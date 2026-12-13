package worker

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const (
	cloudApplyBatch      = 100
	cloudHealthRetention = 72 * time.Hour
	// A server whose agent hasn't been heard from in this long gets no
	// new health sweeps or backups (they would only pile up in its queue).
	cloudOnlineWindow = cloud.OnlineWindow
)

// reconcileCloud is the CloudManager share of a worker tick:
//   - apply results of finished cloud tasks the gateway didn't apply
//     (jobs that expired in the queue, or a failed result hook), so a
//     tenant never stays "provisioning" forever;
//   - queue a health sweep per server that hosts running tenants, at the
//     tenant's configured interval, through the server's agent;
//   - advance migrations with no task in flight (queued ones waiting for
//     a slot, and any whose follow-up the gateway couldn't start);
//   - queue backups that are due under each tenant's policy;
//   - check custom host names' DNS, push changed configs to the cluster
//     proxies and new addresses into running stacks;
//   - prune old health history.
func (w *Worker) reconcileCloud(ctx context.Context, tenantID uuid.UUID) error {
	var created []cloud.Task
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := cloud.EnsureBuiltinTemplates(ctx, tx, tenantID); err != nil {
			return fmt.Errorf("seed templates: %w", err)
		}
		cmds, err := store.ListUnappliedFinishedCloudTasks(ctx, tx, cloudApplyBatch)
		if err != nil {
			return err
		}
		for _, c := range cmds {
			more, err := cloud.ApplyResult(ctx, tx, w.Box, tenantID, c)
			if err != nil {
				return fmt.Errorf("apply %s: %w", c, err)
			}
			created = append(created, more...)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if w.Box != nil {
		err = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			ids, err := store.ListIdleCloudMigrations(ctx, tx)
			if err != nil {
				return err
			}
			for _, id := range ids {
				// One migration that can't advance must not hold up the rest.
				sp, err := tx.Begin(ctx)
				if err != nil {
					return err
				}
				more, err := cloud.AdvanceMigration(ctx, sp, w.Box, tenantID, id)
				if err != nil {
					_ = sp.Rollback(ctx)
					w.Log.Error("cloud migration not advanced", "migration_id", id, "error", err)
					continue
				}
				if err := sp.Commit(ctx); err != nil {
					return err
				}
				created = append(created, more...)
			}
			return nil
		})
		if err != nil {
			return err
		}
		more, err := w.backfillManifests(ctx, tenantID)
		if err != nil {
			return err
		}
		created = append(created, more...)
		more, err = w.scheduleCloudBackups(ctx, tenantID)
		if err != nil {
			return err
		}
		created = append(created, more...)
	}

	// Cluster proxies (the master key is only needed for acme-dns
	// accounts and to reconfigure stacks). A proxy problem must not hold
	// up health sweeps.
	if more, err := w.reconcileCloudProxies(ctx, tenantID); err != nil {
		w.Log.Error("cloud proxies not reconciled", "tenant_id", tenantID, "error", err)
	} else {
		created = append(created, more...)
	}

	err = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		servers, err := store.ListCloudServers(ctx, tx)
		if err != nil {
			return err
		}
		interval := time.Duration(set.HealthIntervalS) * time.Second
		templates, err := cloud.TemplateSpecs(ctx, tx)
		if err != nil {
			return err
		}
		// Proxies get a health sweep even without tenants: it reports who
		// holds the cluster's floating IP.
		proxies, err := store.ListCloudClusterProxies(ctx, tx)
		if err != nil {
			return err
		}
		isProxy := map[uuid.UUID]bool{}
		for _, p := range proxies {
			isProxy[p.ServerID] = true
		}
		for _, cs := range servers {
			if cs.DeviceStatus != "active" || cs.DeviceOS != "linux" {
				continue
			}
			if cs.DeviceLastSeen == nil || time.Since(*cs.DeviceLastSeen) > cloudOnlineWindow {
				continue
			}
			if cs.HealthQueuedAt != nil && time.Since(*cs.HealthQueuedAt) < interval {
				continue
			}
			tenants, err := store.ListCloudTenants(ctx, tx, &cs.ID)
			if err != nil {
				return err
			}
			var checks, stacks []string
			for _, t := range tenants {
				if t.Status != "running" {
					continue
				}
				stacks = append(stacks, fmt.Sprintf("%s %s", t.ID, t.DataPath))
				// The ports of what the tenant actually runs.
				if spec := cloud.EffectiveSpec(t, templates); spec != nil {
					checks = append(checks, cloud.HealthChecks(t.ID, *spec, t.Ports)...)
				}
			}
			if len(stacks) == 0 && !isProxy[cs.ID] {
				continue
			}
			pending, err := store.HasPendingCloudTask(ctx, tx, cs.ID, cloud.ActionHealth)
			if err != nil {
				return err
			}
			if pending {
				continue
			}
			params := map[string]string{
				"CHECKS":    strings.Join(checks, "\n"),
				"STACKS":    strings.Join(stacks, "\n"),
				"DATA_ROOT": cloud.DataRootFor(cs, set),
			}
			if b := cloud.BindAddress(cs); b != "" {
				params["BIND_ADDR"] = b
			}
			t, err := cloud.CreateTask(ctx, tx, tenantID, cs, nil, cloud.ActionHealth, params, nil, interval)
			if err != nil {
				return err
			}
			if err := store.MarkCloudServerHealthQueued(ctx, tx, cs.ID); err != nil {
				return err
			}
			created = append(created, t)
		}
		_, err = store.PruneCloudTenantHealth(ctx, tx, time.Now().Add(-cloudHealthRetention))
		return err
	})
	if err != nil {
		return err
	}

	if w.Gateway != nil {
		for _, t := range created {
			if sent := w.Gateway.DispatchJob(ctx, tenantID, t.DeviceID, t.JobID, t.CommandID); sent {
				_ = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
					return store.MarkJobSent(ctx, tx, t.JobID)
				})
			}
		}
	}
	return nil
}

// scheduleCloudBackups queues a backup task for every tenant whose policy
// says one is due, on the tenant's current server. Tenants in the middle
// of a migration or another task, or whose server is offline, wait.
func (w *Worker) scheduleCloudBackups(ctx context.Context, tenantID uuid.UUID) ([]cloud.Task, error) {
	var created []cloud.Task
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		due, err := store.ListBackupSchedules(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, d := range due {
			if d.Running || (d.Status != "running" && d.Status != "stopped") {
				continue
			}
			if !cloud.BackupDue(d.Policy, d.LastStarted, now) {
				continue
			}
			cs, err := store.GetCloudServer(ctx, tx, d.ServerID)
			if err != nil {
				return err
			}
			if cs.DeviceStatus != "active" || cs.DeviceLastSeen == nil || time.Since(*cs.DeviceLastSeen) > cloudOnlineWindow {
				continue
			}
			// A savepoint per tenant: one that can't be queued must not
			// abort the others.
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			t, err := cloud.StartBackup(ctx, sp, w.Box, tenantID, d.CloudTenantID, nil, "schedule")
			if err != nil {
				_ = sp.Rollback(ctx)
				w.Log.Warn("cloud backup not queued", "cloud_tenant_id", d.CloudTenantID, "error", err)
				// Record the failed attempt so it shows in the tenant's
				// backup list, and so the next try waits for the interval
				// instead of failing again every tick.
				if err := store.InsertFailedCloudBackup(ctx, tx, tenantID, d.CloudTenantID, d.Policy.ID,
					"schedule", "could not start the backup: "+err.Error()); err != nil {
					return err
				}
				continue
			}
			if err := sp.Commit(ctx); err != nil {
				return err
			}
			created = append(created, t)
		}
		return nil
	})
	return created, err
}

// backfillManifests has the agent write a manifest for tenants deployed
// before manifests existed (and reports what images they really run).
func (w *Worker) backfillManifests(ctx context.Context, tenantID uuid.UUID) ([]cloud.Task, error) {
	var created []cloud.Task
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		ids, err := store.TenantsNeedingManifest(ctx, tx, 20)
		if err != nil {
			return err
		}
		for _, id := range ids {
			t, err := store.GetCloudTenant(ctx, tx, id)
			if err != nil {
				return err
			}
			cs, err := store.GetCloudServer(ctx, tx, t.ServerID)
			if err != nil {
				return err
			}
			if cs.DeviceStatus != "active" || cs.DeviceLastSeen == nil || time.Since(*cs.DeviceLastSeen) > cloudOnlineWindow {
				continue
			}
			params, err := cloud.ManifestTaskParams(ctx, tx, t)
			if err != nil {
				w.Log.Warn("cloud manifest not queued", "cloud_tenant_id", id, "error", err)
				continue
			}
			task, err := cloud.CreateTask(ctx, tx, tenantID, cs, &t.ID, cloud.ActionManifest, params, nil, 0)
			if err != nil {
				w.Log.Warn("cloud manifest not queued", "cloud_tenant_id", id, "error", err)
				continue
			}
			created = append(created, task)
		}
		return nil
	})
	return created, err
}

// cloudDomainCheckEvery is how often a custom host name waiting for its
// DNS records is checked.
const cloudDomainCheckEvery = 5 * time.Minute

// reconcileCloudProxies checks pending custom host names, then brings the
// cluster proxies and the stacks' configured addresses up to date.
func (w *Worker) reconcileCloudProxies(ctx context.Context, tenantID uuid.UUID) ([]cloud.Task, error) {
	type pending struct {
		d  store.CloudTenantDomain
		ip string
	}
	var todo []pending
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		list, err := store.ListPendingCloudDomains(ctx, tx, time.Now().Add(-cloudDomainCheckEvery), 50)
		if err != nil || len(list) == 0 {
			return err
		}
		ips := map[uuid.UUID]string{}
		clusters, err := store.ListCloudClusters(ctx, tx)
		if err != nil {
			return err
		}
		for _, c := range clusters {
			ips[c.ID] = c.PublicIP
		}
		for _, d := range list {
			t, err := store.GetCloudTenant(ctx, tx, d.CloudTenantID)
			if err != nil {
				return err
			}
			cs, err := store.GetCloudServer(ctx, tx, t.ServerID)
			if err != nil {
				return err
			}
			if cs.ClusterID == nil {
				continue
			}
			todo = append(todo, pending{d, ips[*cs.ClusterID]})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// DNS lookups outside any transaction.
	type outcome struct {
		id  uuid.UUID
		err error
	}
	results := make([]outcome, 0, len(todo))
	for _, p := range todo {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		verr := cloud.VerifyDomain(lctx, net.DefaultResolver, p.d, p.ip)
		cancel()
		results = append(results, outcome{p.d.ID, verr})
	}
	var created []cloud.Task
	err = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		for _, r := range results {
			var msg *string
			if r.err != nil {
				m := r.err.Error()
				msg = &m
			}
			if err := store.RecordCloudDomainCheck(ctx, tx, r.id, r.err == nil, msg); err != nil {
				return err
			}
		}
		more, err := cloud.ReconcileProxies(ctx, tx, w.Box, tenantID, nil, false, nil)
		if err != nil {
			return fmt.Errorf("cluster proxies: %w", err)
		}
		created = append(created, more...)
		more, err = cloud.ReconfigureTenants(ctx, tx, w.Box, tenantID)
		if err != nil {
			return fmt.Errorf("reconfigure tenants: %w", err)
		}
		created = append(created, more...)
		more, err = cloud.ReconcileFirewalls(ctx, tx, tenantID, nil)
		if err != nil {
			return fmt.Errorf("host firewalls: %w", err)
		}
		created = append(created, more...)
		// Floating IPs: alert and restart keepalived when no proxy holds one.
		more, err = cloud.MonitorClusterVIPs(ctx, tx, w.Box, tenantID, time.Now())
		if err != nil {
			return fmt.Errorf("floating IP monitor: %w", err)
		}
		created = append(created, more...)
		return nil
	})
	return created, err
}

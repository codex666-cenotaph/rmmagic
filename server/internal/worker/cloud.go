package worker

import (
	"context"
	"fmt"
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
	// new health sweeps (they would only pile up in its queue).
	cloudOnlineWindow = 90 * time.Second
)

// reconcileCloud is the CloudManager share of a worker tick:
//   - apply results of finished cloud tasks the gateway didn't apply
//     (jobs that expired in the queue, or a failed result hook), so a
//     tenant never stays "provisioning" forever;
//   - queue a health sweep per server that hosts running tenants, at the
//     tenant's configured interval, through the server's agent;
//   - prune old health history.
func (w *Worker) reconcileCloud(ctx context.Context, tenantID uuid.UUID) error {
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := cloud.EnsureBuiltinTemplates(ctx, tx, tenantID); err != nil {
			return fmt.Errorf("seed templates: %w", err)
		}
		cmds, err := store.ListUnappliedFinishedCloudTasks(ctx, tx, cloudApplyBatch)
		if err != nil {
			return err
		}
		for _, c := range cmds {
			if err := cloud.ApplyResult(ctx, tx, tenantID, c); err != nil {
				return fmt.Errorf("apply %s: %w", c, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	var created []cloud.Task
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
		templates := map[uuid.UUID]cloud.Template{}
		stored, err := store.ListCloudTemplates(ctx, tx)
		if err != nil {
			return err
		}
		for _, st := range stored {
			if t, err := cloud.FromStore(st); err == nil {
				templates[st.ID] = t
			}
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
				if t.TemplateID != nil {
					if tpl, ok := templates[*t.TemplateID]; ok {
						checks = append(checks, cloud.HealthChecks(t.ID, tpl.TemplateSpec, t.Ports)...)
					}
				}
			}
			if len(stacks) == 0 {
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

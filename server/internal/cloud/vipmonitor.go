package cloud

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Floating IP monitor.
//
// A cluster with a floating IP (VIP) needs exactly one proxy holding it:
// with none, every tenant behind the cluster is unreachable. keepalived's
// own state can't be trusted for this (it can report MASTER while the
// address is gone, e.g. after the network was reconfigured underneath it),
// so proxies report whether the VIP is really on one of their interfaces:
// on every health sweep and every proxy sync (vip_held).
//
// Each worker tick, per cluster: when every proxy with a fresh report
// says it doesn't hold the VIP for VIPLostGrace, the monitor opens a
// critical alert (on the primary proxy's device, sent to every
// notification channel) and restarts keepalived on all online proxies,
// again every VIPRemediateEvery while the outage lasts. When a proxy holds
// the VIP again the alert resolves. Two or more holders (split brain) open
// a warning alert; restarting can't settle that safely, so it's left to a
// person.

const (
	// RuleCloudVIP is the alert rule type of the floating IP monitor.
	RuleCloudVIP = "cloud_vip"
	// VIPLostGrace: how long no proxy may hold the VIP before the monitor
	// acts (failover itself takes a few seconds).
	VIPLostGrace = 2 * time.Minute
	// VIPRemediateEvery: the pause between keepalived restarts while the
	// VIP stays lost.
	VIPRemediateEvery = 10 * time.Minute
)

// recordVIPHeld stores a proxy's vip_held report, if it sent one.
func recordVIPHeld(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, kvs []KV) error {
	v, has := firstValue(kvs, "vip_held")
	if !has || (v != "0" && v != "1") {
		return nil
	}
	return store.SetCloudProxyVIPHeld(ctx, tx, serverID, v == "1")
}

// VIPStatus is what the proxies' latest reports say about a cluster's VIP.
type VIPStatus struct {
	// Fresh: proxies with a recent report; Holders: those holding the VIP.
	Fresh   int
	Holders []string
	Missing []string // proxies that report not holding it
}

// ClusterVIPStatus evaluates the proxies' reports no older than fresh.
func ClusterVIPStatus(cl store.CloudCluster, now time.Time, fresh time.Duration) VIPStatus {
	var s VIPStatus
	for _, p := range cl.Proxies {
		if p.VIPHeld == nil || p.VIPCheckedAt == nil || now.Sub(*p.VIPCheckedAt) > fresh {
			continue
		}
		s.Fresh++
		if *p.VIPHeld {
			s.Holders = append(s.Holders, p.ServerName)
		} else {
			s.Missing = append(s.Missing, p.ServerName)
		}
	}
	return s
}

// MonitorClusterVIPs runs the floating IP monitor for an RMM tenant's
// clusters and returns remediation tasks for delivery after commit.
func MonitorClusterVIPs(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, now time.Time) ([]Task, error) {
	clusters, err := store.ListCloudClusters(ctx, tx)
	if err != nil {
		return nil, err
	}
	set, err := store.GetCloudSettings(ctx, tx)
	if err != nil {
		return nil, err
	}
	// A report is current for three health sweeps (at least 5 minutes).
	fresh := 3 * time.Duration(set.HealthIntervalS) * time.Second
	if fresh < 5*time.Minute {
		fresh = 5 * time.Minute
	}
	var out []Task
	for _, cl := range clusters {
		if cl.ProxyVIP == "" || len(cl.Proxies) == 0 {
			// No VIP (any more): nothing to watch; close what was open.
			if cl.VIPLostSince != nil {
				if err := store.SetCloudClusterVIPLost(ctx, tx, cl.ID, nil); err != nil {
					return nil, err
				}
			}
			if err := resolveVIPAlerts(ctx, tx, tenantID, cl, ""); err != nil {
				return nil, err
			}
			continue
		}
		primary, err := store.GetCloudServer(ctx, tx, cl.Proxies[0].ServerID)
		if err != nil {
			return nil, err
		}
		st := ClusterVIPStatus(cl, now, fresh)

		// Split brain: warn, never restart automatically.
		splitKey := vipDedupKey(cl.ID, "split")
		if len(st.Holders) > 1 {
			msg := fmt.Sprintf("Cluster %s: %d proxies hold the floating IP %s (%s)", cl.Name, len(st.Holders),
				cl.ProxyVIP, strings.Join(st.Holders, ", "))
			if err := openVIPAlert(ctx, tx, tenantID, primary.DeviceID, splitKey, "warning", msg, map[string]any{
				"cluster": cl.Name, "vip": cl.ProxyVIP, "holders": st.Holders,
			}); err != nil {
				return nil, err
			}
		} else if err := resolveVIPAlerts(ctx, tx, tenantID, cl, "split"); err != nil {
			return nil, err
		}

		switch {
		case st.Fresh == 0:
			// No current reports (proxies offline or not reporting yet):
			// nothing to conclude; the offline alerts cover the proxies.
			continue
		case len(st.Holders) > 0:
			if cl.VIPLostSince != nil {
				if err := store.SetCloudClusterVIPLost(ctx, tx, cl.ID, nil); err != nil {
					return nil, err
				}
				if err := auditVIP(ctx, tx, tenantID, cl, "cloud.cluster.vip_recovered",
					map[string]any{"holder": st.Holders[0]}); err != nil {
					return nil, err
				}
			}
			if err := resolveVIPAlerts(ctx, tx, tenantID, cl, "lost"); err != nil {
				return nil, err
			}
			continue
		}

		// No proxy with a current report holds the VIP.
		if cl.VIPLostSince == nil {
			if err := store.SetCloudClusterVIPLost(ctx, tx, cl.ID, &now); err != nil {
				return nil, err
			}
			continue
		}
		if now.Sub(*cl.VIPLostSince) < VIPLostGrace {
			continue
		}
		msg := fmt.Sprintf("Cluster %s: no proxy holds the floating IP %s since %s; tenants behind it are unreachable",
			cl.Name, cl.ProxyVIP, cl.VIPLostSince.UTC().Format("15:04 UTC"))
		if err := openVIPAlert(ctx, tx, tenantID, primary.DeviceID, vipDedupKey(cl.ID, "lost"), "critical", msg,
			map[string]any{"cluster": cl.Name, "vip": cl.ProxyVIP, "proxies": st.Missing,
				"lost_since": cl.VIPLostSince.UTC()}); err != nil {
			return nil, err
		}
		if cl.VIPRemediatedAt != nil && now.Sub(*cl.VIPRemediatedAt) < VIPRemediateEvery {
			continue
		}
		if box == nil {
			continue // the proxy config needs the master key
		}
		id := cl.ID
		tasks, err := reconcileProxies(ctx, tx, box, tenantID, &id, true, true, nil)
		if err != nil {
			return nil, err
		}
		if len(tasks) == 0 {
			continue // proxies offline or busy: retried next tick
		}
		if err := store.MarkCloudClusterVIPRemediated(ctx, tx, cl.ID); err != nil {
			return nil, err
		}
		if err := auditVIP(ctx, tx, tenantID, cl, "cloud.cluster.vip_remediate", map[string]any{
			"proxies": len(tasks), "attempt": cl.VIPRemediations + 1, "lost_since": cl.VIPLostSince.UTC(),
		}); err != nil {
			return nil, err
		}
		out = append(out, tasks...)
	}
	return out, nil
}

func vipDedupKey(clusterID uuid.UUID, kind string) string {
	return "cluster:" + clusterID.String() + ":" + RuleCloudVIP + ":" + kind
}

// openVIPAlert opens a monitor alert unless it is already firing, and
// sends it to every notification channel (no pack assignment picks them).
func openVIPAlert(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, key, severity, msg string,
	details map[string]any) error {
	chans, err := store.ListChannels(ctx, tx)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, 0, len(chans))
	for _, c := range chans {
		ids = append(ids, c.ID)
	}
	raw, _ := json.Marshal(details)
	id, inserted, err := store.OpenAlert(ctx, tx, tenantID, deviceID, store.NewAlert{
		RuleType: RuleCloudVIP, DedupKey: key, Severity: severity, Message: msg, Details: raw, ChannelIDs: ids,
	})
	if err != nil || !inserted {
		return err
	}
	return store.EnqueueDeliveries(ctx, tx, tenantID, id, ids, "fired")
}

// resolveVIPAlerts resolves a cluster's firing monitor alerts of one kind
// ("lost", "split"; "" = all).
func resolveVIPAlerts(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, cl store.CloudCluster, kind string) error {
	firing, err := store.ListFiringAlertsByRule(ctx, tx, RuleCloudVIP)
	if err != nil {
		return err
	}
	prefix := "cluster:" + cl.ID.String() + ":" + RuleCloudVIP + ":"
	for _, a := range firing {
		if !strings.HasPrefix(a.DedupKey, prefix) || (kind != "" && a.DedupKey != prefix+kind) {
			continue
		}
		if err := store.ResolveAlert(ctx, tx, a.ID); err != nil {
			return err
		}
		if err := store.EnqueueDeliveries(ctx, tx, tenantID, a.ID, a.ChannelIDs, "resolved"); err != nil {
			return err
		}
	}
	return nil
}

func auditVIP(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, cl store.CloudCluster, action string, details map[string]any) error {
	details["cluster"] = cl.Name
	details["vip"] = cl.ProxyVIP
	raw, _ := json.Marshal(details)
	target := "cloud_cluster"
	id := cl.ID
	return store.InsertAudit(ctx, tx, tenantID, store.AuditEntry{
		ActorType: "system", Action: action, TargetType: &target, TargetID: &id, Details: raw,
	})
}

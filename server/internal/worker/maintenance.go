package worker

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/storage"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// staleDeviceBatch caps how many devices one pass decommissions per
// tenant; later passes catch up.
const staleDeviceBatch = 200

// PruneAgentReleases trims the global agent release catalog to the
// configured number of versions per channel and deletes binaries no
// release uses any more. blobs may be nil (catalog rows only). Exported so
// saving the setting can apply it right away.
func PruneAgentReleases(ctx context.Context, st *store.Store, blobs storage.Store, log *slog.Logger) error {
	var pruned []store.PrunedRelease
	keep := 0
	err := st.System(ctx, func(tx pgx.Tx) error {
		var err error
		if keep, err = store.GetKeepAgentVersions(ctx, tx); err != nil || keep == 0 {
			return err
		}
		pruned, err = store.PruneAgentReleases(ctx, tx, keep)
		return err
	})
	if err != nil {
		return err
	}
	if len(pruned) == 0 {
		return nil
	}
	versions := map[string]bool{}
	for _, p := range pruned {
		versions[p.Channel+"/"+p.Version] = true
		if p.BlobKey != "" && blobs != nil {
			if err := blobs.Delete(ctx, p.BlobKey); err != nil {
				log.Warn("delete pruned agent binary failed", "key", p.BlobKey, "error", err)
			}
		}
	}
	log.Info("pruned old agent releases", "releases", len(pruned), "versions", len(versions), "keep_versions", keep)
	return nil
}

// pruneReleases runs PruneAgentReleases at most every pruneEvery.
func (w *Worker) pruneReleases(ctx context.Context, now time.Time) {
	w.releasePruneMu.Lock()
	if now.Sub(w.lastReleasePrune) < pruneEvery {
		w.releasePruneMu.Unlock()
		return
	}
	w.lastReleasePrune = now
	w.releasePruneMu.Unlock()
	if err := PruneAgentReleases(ctx, w.Store, w.Blobs, w.Log); err != nil {
		w.Log.Error("worker: prune agent releases failed", "error", err)
	}
}

// recentlyRan reports whether a per-tenant task ran within pruneEvery,
// and otherwise records now as its last run.
func recentlyRan(m *sync.Map, tenantID uuid.UUID, now time.Time) bool {
	if last, ok := m.Load(tenantID); ok && now.Sub(last.(time.Time)) < pruneEvery {
		return true
	}
	m.Store(tenantID, now)
	return false
}

// decommissionStale decommissions the tenant's devices that have been
// offline longer than its setting (default 90 days, 0 = off): their
// credentials are revoked as with the Decommission button, and each is
// audited. Runs with the log pruning cadence.
func (w *Worker) decommissionStale(ctx context.Context, tenantID uuid.UUID, now time.Time) error {
	var done []store.StaleDevice
	days := 0
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		if days, err = store.GetDecommissionOfflineDays(ctx, tx); err != nil || days == 0 {
			return err
		}
		stale, err := store.ListStaleDevices(ctx, tx, now.AddDate(0, 0, -days), staleDeviceBatch)
		if err != nil {
			return err
		}
		for _, d := range stale {
			if err := store.DecommissionDevice(ctx, tx, d.ID); err != nil {
				return err
			}
			id := d.ID
			if err := store.InsertAudit(ctx, tx, tenantID, store.AuditEntry{
				ActorType: "system", Action: "device.decommission",
				TargetType: strPtr("device"), TargetID: &id,
				Details: mustJSONRaw(map[string]any{
					"reason": "offline", "hostname": d.Hostname,
					"last_seen_at": d.LastSeen, "offline_days_setting": days,
				}),
			}); err != nil {
				return err
			}
		}
		done = stale
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range done {
		w.Log.Info("decommissioned offline device", "tenant_id", tenantID, "device_id", d.ID,
			"hostname", d.Hostname, "last_seen_at", d.LastSeen, "offline_days_setting", days)
		if w.Gateway != nil {
			w.Gateway.Decommission(ctx, d.ID)
		}
	}
	return nil
}

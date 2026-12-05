package worker

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/rollout"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// rolloutInterval: how often running rolling updates are stepped. Short,
// so the next device follows soon after the previous one reconnects.
const rolloutInterval = 5 * time.Second

// runRollouts steps rolling agent updates until ctx ends. Offers go out
// over this process's gateway, so a worker without one leaves them be.
func (w *Worker) runRollouts(ctx context.Context) {
	if w.Gateway == nil {
		return
	}
	t := time.NewTicker(rolloutInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.TickRollouts(ctx)
		}
	}
}

// TickRollouts steps every tenant's running rolling update once.
func (w *Worker) TickRollouts(ctx context.Context) {
	if w.Gateway == nil {
		return
	}
	var tenants []uuid.UUID
	if err := w.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		tenants, err = store.WorkerListTenants(ctx, tx)
		return err
	}); err != nil {
		w.Log.Error("rollouts: list tenants failed", "error", err)
		return
	}
	for _, tenantID := range tenants {
		if ctx.Err() != nil {
			return
		}
		if err := w.stepRollout(ctx, tenantID); err != nil {
			w.Log.Error("rollout step failed", "tenant_id", tenantID, "error", err)
		}
	}
}

func (w *Worker) stepRollout(ctx context.Context, tenantID uuid.UUID) error {
	var offer *store.AgentRelease
	var offerDevice uuid.UUID
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		r, err := store.ClaimRunningRollout(ctx, tx)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		devs, err := store.ListRolloutDevices(ctx, tx)
		if err != nil {
			return err
		}
		next, changed, dev := rollout.Step(r, devs, w.Gateway.Connected, time.Now())
		if !changed {
			return nil
		}
		if dev != nil {
			rel, err := store.GetRelease(ctx, tx, *dev.ReleaseID)
			if err != nil {
				return err
			}
			if err := store.OfferDeviceUpdate(ctx, tx, tenantID, dev.ID, rel.Version, r.CreatedBy); err != nil {
				return err
			}
			offer, offerDevice = &rel, dev.ID
			w.Log.Info("rolling update: offering", "tenant_id", tenantID, "device_id", dev.ID,
				"hostname", dev.Hostname, "version", rel.Version)
		}
		if next.Status != r.Status {
			w.Log.Info("rolling update "+next.Status, "tenant_id", tenantID, "rollout_id", r.ID,
				"updated", next.UpdatedCount, "reason", next.PausedReason)
		}
		return store.SaveRollout(ctx, tx, next)
	})
	if err != nil {
		return err
	}
	// Sent after commit, so the agent's progress reports find the offer.
	// A device that dropped meanwhile gets it again when it reconnects.
	if offer != nil && !w.Gateway.OfferUpdate(ctx, offerDevice, *offer) {
		w.Log.Warn("rolling update: device went offline before the offer", "device_id", offerDevice)
	}
	return nil
}

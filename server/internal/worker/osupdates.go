package worker

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/osupdate"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const (
	// osScanMaxAge: how stale a device's OS update scan may get before the
	// worker queues a new one (so the fleet's builds and the latest
	// available versions stay current).
	osScanMaxAge = 12 * time.Hour
	// osScansPerTick caps the scans queued per tenant per tick, so a large
	// fleet coming online spreads its scans out.
	osScansPerTick = 50
)

// reconcileOSUpdates keeps every device's OS update status fresh and fires
// the OS update policies whose window is open. Jobs are created in one
// transaction and delivered to online agents after commit.
func (w *Worker) reconcileOSUpdates(ctx context.Context, tenantID uuid.UUID, now time.Time) error {
	var created []store.PendingJob
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		scans, err := w.queueOSScans(ctx, tx, tenantID, now)
		if err != nil {
			return err
		}
		created = append(created, scans...)

		policies, err := store.ListEnabledOSUpdatePolicies(ctx, tx)
		if err != nil {
			return err
		}
		for _, p := range policies {
			jobs, err := w.firePolicyWindow(ctx, tx, tenantID, p, now)
			if err != nil {
				return err
			}
			created = append(created, jobs...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.deliver(ctx, tenantID, created)
	return nil
}

func (w *Worker) deliver(ctx context.Context, tenantID uuid.UUID, jobs []store.PendingJob) {
	if w.Gateway == nil {
		return
	}
	for _, j := range jobs {
		if sent := w.Gateway.DispatchJob(ctx, tenantID, j.DeviceID, j.JobID, j.CommandID); sent {
			_ = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
				return store.MarkJobSent(ctx, tx, j.JobID)
			})
		}
	}
}

// queueOSScans queues a scan for devices whose OS status is missing,
// stale, or due for a re-check after an install rebooted them.
func (w *Worker) queueOSScans(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, now time.Time) ([]store.PendingJob, error) {
	due, err := store.DevicesDueForOSScan(ctx, tx, osScanMaxAge, osScansPerTick)
	if err != nil {
		return nil, err
	}
	params := osupdate.Params{Action: osupdate.ActionScan}.JSON()
	var out []store.PendingJob
	for _, d := range due {
		lang, body, ok := osupdate.Script(d.OS)
		if !ok {
			continue
		}
		jobID, commandID, err := store.CreateOSUpdateJob(ctx, tx, tenantID, d.ID, nil, nil,
			osupdate.ScanTimeoutS, now.Add(osupdate.ScanExpiry), params, body, lang)
		if err != nil {
			return nil, err
		}
		out = append(out, store.PendingJob{JobID: jobID, CommandID: commandID, DeviceID: d.ID})
	}
	return out, nil
}

// firePolicyWindow queues an install on every matching device once per
// policy window. The jobs expire when the window closes, so a device that
// stays offline through the window is not patched outside it.
func (w *Worker) firePolicyWindow(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p store.OSUpdatePolicy, now time.Time) ([]store.PendingJob, error) {
	sched, err := osupdate.NewSchedule(p.ScheduleKind, p.DaysOfWeek, p.StartTime, p.DurationMinutes, p.Timezone)
	if err != nil {
		w.Log.Warn("os update policy has an invalid schedule", "policy_id", p.ID, "error", err)
		return nil, nil
	}
	start, end, open := sched.Current(now)
	if !open || (p.LastWindowAt != nil && !p.LastWindowAt.Before(start)) {
		return nil, nil
	}
	claimed, err := store.ClaimOSUpdatePolicyWindow(ctx, tx, p.ID, start)
	if err != nil || !claimed {
		return nil, err
	}

	devices, err := store.DevicesInScope(ctx, tx, p.ScopeType, p.ScopeID)
	if err != nil {
		return nil, err
	}
	statuses, err := store.ListDeviceOSStatus(ctx, tx)
	if err != nil {
		return nil, err
	}
	busy, err := store.OSUpdateJobsInFlight(ctx, tx)
	if err != nil {
		return nil, err
	}
	params := osupdate.Params{
		Action: osupdate.ActionInstall, Include: p.Include,
		AllowUpgrade: p.AllowUpgrades, Reboot: p.Reboot,
	}.JSON()
	policyID := p.ID
	var out []store.PendingJob
	skipped := map[string]int{}
	for _, d := range devices {
		var st *store.DeviceOSStatus
		if s, ok := statuses[d.ID]; ok {
			st = &s
		}
		if why := osupdate.PolicyTarget(p, d, st, busy[d.ID], now); why != "" {
			skipped[why]++
			continue
		}
		lang, body, _ := osupdate.Script(d.OS)
		jobID, commandID, err := store.CreateOSUpdateJob(ctx, tx, tenantID, d.ID, nil, &policyID,
			osupdate.InstallTimeoutS, end, params, body, lang)
		if err != nil {
			return nil, err
		}
		out = append(out, store.PendingJob{JobID: jobID, CommandID: commandID, DeviceID: d.ID})
	}
	if err := store.SetOSUpdatePolicyJobCount(ctx, tx, p.ID, len(out)); err != nil {
		return nil, err
	}
	if err := store.InsertAudit(ctx, tx, tenantID, store.AuditEntry{
		ActorType: "system", Action: "os_update_policy.run",
		TargetType: strPtr("os_update_policy"), TargetID: &policyID,
		Details: mustJSONRaw(map[string]any{
			"policy_name": p.Name, "window_start": start, "window_end": end,
			"jobs_created": len(out), "skipped": skipped,
		}),
	}); err != nil {
		return nil, err
	}
	w.Log.Info("os update policy window fired", "policy_id", p.ID, "name", p.Name,
		"window_start", start, "jobs", len(out))
	return out, nil
}

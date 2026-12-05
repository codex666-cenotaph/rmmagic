package osupdate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// RescanDelay is how long after an install that rebooted the device the
// worker queues a fresh scan (the device must be back up first).
const RescanDelay = 15 * time.Minute

// ApplyResult records a finished os_update job's outcome on the device's
// OS status. It is a no-op for any other job, and for jobs still running.
func ApplyResult(ctx context.Context, tx pgx.Tx, commandID string) error {
	j, err := store.GetOSUpdateJobByCommand(ctx, tx, commandID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch j.Status {
	case "succeeded", "failed", "timed_out", "expired":
	default:
		return nil
	}
	at := time.Now()
	if j.FinishedAt != nil {
		at = *j.FinishedAt
	}
	params := ParseParams(j.Parameters)
	r := Parse(j.Output)

	if params.Action == ActionReboot {
		// A restart reports no scan; only a run that scheduled the restart
		// changes the status. A failed one shows in the device's runs.
		if j.Status != "succeeded" || !r.Rebooting {
			return nil
		}
		return store.RecordOSReboot(ctx, tx, j.TenantID, j.DeviceID, at, at.Add(RescanDelay))
	}

	if r.Scanned {
		updates, _ := json.Marshal(nonNil(r.Updates))
		if err := store.RecordOSScan(ctx, tx, j.TenantID, j.DeviceID, store.OSScan{
			OSName: r.OSName, OSVersion: r.OSVersion, OSBuild: r.OSBuild,
			DetectedClass: r.Class, Source: r.Source,
			LatestVersion: r.LatestVersion, UpgradeAvailable: r.UpgradeAvailable,
			PendingCount: r.Pending, SecurityCount: r.Security,
			RebootRequired: r.RebootRequired || r.Rebooting,
			Updates:        updates, ScannedAt: at,
		}); err != nil {
			return err
		}
	} else {
		msg := r.Error
		if msg == "" {
			msg = failureMessage(j.Status, j.Output)
		}
		if err := store.RecordOSScanError(ctx, tx, j.TenantID, j.DeviceID,
			r.OSName, r.OSVersion, r.OSBuild, r.Class, msg); err != nil {
			return err
		}
	}

	if params.Action != ActionInstall {
		return nil
	}
	status := r.InstallStatus
	if status == "" || j.Status != "succeeded" {
		// The run didn't get as far as reporting, or the agent marked it
		// failed / timed out: the job status is the truth.
		status = j.Status
		if status == "succeeded" {
			status = "ok"
		}
	}
	if r.Rebooting {
		status = "rebooting"
	}
	var rescan *time.Time
	if r.Rebooting {
		t := at.Add(RescanDelay)
		rescan = &t
	}
	return store.RecordOSInstall(ctx, tx, j.TenantID, j.DeviceID, at, status, r.Installed, rescan)
}

// failureMessage is the error shown for a run that reported no error of
// its own: the job status and the tail of its output.
func failureMessage(status, output string) string {
	msg := "scan " + strings.ReplaceAll(status, "_", " ")
	if status == "succeeded" {
		msg = "the scan reported no result"
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < 3; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, "OSU ") {
			tail = append([]string{l}, tail...)
		}
	}
	if len(tail) > 0 {
		msg += ": " + strings.Join(tail, " / ")
	}
	return clip(msg, 1000)
}

func nonNil(u []Update) []Update {
	if u == nil {
		return []Update{}
	}
	return u
}

// --- device classes ----------------------------------------------------------

// Device classes a policy targets.
const (
	ClassAll         = "all"
	ClassServer      = "server"
	ClassWorkstation = "workstation"
)

// EffectiveClass is how policies class a device: the "server" or
// "workstation" tag when the device has one, else what the OS reported
// (Windows Server / a Linux host without a graphical target -> server),
// else "" (not scanned yet: only "all devices" policies pick it up).
func EffectiveClass(tags []string, detected string) string {
	for _, t := range tags {
		if t == ClassServer {
			return ClassServer
		}
	}
	for _, t := range tags {
		if t == ClassWorkstation {
			return ClassWorkstation
		}
	}
	return detected
}

// --- policy targeting ----------------------------------------------------------

// PolicyTarget decides whether a policy window should queue an install on
// a device. It returns a reason when it shouldn't ("" = queue it).
func PolicyTarget(p store.OSUpdatePolicy, dev store.Device, st *store.DeviceOSStatus, busy map[string]bool, now time.Time) string {
	if !Supported(dev.OS) {
		return "OS updates aren't supported on " + dev.OS
	}
	if len(p.OSFilter) > 0 && !contains(p.OSFilter, dev.OS) {
		return "OS not selected"
	}
	detected := ""
	if st != nil {
		detected = st.DetectedClass
	}
	if p.DeviceClass != ClassAll && EffectiveClass(dev.Tags, detected) != p.DeviceClass {
		return "device class"
	}
	if busy[ActionInstall] {
		return "an install is already queued or running"
	}
	if busy[ActionReboot] {
		return "a restart is queued or running"
	}
	// A fresh scan that found nothing to do: skip the run (no job noise),
	// unless the policy reboots anyway or a reboot is still pending.
	if st != nil && st.ScannedAt != nil && st.Error == "" &&
		now.Sub(*st.ScannedAt) < 24*time.Hour && p.Reboot != RebootAlways &&
		!(st.RebootRequired && p.Reboot == RebootIfRequired) {
		work := st.PendingCount
		if p.Include == IncludeSecurity {
			work = st.SecurityCount
		}
		if p.AllowUpgrades && st.UpgradeAvailable {
			work++
		}
		if work == 0 {
			return "up to date"
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

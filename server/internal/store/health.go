package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Health states a device (or one of its checks) can be in. Ordered worst
// to best by healthRank; aggregation takes the worst across a device's
// checks.
const (
	HealthHealthy  = "healthy"
	HealthWarning  = "warning"
	HealthCritical = "critical"
	HealthUnknown  = "unknown"
)

// Check-type values for schedules. "none" is a plain (non-health)
// schedule; the others interpret a job result into a health state.
const (
	CheckNone     = "none"
	CheckExitCode = "exit_code"
	CheckOutput   = "output"
)

// healthRank orders states from worst (highest) to best so a device's
// overall health is the max over its checks.
func healthRank(status string) int {
	switch status {
	case HealthCritical:
		return 3
	case HealthWarning:
		return 2
	case HealthUnknown:
		return 1
	default: // healthy
		return 0
	}
}

// DeviceHealthCheck is the latest result of one health check on one
// device. JSON tags match the dashboard's snake_case shape.
type DeviceHealthCheck struct {
	ScheduleID uuid.UUID  `json:"schedule_id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Message    string     `json:"message"`
	JobID      *uuid.UUID `json:"job_id"`
	CheckedAt  time.Time  `json:"checked_at"`
}

// healthTokenRe matches a "HEALTH=<status>" token anywhere in script
// output (case-insensitive key and value); the last match wins.
var healthTokenRe = regexp.MustCompile(`(?i)\bHEALTH\s*[=:]\s*(healthy|ok|pass|passing|warning|warn|critical|crit|fail|failed|failing)\b`)

// MapHealth derives a health status from a check-schedule's job result.
// checkType selects the mapping; exitCode is nil when the job did not run
// to a normal completion (timeout/expiry), which is treated as critical
// for exit-code checks. The returned message is a short human summary.
func MapHealth(checkType string, warningExitCodes []int32, exitCode *int, output string) (status, message string) {
	switch checkType {
	case CheckExitCode:
		if exitCode == nil {
			return HealthCritical, "check did not complete"
		}
		if *exitCode == 0 {
			return HealthHealthy, "exit code 0"
		}
		for _, c := range warningExitCodes {
			if int(c) == *exitCode {
				return HealthWarning, "exit code " + itoa(*exitCode)
			}
		}
		return HealthCritical, "exit code " + itoa(*exitCode)

	case CheckOutput:
		m := healthTokenRe.FindAllStringSubmatch(output, -1)
		if len(m) == 0 {
			return HealthUnknown, "no HEALTH token in output"
		}
		token := strings.ToLower(m[len(m)-1][1])
		// Name what the script flagged ("[WARN] reboot pending") rather
		// than only the verdict, so the device says what to look at.
		issues := issueLines(output)
		switch token {
		case "healthy", "ok", "pass", "passing":
			return HealthHealthy, "output reported " + token
		case "warning", "warn":
			if issues != "" {
				return HealthWarning, issues
			}
			return HealthWarning, "output reported " + token
		default: // critical, crit, fail, failed, failing
			if issues != "" {
				return HealthCritical, issues
			}
			return HealthCritical, "output reported " + token
		}

	default:
		return "", ""
	}
}

// issueLineRe matches a line a check script marks as a problem:
// "[WARN] reboot pending", "[CRIT] disk C: 97%", "WARNING: ...".
var issueLineRe = regexp.MustCompile(`(?im)^\s*\[?(?:warn|warning|crit|critical|fail|failed|error)\]?\s*[:\-]?\s+(\S.*?)\s*$`)

// issueLines returns the problems a check's output lists, joined with
// "; ", or "" when it lists none.
func issueLines(output string) string {
	var out []string
	for _, m := range issueLineRe.FindAllStringSubmatch(output, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, "; ")
}

// HealthReasonPendingReboot: the device's only problem is a pending
// reboot, shown as "pending reboot" instead of a plain warning.
const HealthReasonPendingReboot = "pending_reboot"

var rebootRe = regexp.MustCompile(`(?i)\b(reboot|restart|herstart|neustart)`)

// rebootOnly reports whether every problem in a check message is about a
// pending reboot.
func rebootOnly(message string) bool {
	if strings.TrimSpace(message) == "" {
		return false
	}
	for _, part := range strings.Split(message, "; ") {
		if !rebootRe.MatchString(part) {
			return false
		}
	}
	return true
}

// HealthSummary is a device's overall health (the worst of its checks)
// and, when one cause explains it, why (HealthReason*).
type HealthSummary struct {
	Status string
	Reason string
}

// SummarizeHealth folds check results into a HealthSummary: the worst
// status, with reason pending_reboot when the device is in warning only
// because of pending reboots.
func SummarizeHealth(checks []DeviceHealthCheck) HealthSummary {
	h := HealthSummary{}
	for _, c := range checks {
		if h.Status == "" || healthRank(c.Status) > healthRank(h.Status) {
			h.Status = c.Status
		}
	}
	if h.Status != HealthWarning {
		return h
	}
	for _, c := range checks {
		if c.Status == HealthWarning && !rebootOnly(c.Message) {
			return h
		}
	}
	h.Reason = HealthReasonPendingReboot
	return h
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// jobHealthSource is the job + its check-schedule config, looked up by
// command_id. The INNER JOIN means non-check schedules (and ad-hoc jobs
// with no schedule) produce no row, so RecordJobHealth no-ops on them.
type jobHealthSource struct {
	TenantID         uuid.UUID
	DeviceID         uuid.UUID
	ScheduleID       uuid.UUID
	JobID            uuid.UUID
	CheckType        string
	WarningExitCodes []int32
}

// RecordJobHealth maps a completed check-schedule job to a health state
// and upserts it as the device's current result for that check. A warning
// result marks the job succeeded: the check ran fine and the warning lives
// on the device, not the job. Jobs not produced by a health-check schedule
// are ignored. Safe to call on duplicate completions: the upsert just
// rewrites the same row.
func RecordJobHealth(ctx context.Context, tx pgx.Tx, commandID string, exitCode *int, output string) error {
	var src jobHealthSource
	err := tx.QueryRow(ctx, `
		SELECT j.tenant_id, j.device_id, j.schedule_id, j.id, sc.check_type, sc.warning_exit_codes
		FROM jobs j
		JOIN schedules sc ON sc.id = j.schedule_id
		WHERE j.command_id = $1 AND sc.check_type <> 'none'`, commandID).
		Scan(&src.TenantID, &src.DeviceID, &src.ScheduleID, &src.JobID, &src.CheckType, &src.WarningExitCodes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not a health check
	}
	if err != nil {
		return err
	}

	status, message := MapHealth(src.CheckType, src.WarningExitCodes, exitCode, output)
	if status == "" {
		return nil
	}
	if len(message) > 500 {
		message = message[:500]
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO device_health (tenant_id, device_id, schedule_id, status, message, job_id, checked_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (device_id, schedule_id)
		DO UPDATE SET status = EXCLUDED.status, message = EXCLUDED.message,
		              job_id = EXCLUDED.job_id, checked_at = now()`,
		src.TenantID, src.DeviceID, src.ScheduleID, status, message, src.JobID)
	if err != nil {
		return err
	}
	// A warning is a successful check run that found something to look at:
	// the device shows the warning, but the job itself did its work. The
	// agent reports any non-zero exit as failed, so a warning exit code (or
	// a HEALTH=warning script exiting non-zero) would otherwise leave a
	// failed job behind. Checks that did not complete (exitCode nil) and
	// critical results keep their status.
	if status == HealthWarning && exitCode != nil {
		_, err = tx.Exec(ctx, `UPDATE jobs SET status = 'succeeded' WHERE id = $1 AND status = 'failed'`, src.JobID)
	}
	return err
}

// ListDeviceHealth returns the latest result of every health check that
// has run on the device, worst first.
func ListDeviceHealth(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]DeviceHealthCheck, error) {
	rows, err := tx.Query(ctx, `
		SELECT dh.schedule_id, sc.name, dh.status, dh.message, dh.job_id, dh.checked_at
		FROM device_health dh
		JOIN schedules sc ON sc.id = dh.schedule_id
		WHERE dh.device_id = $1
		ORDER BY dh.checked_at DESC`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeviceHealthCheck
	for rows.Next() {
		var c DeviceHealthCheck
		if err := rows.Scan(&c.ScheduleID, &c.Name, &c.Status, &c.Message, &c.JobID, &c.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Stable worst-first ordering on top of the recency ordering.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && healthRank(out[j].Status) > healthRank(out[j-1].Status); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// CombineHealth folds a device's pack health tree state (tree; "" when no
// pack applies or the device was never evaluated) into the summary of
// its script health checks: the worse of the two (docs/PACKS.md). The
// pending-reboot reason survives only while the checks alone explain the
// result, i.e. the tree is strictly better than the checks.
func CombineHealth(checks HealthSummary, tree string) HealthSummary {
	if tree == "" {
		return checks
	}
	if checks.Status == "" || healthRank(tree) > healthRank(checks.Status) {
		return HealthSummary{Status: tree}
	}
	if healthRank(tree) == healthRank(checks.Status) {
		return HealthSummary{Status: checks.Status}
	}
	return checks
}

// DeviceHealthMap returns each device's overall health: the worst of its
// script health checks and its pack health tree, and why when one cause
// explains it. Devices with neither are absent from the map; callers
// treat absence as "unknown".
func DeviceHealthMap(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]HealthSummary, error) {
	rows, err := tx.Query(ctx, `SELECT device_id, status, message FROM device_health`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	checks := map[uuid.UUID][]DeviceHealthCheck{}
	for rows.Next() {
		var id uuid.UUID
		var c DeviceHealthCheck
		if err := rows.Scan(&id, &c.Status, &c.Message); err != nil {
			return nil, err
		}
		checks[id] = append(checks[id], c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := make(map[uuid.UUID]HealthSummary, len(checks))
	for id, cs := range checks {
		out[id] = SummarizeHealth(cs)
	}

	trows, err := tx.Query(ctx, `SELECT device_id, state FROM device_pack_health WHERE state IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer trows.Close()
	for trows.Next() {
		var id uuid.UUID
		var state string
		if err := trows.Scan(&id, &state); err != nil {
			return nil, err
		}
		out[id] = CombineHealth(out[id], state)
	}
	return out, trows.Err()
}

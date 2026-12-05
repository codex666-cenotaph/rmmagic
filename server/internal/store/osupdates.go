package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeviceOSStatus is a device's latest OS update scan (device_os_status).
type DeviceOSStatus struct {
	DeviceID          uuid.UUID
	OSName            string
	OSVersion         string
	OSBuild           string
	DetectedClass     string
	Source            string
	LatestVersion     string
	UpgradeAvailable  bool
	PendingCount      int
	SecurityCount     int
	RebootRequired    bool
	Updates           json.RawMessage
	Error             string
	ScannedAt         *time.Time
	LastInstallAt     *time.Time
	LastInstallStatus string
	LastInstallCount  int
	RescanAt          *time.Time
	LastRebootAt      *time.Time
	UpdatedAt         time.Time
}

const osStatusSelect = `
	SELECT device_id, os_name, os_version, os_build, detected_class, source,
	       latest_version, upgrade_available, pending_count, security_count,
	       reboot_required, updates, error, scanned_at, last_install_at,
	       last_install_status, last_install_count, rescan_at, last_reboot_at, updated_at
	FROM device_os_status`

func scanOSStatus(row pgx.Row) (DeviceOSStatus, error) {
	var s DeviceOSStatus
	err := row.Scan(&s.DeviceID, &s.OSName, &s.OSVersion, &s.OSBuild, &s.DetectedClass, &s.Source,
		&s.LatestVersion, &s.UpgradeAvailable, &s.PendingCount, &s.SecurityCount,
		&s.RebootRequired, &s.Updates, &s.Error, &s.ScannedAt, &s.LastInstallAt,
		&s.LastInstallStatus, &s.LastInstallCount, &s.RescanAt, &s.LastRebootAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// GetDeviceOSStatus returns a device's OS status, ErrNotFound before its
// first scan.
func GetDeviceOSStatus(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (DeviceOSStatus, error) {
	return scanOSStatus(tx.QueryRow(ctx, osStatusSelect+` WHERE device_id = $1`, deviceID))
}

// ListDeviceOSStatus returns every scanned device's OS status, keyed by
// device.
func ListDeviceOSStatus(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]DeviceOSStatus, error) {
	rows, err := tx.Query(ctx, osStatusSelect)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]DeviceOSStatus{}
	for rows.Next() {
		s, err := scanOSStatus(rows)
		if err != nil {
			return nil, err
		}
		out[s.DeviceID] = s
	}
	return out, rows.Err()
}

// OSScan is a completed scan to record.
type OSScan struct {
	OSName           string
	OSVersion        string
	OSBuild          string
	DetectedClass    string
	Source           string
	LatestVersion    string
	UpgradeAvailable bool
	PendingCount     int
	SecurityCount    int
	RebootRequired   bool
	Updates          json.RawMessage
	ScannedAt        time.Time
}

// RecordOSScan stores a successful scan and clears any earlier error and
// pending rescan.
func RecordOSScan(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, s OSScan) error {
	if len(s.Updates) == 0 {
		s.Updates = json.RawMessage(`[]`)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO device_os_status (device_id, tenant_id, os_name, os_version, os_build,
		    detected_class, source, latest_version, upgrade_available, pending_count,
		    security_count, reboot_required, updates, error, scanned_at, rescan_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'',$14,NULL,now())
		ON CONFLICT (device_id) DO UPDATE SET
		    os_name = EXCLUDED.os_name, os_version = EXCLUDED.os_version,
		    os_build = EXCLUDED.os_build, detected_class = EXCLUDED.detected_class,
		    source = EXCLUDED.source, latest_version = EXCLUDED.latest_version,
		    upgrade_available = EXCLUDED.upgrade_available,
		    pending_count = EXCLUDED.pending_count, security_count = EXCLUDED.security_count,
		    reboot_required = EXCLUDED.reboot_required, updates = EXCLUDED.updates,
		    error = '', scanned_at = EXCLUDED.scanned_at, rescan_at = NULL, updated_at = now()`,
		deviceID, tenantID, s.OSName, s.OSVersion, s.OSBuild, s.DetectedClass, s.Source,
		s.LatestVersion, s.UpgradeAvailable, s.PendingCount, s.SecurityCount,
		s.RebootRequired, s.Updates, s.ScannedAt)
	return err
}

// RecordOSScanError notes a failed scan; the last good scan stays. The
// identity fields are filled in when the failed run still reported them
// (a device whose very first scan fails is still listed with its build).
func RecordOSScanError(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	osName, osVersion, osBuild, class, msg string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_os_status (device_id, tenant_id, os_name, os_version, os_build,
		    detected_class, error, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,now())
		ON CONFLICT (device_id) DO UPDATE SET
		    os_name = COALESCE(NULLIF(EXCLUDED.os_name, ''), device_os_status.os_name),
		    os_version = COALESCE(NULLIF(EXCLUDED.os_version, ''), device_os_status.os_version),
		    os_build = COALESCE(NULLIF(EXCLUDED.os_build, ''), device_os_status.os_build),
		    detected_class = COALESCE(NULLIF(EXCLUDED.detected_class, ''), device_os_status.detected_class),
		    error = EXCLUDED.error, rescan_at = NULL, updated_at = now()`,
		deviceID, tenantID, osName, osVersion, osBuild, class, msg)
	return err
}

// RecordOSInstall stores the outcome of an install run. rescanAt, when
// set, asks the worker for a fresh scan after the device has rebooted.
func RecordOSInstall(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	at time.Time, status string, count int, rescanAt *time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_os_status (device_id, tenant_id, last_install_at,
		    last_install_status, last_install_count, rescan_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,now())
		ON CONFLICT (device_id) DO UPDATE SET
		    last_install_at = EXCLUDED.last_install_at,
		    last_install_status = EXCLUDED.last_install_status,
		    last_install_count = EXCLUDED.last_install_count,
		    rescan_at = EXCLUDED.rescan_at, updated_at = now()`,
		deviceID, tenantID, at, status, count, rescanAt)
	return err
}

// RecordOSReboot notes a restart the device has carried out: the pending
// restart is cleared and the worker rescans at rescanAt, once the device is
// back, to confirm it.
func RecordOSReboot(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	at, rescanAt time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_os_status (device_id, tenant_id, last_reboot_at, rescan_at, updated_at)
		VALUES ($1,$2,$3,$4,now())
		ON CONFLICT (device_id) DO UPDATE SET
		    reboot_required = false, last_reboot_at = EXCLUDED.last_reboot_at,
		    rescan_at = EXCLUDED.rescan_at, updated_at = now()`,
		deviceID, tenantID, at, rescanAt)
	return err
}

// CreateOSUpdateJob inserts one os_update job: a server-provided script
// snapshot (no library script) with its action in the parameters.
// policyID is set for jobs an OS update policy created.
func CreateOSUpdateJob(ctx context.Context, tx pgx.Tx,
	tenantID, deviceID uuid.UUID, createdBy, policyID *uuid.UUID,
	timeoutS int, expiresAt time.Time, params json.RawMessage,
	scriptBody, language string) (uuid.UUID, string, error) {
	var id uuid.UUID
	var commandID string
	err := tx.QueryRow(ctx, `
		INSERT INTO jobs (tenant_id, device_id, kind, timeout_s, expires_at,
		                  parameters, script_body, language, created_by, os_update_policy_id)
		VALUES ($1,$2,'os_update',$3,$4,$5,$6,$7,$8,$9)
		RETURNING id, command_id`,
		tenantID, deviceID, timeoutS, expiresAt, params, scriptBody, language, createdBy, policyID).
		Scan(&id, &commandID)
	return id, commandID, err
}

// OSUpdateInFlight reports which of the device's os_update actions are
// queued or running: "scan" and/or "install".
func OSUpdateInFlight(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT COALESCE(parameters->>'ACTION', '')
		FROM jobs
		WHERE device_id = $1 AND kind = 'os_update'
		  AND status IN ('pending', 'sent', 'running') AND expires_at > now()`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out[a] = true
	}
	return out, rows.Err()
}

// OSUpdateJobsInFlight is OSUpdateInFlight for every device at once:
// device -> action -> true.
func OSUpdateJobsInFlight(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]map[string]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT device_id, COALESCE(parameters->>'ACTION', '')
		FROM jobs
		WHERE kind = 'os_update'
		  AND status IN ('pending', 'sent', 'running') AND expires_at > now()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[string]bool{}
	for rows.Next() {
		var id uuid.UUID
		var a string
		if err := rows.Scan(&id, &a); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]bool{}
		}
		out[id][a] = true
	}
	return out, rows.Err()
}

// OSUpdateJob is a finished os_update job, as ApplyResult needs it.
type OSUpdateJob struct {
	JobID      uuid.UUID
	TenantID   uuid.UUID
	DeviceID   uuid.UUID
	Status     string
	Parameters json.RawMessage
	Output     string
	ExitCode   *int
	FinishedAt *time.Time
}

// GetOSUpdateJobByCommand returns the os_update job with this command ID,
// ErrNotFound for any other kind of job.
func GetOSUpdateJobByCommand(ctx context.Context, tx pgx.Tx, commandID string) (OSUpdateJob, error) {
	var j OSUpdateJob
	var out *string
	err := tx.QueryRow(ctx, `
		SELECT j.id, j.tenant_id, j.device_id, j.status, j.parameters,
		       o.output, o.exit_code, j.finished_at
		FROM jobs j
		LEFT JOIN job_outputs o ON o.job_id = j.id
		WHERE j.command_id = $1 AND j.kind = 'os_update'`, commandID).
		Scan(&j.JobID, &j.TenantID, &j.DeviceID, &j.Status, &j.Parameters, &out, &j.ExitCode, &j.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrNotFound
	}
	if out != nil {
		j.Output = *out
	}
	return j, err
}

// DevicesDueForOSScan lists active devices of a supported OS, seen in the
// last week, whose scan is older than maxAge (or never ran, or a rescan
// is due after an install) and that have no os_update job in flight.
func DevicesDueForOSScan(ctx context.Context, tx pgx.Tx, maxAge time.Duration, limit int) ([]Device, error) {
	rows, err := tx.Query(ctx, deviceSelect+`
		LEFT JOIN device_os_status st ON st.device_id = d.id
		WHERE d.status = 'active'
		  AND d.os IN ('linux', 'windows', 'darwin')
		  AND d.last_seen_at > now() - interval '7 days'
		  AND (st.device_id IS NULL
		       OR st.rescan_at <= now()
		       OR COALESCE(st.scanned_at, st.updated_at) < now() - $1 * interval '1 second')
		  AND NOT EXISTS (
		      SELECT 1 FROM jobs j
		      WHERE j.device_id = d.id AND j.kind = 'os_update'
		        AND j.status IN ('pending', 'sent', 'running') AND j.expires_at > now())
		ORDER BY st.scanned_at NULLS FIRST
		LIMIT $2`, int64(maxAge/time.Second), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListDeviceOSUpdateJobs returns a device's recent os_update jobs, newest
// first.
func ListDeviceOSUpdateJobs(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, limit int) ([]Job, error) {
	rows, err := tx.Query(ctx, jobSelect+`
		WHERE j.device_id = $1 AND j.kind = 'os_update'
		ORDER BY j.created_at DESC LIMIT $2`, deviceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// --- policies ----------------------------------------------------------------

// OSUpdatePolicy is one OS update automation policy.
type OSUpdatePolicy struct {
	ID              uuid.UUID
	Name            string
	Enabled         bool
	ScopeType       string
	ScopeID         *uuid.UUID
	DeviceClass     string
	OSFilter        []string
	ScheduleKind    string
	DaysOfWeek      []int
	StartTime       string
	DurationMinutes int
	Timezone        string
	Include         string
	AllowUpgrades   bool
	Reboot          string
	LastWindowAt    *time.Time
	LastRunAt       *time.Time
	LastJobCount    int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const osPolicySelect = `
	SELECT id, name, enabled, scope_type, scope_id, device_class, os_filter,
	       schedule_kind, days_of_week, start_time, duration_minutes, timezone,
	       include, allow_upgrades, reboot, last_window_at, last_run_at,
	       last_job_count, created_at, updated_at
	FROM os_update_policies`

func scanOSPolicy(row pgx.Row) (OSUpdatePolicy, error) {
	var p OSUpdatePolicy
	var days []int16
	err := row.Scan(&p.ID, &p.Name, &p.Enabled, &p.ScopeType, &p.ScopeID, &p.DeviceClass, &p.OSFilter,
		&p.ScheduleKind, &days, &p.StartTime, &p.DurationMinutes, &p.Timezone,
		&p.Include, &p.AllowUpgrades, &p.Reboot, &p.LastWindowAt, &p.LastRunAt,
		&p.LastJobCount, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	p.DaysOfWeek = make([]int, len(days))
	for i, d := range days {
		p.DaysOfWeek[i] = int(d)
	}
	if p.OSFilter == nil {
		p.OSFilter = []string{}
	}
	return p, err
}

func scanOSPolicies(rows pgx.Rows) ([]OSUpdatePolicy, error) {
	defer rows.Close()
	out := []OSUpdatePolicy{}
	for rows.Next() {
		p, err := scanOSPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func ListOSUpdatePolicies(ctx context.Context, tx pgx.Tx) ([]OSUpdatePolicy, error) {
	rows, err := tx.Query(ctx, osPolicySelect+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return scanOSPolicies(rows)
}

// ListEnabledOSUpdatePolicies is the worker's view: enabled policies only.
func ListEnabledOSUpdatePolicies(ctx context.Context, tx pgx.Tx) ([]OSUpdatePolicy, error) {
	rows, err := tx.Query(ctx, osPolicySelect+` WHERE enabled ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return scanOSPolicies(rows)
}

func GetOSUpdatePolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID) (OSUpdatePolicy, error) {
	return scanOSPolicy(tx.QueryRow(ctx, osPolicySelect+` WHERE id = $1`, id))
}

func osPolicyDays(p OSUpdatePolicy) []int16 {
	out := make([]int16, len(p.DaysOfWeek))
	for i, d := range p.DaysOfWeek {
		out[i] = int16(d)
	}
	return out
}

func CreateOSUpdatePolicy(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p OSUpdatePolicy, createdBy *uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO os_update_policies (tenant_id, name, enabled, scope_type, scope_id,
		    device_class, os_filter, schedule_kind, days_of_week, start_time,
		    duration_minutes, timezone, include, allow_upgrades, reboot, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		RETURNING id`,
		tenantID, p.Name, p.Enabled, p.ScopeType, p.ScopeID, p.DeviceClass, p.OSFilter,
		p.ScheduleKind, osPolicyDays(p), p.StartTime, p.DurationMinutes, p.Timezone,
		p.Include, p.AllowUpgrades, p.Reboot, createdBy).Scan(&id)
	return id, err
}

// UpdateOSUpdatePolicy rewrites a policy. A changed schedule may open a
// window that is already running: last_window_at is kept, so a window
// that already fired doesn't fire twice.
func UpdateOSUpdatePolicy(ctx context.Context, tx pgx.Tx, p OSUpdatePolicy) error {
	tag, err := tx.Exec(ctx, `
		UPDATE os_update_policies SET
		    name = $2, enabled = $3, scope_type = $4, scope_id = $5, device_class = $6,
		    os_filter = $7, schedule_kind = $8, days_of_week = $9, start_time = $10,
		    duration_minutes = $11, timezone = $12, include = $13, allow_upgrades = $14,
		    reboot = $15, updated_at = now()
		WHERE id = $1`,
		p.ID, p.Name, p.Enabled, p.ScopeType, p.ScopeID, p.DeviceClass, p.OSFilter,
		p.ScheduleKind, osPolicyDays(p), p.StartTime, p.DurationMinutes, p.Timezone,
		p.Include, p.AllowUpgrades, p.Reboot)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func DeleteOSUpdatePolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM os_update_policies WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimOSUpdatePolicyWindow marks the window starting at windowStart as
// fired for the policy. It returns false when the window was already
// fired (or another worker holds the row), so each window fires once
// across worker processes.
func ClaimOSUpdatePolicyWindow(ctx context.Context, tx pgx.Tx, id uuid.UUID, windowStart time.Time) (bool, error) {
	var got uuid.UUID
	err := tx.QueryRow(ctx, `
		WITH c AS (
			SELECT id FROM os_update_policies
			WHERE id = $1 AND enabled
			  AND (last_window_at IS NULL OR last_window_at < $2)
			FOR UPDATE SKIP LOCKED
		)
		UPDATE os_update_policies p
		SET last_window_at = $2, last_run_at = now()
		FROM c WHERE p.id = c.id
		RETURNING p.id`, id, windowStart).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// SetOSUpdatePolicyJobCount records how many install jobs a window queued.
func SetOSUpdatePolicyJobCount(ctx context.Context, tx pgx.Tx, id uuid.UUID, n int) error {
	_, err := tx.Exec(ctx, `UPDATE os_update_policies SET last_job_count = $2 WHERE id = $1`, id, n)
	return err
}

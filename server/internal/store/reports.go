package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Service reports: a customer's (or the whole visible fleet's) history
// over a period, read in a few set-based queries over the given devices.
// Every function takes the device IDs the caller may see; scope checks
// happen in the API layer.

// ReportAlert is an alert that was open at some point in the period.
type ReportAlert struct {
	ID         uuid.UUID
	DeviceID   uuid.UUID
	Hostname   string
	RuleType   string
	PackID     string // "" outside packs (cloud_vip)
	RuleID     string
	Instance   string
	Severity   string
	Message    string
	Status     string
	FiredAt    time.Time
	ResolvedAt *time.Time
	AckedAt    *time.Time
	AckedBy    string
}

// ReportAlerts returns alerts on the devices that overlap [from, to):
// fired before to and not resolved before from. Newest first, capped.
func ReportAlerts(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, from, to time.Time, limit int) ([]ReportAlert, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.device_id, d.hostname, a.rule_type, coalesce(a.pack_id, ''), coalesce(a.rule_id, ''),
		       a.instance, a.severity, a.message, a.status,
		       a.fired_at, a.resolved_at, a.acked_at, COALESCE(u.email, '')
		FROM alerts a
		JOIN devices d ON d.id = a.device_id
		LEFT JOIN users u ON u.id = a.acked_by
		WHERE a.device_id = ANY($1) AND a.fired_at < $3
		  AND (a.resolved_at IS NULL OR a.resolved_at >= $2)
		ORDER BY a.fired_at DESC
		LIMIT $4`, deviceIDs, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportAlert{}
	for rows.Next() {
		var a ReportAlert
		if err := rows.Scan(&a.ID, &a.DeviceID, &a.Hostname, &a.RuleType, &a.PackID, &a.RuleID, &a.Instance, &a.Severity, &a.Message,
			&a.Status, &a.FiredAt, &a.ResolvedAt, &a.AckedAt, &a.AckedBy); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ReportJob is a job created in the period, without its body or output.
type ReportJob struct {
	ID         uuid.UUID
	Kind       string
	ScriptName string
	DeviceID   uuid.UUID
	Hostname   string
	Status     string
	Spec       json.RawMessage
	Action     string // os_update: parameters.ACTION (scan/install/reboot)
	Scheduled  bool
	ExitCode   *int
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// ReportJobs returns jobs created in [from, to) on the devices, newest
// first, capped. CloudManager tasks are left out: they are host-side
// plumbing, not service delivered to the customer's endpoints.
func ReportJobs(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, from, to time.Time, limit int) ([]ReportJob, error) {
	rows, err := tx.Query(ctx, `
		SELECT j.id, j.kind, COALESCE(s.name, ''), j.device_id, d.hostname, j.status,
		       COALESCE(j.spec, 'null'::jsonb), COALESCE(j.parameters->>'ACTION', ''),
		       j.schedule_id IS NOT NULL, o.exit_code,
		       j.created_at, j.started_at, j.finished_at
		FROM jobs j
		JOIN devices d ON d.id = j.device_id
		LEFT JOIN scripts s ON s.id = j.script_id
		LEFT JOIN job_outputs o ON o.job_id = j.id
		WHERE j.device_id = ANY($1) AND j.created_at >= $2 AND j.created_at < $3
		  AND j.kind <> 'cloud_task'
		ORDER BY j.created_at DESC
		LIMIT $4`, deviceIDs, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportJob{}
	for rows.Next() {
		var j ReportJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.ScriptName, &j.DeviceID, &j.Hostname, &j.Status,
			&j.Spec, &j.Action, &j.Scheduled, &j.ExitCode,
			&j.CreatedAt, &j.StartedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ReportDeviceLoad is one device's telemetry over the period.
type ReportDeviceLoad struct {
	DeviceID uuid.UUID
	Samples  int
	// Minutes with at least one sample: the basis of monitored uptime.
	Minutes int
	CPUAvg  float64
	CPUMax  float64
	MemAvg  *float64
	MemMax  *float64
	// Fullest volume at the last sample of the period, % used.
	DiskPct *float64
}

// ReportDeviceLoads aggregates device_stats per device over [from, to).
func ReportDeviceLoads(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, from, to time.Time) (map[uuid.UUID]ReportDeviceLoad, error) {
	rows, err := tx.Query(ctx, `
		SELECT s.device_id, count(*)::int, count(DISTINCT date_trunc('minute', s.ts))::int,
		       avg(s.cpu_pct)::float8, max(s.cpu_pct)::float8,
		       avg(CASE WHEN s.mem_total > 0 THEN s.mem_used::float8 / s.mem_total * 100 END),
		       max(CASE WHEN s.mem_total > 0 THEN s.mem_used::float8 / s.mem_total * 100 END)
		FROM device_stats s
		WHERE s.device_id = ANY($1) AND s.ts >= $2 AND s.ts < $3
		GROUP BY s.device_id`, deviceIDs, from, to)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]ReportDeviceLoad{}
	for rows.Next() {
		var l ReportDeviceLoad
		if err := rows.Scan(&l.DeviceID, &l.Samples, &l.Minutes, &l.CPUAvg, &l.CPUMax, &l.MemAvg, &l.MemMax); err != nil {
			rows.Close()
			return nil, err
		}
		out[l.DeviceID] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Fullest disk at each device's last sample in the period: one index
	// probe per device.
	rows, err = tx.Query(ctx, `
		SELECT d.id,
		       (SELECT max((x->>'used')::float8 / NULLIF((x->>'total')::float8, 0) * 100)
		          FROM jsonb_array_elements(
		               CASE WHEN jsonb_typeof(s.disks) = 'array' THEN s.disks ELSE '[]'::jsonb END) x)
		FROM unnest($1::uuid[]) AS d(id)
		CROSS JOIN LATERAL (
			SELECT disks FROM device_stats st
			WHERE st.device_id = d.id AND st.ts >= $2 AND st.ts < $3
			ORDER BY st.ts DESC LIMIT 1
		) s`, deviceIDs, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var disk *float64
		if err := rows.Scan(&id, &disk); err != nil {
			return nil, err
		}
		l := out[id]
		l.DeviceID = id
		l.DiskPct = disk
		out[id] = l
	}
	return out, rows.Err()
}

// ReportDay is the fleet load on one day (UTC) across the devices.
type ReportDay struct {
	Day       time.Time
	CPUAvg    float64
	MemAvg    *float64
	Reporting int
}

// ReportDailyLoad averages device_stats per UTC day over [from, to).
func ReportDailyLoad(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, from, to time.Time) ([]ReportDay, error) {
	rows, err := tx.Query(ctx, `
		SELECT date_trunc('day', s.ts AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
		       avg(s.cpu_pct)::float8,
		       avg(CASE WHEN s.mem_total > 0 THEN s.mem_used::float8 / s.mem_total * 100 END),
		       count(DISTINCT s.device_id)::int
		FROM device_stats s
		WHERE s.device_id = ANY($1) AND s.ts >= $2 AND s.ts < $3
		GROUP BY 1 ORDER BY 1`, deviceIDs, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportDay{}
	for rows.Next() {
		var d ReportDay
		if err := rows.Scan(&d.Day, &d.CPUAvg, &d.MemAvg, &d.Reporting); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ReportHardware returns each device's hardware inventory document.
func ReportHardware(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID) (map[uuid.UUID]json.RawMessage, error) {
	rows, err := tx.Query(ctx, `SELECT device_id, data FROM inventory_hw WHERE device_id = ANY($1)`, deviceIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]json.RawMessage{}
	for rows.Next() {
		var id uuid.UUID
		var data json.RawMessage
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		out[id] = data
	}
	return out, rows.Err()
}

// ReportSoftwareCounts returns the number of installed applications
// (system components left out) per device.
func ReportSoftwareCounts(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, count(*)::int FROM device_packages
		WHERE device_id = ANY($1) AND NOT is_system
		GROUP BY device_id`, deviceIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ReportSoftwareItem is one application across the devices.
type ReportSoftwareItem struct {
	Name     string
	Vendor   string
	Versions []string
	Devices  int
}

// ReportSoftware lists the applications installed on the devices (system
// components left out), most widespread first, capped.
func ReportSoftware(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, limit int) ([]ReportSoftwareItem, error) {
	rows, err := tx.Query(ctx, `
		SELECT min(name), max(vendor),
		       (array_agg(DISTINCT version ORDER BY version) FILTER (WHERE version <> ''))[1:10],
		       count(DISTINCT device_id)::int
		FROM device_packages
		WHERE device_id = ANY($1) AND NOT is_system
		GROUP BY lower(name)
		ORDER BY 4 DESC, 1
		LIMIT $2`, deviceIDs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportSoftwareItem{}
	for rows.Next() {
		var it ReportSoftwareItem
		if err := rows.Scan(&it.Name, &it.Vendor, &it.Versions, &it.Devices); err != nil {
			return nil, err
		}
		if it.Versions == nil {
			it.Versions = []string{}
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ReportAudit returns audit entries in [from, to) whose target is one of
// targetIDs (the customer, its sites and devices), newest first, capped.
func ReportAudit(ctx context.Context, tx pgx.Tx, targetIDs []uuid.UUID, from, to time.Time, limit int) ([]AuditEntry, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, actor_type, actor_id, action, target_type, target_id, ip::text, details, created_at
		FROM audit_log
		WHERE created_at >= $2 AND created_at < $3 AND target_id = ANY($1)
		ORDER BY created_at DESC
		LIMIT $4`, targetIDs, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.ActorType, &e.ActorID, &e.Action,
			&e.TargetType, &e.TargetID, &e.IP, &e.Details, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

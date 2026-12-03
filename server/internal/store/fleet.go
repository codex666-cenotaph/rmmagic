package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Fleet-wide reads for the dashboard. Every function takes an optional
// device ID filter: nil means "every device in the tenant" (RLS still
// applies), a non-nil slice narrows to exactly those devices so a
// customer- or site-scoped principal only aggregates what it may see.

// DeviceMetric is a device's most recent telemetry sample, reduced to
// the three numbers the fleet views need.
type DeviceMetric struct {
	DeviceID uuid.UUID
	TS       time.Time
	CPU      float64
	Mem      *float64 // percent; nil when the agent reported no total
	Disk     *float64 // fullest volume, percent used; nil with no disks
}

// LatestDeviceMetrics returns the newest sample per non-decommissioned
// device, looking back no further than since. It walks devices and does
// one primary-key probe per device (device_id, ts DESC), so the cost
// grows with fleet size, not with sample volume.
func LatestDeviceMetrics(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, since time.Time) ([]DeviceMetric, error) {
	q := `
		SELECT d.id, s.ts, s.cpu_pct::float8,
		       CASE WHEN s.mem_total > 0 THEN s.mem_used::float8 / s.mem_total * 100 END,
		       (SELECT max((x->>'used')::float8 / NULLIF((x->>'total')::float8, 0) * 100)
		          FROM jsonb_array_elements(
		               CASE WHEN jsonb_typeof(s.disks) = 'array' THEN s.disks ELSE '[]'::jsonb END) x)
		FROM devices d
		CROSS JOIN LATERAL (
			SELECT ts, cpu_pct, mem_used, mem_total, disks
			FROM device_stats st
			WHERE st.device_id = d.id AND st.ts >= $1
			ORDER BY st.ts DESC
			LIMIT 1
		) s
		WHERE d.status <> 'decommissioned'`
	args := []any{since}
	if deviceIDs != nil {
		q += ` AND d.id = ANY($2)`
		args = append(args, deviceIDs)
	}
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceMetric{}
	for rows.Next() {
		var m DeviceMetric
		if err := rows.Scan(&m.DeviceID, &m.TS, &m.CPU, &m.Mem, &m.Disk); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// FleetBucket is one time bucket of the fleet trend: average CPU and
// memory over every sample in it, and how many distinct devices
// reported.
type FleetBucket struct {
	Index     int
	CPU       float64
	Mem       *float64
	Reporting int
}

// FleetSeries buckets all samples since `since` into fixed-width
// buckets (index 0 starts at since).
func FleetSeries(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, since time.Time, bucket time.Duration) ([]FleetBucket, error) {
	// Two-stage: per (bucket, device) first, so "devices reporting" is a
	// plain count instead of a COUNT(DISTINCT) over every raw sample.
	filter := ""
	args := []any{since, bucket.Seconds()}
	if deviceIDs != nil {
		filter = ` AND device_id = ANY($3)`
		args = append(args, deviceIDs)
	}
	q := `
		SELECT b, (sum(cpu_sum) / sum(n))::float8,
		       (sum(mem_sum) / NULLIF(sum(mem_n), 0))::float8,
		       count(*)::int
		FROM (
			SELECT floor(extract(epoch FROM (ts - $1)) / $2)::int AS b, device_id,
			       sum(cpu_pct)::float8 AS cpu_sum, count(*) AS n,
			       sum(CASE WHEN mem_total > 0 THEN mem_used::float8 / mem_total * 100 END) AS mem_sum,
			       count(*) FILTER (WHERE mem_total > 0) AS mem_n
			FROM device_stats
			WHERE ts >= $1` + filter + `
			GROUP BY 1, 2
		) per_device
		GROUP BY b ORDER BY b`
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FleetBucket{}
	for rows.Next() {
		var b FleetBucket
		if err := rows.Scan(&b.Index, &b.CPU, &b.Mem, &b.Reporting); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// JobLite is the slice of a job the fleet summary aggregates over.
type JobLite struct {
	ID         uuid.UUID
	Kind       string
	ScriptName string
	DeviceID   uuid.UUID
	Status     string
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// ListJobsSince returns jobs created at or after since, newest first,
// capped at limit rows. Unlike ListJobs it carries no script bodies or
// parameters, so tens of thousands of rows stay cheap to aggregate.
func ListJobsSince(ctx context.Context, tx pgx.Tx, since time.Time, limit int) ([]JobLite, error) {
	rows, err := tx.Query(ctx, `
		SELECT j.id, j.kind, COALESCE(s.name, ''), j.device_id, j.status,
		       j.created_at, j.started_at, j.finished_at
		FROM jobs j
		LEFT JOIN scripts s ON s.id = j.script_id
		WHERE j.created_at >= $1
		ORDER BY j.created_at DESC
		LIMIT $2`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobLite{}
	for rows.Next() {
		var j JobLite
		if err := rows.Scan(&j.ID, &j.Kind, &j.ScriptName, &j.DeviceID, &j.Status,
			&j.CreatedAt, &j.StartedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

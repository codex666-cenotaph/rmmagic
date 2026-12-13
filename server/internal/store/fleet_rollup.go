package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Fleet load summary (0046_fleet_stats_rollup): per site and minute, the
// sums the dashboard's load chart needs. The worker keeps it current; the
// chart reads finished minutes from it and only the newest minutes raw.

const (
	// fleetRollupRedo: minutes recomputed on every run, for samples that
	// arrive a little late.
	fleetRollupRedo = 5 * time.Minute
	// fleetRollupBackfill: how far back a first run starts (the chart's
	// longest range plus a margin).
	fleetRollupBackfill = 25 * time.Hour
	// FleetRollupKeep: how long summary rows are kept.
	FleetRollupKeep = 48 * time.Hour
)

// RollupFleetStats brings the tenant's summary up to the last finished
// minute before now, recomputing the last few minutes, and drops rows
// older than FleetRollupKeep.
func RollupFleetStats(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, now time.Time) error {
	until := now.UTC().Truncate(time.Minute)
	var from, covered time.Time
	err := tx.QueryRow(ctx, `SELECT rolled_from, rolled_until FROM fleet_stats_rollup_state`).Scan(&covered, &from)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		from = until.Add(-fleetRollupBackfill)
		covered = from
	case err != nil:
		return err
	default:
		from = from.Add(-fleetRollupRedo)
		if min := until.Add(-fleetRollupBackfill); from.Before(min) {
			from = min
		}
	}
	if !from.Before(until) {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fleet_stats_minute (tenant_id, site_id, minute, cpu_sum, n, mem_sum, mem_n, devices)
		SELECT $1, d.site_id, date_trunc('minute', s.ts),
		       sum(s.cpu_pct)::float8, count(*)::int,
		       coalesce(sum(CASE WHEN s.mem_total > 0 THEN s.mem_used::float8 / s.mem_total * 100 END), 0),
		       count(*) FILTER (WHERE s.mem_total > 0)::int,
		       count(DISTINCT s.device_id)::int
		FROM device_stats s JOIN devices d ON d.id = s.device_id
		WHERE s.tenant_id = $1 AND s.ts >= $2 AND s.ts < $3
		GROUP BY d.site_id, date_trunc('minute', s.ts)
		ON CONFLICT (tenant_id, site_id, minute) DO UPDATE SET
		    cpu_sum = EXCLUDED.cpu_sum, n = EXCLUDED.n, mem_sum = EXCLUDED.mem_sum,
		    mem_n = EXCLUDED.mem_n, devices = EXCLUDED.devices`, tenantID, from, until); err != nil {
		return err
	}
	// Old rows go; coverage starts no earlier than what is kept.
	keepFrom := until.Add(-FleetRollupKeep)
	if covered.Before(keepFrom) {
		covered = keepFrom
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fleet_stats_rollup_state (tenant_id, rolled_from, rolled_until) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id) DO UPDATE SET rolled_from = EXCLUDED.rolled_from, rolled_until = EXCLUDED.rolled_until`,
		tenantID, covered, until); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM fleet_stats_minute WHERE minute < $1`, keepFrom)
	return err
}

// FleetMinute is one minute of fleet load within a scope.
type FleetMinute struct {
	Minute  time.Time
	CPUSum  float64
	N       int
	MemSum  float64
	MemN    int
	Devices int
}

// FleetMinutes returns the scope's load per minute since `since`: from the
// summary up to where it is complete, raw samples after that. siteIDs and
// deviceIDs describe the same scope (the sites and devices the caller may
// see); nil means the whole tenant. ok is false when there is no summary
// yet, so the caller can fall back to FleetSeries.
func FleetMinutes(ctx context.Context, tx pgx.Tx, siteIDs, deviceIDs []uuid.UUID, since time.Time) (out []FleetMinute, ok bool, err error) {
	var covered, until time.Time
	err = tx.QueryRow(ctx, `SELECT rolled_from, rolled_until FROM fleet_stats_rollup_state`).Scan(&covered, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	// The summary must cover the whole range (it does once the worker's
	// first run backfilled it), and be recent.
	if covered.After(since) || until.Before(since) {
		return nil, false, nil
	}
	siteFilter, devFilter := "", ""
	args := []any{since, until}
	if siteIDs != nil {
		args = append(args, siteIDs)
		siteFilter = ` AND site_id = ANY($3)`
	}
	rawArgs := []any{until}
	if deviceIDs != nil {
		rawArgs = append(rawArgs, deviceIDs)
		devFilter = ` AND device_id = ANY($2)`
	}
	rows, err := tx.Query(ctx, `
		SELECT minute, sum(cpu_sum), sum(n)::int, sum(mem_sum), sum(mem_n)::int, sum(devices)::int
		FROM fleet_stats_minute
		WHERE minute >= $1 AND minute < $2`+siteFilter+`
		GROUP BY minute ORDER BY minute`, args...)
	if err != nil {
		return nil, false, err
	}
	out, err = scanFleetMinutes(rows, nil)
	if err != nil {
		return nil, false, err
	}
	// The newest minutes, not summarised yet.
	rows, err = tx.Query(ctx, `
		SELECT date_trunc('minute', ts), sum(cpu_pct)::float8, count(*)::int,
		       coalesce(sum(CASE WHEN mem_total > 0 THEN mem_used::float8 / mem_total * 100 END), 0),
		       count(*) FILTER (WHERE mem_total > 0)::int, count(DISTINCT device_id)::int
		FROM device_stats
		WHERE ts >= $1`+devFilter+`
		GROUP BY 1 ORDER BY 1`, rawArgs...)
	if err != nil {
		return nil, false, err
	}
	out, err = scanFleetMinutes(rows, out)
	return out, true, err
}

func scanFleetMinutes(rows pgx.Rows, out []FleetMinute) ([]FleetMinute, error) {
	defer rows.Close()
	for rows.Next() {
		var m FleetMinute
		if err := rows.Scan(&m.Minute, &m.CPUSum, &m.N, &m.MemSum, &m.MemN, &m.Devices); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// BucketFleetMinutes folds minutes into the chart's buckets (index 0
// starts at since): CPU and memory as the mean over all samples, exactly
// as FleetSeries; reporting as the most devices that reported in any one
// minute of the bucket (agents report every minute, so this matches the
// devices that reported in the bucket).
func BucketFleetMinutes(mins []FleetMinute, since time.Time, bucket time.Duration) []FleetBucket {
	type acc struct {
		cpu, mem  float64
		n, memN   int
		reporting int
	}
	byIdx := map[int]*acc{}
	var order []int
	for _, m := range mins {
		i := int(m.Minute.Sub(since) / bucket)
		if m.Minute.Before(since) {
			continue
		}
		a, ok := byIdx[i]
		if !ok {
			a = &acc{}
			byIdx[i] = a
			order = append(order, i)
		}
		a.cpu += m.CPUSum
		a.n += m.N
		a.mem += m.MemSum
		a.memN += m.MemN
		if m.Devices > a.reporting {
			a.reporting = m.Devices
		}
	}
	out := make([]FleetBucket, 0, len(order))
	for _, i := range order {
		a := byIdx[i]
		if a.n == 0 {
			continue
		}
		b := FleetBucket{Index: i, CPU: a.cpu / float64(a.n), Reporting: a.reporting}
		if a.memN > 0 {
			m := a.mem / float64(a.memN)
			b.Mem = &m
		}
		out = append(out, b)
	}
	return out
}

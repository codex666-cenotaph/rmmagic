package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
)

// Monitoring pack history (0051_pack_history, docs/PACKS.md "History"):
// rule state changes and hourly value rollups, written by the worker and
// read by pack reports and the device rule history.

// Pack history retention (log_retention_settings.pack_history_days).
const (
	DefaultPackHistoryDays = 90
	MinPackHistoryDays     = 7
	MaxPackHistoryDays     = 730
)

// GetPackHistoryDays returns the tenant's pack history retention in days
// (DefaultPackHistoryDays when none was saved).
func GetPackHistoryDays(ctx context.Context, tx pgx.Tx) (int, error) {
	var days int
	err := tx.QueryRow(ctx, `SELECT pack_history_days FROM log_retention_settings`).Scan(&days)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultPackHistoryDays, nil
	}
	return days, err
}

func SavePackHistoryDays(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, days int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO log_retention_settings (tenant_id, pack_history_days) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE SET pack_history_days = EXCLUDED.pack_history_days, updated_at = now()`,
		tenantID, days)
	return err
}

// InsertRuleTransitions records state changes of a device's rule results
// at the given time. Messages are capped at 300 characters.
func InsertRuleTransitions(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, at time.Time, trans []packs.Transition) error {
	if len(trans) == 0 {
		return nil
	}
	n := len(trans)
	packIDs, ruleIDs, insts, froms, tos, msgs, vals := make([]string, n), make([]string, n), make([]string, n),
		make([]string, n), make([]string, n), make([]string, n), make([]*string, n)
	for i, t := range trans {
		packIDs[i], ruleIDs[i], insts[i], froms[i], tos[i] = t.PackID, t.RuleID, t.Instance, t.From, t.To
		msgs[i] = clipText(t.Message, 300)
		if t.Value != nil {
			b, _ := json.Marshal(t.Value)
			s := string(b)
			vals[i] = &s
		}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO pack_rule_transitions (tenant_id, device_id, pack_id, rule_id, instance, at, from_state, to_state, message, value)
		SELECT $1, $2, p, r, i, $3, f, t, m, v::jsonb
		FROM unnest($4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[]) AS x(p, r, i, f, t, m, v)
		ON CONFLICT DO NOTHING`,
		tenantID, deviceID, at, packIDs, ruleIDs, insts, froms, tos, msgs, vals)
	return err
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// UpsertValueSamples adds samples to the device's hourly rollups. A
// sample less than 4.5 minutes after the last one of its series is
// ignored, so several workers or a restart cannot over-count a series
// (packs.SampleEvery is the intended spacing).
func UpsertValueSamples(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, at time.Time, samples []packs.ValueSample) error {
	if len(samples) == 0 {
		return nil
	}
	n := len(samples)
	packIDs, mons, names, insts, vs := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]float64, n)
	for i, s := range samples {
		packIDs[i], mons[i], names[i], insts[i], vs[i] = s.PackID, s.MonitorID, s.Value, s.Instance, s.V
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO pack_value_hourly AS h (tenant_id, device_id, pack_id, monitor_id, value_name, instance, hour,
		                                    n, sum, min, max, last, last_at)
		SELECT $1, $2, p, m, v, i, date_trunc('hour', $3::timestamptz), 1, x, x, x, x, $3
		FROM unnest($4::text[], $5::text[], $6::text[], $7::text[], $8::float8[]) AS s(p, m, v, i, x)
		ON CONFLICT (device_id, pack_id, monitor_id, value_name, instance, hour) DO UPDATE
		SET n = h.n + 1, sum = h.sum + EXCLUDED.sum, min = least(h.min, EXCLUDED.min), max = greatest(h.max, EXCLUDED.max),
		    last = EXCLUDED.last, last_at = EXCLUDED.last_at
		WHERE h.last_at <= EXCLUDED.last_at - interval '270 seconds'`,
		tenantID, deviceID, at, packIDs, mons, names, insts, vs)
	return err
}

// PrunePackHistory deletes up to limit rows of each history table older
// than cutoff; it returns the number of rows deleted.
func PrunePackHistory(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int) (int64, error) {
	a, err := tx.Exec(ctx, `
		DELETE FROM pack_rule_transitions WHERE (device_id, pack_id, rule_id, instance, at) IN (
			SELECT device_id, pack_id, rule_id, instance, at FROM pack_rule_transitions WHERE at < $1 LIMIT $2)`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	b, err := tx.Exec(ctx, `
		DELETE FROM pack_value_hourly WHERE (device_id, pack_id, monitor_id, value_name, instance, hour) IN (
			SELECT device_id, pack_id, monitor_id, value_name, instance, hour FROM pack_value_hourly WHERE hour < $1 LIMIT $2)`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	c, err := tx.Exec(ctx, `
		DELETE FROM device_away_periods WHERE (device_id, started_at) IN (
			SELECT device_id, started_at FROM device_away_periods WHERE ended_at < $1 LIMIT $2)`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	return a.RowsAffected() + b.RowsAffected() + c.RowsAffected(), nil
}

// HistoryFilter selects the history of one pack on some devices.
type HistoryFilter struct {
	DeviceIDs []uuid.UUID
	PackID    string
	RuleID    string // "" = every rule
	Instance  *string
	From, To  time.Time
}

// LoadRuleTransitions returns the pack's state changes in [From, To) and,
// per result, the last change before From. At most limit rows (the
// boolean reports truncation).
func LoadRuleTransitions(ctx context.Context, tx pgx.Tx, f HistoryFilter, limit int) ([]packs.HistoryTransition, bool, error) {
	rows, err := tx.Query(ctx, `
		WITH sel AS (
			SELECT device_id, rule_id, instance, at, from_state, to_state FROM pack_rule_transitions
			WHERE device_id = ANY($1) AND pack_id = $2 AND ($3 = '' OR rule_id = $3)
			  AND ($4::text IS NULL OR instance = $4)
		)
		(SELECT * FROM sel WHERE at >= $5 AND at < $6 ORDER BY at LIMIT $7)
		UNION ALL
		(SELECT DISTINCT ON (device_id, rule_id, instance) * FROM sel WHERE at < $5
		 ORDER BY device_id, rule_id, instance, at DESC)`,
		f.DeviceIDs, f.PackID, f.RuleID, f.Instance, f.From, f.To, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []packs.HistoryTransition
	inPeriod := 0
	for rows.Next() {
		t := packs.HistoryTransition{ResultKey: packs.ResultKey{PackID: f.PackID}}
		if err := rows.Scan(&t.DeviceID, &t.RuleID, &t.Instance, &t.At, &t.From, &t.To); err != nil {
			return nil, false, err
		}
		if !t.At.Before(f.From) {
			inPeriod++
			if inPeriod > limit {
				continue
			}
		}
		out = append(out, t)
	}
	return out, inPeriod > limit, rows.Err()
}

// LoadCurrentRuleResults returns the stored latest results of the pack's
// rules on the devices.
func LoadCurrentRuleResults(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, packID, ruleID string) ([]packs.CurrentResult, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, rule_id, instance, state, message, value, state_since FROM device_rule_states
		WHERE device_id = ANY($1) AND pack_id = $2 AND ($3 = '' OR rule_id = $3)`, deviceIDs, packID, ruleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []packs.CurrentResult
	for rows.Next() {
		c := packs.CurrentResult{ResultKey: packs.ResultKey{PackID: packID}}
		var val json.RawMessage
		if err := rows.Scan(&c.DeviceID, &c.RuleID, &c.Instance, &c.State, &c.Message, &val, &c.Since); err != nil {
			return nil, err
		}
		if len(val) > 0 {
			var s packs.Scalar
			if json.Unmarshal(val, &s) == nil {
				c.Value = &s
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// LoadValueBuckets aggregates the hourly rollups of one value into
// buckets of the given size (aligned to from), per device and instance.
// At most limit rows (the boolean reports truncation).
func LoadValueBuckets(ctx context.Context, tx pgx.Tx, f HistoryFilter, monitorID, value string, bucket time.Duration, limit int) ([]packs.ValueBucket, bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, instance, date_bin(make_interval(secs => $5), hour, $3) AS b,
		       min(min), max(max), sum(sum), sum(n)::int,
		       (array_agg(last ORDER BY last_at DESC))[1], max(last_at)
		FROM pack_value_hourly
		WHERE device_id = ANY($1) AND pack_id = $2 AND hour >= $3 AND hour < $4
		  AND monitor_id = $6 AND value_name = $7 AND ($8::text IS NULL OR instance = $8)
		GROUP BY device_id, instance, b
		ORDER BY device_id, instance, b
		LIMIT $9`,
		f.DeviceIDs, f.PackID, f.From, f.To, bucket.Seconds(), monitorID, value, f.Instance, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []packs.ValueBucket
	for rows.Next() {
		var b packs.ValueBucket
		if err := rows.Scan(&b.DeviceID, &b.Instance, &b.Start, &b.Min, &b.Max, &b.Sum, &b.N, &b.Last, &b.LastAt); err != nil {
			return nil, false, err
		}
		out = append(out, b)
	}
	if len(out) > limit {
		return out[:limit], true, rows.Err()
	}
	return out, false, rows.Err()
}

// ReportPackAlerts returns the pack's alerts on the devices that overlap
// [from, to), newest first, capped at limit.
func ReportPackAlerts(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, packID string, from, to time.Time, limit int) ([]packs.ReportAlertIn, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.device_id, d.hostname, coalesce(a.rule_id, ''), a.instance, a.severity, a.message, a.status,
		       a.fired_at, a.acked_at, a.resolved_at
		FROM alerts a JOIN devices d ON d.id = a.device_id
		WHERE a.device_id = ANY($1) AND a.pack_id = $2 AND a.fired_at < $4
		  AND (a.resolved_at IS NULL OR a.resolved_at >= $3)
		ORDER BY a.fired_at DESC
		LIMIT $5`, deviceIDs, packID, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []packs.ReportAlertIn
	for rows.Next() {
		var a packs.ReportAlertIn
		if err := rows.Scan(&a.ID, &a.DeviceID, &a.Hostname, &a.RuleID, &a.Instance, &a.Severity, &a.Message, &a.Status,
			&a.FiredAt, &a.AckedAt, &a.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

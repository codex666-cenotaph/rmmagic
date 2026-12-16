package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- monitoring packs, agent phase (docs/PACKS.md "Agent phase") ---

// BundlePack records what one delivered pack lets the agent report:
// agent-side probe indexes and script monitor ids, at a digest.
type BundlePack struct {
	Digest   string   `json:"digest"`
	Probes   []int    `json:"probes"`
	Monitors []string `json:"monitors"`
}

// PackBundle is the last bundle a device fetched (device_pack_bundles).
type PackBundle struct {
	Packs         map[string]BundlePack
	ContentSHA256 string
	IssuedAt      time.Time
	FetchedAt     time.Time
}

// GetPackBundle returns ErrNotFound when the device never fetched one
// (agents built before the agent phase never do).
func GetPackBundle(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (PackBundle, error) {
	var b PackBundle
	var raw json.RawMessage
	err := tx.QueryRow(ctx, `
		SELECT packs, content_sha256, issued_at, fetched_at FROM device_pack_bundles WHERE device_id = $1`, deviceID).
		Scan(&raw, &b.ContentSHA256, &b.IssuedAt, &b.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(raw, &b.Packs); err != nil {
		return b, err
	}
	return b, nil
}

// RecordPackBundle stores the bundle just delivered and deletes stored
// results it no longer covers (pack undelivered, digest changed, probe or
// monitor gone), so results of an old digest are never evaluated again.
func RecordPackBundle(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, b PackBundle) error {
	if b.Packs == nil {
		b.Packs = map[string]BundlePack{}
	}
	packs, err := json.Marshal(b.Packs)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO device_pack_bundles (device_id, tenant_id, packs, content_sha256, issued_at, fetched_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (device_id) DO UPDATE
		SET packs = EXCLUDED.packs, content_sha256 = EXCLUDED.content_sha256,
		    issued_at = EXCLUDED.issued_at, fetched_at = EXCLUDED.fetched_at`,
		deviceID, tenantID, packs, b.ContentSHA256, b.IssuedAt, b.FetchedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM device_pack_detections d
		WHERE d.device_id = $1 AND NOT EXISTS (
			SELECT 1 FROM jsonb_each($2::jsonb) b
			WHERE b.key = d.pack_id AND b.value->>'digest' = d.digest
			  AND coalesce(b.value->'probes', '[]') @> to_jsonb(d.probe_index))`, deviceID, packs); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		DELETE FROM device_pack_results r
		WHERE r.device_id = $1 AND NOT EXISTS (
			SELECT 1 FROM jsonb_each($2::jsonb) b
			WHERE b.key = r.pack_id AND b.value->>'digest' = r.digest
			  AND coalesce(b.value->'monitors', '[]') @> to_jsonb(r.monitor_id))`, deviceID, packs)
	return err
}

// PackDetection is one stored agent-side probe result.
type PackDetection struct {
	DeviceID   uuid.UUID
	PackID     string
	Digest     string
	ProbeIndex int
	State      string // positive, negative, unknown
	Reason     string
	ReportedAt time.Time
}

// PackResult is one stored script monitor run.
type PackResult struct {
	DeviceID    uuid.UUID
	PackID      string
	Digest      string
	MonitorID   string
	StartedAt   time.Time
	FinishedAt  time.Time
	CollectedAt time.Time
	ExitCode    *int
	TimedOut    bool
	Error       string
	Output      json.RawMessage // parsed packs.MonitorOutput; nil when the run failed
	Stdout      string          // only filled by GetDevicePackResult
	Stderr      string          // idem
	Truncated   bool
	OutputBytes int // length of stdout as stored
}

// UpsertPackDetections stores the latest result of each reported probe.
func UpsertPackDetections(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, rows []PackDetection) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, d := range rows {
		batch.Queue(`
			INSERT INTO device_pack_detections (tenant_id, device_id, pack_id, digest, probe_index, state, reason, reported_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (device_id, pack_id, probe_index) DO UPDATE
			SET digest = EXCLUDED.digest, state = EXCLUDED.state, reason = EXCLUDED.reason,
			    reported_at = EXCLUDED.reported_at`,
			tenantID, deviceID, d.PackID, d.Digest, d.ProbeIndex, d.State, d.Reason, d.ReportedAt)
	}
	return tx.SendBatch(ctx, batch).Close()
}

// UpsertPackResults stores the latest run of each reported monitor.
func UpsertPackResults(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, rows []PackResult) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(`
			INSERT INTO device_pack_results (tenant_id, device_id, pack_id, digest, monitor_id, started_at, finished_at,
			                                 collected_at, exit_code, timed_out, error, output, stdout, stderr, truncated)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			ON CONFLICT (device_id, pack_id, monitor_id) DO UPDATE
			SET digest = EXCLUDED.digest, started_at = EXCLUDED.started_at, finished_at = EXCLUDED.finished_at,
			    collected_at = EXCLUDED.collected_at, exit_code = EXCLUDED.exit_code, timed_out = EXCLUDED.timed_out,
			    error = EXCLUDED.error, output = EXCLUDED.output, stdout = EXCLUDED.stdout, stderr = EXCLUDED.stderr,
			    truncated = EXCLUDED.truncated
			-- An older run never replaces a newer one (retried uploads).
			WHERE device_pack_results.finished_at <= EXCLUDED.finished_at`,
			tenantID, deviceID, r.PackID, r.Digest, r.MonitorID, r.StartedAt, r.FinishedAt, r.CollectedAt,
			r.ExitCode, r.TimedOut, r.Error, nullJSON(r.Output), r.Stdout, r.Stderr, r.Truncated)
	}
	return tx.SendBatch(ctx, batch).Close()
}

// ListPackAgentData loads every stored detection and result of the
// tenant (without stdout/stderr), for the worker.
func ListPackAgentData(ctx context.Context, tx pgx.Tx) (map[uuid.UUID][]PackDetection, map[uuid.UUID][]PackResult, error) {
	dets := map[uuid.UUID][]PackDetection{}
	rows, err := tx.Query(ctx, `
		SELECT device_id, pack_id, digest, probe_index, state, reason, reported_at FROM device_pack_detections`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var d PackDetection
		if err := rows.Scan(&d.DeviceID, &d.PackID, &d.Digest, &d.ProbeIndex, &d.State, &d.Reason, &d.ReportedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		dets[d.DeviceID] = append(dets[d.DeviceID], d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	res, err := listPackResults(ctx, tx, nil)
	if err != nil {
		return nil, nil, err
	}
	byDevice := map[uuid.UUID][]PackResult{}
	for _, r := range res {
		byDevice[r.DeviceID] = append(byDevice[r.DeviceID], r)
	}
	return dets, byDevice, nil
}

func listPackResults(ctx context.Context, tx pgx.Tx, deviceID *uuid.UUID) ([]PackResult, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, pack_id, digest, monitor_id, started_at, finished_at, collected_at, exit_code, timed_out,
		       error, output, truncated, length(stdout)
		FROM device_pack_results WHERE $1::uuid IS NULL OR device_id = $1
		ORDER BY pack_id, monitor_id`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PackResult
	for rows.Next() {
		var r PackResult
		if err := rows.Scan(&r.DeviceID, &r.PackID, &r.Digest, &r.MonitorID, &r.StartedAt, &r.FinishedAt, &r.CollectedAt,
			&r.ExitCode, &r.TimedOut, &r.Error, &r.Output, &r.Truncated, &r.OutputBytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListDevicePackAgentData returns one device's detections and results
// (without stdout/stderr), for the dashboard.
func ListDevicePackAgentData(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]PackDetection, []PackResult, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, pack_id, digest, probe_index, state, reason, reported_at
		FROM device_pack_detections WHERE device_id = $1 ORDER BY pack_id, probe_index`, deviceID)
	if err != nil {
		return nil, nil, err
	}
	var dets []PackDetection
	for rows.Next() {
		var d PackDetection
		if err := rows.Scan(&d.DeviceID, &d.PackID, &d.Digest, &d.ProbeIndex, &d.State, &d.Reason, &d.ReportedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		dets = append(dets, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	res, err := listPackResults(ctx, tx, &deviceID)
	return dets, res, err
}

// GetDevicePackResult returns one monitor's last run with its output.
func GetDevicePackResult(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, packID, monitorID string) (PackResult, error) {
	var r PackResult
	err := tx.QueryRow(ctx, `
		SELECT device_id, pack_id, digest, monitor_id, started_at, finished_at, collected_at, exit_code, timed_out,
		       error, output, truncated, stdout, stderr
		FROM device_pack_results WHERE device_id = $1 AND pack_id = $2 AND monitor_id = $3`, deviceID, packID, monitorID).
		Scan(&r.DeviceID, &r.PackID, &r.Digest, &r.MonitorID, &r.StartedAt, &r.FinishedAt, &r.CollectedAt,
			&r.ExitCode, &r.TimedOut, &r.Error, &r.Output, &r.Truncated, &r.Stdout, &r.Stderr)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	r.OutputBytes = len(r.Stdout)
	return r, err
}

package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Offline devices (docs/PACKS.md "Offline devices"): a device that is
// offline and does not run the Agent pack's "offline" rule keeps its last
// known health tree; its offline periods are recorded so reports count
// them as no data.

// PackHealthState is what the worker needs of a device's stored tree to
// keep it while the device is away.
type PackHealthState struct {
	Tree        json.RawMessage
	Detections  json.RawMessage
	AwaySince   *time.Time
	BackAt      *time.Time
	TreeAsOf    *time.Time
	EvaluatedAt time.Time
}

// ListPackHealthStates returns the tenant's stored trees by device.
func ListPackHealthStates(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]PackHealthState, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, tree, detections, away_since, back_at, tree_as_of, evaluated_at FROM device_pack_health`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]PackHealthState{}
	for rows.Next() {
		var id uuid.UUID
		var h PackHealthState
		if err := rows.Scan(&id, &h.Tree, &h.Detections, &h.AwaySince, &h.BackAt, &h.TreeAsOf, &h.EvaluatedAt); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// SetPackHealthAway records whether the device's stored tree is a kept
// one (awaySince non-nil), when it reconnected (backAt) and when the
// tree was computed (treeAsOf).
func SetPackHealthAway(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, awaySince, backAt, treeAsOf *time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE device_pack_health SET away_since = $2, back_at = $3, tree_as_of = $4 WHERE device_id = $1`,
		deviceID, awaySince, backAt, treeAsOf)
	return err
}

// OpenAwayPeriod starts an offline period (no-op when one is open).
func OpenAwayPeriod(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_away_periods (tenant_id, device_id, started_at)
		SELECT $1, $2, $3
		WHERE NOT EXISTS (SELECT 1 FROM device_away_periods WHERE device_id = $2 AND ended_at IS NULL)
		ON CONFLICT DO NOTHING`, tenantID, deviceID, at)
	return err
}

// CloseAwayPeriod ends the device's open offline period.
func CloseAwayPeriod(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, at time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE device_away_periods SET ended_at = greatest($2, started_at)
		WHERE device_id = $1 AND ended_at IS NULL`, deviceID, at)
	return err
}

// AwayPeriod is one offline period; End nil while it lasts.
type AwayPeriod struct {
	DeviceID uuid.UUID
	Start    time.Time
	End      *time.Time
}

// ListAwayPeriods returns the offline periods of the given devices that
// overlap [from, to).
func ListAwayPeriods(ctx context.Context, tx pgx.Tx, deviceIDs []uuid.UUID, from, to time.Time) ([]AwayPeriod, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, started_at, ended_at FROM device_away_periods
		WHERE device_id = ANY($1) AND started_at < $3 AND (ended_at IS NULL OR ended_at > $2)
		ORDER BY device_id, started_at`, deviceIDs, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AwayPeriod
	for rows.Next() {
		var p AwayPeriod
		if err := rows.Scan(&p.DeviceID, &p.Start, &p.End); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AwayDevices returns, per device whose kept tree is shown (offline and
// not running the offline rule), since when it is away and when its
// tree was computed.
func AwayDevices(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]AwayInfo, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, away_since, coalesce(tree_as_of, evaluated_at) FROM device_pack_health
		WHERE away_since IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]AwayInfo{}
	for rows.Next() {
		var id uuid.UUID
		var a AwayInfo
		if err := rows.Scan(&id, &a.Since, &a.AsOf); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}

// AwayInfo says a device is offline with a kept health tree.
type AwayInfo struct {
	Since time.Time `json:"since"`
	AsOf  time.Time `json:"as_of"`
}

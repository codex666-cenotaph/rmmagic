package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AgentRollout is a rolling update job: it walks the tenant's outdated
// agents one at a time (see worker.stepRollout).
type AgentRollout struct {
	ID               uuid.UUID
	Status           string // running, paused, completed, cancelled
	CurrentDeviceID  *uuid.UUID
	CurrentVersion   string
	CurrentStartedAt *time.Time
	PausedDeviceID   *uuid.UUID
	PausedReason     string
	SkippedDeviceIDs []uuid.UUID
	UpdatedCount     int
	CreatedBy        *uuid.UUID
	CreatedAt        time.Time
	UpdatedAt        time.Time
	FinishedAt       *time.Time
}

// Active reports whether the job still holds the tenant's one active slot.
func (r AgentRollout) Active() bool { return r.Status == "running" || r.Status == "paused" }

// ErrRolloutActive: the tenant already has a running or paused job.
var ErrRolloutActive = errors.New("a rolling update is already active")

const rolloutSelect = `
	SELECT id, status, current_device_id, current_version, current_started_at,
	       paused_device_id, paused_reason, skipped_device_ids, updated_count,
	       created_by, created_at, updated_at, finished_at
	FROM agent_rollouts`

func scanRollout(row pgx.Row) (AgentRollout, error) {
	var r AgentRollout
	err := row.Scan(&r.ID, &r.Status, &r.CurrentDeviceID, &r.CurrentVersion, &r.CurrentStartedAt,
		&r.PausedDeviceID, &r.PausedReason, &r.SkippedDeviceIDs, &r.UpdatedCount,
		&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// CreateRollout starts a rolling update job.
func CreateRollout(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, createdBy *uuid.UUID) (AgentRollout, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_rollouts
		WHERE status IN ('running','paused'))`).Scan(&exists); err != nil {
		return AgentRollout{}, err
	}
	if exists {
		return AgentRollout{}, ErrRolloutActive
	}
	return scanRollout(tx.QueryRow(ctx, `
		INSERT INTO agent_rollouts (tenant_id, created_by) VALUES ($1, $2)
		RETURNING id, status, current_device_id, current_version, current_started_at,
		          paused_device_id, paused_reason, skipped_device_ids, updated_count,
		          created_by, created_at, updated_at, finished_at`, tenantID, createdBy))
}

// LatestRollout returns the tenant's most recent job, active or not.
func LatestRollout(ctx context.Context, tx pgx.Tx) (AgentRollout, error) {
	return scanRollout(tx.QueryRow(ctx, rolloutSelect+` ORDER BY created_at DESC LIMIT 1`))
}

// GetRolloutForUpdate locks one job.
func GetRolloutForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (AgentRollout, error) {
	return scanRollout(tx.QueryRow(ctx, rolloutSelect+` WHERE id = $1 FOR UPDATE`, id))
}

// ClaimRunningRollout locks the tenant's running job, if any. Another
// worker already stepping it makes this return ErrNotFound.
func ClaimRunningRollout(ctx context.Context, tx pgx.Tx) (AgentRollout, error) {
	return scanRollout(tx.QueryRow(ctx, rolloutSelect+`
		WHERE status = 'running' FOR UPDATE SKIP LOCKED`))
}

// SaveRollout writes a job's mutable fields.
func SaveRollout(ctx context.Context, tx pgx.Tx, r AgentRollout) error {
	if r.SkippedDeviceIDs == nil {
		r.SkippedDeviceIDs = []uuid.UUID{}
	}
	_, err := tx.Exec(ctx, `
		UPDATE agent_rollouts SET status=$2, current_device_id=$3, current_version=$4,
		       current_started_at=$5, paused_device_id=$6, paused_reason=$7,
		       skipped_device_ids=$8, updated_count=$9, finished_at=$10, updated_at=now()
		WHERE id=$1`,
		r.ID, r.Status, r.CurrentDeviceID, r.CurrentVersion, r.CurrentStartedAt,
		r.PausedDeviceID, r.PausedReason, r.SkippedDeviceIDs, r.UpdatedCount, r.FinishedAt)
	return err
}

// RolloutDevice is an active device with the newest downloadable release
// for its channel and platform, and its last update offer.
type RolloutDevice struct {
	ID            uuid.UUID
	Hostname      string
	OS            string
	Arch          string
	AgentVersion  string
	LastSeenAt    *time.Time
	ReleaseID     *uuid.UUID // nil: no release for this platform
	TargetVersion string
	// the device's update row; Phase is empty when it never had one
	Phase          string
	OfferedVersion string
	UpdateError    string
	PhaseAt        *time.Time
}

// ListRolloutDevices lists the tenant's active devices, by hostname.
func ListRolloutDevices(ctx context.Context, tx pgx.Tx) ([]RolloutDevice, error) {
	rows, err := tx.Query(ctx, `
		SELECT d.id, d.hostname, d.os, d.arch, d.agent_version, d.last_seen_at,
		       r.id, COALESCE(r.version, ''),
		       COALESCE(u.phase, ''), COALESCE(u.version, ''), COALESCE(u.error, ''), u.updated_at
		FROM devices d
		LEFT JOIN LATERAL (
			SELECT id, version FROM agent_releases ar
			WHERE ar.channel = d.update_channel AND ar.os = d.os AND ar.arch = d.arch
			  AND (ar.storage_key IS NOT NULL OR ar.url IS NOT NULL)
			ORDER BY ar.created_at DESC LIMIT 1) r ON true
		LEFT JOIN device_updates u ON u.device_id = d.id
		WHERE d.status = 'active'
		ORDER BY d.hostname, d.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RolloutDevice
	for rows.Next() {
		var d RolloutDevice
		if err := rows.Scan(&d.ID, &d.Hostname, &d.OS, &d.Arch, &d.AgentVersion, &d.LastSeenAt,
			&d.ReleaseID, &d.TargetVersion, &d.Phase, &d.OfferedVersion, &d.UpdateError, &d.PhaseAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

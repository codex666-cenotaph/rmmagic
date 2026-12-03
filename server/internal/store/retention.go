package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Log retention (0028_log_retention): how long finished job history is
// kept. 0 means keep everything.
const (
	MinJobLogDays = 7
	MaxJobLogDays = 3650
)

// GetJobLogDays returns the tenant's job log retention in days, 0 when
// none was saved (keep everything).
func GetJobLogDays(ctx context.Context, tx pgx.Tx) (int, error) {
	var days int
	err := tx.QueryRow(ctx, `SELECT job_log_days FROM log_retention_settings`).Scan(&days)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return days, err
}

func SaveJobLogDays(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, days int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO log_retention_settings (tenant_id, job_log_days) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE SET job_log_days = EXCLUDED.job_log_days, updated_at = now()`,
		tenantID, days)
	return err
}

// PruneJobs deletes up to limit finished jobs (succeeded, failed, timed
// out or expired) that finished and were created before cutoff, with their
// output and CloudManager task record. Queued and running jobs are never
// touched, nor CloudManager tasks whose result hasn't been applied yet.
// References from health checks, tenants, backups and migrations are
// ON DELETE SET NULL. Returns the number of jobs deleted.
func PruneJobs(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, `
		WITH victims AS (
			SELECT j.id FROM jobs j
			WHERE j.status IN ('succeeded', 'failed', 'timed_out', 'expired')
			  AND j.finished_at < $1 AND j.created_at < $1
			  AND NOT EXISTS (SELECT 1 FROM cloud_tasks ct
			                  WHERE ct.job_id = j.id AND ct.applied_at IS NULL)
			ORDER BY j.finished_at
			LIMIT $2
		), outputs AS (
			DELETE FROM job_outputs WHERE job_id IN (SELECT id FROM victims)
		), tasks AS (
			DELETE FROM cloud_tasks WHERE job_id IN (SELECT id FROM victims)
		)
		DELETE FROM jobs WHERE id IN (SELECT id FROM victims)`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

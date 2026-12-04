package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- destinations ---

// BackupDestination is where restic repositories live. Config is the
// non-secret location; SecretsSealed holds the repository password and
// credentials (sealed with the master key).
type BackupDestination struct {
	ID            uuid.UUID
	Name          string
	Kind          string
	Config        json.RawMessage
	SecretsSealed []byte
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

const backupDestSelect = `SELECT id, name, kind, config, secrets_sealed, created_at, updated_at FROM cloud_backup_destinations`

func scanBackupDest(row pgx.Row) (BackupDestination, error) {
	var d BackupDestination
	err := row.Scan(&d.ID, &d.Name, &d.Kind, &d.Config, &d.SecretsSealed, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func ListBackupDestinations(ctx context.Context, tx pgx.Tx) ([]BackupDestination, error) {
	rows, err := tx.Query(ctx, backupDestSelect+" ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BackupDestination{}
	for rows.Next() {
		d, err := scanBackupDest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func GetBackupDestination(ctx context.Context, tx pgx.Tx, id uuid.UUID) (BackupDestination, error) {
	return scanBackupDest(tx.QueryRow(ctx, backupDestSelect+" WHERE id = $1", id))
}

func CreateBackupDestination(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, d BackupDestination) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_backup_destinations (id, tenant_id, name, kind, config, secrets_sealed)
		VALUES ($1,$2,$3,$4,$5,$6)`, d.ID, tenantID, d.Name, d.Kind, d.Config, d.SecretsSealed)
	return err
}

func UpdateBackupDestination(ctx context.Context, tx pgx.Tx, d BackupDestination) error {
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_backup_destinations SET name=$2, kind=$3, config=$4, secrets_sealed=$5, updated_at=now()
		WHERE id=$1`, d.ID, d.Name, d.Kind, d.Config, d.SecretsSealed)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func DeleteBackupDestination(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_backup_destinations WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// --- policies ---

type BackupPolicy struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	DestinationID   uuid.UUID `json:"destination_id"`
	DestinationName string    `json:"destination_name"`
	IntervalHours   int       `json:"interval_hours"`
	RunAtHour       *int      `json:"run_at_hour"`
	KeepLast        int       `json:"keep_last"`
	KeepDaily       int       `json:"keep_daily"`
	KeepWeekly      int       `json:"keep_weekly"`
	KeepMonthly     int       `json:"keep_monthly"`
	Enabled         bool      `json:"enabled"`
	TenantCount     int       `json:"tenant_count"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

const backupPolicySelect = `
	SELECT p.id, p.name, p.destination_id, d.name, p.interval_hours, p.run_at_hour,
	       p.keep_last, p.keep_daily, p.keep_weekly, p.keep_monthly, p.enabled,
	       (SELECT count(*) FROM cloud_tenants t WHERE t.backup_policy_id = p.id),
	       p.created_at, p.updated_at
	FROM cloud_backup_policies p
	JOIN cloud_backup_destinations d ON d.id = p.destination_id`

func scanBackupPolicy(row pgx.Row) (BackupPolicy, error) {
	var p BackupPolicy
	err := row.Scan(&p.ID, &p.Name, &p.DestinationID, &p.DestinationName, &p.IntervalHours, &p.RunAtHour,
		&p.KeepLast, &p.KeepDaily, &p.KeepWeekly, &p.KeepMonthly, &p.Enabled, &p.TenantCount,
		&p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func ListBackupPolicies(ctx context.Context, tx pgx.Tx) ([]BackupPolicy, error) {
	rows, err := tx.Query(ctx, backupPolicySelect+" ORDER BY p.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BackupPolicy{}
	for rows.Next() {
		p, err := scanBackupPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func GetBackupPolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID) (BackupPolicy, error) {
	return scanBackupPolicy(tx.QueryRow(ctx, backupPolicySelect+" WHERE p.id = $1", id))
}

func CreateBackupPolicy(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p BackupPolicy) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_backup_policies (id, tenant_id, name, destination_id, interval_hours, run_at_hour,
		                                   keep_last, keep_daily, keep_weekly, keep_monthly, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		p.ID, tenantID, p.Name, p.DestinationID, p.IntervalHours, p.RunAtHour,
		p.KeepLast, p.KeepDaily, p.KeepWeekly, p.KeepMonthly, p.Enabled)
	return err
}

func UpdateBackupPolicy(ctx context.Context, tx pgx.Tx, p BackupPolicy) error {
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_backup_policies SET name=$2, destination_id=$3, interval_hours=$4, run_at_hour=$5,
			keep_last=$6, keep_daily=$7, keep_weekly=$8, keep_monthly=$9, enabled=$10, updated_at=now()
		WHERE id=$1`,
		p.ID, p.Name, p.DestinationID, p.IntervalHours, p.RunAtHour,
		p.KeepLast, p.KeepDaily, p.KeepWeekly, p.KeepMonthly, p.Enabled)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func DeleteBackupPolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_backup_policies WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// CountPoliciesUsingDestination guards destination deletes.
func CountPoliciesUsingDestination(ctx context.Context, tx pgx.Tx, destID uuid.UUID) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM cloud_backup_policies WHERE destination_id=$1`, destID).Scan(&n)
	return n, err
}

func SetCloudTenantBackupPolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID, policyID *uuid.UUID) error {
	tag, err := tx.Exec(ctx, `UPDATE cloud_tenants SET backup_policy_id=$2, updated_at=now() WHERE id=$1`, id, policyID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// --- backup runs ---

type CloudBackup struct {
	ID              uuid.UUID  `json:"id"`
	CloudTenantID   *uuid.UUID `json:"cloud_tenant_id"`
	TenantName      string     `json:"tenant_name"`
	PolicyID        *uuid.UUID `json:"policy_id"`
	DestinationID   *uuid.UUID `json:"destination_id"`
	DestinationName *string    `json:"destination_name"`
	ServerID        *uuid.UUID `json:"server_id"`
	ServerName      *string    `json:"server_name"`
	JobID           *uuid.UUID `json:"task_id"`
	Kind            string     `json:"kind"`
	Trigger         string     `json:"trigger"`
	Status          string     `json:"status"`
	SnapshotID      *string    `json:"snapshot_id"`
	SnapshotTime    *time.Time `json:"snapshot_time"`
	SourceSnapshot  *string    `json:"source_snapshot"`
	AddedBytes      *int64     `json:"added_bytes"`
	TotalBytes      *int64     `json:"total_bytes"`
	Pruned          bool       `json:"pruned"`
	Error           *string    `json:"error"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	// file_restore: the paths restored (relative to the tenant folder;
	// where they ended up once finished) and 'beside' or 'overwrite'.
	Paths       []string `json:"paths"`
	RestoreMode *string  `json:"restore_mode"`
}

const cloudBackupSelect = `
	SELECT b.id, b.cloud_tenant_id, b.tenant_name, b.policy_id, b.destination_id, d.name, b.server_id, s.name,
	       b.job_id, b.kind, b.trigger, b.status, b.snapshot_id, b.snapshot_time, b.source_snapshot,
	       b.added_bytes, b.total_bytes, b.pruned, b.error, b.started_at, b.finished_at,
	       b.paths, b.restore_mode
	FROM cloud_backups b
	LEFT JOIN cloud_backup_destinations d ON d.id = b.destination_id
	LEFT JOIN cloud_servers s ON s.id = b.server_id`

func scanCloudBackup(row pgx.Row) (CloudBackup, error) {
	var b CloudBackup
	err := row.Scan(&b.ID, &b.CloudTenantID, &b.TenantName, &b.PolicyID, &b.DestinationID, &b.DestinationName,
		&b.ServerID, &b.ServerName, &b.JobID, &b.Kind, &b.Trigger, &b.Status, &b.SnapshotID, &b.SnapshotTime,
		&b.SourceSnapshot, &b.AddedBytes, &b.TotalBytes, &b.Pruned, &b.Error, &b.StartedAt, &b.FinishedAt,
		&b.Paths, &b.RestoreMode)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

func InsertCloudBackup(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, b CloudBackup) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_backups (tenant_id, cloud_tenant_id, tenant_name, policy_id, destination_id, server_id,
		                           job_id, kind, trigger, source_snapshot, paths, restore_mode)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		tenantID, b.CloudTenantID, b.TenantName, b.PolicyID, b.DestinationID, b.ServerID,
		b.JobID, b.Kind, b.Trigger, b.SourceSnapshot, b.Paths, b.RestoreMode).Scan(&id)
	return id, err
}

// InsertFailedCloudBackup records a backup that could not even be started
// (a destination whose secrets can't be opened, a template that can't be
// resolved, ...), so the failure is visible next to the real runs.
func InsertFailedCloudBackup(ctx context.Context, tx pgx.Tx, tenantID, cloudTenantID, policyID uuid.UUID,
	trigger, msg string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_backups (tenant_id, cloud_tenant_id, tenant_name, policy_id, destination_id, server_id,
		                           kind, trigger, status, error, finished_at)
		SELECT $1, t.id, t.name, p.id, p.destination_id, t.server_id, 'backup', $4, 'failed', $5, now()
		FROM cloud_tenants t
		LEFT JOIN cloud_backup_policies p ON p.id = $3
		WHERE t.id = $2`,
		tenantID, cloudTenantID, policyID, trigger, msg)
	return err
}

// LastCloudBackupAttempt returns when the tenant's last scheduled backup
// started (nil if never; manual runs don't move the schedule) and whether
// a backup or restore is in flight.
func LastCloudBackupAttempt(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID) (*time.Time, bool, error) {
	var last *time.Time
	var running bool
	err := tx.QueryRow(ctx, `
		SELECT (SELECT max(started_at) FROM cloud_backups
		         WHERE cloud_tenant_id = $1 AND kind = 'backup' AND trigger = 'schedule'),
		       EXISTS (SELECT 1 FROM cloud_backups WHERE cloud_tenant_id = $1 AND status = 'running')`,
		cloudTenantID).Scan(&last, &running)
	return last, running, err
}

func GetCloudBackup(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudBackup, error) {
	return scanCloudBackup(tx.QueryRow(ctx, cloudBackupSelect+" WHERE b.id = $1", id))
}

func GetCloudBackupByJob(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) (CloudBackup, error) {
	return scanCloudBackup(tx.QueryRow(ctx, cloudBackupSelect+" WHERE b.job_id = $1", jobID))
}

func ListCloudBackups(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID, limit int) ([]CloudBackup, error) {
	rows, err := tx.Query(ctx, cloudBackupSelect+" WHERE b.cloud_tenant_id = $1 ORDER BY b.started_at DESC LIMIT $2",
		cloudTenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudBackup{}
	for rows.Next() {
		b, err := scanCloudBackup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CloudBackupResult is what a finished backup/restore task reports.
type CloudBackupResult struct {
	OK           bool
	SnapshotID   *string
	SnapshotTime *time.Time
	AddedBytes   *int64
	TotalBytes   *int64
	Error        *string
	// Paths, when set, replaces the recorded paths (a file restore reports
	// where the items ended up).
	Paths []string
}

func FinishCloudBackup(ctx context.Context, tx pgx.Tx, id uuid.UUID, r CloudBackupResult) error {
	status := "failed"
	if r.OK {
		status = "succeeded"
	}
	_, err := tx.Exec(ctx, `
		UPDATE cloud_backups SET status=$2, snapshot_id=COALESCE($3, snapshot_id),
			snapshot_time=COALESCE($4, snapshot_time), added_bytes=$5, total_bytes=$6, error=$7, finished_at=now(),
			paths=COALESCE($8, paths)
		WHERE id=$1`, id, status, r.SnapshotID, r.SnapshotTime, r.AddedBytes, r.TotalBytes, r.Error, r.Paths)
	return err
}

// MarkPrunedSnapshots flags a tenant's snapshots on a destination that the
// repository no longer has; remaining holds the full IDs still present.
func MarkPrunedSnapshots(ctx context.Context, tx pgx.Tx, cloudTenantID, destID uuid.UUID, remaining []string) error {
	if remaining == nil {
		remaining = []string{}
	}
	_, err := tx.Exec(ctx, `
		UPDATE cloud_backups SET pruned = true
		WHERE cloud_tenant_id = $1 AND destination_id = $2 AND kind = 'backup'
		  AND snapshot_id IS NOT NULL AND NOT pruned AND NOT (snapshot_id = ANY($3))`,
		cloudTenantID, destID, remaining)
	return err
}

// BackupSchedule is the scheduling view of one tenant with a policy.
type BackupSchedule struct {
	CloudTenantID uuid.UUID
	ServerID      uuid.UUID
	Status        string
	Policy        BackupPolicy
	LastStarted   *time.Time
	Running       bool
}

// ListBackupSchedules returns tenants with an enabled policy and when
// their last scheduled-or-manual backup started.
func ListBackupSchedules(ctx context.Context, tx pgx.Tx) ([]BackupSchedule, error) {
	rows, err := tx.Query(ctx, `
		SELECT t.id, t.server_id, t.status, p.id,
		       -- Only scheduled runs set the rhythm: a manual "Back up now"
		       -- must not push the next nightly run back a day.
		       (SELECT max(b.started_at) FROM cloud_backups b
		         WHERE b.cloud_tenant_id = t.id AND b.kind = 'backup' AND b.trigger = 'schedule'),
		       EXISTS (SELECT 1 FROM cloud_backups b WHERE b.cloud_tenant_id = t.id AND b.status = 'running')
		FROM cloud_tenants t
		JOIN cloud_backup_policies p ON p.id = t.backup_policy_id
		WHERE p.enabled`)
	if err != nil {
		return nil, err
	}
	type row struct {
		s  BackupSchedule
		pi uuid.UUID
	}
	var tmp []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.s.CloudTenantID, &r.s.ServerID, &r.s.Status, &r.pi, &r.s.LastStarted, &r.s.Running); err != nil {
			rows.Close()
			return nil, err
		}
		tmp = append(tmp, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	policies := map[uuid.UUID]BackupPolicy{}
	out := make([]BackupSchedule, 0, len(tmp))
	for _, r := range tmp {
		p, ok := policies[r.pi]
		if !ok {
			var err error
			if p, err = GetBackupPolicy(ctx, tx, r.pi); err != nil {
				return nil, err
			}
			policies[r.pi] = p
		}
		r.s.Policy = p
		out = append(out, r.s)
	}
	return out, nil
}

// HasRunningCloudBackup reports a backup or restore in flight for a tenant.
func HasRunningCloudBackup(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cloud_backups WHERE cloud_tenant_id=$1 AND status='running')`,
		cloudTenantID).Scan(&ok)
	return ok, err
}

// LatestCloudBackups returns each tenant's most recent backup run.
func LatestCloudBackups(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]CloudBackup, error) {
	rows, err := tx.Query(ctx, cloudBackupSelect+`
		WHERE b.id IN (SELECT DISTINCT ON (cloud_tenant_id) id FROM cloud_backups
		               WHERE kind = 'backup' AND cloud_tenant_id IS NOT NULL
		               ORDER BY cloud_tenant_id, started_at DESC)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]CloudBackup{}
	for rows.Next() {
		b, err := scanCloudBackup(rows)
		if err != nil {
			return nil, err
		}
		out[*b.CloudTenantID] = b
	}
	return out, rows.Err()
}

// --- reachability ---

type BackupReachability struct {
	DestinationID uuid.UUID `json:"destination_id"`
	ServerID      uuid.UUID `json:"server_id"`
	ServerName    string    `json:"server_name"`
	OK            bool      `json:"ok"`
	Error         *string   `json:"error"`
	CheckedAt     time.Time `json:"checked_at"`
}

func UpsertBackupReachability(ctx context.Context, tx pgx.Tx, tenantID, destID, serverID uuid.UUID, ok bool, errMsg *string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_backup_reachability (tenant_id, destination_id, server_id, ok, error, checked_at)
		VALUES ($1,$2,$3,$4,$5,now())
		ON CONFLICT (destination_id, server_id) DO UPDATE SET ok=EXCLUDED.ok, error=EXCLUDED.error, checked_at=now()`,
		tenantID, destID, serverID, ok, errMsg)
	return err
}

func ListBackupReachability(ctx context.Context, tx pgx.Tx) ([]BackupReachability, error) {
	rows, err := tx.Query(ctx, `
		SELECT r.destination_id, r.server_id, s.name, r.ok, r.error, r.checked_at
		FROM cloud_backup_reachability r JOIN cloud_servers s ON s.id = r.server_id
		ORDER BY s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BackupReachability{}
	for rows.Next() {
		var r BackupReachability
		if err := rows.Scan(&r.DestinationID, &r.ServerID, &r.ServerName, &r.OK, &r.Error, &r.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

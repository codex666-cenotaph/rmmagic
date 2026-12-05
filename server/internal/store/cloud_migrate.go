package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CloudMigration is a move or copy of one cloud tenant to another server.
type CloudMigration struct {
	ID               uuid.UUID
	Kind             string // move | copy
	CloudTenantID    *uuid.UUID
	TargetTenantID   *uuid.UUID
	TenantName       string
	TargetName       string
	SourceServerID   uuid.UUID
	SourceServerName string
	TargetServerID   uuid.UUID
	TargetServerName string
	SourcePath       string
	TargetPath       string
	// Ports reserved on the target, by template port key.
	TargetPorts     map[string]int
	TransferHost    string
	TargetAddresses []string
	// Checks reported by the steps: [{id, status, label, detail, value}].
	Checks           json.RawMessage
	SSHPort          *int
	TargetHostKey    *string
	SSHKeySealed     []byte
	SSHPublicKey     string
	SourceStatus     string
	AutoCutover      bool
	RemoveSource     bool
	StartTarget      bool
	BackupPolicyID   *uuid.UUID
	BackupReachable  *bool
	Status           string
	Stage            string
	FailedStage      *string
	LivePasses       int
	LastPassSeconds  *int
	TransferredBytes int64
	CancelRequested  bool
	CutoverRequested bool
	FrozenAt         *time.Time
	UnfrozenAt       *time.Time
	Error            *string
	Warnings         []string
	Log              string
	ActiveJobID      *uuid.UUID
	ActiveJobState   *string
	CreatedBy        *uuid.UUID
	CreatedAt        time.Time
	StartedAt        *time.Time
	FinishedAt       *time.Time
	UpdatedAt        time.Time
}

// Active reports whether the migration has not reached a final state.
func (m CloudMigration) Active() bool { return m.Status == "queued" || m.Status == "running" }

const cloudMigrationSelect = `
	SELECT m.id, m.kind, m.cloud_tenant_id, m.target_tenant_id, m.tenant_name, m.target_name,
	       m.source_server_id, ss.name, m.target_server_id, ts.name, m.source_path, m.target_path,
	       m.target_ports,
	       m.transfer_host, m.target_addresses, m.checks, m.ssh_port, m.target_host_key, m.ssh_key_sealed, m.ssh_public_key,
	       m.source_status, m.auto_cutover, m.remove_source, m.start_target,
	       m.backup_policy_id, m.backup_reachable, m.status, m.stage, m.failed_stage,
	       m.live_passes, m.last_pass_seconds, m.transferred_bytes, m.cancel_requested, m.cutover_requested,
	       m.frozen_at, m.unfrozen_at, m.error, m.warnings, m.log, m.active_job_id, j.status,
	       m.created_by, m.created_at, m.started_at, m.finished_at, m.updated_at
	FROM cloud_migrations m
	JOIN cloud_servers ss ON ss.id = m.source_server_id
	JOIN cloud_servers ts ON ts.id = m.target_server_id
	LEFT JOIN jobs j ON j.id = m.active_job_id`

func scanCloudMigration(row pgx.Row) (CloudMigration, error) {
	var m CloudMigration
	err := row.Scan(&m.ID, &m.Kind, &m.CloudTenantID, &m.TargetTenantID, &m.TenantName, &m.TargetName,
		&m.SourceServerID, &m.SourceServerName, &m.TargetServerID, &m.TargetServerName, &m.SourcePath, &m.TargetPath,
		&m.TargetPorts,
		&m.TransferHost, &m.TargetAddresses, &m.Checks, &m.SSHPort, &m.TargetHostKey, &m.SSHKeySealed, &m.SSHPublicKey,
		&m.SourceStatus, &m.AutoCutover, &m.RemoveSource, &m.StartTarget,
		&m.BackupPolicyID, &m.BackupReachable, &m.Status, &m.Stage, &m.FailedStage,
		&m.LivePasses, &m.LastPassSeconds, &m.TransferredBytes, &m.CancelRequested, &m.CutoverRequested,
		&m.FrozenAt, &m.UnfrozenAt, &m.Error, &m.Warnings, &m.Log, &m.ActiveJobID, &m.ActiveJobState,
		&m.CreatedBy, &m.CreatedAt, &m.StartedAt, &m.FinishedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
	if m.TargetPorts == nil {
		m.TargetPorts = map[string]int{}
	}
	return m, err
}

func InsertCloudMigration(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, m CloudMigration) (uuid.UUID, error) {
	if m.ID == uuid.Nil {
		m.ID = uuid.New()
	}
	if len(m.Checks) == 0 {
		m.Checks = json.RawMessage("[]")
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_migrations (id, tenant_id, kind, cloud_tenant_id, target_tenant_id, tenant_name, target_name,
		    source_server_id, target_server_id, source_path, target_path,
		    target_ports, transfer_host,
		    ssh_key_sealed, ssh_public_key, source_status, auto_cutover, remove_source, start_target,
		    backup_policy_id, created_by, checks)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		m.ID, tenantID, m.Kind, m.CloudTenantID, m.TargetTenantID, m.TenantName, m.TargetName,
		m.SourceServerID, m.TargetServerID, m.SourcePath, m.TargetPath,
		targetPorts(m.TargetPorts), m.TransferHost,
		m.SSHKeySealed, m.SSHPublicKey, m.SourceStatus, m.AutoCutover, m.RemoveSource, m.StartTarget,
		m.BackupPolicyID, m.CreatedBy, m.Checks)
	return m.ID, err
}

func GetCloudMigration(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudMigration, error) {
	return scanCloudMigration(tx.QueryRow(ctx, cloudMigrationSelect+" WHERE m.id = $1", id))
}

// GetCloudMigrationForUpdate locks the migration row: result application
// and the worker both advance migrations.
func GetCloudMigrationForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudMigration, error) {
	return scanCloudMigration(tx.QueryRow(ctx, cloudMigrationSelect+" WHERE m.id = $1 FOR UPDATE OF m", id))
}

// GetCloudMigrationByJob finds the migration a task belongs to.
func GetCloudMigrationByJob(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) (CloudMigration, error) {
	return scanCloudMigration(tx.QueryRow(ctx, cloudMigrationSelect+" WHERE m.active_job_id = $1 FOR UPDATE OF m", jobID))
}

// ListCloudMigrations returns migrations newest first: active ones plus
// those finished within `recent`, optionally of one tenant.
// Pre-flight tests are left out unless includePreflight.
func ListCloudMigrations(ctx context.Context, tx pgx.Tx, cloudTenantID *uuid.UUID, recent time.Duration, limit int,
	includePreflight bool) ([]CloudMigration, error) {
	q := cloudMigrationSelect + ` WHERE (m.status IN ('queued','running') OR m.finished_at > $1)`
	if !includePreflight {
		q += ` AND m.kind <> 'preflight'`
	}
	args := []any{time.Now().Add(-recent)}
	if cloudTenantID != nil {
		q += ` AND (m.cloud_tenant_id = $2 OR m.target_tenant_id = $2)`
		args = append(args, *cloudTenantID)
	}
	if limit <= 0 {
		limit = 50
	}
	q += ` ORDER BY m.created_at DESC LIMIT ` + strconv.Itoa(limit)
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudMigration{}
	for rows.Next() {
		m, err := scanCloudMigration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListIdleCloudMigrations returns active migrations with no task in
// flight, oldest first: the ones the engine must advance.
func ListIdleCloudMigrations(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM cloud_migrations
		WHERE status IN ('queued','running') AND active_job_id IS NULL
		ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CountRunningMigrationsOn counts started migrations that use a server as
// source or target.
func CountRunningMigrationsOn(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT count(*) FROM cloud_migrations
		WHERE status = 'running' AND kind <> 'preflight' AND (source_server_id = $1 OR target_server_id = $1)`, serverID).Scan(&n)
	return n, err
}

// SaveCloudMigration writes the migration's mutable state.
func SaveCloudMigration(ctx context.Context, tx pgx.Tx, m CloudMigration) error {
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
	if m.TargetAddresses == nil {
		m.TargetAddresses = []string{}
	}
	if len(m.Checks) == 0 {
		m.Checks = json.RawMessage("[]")
	}
	_, err := tx.Exec(ctx, `
		UPDATE cloud_migrations SET
			target_tenant_id = $2, ssh_port = $3, target_host_key = $4, ssh_key_sealed = $5,
			backup_reachable = $6, status = $7, stage = $8, failed_stage = $9,
			live_passes = $10, last_pass_seconds = $11, transferred_bytes = $12,
			cancel_requested = $13, cutover_requested = $14, frozen_at = $15, unfrozen_at = $16,
			error = $17, warnings = $18, log = $19, active_job_id = $20,
			started_at = $21, finished_at = $22, backup_policy_id = $23,
			transfer_host = $24, target_addresses = $25, checks = $26, updated_at = now()
		WHERE id = $1`,
		m.ID, m.TargetTenantID, m.SSHPort, m.TargetHostKey, m.SSHKeySealed,
		m.BackupReachable, m.Status, m.Stage, m.FailedStage,
		m.LivePasses, m.LastPassSeconds, m.TransferredBytes,
		m.CancelRequested, m.CutoverRequested, m.FrozenAt, m.UnfrozenAt,
		m.Error, m.Warnings, m.Log, m.ActiveJobID,
		m.StartedAt, m.FinishedAt, m.BackupPolicyID, m.TransferHost, m.TargetAddresses, m.Checks)
	return err
}

// ActiveMigrationOf returns the active migration of a tenant (as source).
func ActiveMigrationOf(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID) (CloudMigration, error) {
	return scanCloudMigration(tx.QueryRow(ctx, cloudMigrationSelect+`
		WHERE (m.cloud_tenant_id = $1 OR m.target_tenant_id = $1) AND m.status IN ('queued','running')
		  AND m.kind <> 'preflight'
		ORDER BY m.created_at DESC LIMIT 1`, cloudTenantID))
}

// SetCloudTenantStatus sets a tenant's status (and error) outside of a task.
func SetCloudTenantStatus(ctx context.Context, tx pgx.Tx, id uuid.UUID, status string, lastError *string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET status = $2, last_error = $3, updated_at = now() WHERE id = $1`,
		id, status, lastError)
	return err
}

// RelocateCloudTenant points a tenant at its new server after a move.
func RelocateCloudTenant(ctx context.Context, tx pgx.Tx, id, serverID uuid.UUID, ports map[string]int,
	dataPath, status string, backupPolicyID *uuid.UUID) error {
	// Leaving the cluster: the customer's names point at the old cluster's
	// address, so they go back to DNS verification.
	if _, err := tx.Exec(ctx, `
		UPDATE cloud_tenant_domains d SET status = 'pending_dns', verified_at = NULL, active_at = NULL,
		       last_checked_at = NULL
		FROM cloud_tenants t, cloud_servers src, cloud_servers dst
		WHERE d.cloud_tenant_id = $1 AND d.kind = 'custom' AND t.id = $1
		  AND src.id = t.server_id AND dst.id = $2
		  AND src.cluster_id IS DISTINCT FROM dst.cluster_id`, id, serverID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET server_id = $2, data_path = $3, status = $4, last_error = NULL,
			backup_policy_id = $5, updated_at = now()
		WHERE id = $1`, id, serverID, dataPath, status, backupPolicyID); err != nil {
		return err
	}
	return SetCloudTenantPorts(ctx, tx, id, serverID, ports)
}

func targetPorts(p map[string]int) map[string]int {
	if p == nil {
		return map[string]int{}
	}
	return p
}

// AppendCloudTenantLog adds text to a tenant's provisioning log, keeping
// the newest maxBytes.
func AppendCloudTenantLog(ctx context.Context, tx pgx.Tx, id uuid.UUID, text string, maxBytes int) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET provision_log = right(provision_log || $2, $3) WHERE id = $1`,
		id, text, maxBytes)
	return err
}

// JobProgress is what decides whether a delivered job is stuck: its state
// and timing, and whether its device's agent is still heard from.
type JobProgress struct {
	Status         string
	TimeoutS       int
	CreatedAt      time.Time
	SentAt         *time.Time
	DeviceStatus   string
	DeviceLastSeen *time.Time
}

func GetJobProgress(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) (JobProgress, error) {
	var p JobProgress
	err := tx.QueryRow(ctx, `
		SELECT j.status, j.timeout_s, j.created_at, j.sent_at, d.status, d.last_seen_at
		FROM jobs j JOIN devices d ON d.id = j.device_id WHERE j.id = $1`, jobID).
		Scan(&p.Status, &p.TimeoutS, &p.CreatedAt, &p.SentAt, &p.DeviceStatus, &p.DeviceLastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

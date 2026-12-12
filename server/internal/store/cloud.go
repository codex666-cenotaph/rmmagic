package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- settings ---

// CloudSettings are the per-tenant CloudManager defaults. Images and port
// bases live in environment templates (see cloud_templates); the old
// settings columns only seed the built-in template.
type CloudSettings struct {
	TenantDataRoot  string `json:"tenant_data_root"`
	HealthIntervalS int    `json:"health_interval_s"`
	// Backup policy given to newly provisioned tenants (nil = none).
	DefaultBackupPolicyID *uuid.UUID `json:"default_backup_policy_id"`
	// How many migrations may run at once per server.
	MigrationParallel int        `json:"migration_parallel"`
	UpdatedAt         *time.Time `json:"updated_at,omitempty"`
}

// DefaultCloudSettings mirrors the column defaults in 0015_cloudmanager.
func DefaultCloudSettings() CloudSettings {
	return CloudSettings{
		TenantDataRoot:    "/opt/cloudmanager/tenants",
		HealthIntervalS:   300,
		MigrationParallel: 2,
	}
}

// GetCloudSettings returns the tenant's settings, or the defaults when
// none were saved yet.
func GetCloudSettings(ctx context.Context, tx pgx.Tx) (CloudSettings, error) {
	s := DefaultCloudSettings()
	var updated time.Time
	err := tx.QueryRow(ctx, `
		SELECT tenant_data_root, health_interval_s, default_backup_policy_id, migration_parallel, updated_at
		FROM cloud_settings`).
		Scan(&s.TenantDataRoot, &s.HealthIntervalS, &s.DefaultBackupPolicyID, &s.MigrationParallel, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultCloudSettings(), nil
	}
	if err != nil {
		return s, err
	}
	s.UpdatedAt = &updated
	return s, nil
}

func SaveCloudSettings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, s CloudSettings) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_settings (tenant_id, tenant_data_root, health_interval_s,
		                            default_backup_policy_id, migration_parallel)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id) DO UPDATE SET
			tenant_data_root = EXCLUDED.tenant_data_root,
			health_interval_s = EXCLUDED.health_interval_s,
			default_backup_policy_id = EXCLUDED.default_backup_policy_id,
			migration_parallel = EXCLUDED.migration_parallel,
			updated_at = now()`,
		tenantID, s.TenantDataRoot, s.HealthIntervalS, s.DefaultBackupPolicyID, s.MigrationParallel)
	return err
}

// --- servers ---

// CloudServer is a device designated as a cloud host, joined with the
// device facts the UI and authorization need.
type CloudServer struct {
	ID               uuid.UUID
	DeviceID         uuid.UUID
	Name             string
	PublicHost       string
	DataRoot         *string
	Notes            string
	Tags             []string
	CPUCores         *int
	RAMGB            *float64
	DiskGB           *float64
	DiskUsedGB       *float64
	OSInfo           *string
	Kernel           *string
	DockerVersion    *string
	DockerContainers *int
	ProbedAt         *time.Time
	LastError        *string
	HealthQueuedAt   *time.Time
	// Cluster the server belongs to, and the address its proxy reaches
	// the server's tenant ports at (empty: PublicHost).
	ClusterID      *uuid.UUID
	ClusterName    *string
	PrivateAddress string
	// Host firewall (see cloud_clusters.host_firewall): hash of the
	// ruleset the server runs ("" = none), of the last one sent.
	FirewallAppliedHash *string
	FirewallAppliedAt   *time.Time
	FirewallSyncHash    *string
	FirewallSyncAt      *time.Time
	FirewallError       *string
	CreatedAt           time.Time
	UpdatedAt           time.Time

	// From the device.
	Hostname       string
	DeviceOS       string
	DeviceStatus   string
	DeviceLastSeen *time.Time
	SiteID         uuid.UUID
	SiteName       string
	CustomerID     uuid.UUID
	CustomerName   string
}

const cloudServerSelect = `
	SELECT cs.id, cs.device_id, cs.name, cs.public_host, cs.data_root, cs.notes, cs.tags,
	       cs.cpu_cores, cs.ram_gb, cs.disk_gb, cs.disk_used_gb, cs.os_info, cs.kernel,
	       cs.docker_version, cs.docker_containers, cs.probed_at, cs.last_error, cs.health_queued_at,
	       cs.cluster_id, cl.name, cs.private_address,
	       cs.firewall_applied_hash, cs.firewall_applied_at, cs.firewall_sync_hash, cs.firewall_sync_at,
	       cs.firewall_error,
	       cs.created_at, cs.updated_at,
	       d.hostname, d.os, d.status, d.last_seen_at, d.site_id, s.name, s.customer_id, c.name
	FROM cloud_servers cs
	JOIN devices d ON d.id = cs.device_id
	JOIN sites s ON s.id = d.site_id
	JOIN customers c ON c.id = s.customer_id
	LEFT JOIN cloud_clusters cl ON cl.id = cs.cluster_id`

func scanCloudServer(row pgx.Row) (CloudServer, error) {
	var cs CloudServer
	err := row.Scan(&cs.ID, &cs.DeviceID, &cs.Name, &cs.PublicHost, &cs.DataRoot, &cs.Notes, &cs.Tags,
		&cs.CPUCores, &cs.RAMGB, &cs.DiskGB, &cs.DiskUsedGB, &cs.OSInfo, &cs.Kernel,
		&cs.DockerVersion, &cs.DockerContainers, &cs.ProbedAt, &cs.LastError, &cs.HealthQueuedAt,
		&cs.ClusterID, &cs.ClusterName, &cs.PrivateAddress,
		&cs.FirewallAppliedHash, &cs.FirewallAppliedAt, &cs.FirewallSyncHash, &cs.FirewallSyncAt,
		&cs.FirewallError,
		&cs.CreatedAt, &cs.UpdatedAt,
		&cs.Hostname, &cs.DeviceOS, &cs.DeviceStatus, &cs.DeviceLastSeen, &cs.SiteID, &cs.SiteName,
		&cs.CustomerID, &cs.CustomerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return cs, ErrNotFound
	}
	return cs, err
}

func ListCloudServers(ctx context.Context, tx pgx.Tx) ([]CloudServer, error) {
	rows, err := tx.Query(ctx, cloudServerSelect+" ORDER BY cs.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudServer
	for rows.Next() {
		cs, err := scanCloudServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

func GetCloudServer(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudServer, error) {
	return scanCloudServer(tx.QueryRow(ctx, cloudServerSelect+" WHERE cs.id = $1", id))
}

type CloudServerInput struct {
	Name           string
	PublicHost     string
	DataRoot       *string
	Notes          string
	Tags           []string
	ClusterID      *uuid.UUID
	PrivateAddress string
}

func CreateCloudServer(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, in CloudServerInput) (uuid.UUID, error) {
	if in.Tags == nil {
		in.Tags = []string{}
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_servers (tenant_id, device_id, name, public_host, data_root, notes, tags,
		                           cluster_id, private_address)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		tenantID, deviceID, in.Name, in.PublicHost, in.DataRoot, in.Notes, in.Tags,
		in.ClusterID, in.PrivateAddress).Scan(&id)
	return id, err
}

func UpdateCloudServer(ctx context.Context, tx pgx.Tx, id uuid.UUID, in CloudServerInput) error {
	if in.Tags == nil {
		in.Tags = []string{}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_servers SET name=$2, public_host=$3, data_root=$4, notes=$5, tags=$6,
		       cluster_id=$7, private_address=$8, updated_at=now()
		WHERE id=$1`, id, in.Name, in.PublicHost, in.DataRoot, in.Notes, in.Tags,
		in.ClusterID, in.PrivateAddress)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteCloudServer removes a server that hosts no tenant records.
func DeleteCloudServer(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_servers WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// CloudServerFacts are the probe/health-reported host facts; nil fields
// leave the stored value unchanged.
type CloudServerFacts struct {
	CPUCores         *int
	RAMGB            *float64
	DiskGB           *float64
	DiskUsedGB       *float64
	OSInfo           *string
	Kernel           *string
	DockerVersion    *string
	DockerContainers *int
	Probed           bool
	LastError        *string
}

func UpdateCloudServerFacts(ctx context.Context, tx pgx.Tx, id uuid.UUID, f CloudServerFacts) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_servers SET
			cpu_cores = COALESCE($2, cpu_cores),
			ram_gb = COALESCE($3, ram_gb),
			disk_gb = COALESCE($4, disk_gb),
			disk_used_gb = COALESCE($5, disk_used_gb),
			os_info = COALESCE($6, os_info),
			kernel = COALESCE($7, kernel),
			docker_version = COALESCE($8, docker_version),
			docker_containers = COALESCE($9, docker_containers),
			probed_at = CASE WHEN $10 THEN now() ELSE probed_at END,
			last_error = CASE WHEN $10 THEN $11 ELSE last_error END,
			updated_at = now()
		WHERE id = $1`,
		id, f.CPUCores, f.RAMGB, f.DiskGB, f.DiskUsedGB, f.OSInfo, f.Kernel,
		f.DockerVersion, f.DockerContainers, f.Probed, f.LastError)
	return err
}

func MarkCloudServerHealthQueued(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_servers SET health_queued_at = now() WHERE id = $1`, id)
	return err
}

// --- tenants ---

type CloudTenant struct {
	ID         uuid.UUID
	ServerID   uuid.UUID
	ServerName string
	// RMM customer the tenant belongs to, if assigned.
	CustomerID    *uuid.UUID
	CustomerName  *string
	Name          string
	DisplayName   string
	AdminEmail    string
	SecretsSealed []byte
	DataPath      string
	Status        string
	ProvisionLog  string
	LastError     *string
	MaxUsers      int
	StorageGB     int
	// Template the tenant is deployed from (nil only for tenants from
	// before the template library, until the built-in is attached).
	TemplateID   *uuid.UUID
	TemplateName *string
	TemplateSlug *string
	// Version of the last successful deploy vs. the template's current.
	TemplateVersion        *int
	TemplateCurrentVersion *int
	// Spec is the template definition (cloud.TemplateSpec JSON) of the
	// last successful deploy; nil until there was one.
	Spec json.RawMessage
	// Non-secret input values.
	Variables map[string]string
	// Allocated ports, key → port.
	Ports map[string]int
	// Pinned images by variable key; digests once a deploy reported them.
	Images         map[string]PinnedImage
	ActiveJobID    *uuid.UUID
	ActiveJobState *string // status of the active job, if any
	BackupPolicyID *uuid.UUID
	ManifestAt     *time.Time
	// How users reach the tenant, as its stack was last configured
	// (cloud.TenantAccess hash); nil before the first deploy that set it.
	AccessHash *string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// PinnedImage is an image reference a tenant runs and, once known, the
// registry digest it resolved to on its server.
type PinnedImage struct {
	Ref    string  `json:"ref"`
	Digest *string `json:"digest,omitempty"`
}

const cloudTenantSelect = `
	SELECT t.id, t.server_id, cs.name, t.customer_id, cu.name, t.name, t.display_name, t.admin_email,
	       t.secrets_sealed, t.data_path,
	       t.status, t.provision_log, t.last_error, t.max_users, t.storage_gb,
	       t.template_id, tpl.name, tpl.slug, t.template_version, tpl.version, t.spec, t.variables, t.images,
	       COALESCE((SELECT jsonb_object_agg(p.key, p.port) FROM cloud_tenant_ports p
	                 WHERE p.cloud_tenant_id = t.id), '{}'::jsonb),
	       t.active_job_id, j.status, t.backup_policy_id, t.manifest_at, t.access_hash, t.created_at, t.updated_at
	FROM cloud_tenants t
	JOIN cloud_servers cs ON cs.id = t.server_id
	LEFT JOIN customers cu ON cu.id = t.customer_id
	LEFT JOIN cloud_templates tpl ON tpl.id = t.template_id
	LEFT JOIN jobs j ON j.id = t.active_job_id`

func scanCloudTenant(row pgx.Row) (CloudTenant, error) {
	var t CloudTenant
	err := row.Scan(&t.ID, &t.ServerID, &t.ServerName, &t.CustomerID, &t.CustomerName, &t.Name, &t.DisplayName, &t.AdminEmail,
		&t.SecretsSealed, &t.DataPath,
		&t.Status, &t.ProvisionLog, &t.LastError, &t.MaxUsers, &t.StorageGB,
		&t.TemplateID, &t.TemplateName, &t.TemplateSlug, &t.TemplateVersion, &t.TemplateCurrentVersion,
		&t.Spec, &t.Variables, &t.Images, &t.Ports,
		&t.ActiveJobID, &t.ActiveJobState, &t.BackupPolicyID, &t.ManifestAt, &t.AccessHash, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if t.Variables == nil {
		t.Variables = map[string]string{}
	}
	if t.Ports == nil {
		t.Ports = map[string]int{}
	}
	if t.Images == nil {
		t.Images = map[string]PinnedImage{}
	}
	return t, err
}

// ListCloudTenants lists tenants, optionally of one server.
func ListCloudTenants(ctx context.Context, tx pgx.Tx, serverID *uuid.UUID) ([]CloudTenant, error) {
	q := cloudTenantSelect
	var args []any
	if serverID != nil {
		q += " WHERE t.server_id = $1"
		args = append(args, *serverID)
	}
	q += " ORDER BY t.name"
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudTenant
	for rows.Next() {
		t, err := scanCloudTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func GetCloudTenant(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudTenant, error) {
	return scanCloudTenant(tx.QueryRow(ctx, cloudTenantSelect+" WHERE t.id = $1", id))
}

// GetCloudTenantForUpdate locks the tenant row so concurrent actions on
// the same tenant serialize.
func GetCloudTenantForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudTenant, error) {
	return scanCloudTenant(tx.QueryRow(ctx, cloudTenantSelect+" WHERE t.id = $1 FOR UPDATE OF t", id))
}

type NewCloudTenant struct {
	ID          uuid.UUID
	ServerID    uuid.UUID
	CustomerID  *uuid.UUID
	TemplateID  *uuid.UUID
	Name        string
	DisplayName string
	AdminEmail  string
	Variables   map[string]string
	// Spec / TemplateVersion: a copy or import starts from what its source
	// ran; nil for a new tenant (its template's current version deploys).
	Spec            json.RawMessage
	TemplateVersion *int
	Images          map[string]PinnedImage
	SecretsSealed   []byte
	DataPath        string
	MaxUsers        int
	StorageGB       int
	BackupPolicyID  *uuid.UUID
	// Status to create the record in ("" = pending).
	Status string
}

// CreateCloudTenant inserts a tenant; its ports are set separately
// (AllocateCloudPorts / SetCloudTenantPorts).
func CreateCloudTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, t NewCloudTenant) error {
	if t.Status == "" {
		t.Status = "pending"
	}
	if t.Variables == nil {
		t.Variables = map[string]string{}
	}
	if t.Images == nil {
		t.Images = map[string]PinnedImage{}
	}
	var spec any
	if len(t.Spec) > 0 {
		spec = t.Spec
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_tenants (id, tenant_id, server_id, template_id, template_version, spec, name,
		                           display_name, admin_email, variables, images, secrets_sealed, data_path,
		                           max_users, storage_gb, backup_policy_id, status, customer_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		t.ID, tenantID, t.ServerID, t.TemplateID, t.TemplateVersion, spec, t.Name,
		t.DisplayName, t.AdminEmail, t.Variables, t.Images, t.SecretsSealed, t.DataPath,
		t.MaxUsers, t.StorageGB, t.BackupPolicyID, t.Status, t.CustomerID)
	return err
}

// SetCloudTenantCustomer assigns the tenant to a customer (nil: none).
func SetCloudTenantCustomer(ctx context.Context, tx pgx.Tx, id uuid.UUID, customerID *uuid.UUID) error {
	tag, err := tx.Exec(ctx, `UPDATE cloud_tenants SET customer_id=$2, updated_at=now() WHERE id=$1`, id, customerID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// SetCloudTenantTask records the task now acting on the tenant and the
// transitional status it puts the tenant in.
func SetCloudTenantTask(ctx context.Context, tx pgx.Tx, id, jobID uuid.UUID, status string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET active_job_id=$2, status=$3, last_error=NULL, updated_at=now()
		WHERE id=$1`, id, jobID, status)
	return err
}

// FinishCloudTenantTask applies a task outcome: final status, error and
// (for provisioning) the captured log. Only clears active_job_id when it
// still points at this job, so a newer task is never clobbered.
func FinishCloudTenantTask(ctx context.Context, tx pgx.Tx, id, jobID uuid.UUID, status string, lastError *string, log *string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET
			status = CASE WHEN active_job_id = $2 THEN $3 ELSE status END,
			last_error = CASE WHEN active_job_id = $2 THEN $4 ELSE last_error END,
			provision_log = COALESCE($5, provision_log),
			active_job_id = CASE WHEN active_job_id = $2 THEN NULL ELSE active_job_id END,
			updated_at = now()
		WHERE id = $1`, id, jobID, status, lastError, log)
	return err
}

func DeleteCloudTenant(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE cloud_tasks SET cloud_tenant_id = NULL WHERE cloud_tenant_id = $1`, id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_tenants WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// CountCloudTenants returns how many tenant records a server still has.
func CountCloudTenants(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM cloud_tenants WHERE server_id=$1`, serverID).Scan(&n)
	return n, err
}

func LockCloudServer(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var x uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM cloud_servers WHERE id=$1 FOR UPDATE`, id).Scan(&x)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// --- tasks ---

// CreateCloudTaskJob inserts the job half of a cloud task: a server-built
// script snapshot the agent runs like any script job.
func CreateCloudTaskJob(ctx context.Context, tx pgx.Tx,
	tenantID, deviceID uuid.UUID, createdBy *uuid.UUID,
	timeoutS int, expiresAt time.Time, params json.RawMessage, scriptBody string) (uuid.UUID, string, error) {
	var id uuid.UUID
	var commandID string
	err := tx.QueryRow(ctx, `
		INSERT INTO jobs (tenant_id, device_id, kind, timeout_s, expires_at,
		                  parameters, script_body, language, created_by)
		VALUES ($1,$2,'cloud_task',$3,$4,$5,$6,'bash',$7)
		RETURNING id, command_id`,
		tenantID, deviceID, timeoutS, expiresAt, params, scriptBody, createdBy).
		Scan(&id, &commandID)
	return id, commandID, err
}

func InsertCloudTask(ctx context.Context, tx pgx.Tx, tenantID, jobID, serverID uuid.UUID, cloudTenantID *uuid.UUID, action string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_tasks (job_id, tenant_id, server_id, cloud_tenant_id, action)
		VALUES ($1,$2,$3,$4,$5)`, jobID, tenantID, serverID, cloudTenantID, action)
	return err
}

// CloudTask is a cloud task with its job's state and (once finished) output.
type CloudTask struct {
	JobID         uuid.UUID
	ServerID      uuid.UUID
	CloudTenantID *uuid.UUID
	Action        string
	Result        json.RawMessage
	AppliedAt     *time.Time
	CreatedAt     time.Time
	Status        string
	CommandID     string
	Parameters    json.RawMessage
	StartedAt     *time.Time
	FinishedAt    *time.Time
	Output        *string
	ExitCode      *int
}

const cloudTaskSelect = `
	SELECT ct.job_id, ct.server_id, ct.cloud_tenant_id, ct.action, COALESCE(ct.result, 'null'::jsonb),
	       ct.applied_at, ct.created_at, j.status, j.command_id, j.parameters, j.started_at, j.finished_at,
	       o.output, o.exit_code
	FROM cloud_tasks ct
	JOIN jobs j ON j.id = ct.job_id
	LEFT JOIN job_outputs o ON o.job_id = ct.job_id`

func scanCloudTask(row pgx.Row) (CloudTask, error) {
	var t CloudTask
	err := row.Scan(&t.JobID, &t.ServerID, &t.CloudTenantID, &t.Action, &t.Result,
		&t.AppliedAt, &t.CreatedAt, &t.Status, &t.CommandID, &t.Parameters, &t.StartedAt, &t.FinishedAt,
		&t.Output, &t.ExitCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func GetCloudTask(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) (CloudTask, error) {
	return scanCloudTask(tx.QueryRow(ctx, cloudTaskSelect+" WHERE ct.job_id = $1", jobID))
}

// GetCloudTaskByCommand locks the task row, so concurrent result
// deliveries (gateway + worker sweep) apply it once.
func GetCloudTaskByCommand(ctx context.Context, tx pgx.Tx, commandID string) (CloudTask, error) {
	return scanCloudTask(tx.QueryRow(ctx, cloudTaskSelect+" WHERE j.command_id = $1 FOR UPDATE OF ct", commandID))
}

// ListCloudTasks returns a server's recent tasks (newest first),
// optionally excluding routine health sweeps.
func ListCloudTasks(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, includeHealth bool, limit int) ([]CloudTask, error) {
	q := cloudTaskSelect + " WHERE ct.server_id = $1"
	if !includeHealth {
		q += " AND ct.action <> 'health'"
	}
	q += " ORDER BY ct.created_at DESC LIMIT $2"
	rows, err := tx.Query(ctx, q, serverID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudTask
	for rows.Next() {
		t, err := scanCloudTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListUnappliedFinishedCloudTasks returns command IDs of cloud tasks whose
// job reached a terminal state but whose result was never applied (e.g.
// the job expired in the queue, or the gateway hook failed).
func ListUnappliedFinishedCloudTasks(ctx context.Context, tx pgx.Tx, limit int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT j.command_id FROM cloud_tasks ct JOIN jobs j ON j.id = ct.job_id
		WHERE ct.applied_at IS NULL
		  AND j.status IN ('succeeded','failed','timed_out','expired')
		ORDER BY ct.created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkCloudTaskApplied stores the parsed result and scrubs secret
// parameters from the job row: they are only needed until the agent ran.
func MarkCloudTaskApplied(ctx context.Context, tx pgx.Tx, jobID uuid.UUID, result json.RawMessage) error {
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE cloud_tasks SET applied_at = now(), result = NULLIF($2::jsonb, 'null'::jsonb)
		WHERE job_id = $1`, jobID, result); err != nil {
		return err
	}
	return ScrubJobSecrets(ctx, tx, jobID)
}

// ScrubJobSecrets removes SECRET_* parameters from a job.
func ScrubJobSecrets(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE jobs SET parameters = COALESCE((
			SELECT jsonb_object_agg(k, v) FROM jsonb_each(parameters) AS e(k, v)
			WHERE k NOT LIKE 'SECRET\_%'), '{}'::jsonb)
		WHERE id = $1`, jobID)
	return err
}

// HasPendingCloudTask reports whether the server has an unfinished task
// of the given action (used to avoid stacking health sweeps).
func HasPendingCloudTask(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, action string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM cloud_tasks ct JOIN jobs j ON j.id = ct.job_id
		               WHERE ct.server_id = $1 AND ct.action = $2
		                 AND j.status IN ('pending','sent','running'))`, serverID, action).Scan(&ok)
	return ok, err
}

// --- health ---

// HTTPCheck is one health-checked port's result.
type HTTPCheck struct {
	OK bool     `json:"ok"`
	MS *float64 `json:"ms"`
}

type CloudTenantHealth struct {
	CheckedAt time.Time `json:"time"`
	// Healthy: every HTTP check answered 200 and no container is down.
	Healthy bool `json:"healthy"`
	// Checks by template port key.
	Checks     map[string]HTTPCheck `json:"checks"`
	Containers json.RawMessage      `json:"containers_status"`
}

func InsertCloudTenantHealth(ctx context.Context, tx pgx.Tx, tenantID, cloudTenantID uuid.UUID, h CloudTenantHealth) error {
	containers := h.Containers
	if len(containers) == 0 {
		containers = json.RawMessage("{}")
	}
	if h.Checks == nil {
		h.Checks = map[string]HTTPCheck{}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_tenant_health (tenant_id, cloud_tenant_id, healthy, checks, containers)
		VALUES ($1,$2,$3,$4,$5)`,
		tenantID, cloudTenantID, h.Healthy, h.Checks, containers)
	return err
}

func ListCloudTenantHealth(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID, since time.Time) ([]CloudTenantHealth, error) {
	rows, err := tx.Query(ctx, `
		SELECT checked_at, healthy, checks, containers
		FROM cloud_tenant_health
		WHERE cloud_tenant_id = $1 AND checked_at >= $2
		ORDER BY checked_at LIMIT 5000`, cloudTenantID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudTenantHealth{}
	for rows.Next() {
		var h CloudTenantHealth
		if err := rows.Scan(&h.CheckedAt, &h.Healthy, &h.Checks, &h.Containers); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// LatestCloudTenantHealth returns each tenant's most recent check.
func LatestCloudTenantHealth(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]CloudTenantHealth, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (cloud_tenant_id) cloud_tenant_id, checked_at, healthy, checks, containers
		FROM cloud_tenant_health
		ORDER BY cloud_tenant_id, checked_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]CloudTenantHealth{}
	for rows.Next() {
		var id uuid.UUID
		var h CloudTenantHealth
		if err := rows.Scan(&id, &h.CheckedAt, &h.Healthy, &h.Checks, &h.Containers); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// PruneCloudTenantHealth drops health history older than cutoff.
func PruneCloudTenantHealth(ctx context.Context, tx pgx.Tx, cutoff time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_tenant_health WHERE checked_at < $1`, cutoff)
	return tag.RowsAffected(), err
}

// SetCloudTenantImages records the images a tenant runs (by variable
// key): the references and, when known, the digests they resolved to.
func SetCloudTenantImages(ctx context.Context, tx pgx.Tx, id uuid.UUID, im map[string]PinnedImage) error {
	if im == nil {
		im = map[string]PinnedImage{}
	}
	_, err := tx.Exec(ctx, `UPDATE cloud_tenants SET images = $2, updated_at = now() WHERE id = $1`, id, im)
	return err
}

// SetCloudTenantSpec records what a successful deploy ran: the template
// definition and the template version it came from.
func SetCloudTenantSpec(ctx context.Context, tx pgx.Tx, id uuid.UUID, spec json.RawMessage, version *int) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET spec = $2, template_version = COALESCE($3, template_version), updated_at = now()
		WHERE id = $1`, id, spec, version)
	return err
}

// MarkCloudTenantManifest records that the tenant's manifest was written.
func MarkCloudTenantManifest(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_tenants SET manifest_at = now() WHERE id = $1`, id)
	return err
}

// ReplaceJobOutput overwrites a job's stored output (used to drop secrets
// a task printed once they have been sealed).
func ReplaceJobOutput(ctx context.Context, tx pgx.Tx, jobID uuid.UUID, output string) error {
	_, err := tx.Exec(ctx, `UPDATE job_outputs SET output = $2 WHERE job_id = $1`, jobID, output)
	return err
}

// SetCloudTenantSecrets replaces a tenant's sealed secrets (import).
func SetCloudTenantSecrets(ctx context.Context, tx pgx.Tx, id uuid.UUID, sealed []byte) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_tenants SET secrets_sealed = $2, updated_at = now() WHERE id = $1`, id, sealed)
	return err
}

// TenantsNeedingManifest lists running/stopped tenants whose manifest was
// never written, with no task in flight and no manifest attempt in the
// last hour.
func TenantsNeedingManifest(ctx context.Context, tx pgx.Tx, limit int) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT t.id FROM cloud_tenants t
		LEFT JOIN jobs j ON j.id = t.active_job_id
		WHERE t.manifest_at IS NULL AND t.status IN ('running', 'stopped')
		  AND (t.active_job_id IS NULL OR j.status NOT IN ('pending', 'sent', 'running'))
		  AND NOT EXISTS (SELECT 1 FROM cloud_tasks ct WHERE ct.cloud_tenant_id = t.id
		                  AND ct.action = 'manifest' AND ct.created_at > now() - interval '1 hour')
		ORDER BY t.created_at LIMIT $1`, limit)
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

// SetCloudTenantAccessHash records the access (URLs, host names) a
// tenant's stack is now configured with.
func SetCloudTenantAccessHash(ctx context.Context, tx pgx.Tx, id uuid.UUID, hash string) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_tenants SET access_hash = $2 WHERE id = $1`, id, hash)
	return err
}

// MarkCloudFirewallSyncSent records that a ruleset (by hash) was sent.
func MarkCloudFirewallSyncSent(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, hash string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_servers SET firewall_sync_hash = $2, firewall_sync_at = now() WHERE id = $1`, serverID, hash)
	return err
}

// MarkCloudFirewallApplied records a firewall_sync's outcome: on success
// the hash the server now runs ("" = the table was removed), else the error.
func MarkCloudFirewallApplied(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, ok bool, hash, errMsg string) error {
	if !ok {
		_, err := tx.Exec(ctx, `UPDATE cloud_servers SET firewall_error = $2 WHERE id = $1`, serverID, errMsg)
		return err
	}
	var h *string
	if hash != "" {
		h = &hash
	}
	_, err := tx.Exec(ctx, `
		UPDATE cloud_servers SET firewall_applied_hash = $2, firewall_applied_at = now(), firewall_error = NULL
		WHERE id = $1`, serverID, h)
	return err
}

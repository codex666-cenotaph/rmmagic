package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// --- clusters ---

// CloudCluster is a group of cloud servers behind one public IP, served
// by a Caddy reverse proxy on ProxyServerID.
type CloudCluster struct {
	ID                    uuid.UUID
	Name                  string
	PublicIP              string
	BaseDomain            string
	ProxyServerID         *uuid.UUID
	ProxyServerName       *string
	DefaultBackupPolicyID *uuid.UUID
	ACMEEmail             string
	ACMECA                string
	Notes                 string
	AppliedHash           *string
	AppliedAt             *time.Time
	SyncHash              *string
	SyncAt                *time.Time
	ProxyError            *string
	CaddyVersion          *string
	ServerCount           int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

const cloudClusterSelect = `
	SELECT cl.id, cl.name, cl.public_ip, cl.base_domain, cl.proxy_server_id, ps.name,
	       cl.default_backup_policy_id, cl.acme_email, cl.acme_ca, cl.notes,
	       cl.applied_hash, cl.applied_at, cl.sync_hash, cl.sync_at, cl.proxy_error, cl.caddy_version,
	       (SELECT count(*) FROM cloud_servers s WHERE s.cluster_id = cl.id),
	       cl.created_at, cl.updated_at
	FROM cloud_clusters cl
	LEFT JOIN cloud_servers ps ON ps.id = cl.proxy_server_id`

func scanCloudCluster(row pgx.Row) (CloudCluster, error) {
	var c CloudCluster
	err := row.Scan(&c.ID, &c.Name, &c.PublicIP, &c.BaseDomain, &c.ProxyServerID, &c.ProxyServerName,
		&c.DefaultBackupPolicyID, &c.ACMEEmail, &c.ACMECA, &c.Notes,
		&c.AppliedHash, &c.AppliedAt, &c.SyncHash, &c.SyncAt, &c.ProxyError, &c.CaddyVersion,
		&c.ServerCount, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func ListCloudClusters(ctx context.Context, tx pgx.Tx) ([]CloudCluster, error) {
	rows, err := tx.Query(ctx, cloudClusterSelect+" ORDER BY cl.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudCluster{}
	for rows.Next() {
		c, err := scanCloudCluster(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func GetCloudCluster(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudCluster, error) {
	return scanCloudCluster(tx.QueryRow(ctx, cloudClusterSelect+" WHERE cl.id = $1", id))
}

type CloudClusterInput struct {
	Name                  string
	PublicIP              string
	BaseDomain            string
	ProxyServerID         *uuid.UUID
	DefaultBackupPolicyID *uuid.UUID
	ACMEEmail             string
	ACMECA                string
	Notes                 string
}

func CreateCloudCluster(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in CloudClusterInput) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_clusters (tenant_id, name, public_ip, base_domain, proxy_server_id,
		                            default_backup_policy_id, acme_email, acme_ca, notes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		tenantID, in.Name, in.PublicIP, in.BaseDomain, in.ProxyServerID,
		in.DefaultBackupPolicyID, in.ACMEEmail, in.ACMECA, in.Notes).Scan(&id)
	return id, err
}

func UpdateCloudCluster(ctx context.Context, tx pgx.Tx, id uuid.UUID, in CloudClusterInput) error {
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_clusters SET name=$2, public_ip=$3, base_domain=$4, proxy_server_id=$5,
		       default_backup_policy_id=$6, acme_email=$7, acme_ca=$8, notes=$9, updated_at=now()
		WHERE id=$1`, id, in.Name, in.PublicIP, in.BaseDomain, in.ProxyServerID,
		in.DefaultBackupPolicyID, in.ACMEEmail, in.ACMECA, in.Notes)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteCloudCluster removes a cluster; its servers leave it (their
// tenants' generated host names go with the next reconcile).
func DeleteCloudCluster(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_clusters WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// MarkCloudClusterSyncSent records that a config with hash was sent to
// the cluster's proxy.
func MarkCloudClusterSyncSent(ctx context.Context, tx pgx.Tx, id uuid.UUID, hash string) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_clusters SET sync_hash=$2, sync_at=now() WHERE id=$1`, id, hash)
	return err
}

// MarkCloudClusterSynced records a proxy_sync result: on success the
// proxy runs the config with hash; on failure the error.
func MarkCloudClusterSynced(ctx context.Context, tx pgx.Tx, id uuid.UUID, ok bool, hash string,
	caddyVersion *string, proxyError *string) error {
	if ok {
		_, err := tx.Exec(ctx, `
			UPDATE cloud_clusters SET applied_hash=$2, applied_at=now(), proxy_error=NULL,
			       caddy_version=COALESCE($3, caddy_version)
			WHERE id=$1`, id, hash, caddyVersion)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE cloud_clusters SET proxy_error=$2 WHERE id=$1`, id, proxyError)
	return err
}

// ResetCloudClusterSync forgets the last sent config, so the next
// reconcile pushes the config again even when nothing changed.
func ResetCloudClusterSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_clusters SET sync_hash=NULL, sync_at=NULL, applied_hash=NULL WHERE id=$1`, id)
	return err
}

// ListCloudClusterServers lists the servers in a cluster.
func ListCloudClusterServers(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID) ([]CloudServer, error) {
	rows, err := tx.Query(ctx, cloudServerSelect+" WHERE cs.cluster_id = $1 ORDER BY cs.name", clusterID)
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

// --- domains ---

// CloudTenantDomain is a host name one of a tenant's public ports is
// served at by its cluster's proxy.
type CloudTenantDomain struct {
	ID            uuid.UUID
	CloudTenantID uuid.UUID
	PortKey       string
	Hostname      string
	Kind          string // generated | custom
	Validation    string // http01 | dns01
	Status        string // pending_dns | verified
	ACMEDNSSealed []byte
	ACMEDNSTarget *string
	LastCheckedAt *time.Time
	LastError     *string
	VerifiedAt    *time.Time
	ActiveAt      *time.Time
	CreatedAt     time.Time
}

const cloudDomainSelect = `
	SELECT d.id, d.cloud_tenant_id, d.port_key, d.hostname, d.kind, d.validation, d.status,
	       d.acmedns_sealed, d.acmedns_target, d.last_checked_at, d.last_error, d.verified_at,
	       d.active_at, d.created_at
	FROM cloud_tenant_domains d`

func scanCloudDomain(row pgx.Row) (CloudTenantDomain, error) {
	var d CloudTenantDomain
	err := row.Scan(&d.ID, &d.CloudTenantID, &d.PortKey, &d.Hostname, &d.Kind, &d.Validation, &d.Status,
		&d.ACMEDNSSealed, &d.ACMEDNSTarget, &d.LastCheckedAt, &d.LastError, &d.VerifiedAt,
		&d.ActiveAt, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func queryCloudDomains(ctx context.Context, tx pgx.Tx, q string, args ...any) ([]CloudTenantDomain, error) {
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudTenantDomain{}
	for rows.Next() {
		d, err := scanCloudDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListCloudTenantDomains lists a tenant's host names: generated first,
// then custom, by name.
func ListCloudTenantDomains(ctx context.Context, tx pgx.Tx, cloudTenantID uuid.UUID) ([]CloudTenantDomain, error) {
	return queryCloudDomains(ctx, tx, cloudDomainSelect+
		" WHERE d.cloud_tenant_id = $1 ORDER BY d.kind DESC, d.hostname", cloudTenantID)
}

// ListAllCloudTenantDomains lists every host name of the RMM tenant.
func ListAllCloudTenantDomains(ctx context.Context, tx pgx.Tx) ([]CloudTenantDomain, error) {
	return queryCloudDomains(ctx, tx, cloudDomainSelect+" ORDER BY d.hostname")
}

func GetCloudTenantDomain(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudTenantDomain, error) {
	return scanCloudDomain(tx.QueryRow(ctx, cloudDomainSelect+" WHERE d.id = $1", id))
}

// ListPendingCloudDomains lists custom host names whose DNS has not been
// verified yet and was last checked before cutoff (or never).
func ListPendingCloudDomains(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int) ([]CloudTenantDomain, error) {
	return queryCloudDomains(ctx, tx, cloudDomainSelect+`
		WHERE d.status = 'pending_dns' AND (d.last_checked_at IS NULL OR d.last_checked_at < $1)
		ORDER BY d.last_checked_at NULLS FIRST LIMIT $2`, cutoff, limit)
}

type NewCloudTenantDomain struct {
	CloudTenantID uuid.UUID
	PortKey       string
	Hostname      string
	Kind          string
	Validation    string
	Status        string
	ACMEDNSSealed []byte
	ACMEDNSTarget *string
}

// ErrHostnameTaken is returned when a host name already routes to a
// tenant (of any MSP).
var ErrHostnameTaken = errors.New("host name is already in use")

func CreateCloudTenantDomain(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, d NewCloudTenantDomain) (uuid.UUID, error) {
	var id uuid.UUID
	// A savepoint, so a duplicate leaves the caller's transaction usable.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return id, err
	}
	err = sp.QueryRow(ctx, `
		INSERT INTO cloud_tenant_domains (tenant_id, cloud_tenant_id, port_key, hostname, kind,
		                                  validation, status, acmedns_sealed, acmedns_target,
		                                  verified_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, CASE WHEN $7 = 'verified' THEN now() END)
		RETURNING id`,
		tenantID, d.CloudTenantID, d.PortKey, d.Hostname, d.Kind, d.Validation, d.Status,
		d.ACMEDNSSealed, d.ACMEDNSTarget).Scan(&id)
	if err != nil {
		_ = sp.Rollback(ctx)
		if isUniqueViolation(err) {
			return id, ErrHostnameTaken
		}
		return id, err
	}
	return id, sp.Commit(ctx)
}

func DeleteCloudTenantDomain(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_tenant_domains WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// RecordCloudDomainCheck stores the outcome of a DNS check.
func RecordCloudDomainCheck(ctx context.Context, tx pgx.Tx, id uuid.UUID, verified bool, checkErr *string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenant_domains SET last_checked_at = now(), last_error = $3,
		       status = CASE WHEN $2 THEN 'verified' ELSE status END,
		       verified_at = CASE WHEN $2 AND verified_at IS NULL THEN now() ELSE verified_at END
		WHERE id = $1`, id, verified, checkErr)
	return err
}

// MarkCloudDomainsActive stamps active_at on host names the proxy now
// serves.
func MarkCloudDomainsActive(ctx context.Context, tx pgx.Tx, hostnames []string) error {
	if len(hostnames) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenant_domains SET active_at = now()
		WHERE active_at IS NULL AND hostname = ANY($1)`, hostnames)
	return err
}

// ReplaceGeneratedCloudDomains makes a tenant's generated host names
// exactly want (port key → host name). It reports whether anything
// changed; a name taken by another tenant is skipped and returned.
func ReplaceGeneratedCloudDomains(ctx context.Context, tx pgx.Tx, tenantID, cloudTenantID uuid.UUID,
	want map[string]string) (changed bool, taken []string, err error) {
	have, err := queryCloudDomains(ctx, tx, cloudDomainSelect+
		" WHERE d.cloud_tenant_id = $1 AND d.kind = 'generated'", cloudTenantID)
	if err != nil {
		return false, nil, err
	}
	keep := map[string]bool{}
	for _, d := range have {
		if want[d.PortKey] == d.Hostname {
			keep[d.PortKey] = true
			continue
		}
		if err := DeleteCloudTenantDomain(ctx, tx, d.ID); err != nil {
			return false, nil, err
		}
		changed = true
	}
	for key, host := range want {
		if keep[key] {
			continue
		}
		_, err := CreateCloudTenantDomain(ctx, tx, tenantID, NewCloudTenantDomain{
			CloudTenantID: cloudTenantID, PortKey: key, Hostname: host,
			Kind: "generated", Validation: "http01", Status: "verified",
		})
		if errors.Is(err, ErrHostnameTaken) {
			taken = append(taken, host)
			continue
		}
		if err != nil {
			return false, nil, err
		}
		changed = true
	}
	return changed, taken, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CloudClusterDomain is a host name served by a cluster's proxy, with the
// tenant and server it routes to.
type CloudClusterDomain struct {
	CloudTenantDomain
	TenantName string
	ServerID   uuid.UUID
	ServerName string
}

// ListCloudClusterDomains lists the host names of every tenant on the
// cluster's servers, by tenant then host name.
func ListCloudClusterDomains(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID) ([]CloudClusterDomain, error) {
	rows, err := tx.Query(ctx, `
		SELECT d.id, d.cloud_tenant_id, d.port_key, d.hostname, d.kind, d.validation, d.status,
		       d.acmedns_sealed, d.acmedns_target, d.last_checked_at, d.last_error, d.verified_at,
		       d.active_at, d.created_at, t.name, s.id, s.name
		FROM cloud_tenant_domains d
		JOIN cloud_tenants t ON t.id = d.cloud_tenant_id
		JOIN cloud_servers s ON s.id = t.server_id
		WHERE s.cluster_id = $1
		ORDER BY t.name, d.kind DESC, d.hostname`, clusterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudClusterDomain{}
	for rows.Next() {
		var d CloudClusterDomain
		if err := rows.Scan(&d.ID, &d.CloudTenantID, &d.PortKey, &d.Hostname, &d.Kind, &d.Validation, &d.Status,
			&d.ACMEDNSSealed, &d.ACMEDNSTarget, &d.LastCheckedAt, &d.LastError, &d.VerifiedAt,
			&d.ActiveAt, &d.CreatedAt, &d.TenantName, &d.ServerID, &d.ServerName); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListCloudClusterTasks lists the given actions' tasks on the cluster's
// servers (proxy syncs, tenant reconfigures), newest first.
func ListCloudClusterTasks(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID, actions []string, limit int) ([]CloudTask, error) {
	rows, err := tx.Query(ctx, cloudTaskSelect+`
		WHERE ct.server_id IN (SELECT id FROM cloud_servers WHERE cluster_id = $1)
		  AND ct.action = ANY($2)
		ORDER BY ct.created_at DESC LIMIT $3`, clusterID, actions, limit)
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

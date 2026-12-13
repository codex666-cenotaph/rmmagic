package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// --- clusters ---

// CloudCluster is a group of cloud servers behind one public IP, served
// by Caddy reverse proxies on its proxy servers (Proxies; the first is
// the primary). With a ProxyVIP, keepalived moves that address to the
// healthiest proxy, so the firewall's port forward survives a failover.
type CloudCluster struct {
	ID                    uuid.UUID
	Name                  string
	PublicIP              string
	BaseDomain            string
	ProxyVIP              string
	VRRPID                *int
	CertStorage           CertStorage
	CertStorageSealed     []byte
	DefaultBackupPolicyID *uuid.UUID
	ACMEEmail             string
	ACMECA                string
	Notes                 string
	// VRRP adverts' secret, sealed (nil until the cluster has a VIP).
	VRRPSecretSealed []byte
	// HostFirewall: the cluster's servers run the RMMagic nftables table;
	// FirewallAllow are extra sources (IPs/CIDRs) let to tenant ports.
	HostFirewall  bool
	FirewallAllow []string
	// NetworkPlan: the segmentation wizard's plan (JSON, {} = none).
	NetworkPlan json.RawMessage
	// Floating IP monitor: since when no proxy holds the VIP, and the
	// automatic keepalived restarts of this outage.
	VIPLostSince    *time.Time
	VIPRemediatedAt *time.Time
	VIPRemediations int
	ServerCount     int
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// Proxies in order (primary first), loaded with the cluster.
	Proxies []CloudClusterProxy
}

// CertStorage is where a cluster's proxies share certificates and ACME
// challenges (S3-compatible); its keys are in CertStorageSealed.
type CertStorage struct {
	Endpoint string `json:"endpoint,omitempty"` // http(s)://host[:port]
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
	Region   string `json:"region,omitempty"`
}

// Configured reports whether shared storage is set up.
func (s CertStorage) Configured() bool { return s.Endpoint != "" && s.Bucket != "" }

// ProxyServerID is the primary proxy (nil: none).
func (c CloudCluster) ProxyServerID() *uuid.UUID {
	if len(c.Proxies) == 0 {
		return nil
	}
	id := c.Proxies[0].ServerID
	return &id
}

// IsProxy reports whether the server is one of the cluster's proxies.
func (c CloudCluster) IsProxy(serverID uuid.UUID) bool {
	for _, p := range c.Proxies {
		if p.ServerID == serverID {
			return true
		}
	}
	return false
}

// CloudClusterProxy is one proxy server of a cluster and its state.
type CloudClusterProxy struct {
	ClusterID    uuid.UUID
	ServerID     uuid.UUID
	ServerName   string
	Position     int
	AppliedHash  *string
	AppliedAt    *time.Time
	SyncHash     *string
	SyncAt       *time.Time
	ProxyError   *string
	CaddyVersion *string
	VRRPState    *string
	VRRPStateAt  *time.Time
	// Whether the VIP was on one of the proxy's interfaces at its last
	// check (nil: never checked, or no VIP).
	VIPHeld      *bool
	VIPCheckedAt *time.Time
}

const cloudClusterSelect = `
	SELECT cl.id, cl.name, cl.public_ip, cl.base_domain, cl.proxy_vip, cl.vrrp_id, cl.cert_storage,
	       cl.cert_storage_sealed, cl.default_backup_policy_id, cl.acme_email, cl.acme_ca, cl.notes,
	       cl.vrrp_secret_sealed, cl.host_firewall, cl.firewall_allow, cl.network_plan,
	       cl.vip_lost_since, cl.vip_remediated_at, cl.vip_remediations,
	       (SELECT count(*) FROM cloud_servers s WHERE s.cluster_id = cl.id),
	       cl.created_at, cl.updated_at
	FROM cloud_clusters cl`

func scanCloudCluster(row pgx.Row) (CloudCluster, error) {
	var c CloudCluster
	var vrrp *int16
	var storage []byte
	err := row.Scan(&c.ID, &c.Name, &c.PublicIP, &c.BaseDomain, &c.ProxyVIP, &vrrp, &storage,
		&c.CertStorageSealed, &c.DefaultBackupPolicyID, &c.ACMEEmail, &c.ACMECA, &c.Notes,
		&c.VRRPSecretSealed, &c.HostFirewall, &c.FirewallAllow, &c.NetworkPlan,
		&c.VIPLostSince, &c.VIPRemediatedAt, &c.VIPRemediations,
		&c.ServerCount, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if vrrp != nil {
		v := int(*vrrp)
		c.VRRPID = &v
	}
	_ = json.Unmarshal(storage, &c.CertStorage)
	return c, nil
}

const cloudProxySelect = `
	SELECT p.cluster_id, p.server_id, s.name, p.position, p.applied_hash, p.applied_at, p.sync_hash,
	       p.sync_at, p.proxy_error, p.caddy_version, p.vrrp_state, p.vrrp_state_at,
	       p.vip_held, p.vip_checked_at
	FROM cloud_cluster_proxies p JOIN cloud_servers s ON s.id = p.server_id`

func queryCloudProxies(ctx context.Context, tx pgx.Tx, q string, args ...any) ([]CloudClusterProxy, error) {
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudClusterProxy{}
	for rows.Next() {
		var p CloudClusterProxy
		if err := rows.Scan(&p.ClusterID, &p.ServerID, &p.ServerName, &p.Position, &p.AppliedHash,
			&p.AppliedAt, &p.SyncHash, &p.SyncAt, &p.ProxyError, &p.CaddyVersion,
			&p.VRRPState, &p.VRRPStateAt, &p.VIPHeld, &p.VIPCheckedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListCloudClusterProxies lists every cluster's proxies, by cluster and
// position.
func ListCloudClusterProxies(ctx context.Context, tx pgx.Tx) ([]CloudClusterProxy, error) {
	return queryCloudProxies(ctx, tx, cloudProxySelect+" ORDER BY p.cluster_id, p.position")
}

func ListCloudClusters(ctx context.Context, tx pgx.Tx) ([]CloudCluster, error) {
	rows, err := tx.Query(ctx, cloudClusterSelect+" ORDER BY cl.name")
	if err != nil {
		return nil, err
	}
	out := []CloudCluster{}
	for rows.Next() {
		c, err := scanCloudCluster(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	proxies, err := ListCloudClusterProxies(ctx, tx)
	if err != nil {
		return nil, err
	}
	byCluster := map[uuid.UUID][]CloudClusterProxy{}
	for _, p := range proxies {
		byCluster[p.ClusterID] = append(byCluster[p.ClusterID], p)
	}
	for i := range out {
		out[i].Proxies = byCluster[out[i].ID]
	}
	return out, nil
}

func GetCloudCluster(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudCluster, error) {
	c, err := scanCloudCluster(tx.QueryRow(ctx, cloudClusterSelect+" WHERE cl.id = $1", id))
	if err != nil {
		return c, err
	}
	c.Proxies, err = queryCloudProxies(ctx, tx, cloudProxySelect+" WHERE p.cluster_id = $1 ORDER BY p.position", id)
	return c, err
}

// GetCloudProxyOf returns the proxy role a server has (ErrNotFound: none).
func GetCloudProxyOf(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) (CloudClusterProxy, error) {
	list, err := queryCloudProxies(ctx, tx, cloudProxySelect+" WHERE p.server_id = $1", serverID)
	if err != nil {
		return CloudClusterProxy{}, err
	}
	if len(list) == 0 {
		return CloudClusterProxy{}, ErrNotFound
	}
	return list[0], nil
}

type CloudClusterInput struct {
	Name                  string
	PublicIP              string
	BaseDomain            string
	ProxyVIP              string
	VRRPID                *int
	CertStorage           CertStorage
	CertStorageSealed     []byte
	DefaultBackupPolicyID *uuid.UUID
	ACMEEmail             string
	ACMECA                string
	Notes                 string
	HostFirewall          bool
	FirewallAllow         []string
}

func CreateCloudCluster(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in CloudClusterInput) (uuid.UUID, error) {
	storage, _ := json.Marshal(in.CertStorage)
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_clusters (tenant_id, name, public_ip, base_domain, proxy_vip, vrrp_id, cert_storage,
		                            cert_storage_sealed, default_backup_policy_id, acme_email, acme_ca, notes,
		                            host_firewall, firewall_allow)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING id`,
		tenantID, in.Name, in.PublicIP, in.BaseDomain, in.ProxyVIP, in.VRRPID, storage, in.CertStorageSealed,
		in.DefaultBackupPolicyID, in.ACMEEmail, in.ACMECA, in.Notes, in.HostFirewall, nonNilStrings(in.FirewallAllow)).Scan(&id)
	return id, err
}

func UpdateCloudCluster(ctx context.Context, tx pgx.Tx, id uuid.UUID, in CloudClusterInput) error {
	storage, _ := json.Marshal(in.CertStorage)
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_clusters SET name=$2, public_ip=$3, base_domain=$4, proxy_vip=$5, vrrp_id=$6,
		       cert_storage=$7, cert_storage_sealed=$8, default_backup_policy_id=$9, acme_email=$10,
		       acme_ca=$11, notes=$12, host_firewall=$13, firewall_allow=$14, updated_at=now()
		WHERE id=$1`, id, in.Name, in.PublicIP, in.BaseDomain, in.ProxyVIP, in.VRRPID, storage,
		in.CertStorageSealed, in.DefaultBackupPolicyID, in.ACMEEmail, in.ACMECA, in.Notes,
		in.HostFirewall, nonNilStrings(in.FirewallAllow))
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// FreeVRRPID returns the lowest VRRP router id no other cluster of the
// tenant uses (0: all 255 taken).
func FreeVRRPID(ctx context.Context, tx pgx.Tx, except uuid.UUID) (int, error) {
	var id int
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(min(n), 0) FROM generate_series(1, 255) n
		WHERE n NOT IN (SELECT vrrp_id FROM cloud_clusters WHERE vrrp_id IS NOT NULL AND id <> $1)`,
		except).Scan(&id)
	return id, err
}

// SetCloudClusterProxies makes servers (in order) the cluster's proxies,
// keeping the state of those that stay. Servers that lose the role are
// returned; servers that get it are no longer retiring.
func SetCloudClusterProxies(ctx context.Context, tx pgx.Tx, tenantID, clusterID uuid.UUID,
	servers []uuid.UUID) (removed []uuid.UUID, err error) {
	rows, err := tx.Query(ctx, `
		DELETE FROM cloud_cluster_proxies WHERE cluster_id = $1 AND NOT (server_id = ANY($2))
		RETURNING server_id`, clusterID, servers)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		removed = append(removed, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, sid := range servers {
		if _, err := tx.Exec(ctx, `
			INSERT INTO cloud_cluster_proxies (tenant_id, cluster_id, server_id, position)
			VALUES ($1,$2,$3,$4)
			ON CONFLICT (cluster_id, server_id) DO UPDATE SET position = EXCLUDED.position`,
			tenantID, clusterID, sid, i); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM cloud_proxy_retirements WHERE server_id = $1`, sid); err != nil {
			return nil, err
		}
	}
	return removed, nil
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

// MarkCloudProxySyncSent records that a config with hash was sent to one
// of the cluster's proxies.
func MarkCloudProxySyncSent(ctx context.Context, tx pgx.Tx, clusterID, serverID uuid.UUID, hash string) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_cluster_proxies SET sync_hash=$3, sync_at=now()
		WHERE cluster_id=$1 AND server_id=$2`, clusterID, serverID, hash)
	return err
}

// MarkCloudProxySynced records a proxy_sync result on one proxy: on
// success it runs the config with hash; on failure the error.
func MarkCloudProxySynced(ctx context.Context, tx pgx.Tx, clusterID, serverID uuid.UUID, ok bool, hash string,
	caddyVersion, vrrpState, proxyError *string) error {
	if ok {
		_, err := tx.Exec(ctx, `
			UPDATE cloud_cluster_proxies SET applied_hash=$3, applied_at=now(), proxy_error=NULL,
			       caddy_version=COALESCE($4, caddy_version),
			       vrrp_state=$5, vrrp_state_at=now()
			WHERE cluster_id=$1 AND server_id=$2`, clusterID, serverID, hash, caddyVersion, vrrpState)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE cloud_cluster_proxies SET proxy_error=$3
		WHERE cluster_id=$1 AND server_id=$2`, clusterID, serverID, proxyError)
	return err
}

// SetCloudProxyVRRPState records keepalived's state on a proxy server, as
// a health sweep found it (nil: no keepalived there).
// SetCloudProxyVIPHeld records whether a proxy holds the cluster's VIP.
func SetCloudProxyVIPHeld(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, held bool) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_cluster_proxies SET vip_held=$2, vip_checked_at=now()
		WHERE server_id=$1`, serverID, held)
	return err
}

// SetCloudClusterVIPLost records since when no proxy holds the VIP
// (nil: one does again, which also ends the outage's remediation count).
func SetCloudClusterVIPLost(ctx context.Context, tx pgx.Tx, id uuid.UUID, since *time.Time) error {
	q := `UPDATE cloud_clusters SET vip_lost_since=$2 WHERE id=$1`
	if since == nil {
		q = `UPDATE cloud_clusters SET vip_lost_since=NULL, vip_remediations=0 WHERE id=$1`
		_, err := tx.Exec(ctx, q, id)
		return err
	}
	_, err := tx.Exec(ctx, q, id, since)
	return err
}

// MarkCloudClusterVIPRemediated records an automatic keepalived restart.
func MarkCloudClusterVIPRemediated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_clusters SET vip_remediated_at=now(),
		vip_remediations=vip_remediations+1 WHERE id=$1`, id)
	return err
}

func SetCloudProxyVRRPState(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, state *string) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_cluster_proxies SET vrrp_state=$2, vrrp_state_at=now()
		WHERE server_id=$1`, serverID, state)
	return err
}

// ResetCloudClusterSync forgets the configs last sent to the cluster's
// proxies, so the next reconcile pushes them again.
func ResetCloudClusterSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_cluster_proxies SET sync_hash=NULL, sync_at=NULL, applied_hash=NULL
		WHERE cluster_id=$1`, id)
	return err
}

// --- retiring proxies ---

// RetireCloudProxy queues the removal of a former proxy's Caddy and
// keepalived.
func RetireCloudProxy(ctx context.Context, tx pgx.Tx, tenantID, serverID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_proxy_retirements (server_id, tenant_id) VALUES ($1,$2)
		ON CONFLICT (server_id) DO UPDATE SET sent_at = NULL, last_error = NULL`, serverID, tenantID)
	return err
}

// CloudProxyRetirement is a former proxy server still to be cleaned up.
type CloudProxyRetirement struct {
	ServerID  uuid.UUID
	SentAt    *time.Time
	LastError *string
}

func ListCloudProxyRetirements(ctx context.Context, tx pgx.Tx) ([]CloudProxyRetirement, error) {
	rows, err := tx.Query(ctx, `SELECT server_id, sent_at, last_error FROM cloud_proxy_retirements ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudProxyRetirement
	for rows.Next() {
		var r CloudProxyRetirement
		if err := rows.Scan(&r.ServerID, &r.SentAt, &r.LastError); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func MarkCloudProxyRetirementSent(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_proxy_retirements SET sent_at=now() WHERE server_id=$1`, serverID)
	return err
}

// FinishCloudProxyRetirement records a proxy_remove result: done on
// success, the error otherwise (retried later).
func FinishCloudProxyRetirement(ctx context.Context, tx pgx.Tx, serverID uuid.UUID, ok bool, msg *string) error {
	if ok {
		_, err := tx.Exec(ctx, `DELETE FROM cloud_proxy_retirements WHERE server_id=$1`, serverID)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE cloud_proxy_retirements SET last_error=$2 WHERE server_id=$1`, serverID, msg)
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

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// SetCloudClusterVRRPSecret stores a cluster's sealed VRRP secret.
func SetCloudClusterVRRPSecret(ctx context.Context, tx pgx.Tx, id uuid.UUID, sealed []byte) error {
	_, err := tx.Exec(ctx, `UPDATE cloud_clusters SET vrrp_secret_sealed = $2 WHERE id = $1`, id, sealed)
	return err
}

// SetCloudClusterNetworkPlan stores the segmentation wizard's plan.
func SetCloudClusterNetworkPlan(ctx context.Context, tx pgx.Tx, id uuid.UUID, plan []byte) error {
	tag, err := tx.Exec(ctx, `UPDATE cloud_clusters SET network_plan = $2, updated_at = now() WHERE id = $1`, id, plan)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

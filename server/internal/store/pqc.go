package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PQCDevice is one active device as the post-quantum status page needs it.
type PQCDevice struct {
	ID                                uuid.UUID
	Hostname, CustomerName, SiteName  string
	AgentVersion                      string
	LastSeenAt                        *time.Time
	KeyScheme                         string // "" when the device has no active key
	TLSProtocol, TLSCipher, TLSGroup  *string
	TLSSeenAt                         *time.Time
	TLSClientProtocol, TLSClientGroup *string
}

// ListPQCDevices returns the tenant's active devices with their identity
// scheme and last observed TLS (RLS scopes it to the tenant).
func ListPQCDevices(ctx context.Context, tx pgx.Tx) ([]PQCDevice, error) {
	rows, err := tx.Query(ctx, `
		SELECT d.id, d.hostname, c.name, s.name, d.agent_version, d.last_seen_at,
		       COALESCE((SELECT dc.key_scheme FROM device_credentials dc
		                 WHERE dc.device_id = d.id AND dc.revoked_at IS NULL
		                 ORDER BY dc.issued_at DESC LIMIT 1), ''),
		       d.tls_protocol, d.tls_cipher, d.tls_group, d.tls_seen_at,
		       d.tls_client_protocol, d.tls_client_group
		FROM devices d
		JOIN sites s ON s.id = d.site_id
		JOIN customers c ON c.id = s.customer_id
		WHERE d.status = 'active'
		ORDER BY d.hostname, d.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PQCDevice
	for rows.Next() {
		var d PQCDevice
		if err := rows.Scan(&d.ID, &d.Hostname, &d.CustomerName, &d.SiteName, &d.AgentVersion, &d.LastSeenAt,
			&d.KeyScheme, &d.TLSProtocol, &d.TLSCipher, &d.TLSGroup, &d.TLSSeenAt,
			&d.TLSClientProtocol, &d.TLSClientGroup); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// PasswordHashKinds counts the tenant's users by the algorithm prefix of
// their stored password hash ("argon2id", "other").
func PasswordHashKinds(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `
		SELECT CASE WHEN password_hash LIKE '$argon2id$%' THEN 'argon2id' ELSE 'other' END, count(*)
		FROM users GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// ChannelCounts counts the tenant's notification channels by type
// ("email", "webhook").
func ChannelCounts(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `SELECT type, count(*) FROM notification_channels GROUP BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// BMCTargetCount counts the tenant's BMC targets and how many have a
// pinned certificate.
func BMCTargetCount(ctx context.Context, tx pgx.Tx) (total, pinned int, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE tls_fingerprint <> '') FROM bmc_targets`).Scan(&total, &pinned)
	return total, pinned, err
}

// DBConnTLS reports the TLS of the server's own database connection as
// Postgres sees it (pg_stat_ssl for this backend): ok=false when the
// connection is not encrypted.
func DBConnTLS(ctx context.Context, tx pgx.Tx) (ok bool, version, cipher string, err error) {
	var v, c *string
	err = tx.QueryRow(ctx, `SELECT ssl, version, cipher FROM pg_stat_ssl WHERE pid = pg_backend_pid()`).Scan(&ok, &v, &c)
	if v != nil {
		version = *v
	}
	if c != nil {
		cipher = *c
	}
	return ok, version, cipher, err
}

// BackupDestinationCounts counts CloudManager backup destinations by kind
// ("local", "sftp", "s3").
func BackupDestinationCounts(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `SELECT kind, count(*) FROM cloud_backup_destinations GROUP BY kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

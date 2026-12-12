package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CloudCustomerSettings is what a customer's CloudManager tenants share.
type CloudCustomerSettings struct {
	CustomerID   uuid.UUID
	CustomerName string
	Domain       string
	AdminEmail   string
	UpdatedAt    *time.Time
}

// GetCloudCustomerSettings returns a customer's settings; a customer
// without any has empty ones (ErrNotFound only for an unknown customer).
func GetCloudCustomerSettings(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) (CloudCustomerSettings, error) {
	var s CloudCustomerSettings
	err := tx.QueryRow(ctx, `
		SELECT c.id, c.name, coalesce(s.domain, ''), coalesce(s.admin_email, ''), s.updated_at
		FROM customers c LEFT JOIN cloud_customer_settings s ON s.customer_id = c.id
		WHERE c.id = $1`, customerID).Scan(&s.CustomerID, &s.CustomerName, &s.Domain, &s.AdminEmail, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// ListCloudCustomerSettings lists the customers that have settings.
func ListCloudCustomerSettings(ctx context.Context, tx pgx.Tx) ([]CloudCustomerSettings, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.id, c.name, s.domain, s.admin_email, s.updated_at
		FROM cloud_customer_settings s JOIN customers c ON c.id = s.customer_id
		ORDER BY c.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudCustomerSettings{}
	for rows.Next() {
		var s CloudCustomerSettings
		if err := rows.Scan(&s.CustomerID, &s.CustomerName, &s.Domain, &s.AdminEmail, &s.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetCloudCustomerSettings stores a customer's settings.
func SetCloudCustomerSettings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, s CloudCustomerSettings) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_customer_settings (customer_id, tenant_id, domain, admin_email)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (customer_id) DO UPDATE SET domain = $3, admin_email = $4, updated_at = now()`,
		s.CustomerID, tenantID, s.Domain, s.AdminEmail)
	return err
}

// CloudTenantLink binds a use (Key) of a tenant to the tenant that
// provides it.
type CloudTenantLink struct {
	CloudTenantID uuid.UUID
	Key           string
	TargetID      uuid.UUID
	TargetName    string // display name
}

// ListCloudTenantLinks lists links: of one consumer tenant, or all.
func ListCloudTenantLinks(ctx context.Context, tx pgx.Tx, consumer *uuid.UUID) ([]CloudTenantLink, error) {
	rows, err := tx.Query(ctx, `
		SELECT l.cloud_tenant_id, l.key, l.target_id, t.display_name
		FROM cloud_tenant_links l JOIN cloud_tenants t ON t.id = l.target_id
		WHERE $1::uuid IS NULL OR l.cloud_tenant_id = $1
		ORDER BY l.cloud_tenant_id, l.key`, consumer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudTenantLink{}
	for rows.Next() {
		var l CloudTenantLink
		if err := rows.Scan(&l.CloudTenantID, &l.Key, &l.TargetID, &l.TargetName); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetCloudTenantLink links (target non-nil) or unlinks a use.
func SetCloudTenantLink(ctx context.Context, tx pgx.Tx, tenantID, consumer uuid.UUID, key string, target *uuid.UUID) error {
	if target == nil {
		_, err := tx.Exec(ctx, `DELETE FROM cloud_tenant_links WHERE cloud_tenant_id = $1 AND key = $2`, consumer, key)
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO cloud_tenant_links (cloud_tenant_id, tenant_id, key, target_id) VALUES ($1, $2, $3, $4)
		ON CONFLICT (cloud_tenant_id, key) DO UPDATE SET target_id = $4, created_at = now()`,
		consumer, tenantID, key, *target)
	return err
}

// DeleteCloudTenantLinksAcrossCustomers removes the links to and from a
// tenant whose two ends no longer belong to the same customer.
func DeleteCloudTenantLinksAcrossCustomers(ctx context.Context, tx pgx.Tx, id uuid.UUID) (int64, error) {
	tag, err := tx.Exec(ctx, `
		DELETE FROM cloud_tenant_links l
		USING cloud_tenants a, cloud_tenants b
		WHERE a.id = l.cloud_tenant_id AND b.id = l.target_id
		  AND (l.cloud_tenant_id = $1 OR l.target_id = $1)
		  AND (a.customer_id IS NULL OR b.customer_id IS NULL OR a.customer_id <> b.customer_id)`, id)
	return tag.RowsAffected(), err
}

// ResetCloudFirewallApplied makes the next reconcile push the server's
// host firewall again (e.g. a linked stack on it got new networks).
func ResetCloudFirewallApplied(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_servers SET firewall_applied_hash = NULL, firewall_sync_hash = NULL
		WHERE id = $1 AND firewall_applied_hash IS NOT NULL`, serverID)
	return err
}

// ListCloudTenantLinksTo lists the links to a provider tenant.
func ListCloudTenantLinksTo(ctx context.Context, tx pgx.Tx, provider uuid.UUID) ([]CloudTenantLink, error) {
	rows, err := tx.Query(ctx, `
		SELECT l.cloud_tenant_id, l.key, l.target_id, t.display_name
		FROM cloud_tenant_links l JOIN cloud_tenants t ON t.id = l.target_id
		WHERE l.target_id = $1 ORDER BY l.cloud_tenant_id, l.key`, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudTenantLink{}
	for rows.Next() {
		var l CloudTenantLink
		if err := rows.Scan(&l.CloudTenantID, &l.Key, &l.TargetID, &l.TargetName); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

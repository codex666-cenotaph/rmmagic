package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PlatformSettings is the installation-wide configuration (one row, no
// tenant scope): the public domain served over HTTPS and the operator
// tenant allowed to change it.
type PlatformSettings struct {
	OperatorTenantID *uuid.UUID
	PublicDomain     string
	ForceHTTPS       bool
	HSTS             bool
}

func GetPlatformSettings(ctx context.Context, tx pgx.Tx) (PlatformSettings, error) {
	var ps PlatformSettings
	err := tx.QueryRow(ctx, `
		SELECT operator_tenant_id, public_domain, force_https, hsts
		FROM platform_settings WHERE id`).
		Scan(&ps.OperatorTenantID, &ps.PublicDomain, &ps.ForceHTTPS, &ps.HSTS)
	if errors.Is(err, pgx.ErrNoRows) {
		return PlatformSettings{}, nil
	}
	return ps, err
}

func SavePlatformTLS(ctx context.Context, tx pgx.Tx, domain string, forceHTTPS, hsts bool, by uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE platform_settings
		SET public_domain = $1, force_https = $2, hsts = $3, updated_at = now(), updated_by = $4
		WHERE id`, domain, forceHTTPS, hsts, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimPlatformOperator makes tenantID the operator tenant if none is set
// yet. Privileged connection only (bootstrap).
func ClaimPlatformOperator(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO platform_settings (id, operator_tenant_id) VALUES (true, $1)
		ON CONFLICT (id) DO UPDATE SET operator_tenant_id = EXCLUDED.operator_tenant_id
		WHERE platform_settings.operator_tenant_id IS NULL`, tenantID)
	return err
}

// SetPlatformDomain sets the public domain from the command line
// (deploy.sh). Privileged connection only.
func SetPlatformDomain(ctx context.Context, tx pgx.Tx, domain string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO platform_settings (id, public_domain) VALUES (true, $1)
		ON CONFLICT (id) DO UPDATE SET public_domain = EXCLUDED.public_domain,
			force_https = false, hsts = false, updated_at = now()`, domain)
	return err
}

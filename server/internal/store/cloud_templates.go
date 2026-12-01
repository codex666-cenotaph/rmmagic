package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- environment templates ---

// CloudTemplate is a library entry. Variables and Ports are the JSON
// arrays the cloud package defines (cloud.TemplateVar / TemplatePort).
type CloudTemplate struct {
	ID          uuid.UUID
	Slug        string
	Name        string
	Description string
	BuiltinKey  *string
	Compose     string
	PostInstall string
	Variables   json.RawMessage
	Ports       json.RawMessage
	DataDirs    []string
	Version     int
	TenantCount int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const cloudTemplateSelect = `
	SELECT ct.id, ct.slug, ct.name, ct.description, ct.builtin_key, ct.compose, ct.post_install,
	       ct.variables, ct.ports, ct.data_dirs, ct.version,
	       (SELECT count(*) FROM cloud_tenants t WHERE t.template_id = ct.id),
	       ct.created_at, ct.updated_at
	FROM cloud_templates ct`

func scanCloudTemplate(row pgx.Row) (CloudTemplate, error) {
	var t CloudTemplate
	err := row.Scan(&t.ID, &t.Slug, &t.Name, &t.Description, &t.BuiltinKey, &t.Compose, &t.PostInstall,
		&t.Variables, &t.Ports, &t.DataDirs, &t.Version, &t.TenantCount, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func ListCloudTemplates(ctx context.Context, tx pgx.Tx) ([]CloudTemplate, error) {
	rows, err := tx.Query(ctx, cloudTemplateSelect+" ORDER BY ct.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudTemplate{}
	for rows.Next() {
		t, err := scanCloudTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func GetCloudTemplate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (CloudTemplate, error) {
	return scanCloudTemplate(tx.QueryRow(ctx, cloudTemplateSelect+" WHERE ct.id = $1", id))
}

// GetCloudTemplateByBuiltin returns the template seeded from a built-in.
func GetCloudTemplateByBuiltin(ctx context.Context, tx pgx.Tx, key string) (CloudTemplate, error) {
	return scanCloudTemplate(tx.QueryRow(ctx,
		cloudTemplateSelect+" WHERE ct.builtin_key = $1 ORDER BY ct.created_at LIMIT 1", key))
}

// CloudTemplateInput is a template's editable content.
type CloudTemplateInput struct {
	Slug        string
	Name        string
	Description string
	BuiltinKey  *string
	Compose     string
	PostInstall string
	Variables   json.RawMessage
	Ports       json.RawMessage
	DataDirs    []string
}

func CreateCloudTemplate(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in CloudTemplateInput) (uuid.UUID, error) {
	if in.DataDirs == nil {
		in.DataDirs = []string{}
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_templates (tenant_id, slug, name, description, builtin_key, compose, post_install,
		                             variables, ports, data_dirs)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		tenantID, in.Slug, in.Name, in.Description, in.BuiltinKey, in.Compose, in.PostInstall,
		in.Variables, in.Ports, in.DataDirs).Scan(&id)
	return id, err
}

// UpdateCloudTemplate replaces a template's content and bumps its version.
// The built-in origin is kept (it enables "reset to built-in").
func UpdateCloudTemplate(ctx context.Context, tx pgx.Tx, id uuid.UUID, in CloudTemplateInput) error {
	if in.DataDirs == nil {
		in.DataDirs = []string{}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET slug=$2, name=$3, description=$4, compose=$5, post_install=$6,
		       variables=$7, ports=$8, data_dirs=$9, version = version + 1, updated_at = now()
		WHERE id = $1`,
		id, in.Slug, in.Name, in.Description, in.Compose, in.PostInstall, in.Variables, in.Ports, in.DataDirs)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ErrTemplateInUse is returned when deleting a template tenants use.
var ErrTemplateInUse = errors.New("template is in use")

func DeleteCloudTemplate(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM cloud_tenants WHERE template_id = $1`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrTemplateInUse
	}
	tag, err := tx.Exec(ctx, `DELETE FROM cloud_templates WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ClaimCloudTemplateSeed records that a built-in was seeded for the
// tenant. It returns false when it already was (or a concurrent
// transaction just did), so each built-in is seeded once per tenant and
// a deleted built-in stays deleted.
func ClaimCloudTemplateSeed(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, key string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO cloud_template_seeds (tenant_id, builtin_key) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, tenantID, key)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// CloudTemplateSlugFree reports whether a slug is unused.
func CloudTemplateSlugFree(ctx context.Context, tx pgx.Tx, slug string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cloud_templates WHERE slug = $1)`, slug).Scan(&exists)
	return !exists, err
}

// AttachLegacyCloudTenants points tenants created before templates at
// the given (built-in) template.
func AttachLegacyCloudTenants(ctx context.Context, tx pgx.Tx, templateID uuid.UUID) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET template_id = $1,
		       template_version = (SELECT version FROM cloud_templates WHERE id = $1)
		WHERE template_id IS NULL`, templateID)
	return tag.RowsAffected(), err
}

// HasLegacyCloudTenants reports whether any tenant has no template yet.
func HasLegacyCloudTenants(ctx context.Context, tx pgx.Tx) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cloud_tenants WHERE template_id IS NULL)`).Scan(&ok)
	return ok, err
}

// LegacyCloudImages returns the images an MSP configured in Cloud
// Settings before templates existed (nil when never saved).
func LegacyCloudImages(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	var nc, oo, db string
	err := tx.QueryRow(ctx, `SELECT nextcloud_image, onlyoffice_image, db_image FROM cloud_settings`).Scan(&nc, &oo, &db)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"NC_IMAGE": nc, "OO_IMAGE": oo, "DB_IMAGE": db}, nil
}

// LegacyCloudPortBases returns the port bases from Cloud Settings (nil
// when never saved).
func LegacyCloudPortBases(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	var nc, oo, db int
	err := tx.QueryRow(ctx, `SELECT nextcloud_port_base, onlyoffice_port_base, db_port_base FROM cloud_settings`).Scan(&nc, &oo, &db)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]int{"NC_PORT": nc, "OO_PORT": oo, "DB_PORT": db}, nil
}

// --- tenant ports ---

// UsedCloudPorts returns every port allocated on a server.
func UsedCloudPorts(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) (map[int]bool, error) {
	rows, err := tx.Query(ctx, `SELECT port FROM cloud_tenant_ports WHERE server_id = $1`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// ErrNoFreePort is returned when a server has no free port above a base.
var ErrNoFreePort = errors.New("no free port")

// AllocateCloudPorts gives the tenant a port for every key it doesn't
// have yet: the lowest free port on the server at or above the key's
// base. Callers hold the server lock (LockCloudServer); the UNIQUE
// (server_id, port) constraint is the backstop. Returns the tenant's
// full key → port map.
func AllocateCloudPorts(ctx context.Context, tx pgx.Tx, tenantID, serverID, cloudTenantID uuid.UUID,
	have map[string]int, want []PortRequest) (map[string]int, error) {
	out := map[string]int{}
	for k, v := range have {
		out[k] = v
	}
	var used map[int]bool
	for _, w := range want {
		if _, ok := out[w.Key]; ok {
			continue
		}
		if used == nil {
			var err error
			if used, err = UsedCloudPorts(ctx, tx, serverID); err != nil {
				return nil, err
			}
		}
		port := w.Base
		for used[port] {
			port++
		}
		if port > 65535 {
			return nil, fmt.Errorf("%w for %s at or above %d", ErrNoFreePort, w.Key, w.Base)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO cloud_tenant_ports (cloud_tenant_id, tenant_id, server_id, key, port)
			VALUES ($1,$2,$3,$4,$5)`, cloudTenantID, tenantID, serverID, w.Key, port); err != nil {
			return nil, err
		}
		used[port] = true
		out[w.Key] = port
	}
	return out, nil
}

// PortRequest asks for a port of a key at or above a base.
type PortRequest struct {
	Key  string
	Base int
}

// --- tenant template fields ---

// SetCloudTenantDeployed records the template version a deploy used and
// (when given) the re-sealed secrets.
func SetCloudTenantDeployed(ctx context.Context, tx pgx.Tx, id uuid.UUID, version int, sealed []byte) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_tenants SET template_version = $2,
		       secrets_sealed = COALESCE($3, secrets_sealed), updated_at = now()
		WHERE id = $1`, id, version, sealed)
	return err
}

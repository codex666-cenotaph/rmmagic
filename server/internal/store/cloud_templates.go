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
	ID             uuid.UUID
	Slug           string
	Name           string
	Description    string
	BuiltinKey     *string
	Compose        string
	PreStart       string
	PostInstall    string
	PreBackup      string
	PostBackup     string
	BackupExcludes []string
	FreezeFirst    []string
	Variables      json.RawMessage
	Ports          json.RawMessage
	DataDirs       []string
	// PostFileRestore runs after single files were restored into the
	// stack; FileRoot is where the snapshot browser opens.
	PostFileRestore string
	FileRoot        string
	// Links: what the stack offers other tenants and what it can use.
	Provides    json.RawMessage
	Uses        json.RawMessage
	Version     int
	TenantCount int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const cloudTemplateSelect = `
	SELECT ct.id, ct.slug, ct.name, ct.description, ct.builtin_key, ct.compose,
	       ct.pre_start, ct.post_install, ct.pre_backup, ct.post_backup, ct.backup_excludes, ct.freeze_first,
	       ct.variables, ct.ports, ct.data_dirs, ct.post_file_restore, ct.file_root, ct.provides, ct.uses, ct.version,
	       (SELECT count(*) FROM cloud_tenants t WHERE t.template_id = ct.id),
	       ct.created_at, ct.updated_at
	FROM cloud_templates ct`

func scanCloudTemplate(row pgx.Row) (CloudTemplate, error) {
	var t CloudTemplate
	err := row.Scan(&t.ID, &t.Slug, &t.Name, &t.Description, &t.BuiltinKey, &t.Compose,
		&t.PreStart, &t.PostInstall, &t.PreBackup, &t.PostBackup, &t.BackupExcludes, &t.FreezeFirst,
		&t.Variables, &t.Ports, &t.DataDirs, &t.PostFileRestore, &t.FileRoot, &t.Provides, &t.Uses, &t.Version, &t.TenantCount, &t.CreatedAt, &t.UpdatedAt)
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
	Slug           string
	Name           string
	Description    string
	BuiltinKey     *string
	Compose        string
	PreStart       string
	PostInstall    string
	PreBackup      string
	PostBackup     string
	BackupExcludes []string
	FreezeFirst    []string
	Variables      json.RawMessage
	Ports          json.RawMessage
	DataDirs       []string
	// PostFileRestore runs after single files were restored into the
	// stack; FileRoot is where the snapshot browser opens.
	PostFileRestore string
	FileRoot        string
	Provides        json.RawMessage
	Uses            json.RawMessage
}

func (in *CloudTemplateInput) normalize() {
	if len(in.Provides) == 0 {
		in.Provides = json.RawMessage("[]")
	}
	if len(in.Uses) == 0 {
		in.Uses = json.RawMessage("[]")
	}
	if in.DataDirs == nil {
		in.DataDirs = []string{}
	}
	if in.BackupExcludes == nil {
		in.BackupExcludes = []string{}
	}
	if in.FreezeFirst == nil {
		in.FreezeFirst = []string{}
	}
}

func CreateCloudTemplate(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in CloudTemplateInput) (uuid.UUID, error) {
	in.normalize()
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO cloud_templates (tenant_id, slug, name, description, builtin_key, compose,
		                             pre_start, post_install, pre_backup, post_backup, backup_excludes, freeze_first,
		                             variables, ports, data_dirs, post_file_restore, file_root, provides, uses)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19) RETURNING id`,
		tenantID, in.Slug, in.Name, in.Description, in.BuiltinKey, in.Compose,
		in.PreStart, in.PostInstall, in.PreBackup, in.PostBackup, in.BackupExcludes, in.FreezeFirst,
		in.Variables, in.Ports, in.DataDirs, in.PostFileRestore, in.FileRoot, in.Provides, in.Uses).Scan(&id)
	return id, err
}

// UpdateCloudTemplate replaces a template's content and bumps its version.
// The built-in origin is kept (it enables "reset to built-in").
func UpdateCloudTemplate(ctx context.Context, tx pgx.Tx, id uuid.UUID, in CloudTemplateInput) error {
	in.normalize()
	tag, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET slug=$2, name=$3, description=$4, compose=$5,
		       pre_start=$6, post_install=$7, pre_backup=$8, post_backup=$9, backup_excludes=$10, freeze_first=$11,
		       variables=$12, ports=$13, data_dirs=$14, post_file_restore=$15, file_root=$16,
		       provides=$17, uses=$18,
		       version = version + 1, updated_at = now()
		WHERE id = $1`,
		id, in.Slug, in.Name, in.Description, in.Compose,
		in.PreStart, in.PostInstall, in.PreBackup, in.PostBackup, in.BackupExcludes, in.FreezeFirst,
		in.Variables, in.Ports, in.DataDirs, in.PostFileRestore, in.FileRoot, in.Provides, in.Uses)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// FillCloudTemplateFileRestore gives a built-in template seeded before
// file restores existed its file-restore hook and browser root. Only the
// two new fields change (no version bump: deploys are unaffected), and
// only where both are still empty.
func FillCloudTemplateFileRestore(ctx context.Context, tx pgx.Tx, builtinKey, hook, root string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET post_file_restore = $2, file_root = $3
		WHERE builtin_key = $1 AND post_file_restore = '' AND file_root = ''`, builtinKey, hook, root)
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

// UsedCloudPorts returns every port taken on a server: allocated to a
// tenant, or reserved there by a move/copy still in flight.
func UsedCloudPorts(ctx context.Context, tx pgx.Tx, serverID uuid.UUID) (map[int]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT port FROM cloud_tenant_ports WHERE server_id = $1
		UNION
		SELECT (e.value)::int FROM cloud_migrations m, jsonb_each_text(m.target_ports) e
		WHERE m.target_server_id = $1 AND m.status IN ('queued','running') AND m.kind <> 'preflight'`, serverID)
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

// PickCloudPorts chooses a port for every requested key not in have: the
// lowest free port on the server at or above the key's base. Nothing is
// stored. Callers hold the server lock (LockCloudServer).
func PickCloudPorts(ctx context.Context, tx pgx.Tx, serverID uuid.UUID,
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
			for _, v := range have {
				used[v] = true
			}
		}
		port := w.Base
		for used[port] {
			port++
		}
		if port > 65535 {
			return nil, fmt.Errorf("%w for %s at or above %d", ErrNoFreePort, w.Key, w.Base)
		}
		used[port] = true
		out[w.Key] = port
	}
	return out, nil
}

// AllocateCloudPorts gives the tenant a port for every key it doesn't
// have yet (see PickCloudPorts) and stores them. The UNIQUE (server_id,
// port) constraint is the backstop. Returns the tenant's full key → port
// map.
func AllocateCloudPorts(ctx context.Context, tx pgx.Tx, serverID, cloudTenantID uuid.UUID,
	have map[string]int, want []PortRequest) (map[string]int, error) {
	out, err := PickCloudPorts(ctx, tx, serverID, have, want)
	if err != nil {
		return nil, err
	}
	for k, port := range out {
		if _, had := have[k]; had {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO cloud_tenant_ports (cloud_tenant_id, tenant_id, server_id, key, port)
			SELECT $1, tenant_id, $2, $3, $4 FROM cloud_tenants WHERE id = $1`,
			cloudTenantID, serverID, k, port); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SetCloudTenantPorts replaces a tenant's ports (a move, copy or import
// brings its own).
func SetCloudTenantPorts(ctx context.Context, tx pgx.Tx, cloudTenantID, serverID uuid.UUID, ports map[string]int) error {
	if _, err := tx.Exec(ctx, `DELETE FROM cloud_tenant_ports WHERE cloud_tenant_id = $1`, cloudTenantID); err != nil {
		return err
	}
	for k, port := range ports {
		if _, err := tx.Exec(ctx, `
			INSERT INTO cloud_tenant_ports (cloud_tenant_id, tenant_id, server_id, key, port)
			SELECT $1, tenant_id, $2, $3, $4 FROM cloud_tenants WHERE id = $1`,
			cloudTenantID, serverID, k, port); err != nil {
			return err
		}
	}
	return nil
}

// PortRequest asks for a port of a key at or above a base.
type PortRequest struct {
	Key  string
	Base int
}

// ReplaceCloudTemplatePostInstall moves a built-in template whose
// post-install hook is still the shipped old one to the new hook (a new
// template version; an MSP's own edit is left alone).
func ReplaceCloudTemplatePostInstall(ctx context.Context, tx pgx.Tx, builtinKey, old, hook string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET post_install = $3, version = version + 1, updated_at = now()
		WHERE builtin_key = $1 AND post_install = $2`, builtinKey, old, hook)
	return err
}

// ReplaceCloudTemplateCompose moves a built-in template whose compose file
// is still a shipped old one to the new file (a new template version; an
// MSP's own edit is left alone).
func ReplaceCloudTemplateCompose(ctx context.Context, tx pgx.Tx, builtinKey, old, compose string) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET compose = $3, version = version + 1, updated_at = now()
		WHERE builtin_key = $1 AND compose = $2`, builtinKey, old, compose)
	return err
}

// SetCloudTemplateLinksIfUnset gives a built-in template whose post-install
// hook is the shipped one its provides and uses, where it has none yet (an
// MSP's own edits are left alone).
func SetCloudTemplateLinksIfUnset(ctx context.Context, tx pgx.Tx, builtinKey, hook string, provides, uses json.RawMessage) error {
	_, err := tx.Exec(ctx, `
		UPDATE cloud_templates SET provides = $3, uses = $4, version = version + 1, updated_at = now()
		WHERE builtin_key = $1 AND post_install = $2 AND provides = '[]'::jsonb AND uses = '[]'::jsonb
		  AND ($3::jsonb <> '[]'::jsonb OR $4::jsonb <> '[]'::jsonb)`, builtinKey, hook, provides, uses)
	return err
}

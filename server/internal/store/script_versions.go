package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Script version history (0036_script_versions).

const (
	// DefaultScriptKeepVersions is how many earlier versions of each
	// script are kept when the tenant saved no setting.
	DefaultScriptKeepVersions = 10
	MinScriptKeepVersions     = 1
	MaxScriptKeepVersions     = 100
)

// ScriptVersion is an earlier version of a script.
type ScriptVersion struct {
	Version     int
	Name        string
	Description string
	Category    string
	Tags        []string
	Language    string
	Body        string
	Parameters  json.RawMessage
	AuthorID    *uuid.UUID
	AuthorEmail string
	WrittenAt   time.Time
	ReplacedAt  time.Time
}

// snapshotScript copies the live script as it is now into
// script_versions, before an update replaces it. A missing or archived
// script copies nothing (the update then reports ErrNotFound).
func snapshotScript(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO script_versions (tenant_id, script_id, version, name, description, category, tags,
		                             language, body, parameters, author_id, written_at)
		SELECT tenant_id, id, version, name, description, category, tags,
		       language, body, parameters, COALESCE(updated_by, created_by), updated_at
		FROM scripts WHERE id = $1 AND archived_at IS NULL
		ON CONFLICT (script_id, version) DO NOTHING`, id)
	return err
}

// PruneScriptVersions keeps the newest keep earlier versions of one
// script (scriptID) or of every script in the tenant (nil).
func PruneScriptVersions(ctx context.Context, tx pgx.Tx, scriptID *uuid.UUID, keep int) error {
	_, err := tx.Exec(ctx, `
		DELETE FROM script_versions WHERE id IN (
			SELECT id FROM (
				SELECT id, row_number() OVER (PARTITION BY script_id ORDER BY version DESC) AS n
				FROM script_versions WHERE $1::uuid IS NULL OR script_id = $1
			) ranked WHERE n > $2)`, scriptID, keep)
	return err
}

// ListScriptVersions returns a script's earlier versions, newest first.
func ListScriptVersions(ctx context.Context, tx pgx.Tx, scriptID uuid.UUID) ([]ScriptVersion, error) {
	rows, err := tx.Query(ctx, `
		SELECT v.version, v.name, v.description, v.category, v.tags, v.language, v.body, v.parameters,
		       v.author_id, COALESCE(u.email, ''), v.written_at, v.replaced_at
		FROM script_versions v LEFT JOIN users u ON u.id = v.author_id
		WHERE v.script_id = $1 ORDER BY v.version DESC`, scriptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScriptVersion{}
	for rows.Next() {
		var v ScriptVersion
		if err := rows.Scan(&v.Version, &v.Name, &v.Description, &v.Category, &v.Tags, &v.Language, &v.Body,
			&v.Parameters, &v.AuthorID, &v.AuthorEmail, &v.WrittenAt, &v.ReplacedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetScriptVersion returns one earlier version of a script.
func GetScriptVersion(ctx context.Context, tx pgx.Tx, scriptID uuid.UUID, version int) (ScriptVersion, error) {
	all, err := ListScriptVersions(ctx, tx, scriptID)
	if err != nil {
		return ScriptVersion{}, err
	}
	for _, v := range all {
		if v.Version == version {
			return v, nil
		}
	}
	return ScriptVersion{}, ErrNotFound
}

// ScriptAuthorEmail is who wrote the script's current version.
func ScriptAuthorEmail(ctx context.Context, tx pgx.Tx, scriptID uuid.UUID) (string, error) {
	var email string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(u.email, '') FROM scripts s
		LEFT JOIN users u ON u.id = COALESCE(s.updated_by, s.created_by)
		WHERE s.id = $1`, scriptID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return email, err
}

// GetScriptKeepVersions returns how many earlier versions of each script
// the tenant keeps.
func GetScriptKeepVersions(ctx context.Context, tx pgx.Tx) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT keep_versions FROM script_settings`).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultScriptKeepVersions, nil
	}
	return n, err
}

// SaveScriptKeepVersions stores the setting and prunes every script's
// history to it.
func SaveScriptKeepVersions(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, keep int) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO script_settings (tenant_id, keep_versions) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE SET keep_versions = EXCLUDED.keep_versions, updated_at = now()`,
		tenantID, keep); err != nil {
		return err
	}
	return PruneScriptVersions(ctx, tx, nil, keep)
}

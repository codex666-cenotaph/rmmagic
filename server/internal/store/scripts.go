package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Script struct {
	ID          uuid.UUID
	Name        string
	Description string
	Category    string
	Tags        []string
	Language    string
	Body        string
	Parameters  json.RawMessage // [{name,description,default,required}]
	Version     int
	// AICleared means a person approved this script version for use by
	// the AI assistant / MCP server.
	AICleared   bool
	AIClearedBy *uuid.UUID
	AIClearedAt *time.Time
	ArchivedAt  *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const scriptSelect = `SELECT id, name, description, category, tags, language, body, parameters,
    version, ai_cleared, ai_cleared_by, ai_cleared_at,
    archived_at, created_at, updated_at FROM scripts`

func scanScript(row pgx.Row) (Script, error) {
	var s Script
	err := row.Scan(&s.ID, &s.Name, &s.Description, &s.Category, &s.Tags, &s.Language, &s.Body,
		&s.Parameters, &s.Version, &s.AICleared, &s.AIClearedBy, &s.AIClearedAt, &s.ArchivedAt, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

func ListScripts(ctx context.Context, tx pgx.Tx, includeArchived bool) ([]Script, error) {
	q := scriptSelect
	if !includeArchived {
		q += " WHERE archived_at IS NULL"
	}
	q += " ORDER BY category, name"
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Script
	for rows.Next() {
		s, err := scanScript(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func GetScript(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Script, error) {
	return scanScript(tx.QueryRow(ctx, scriptSelect+" WHERE id = $1", id))
}

func CreateScript(ctx context.Context, tx pgx.Tx, tenantID, createdBy uuid.UUID,
	name, description, category string, tags []string, language, body string, parameters json.RawMessage) (uuid.UUID, error) {
	if tags == nil {
		tags = []string{}
	}
	// uuid.Nil: created by the system (e.g. generated scripts).
	var by any
	if createdBy != uuid.Nil {
		by = createdBy
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO scripts (tenant_id, name, description, category, tags, language, body, parameters, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		tenantID, name, description, category, tags, language, body, parameters, by).Scan(&id)
	return id, err
}

// UpdateScript replaces a script's fields. A nil category or nil tags
// keeps the stored value (older clients don't send them).
//
// The version being replaced is kept in script_versions (see
// SnapshotScript), and the script's history is pruned to the tenant's
// keep_versions. by is who wrote the new version.
func UpdateScript(ctx context.Context, tx pgx.Tx, id uuid.UUID, by uuid.UUID,
	name, description string, category *string, tags []string, language, body string, parameters json.RawMessage) error {
	if err := snapshotScript(ctx, tx, id); err != nil {
		return err
	}
	var byArg any
	if by != uuid.Nil {
		byArg = by
	}
	tag, err := tx.Exec(ctx, `
		UPDATE scripts SET name=$2, description=$3, language=$4, body=$5, parameters=$6,
		       category=COALESCE($7, category),
		       tags=COALESCE($8::text[], tags),
		       updated_by=$9,
		       version=version+1, updated_at=now(),
		       -- Any change to what runs revokes AI clearance; renaming or
		       -- re-describing keeps it.
		       ai_cleared    = ai_cleared AND body = $5 AND language = $4 AND parameters = $6::jsonb,
		       ai_cleared_by = CASE WHEN body = $5 AND language = $4 AND parameters = $6::jsonb
		                            THEN ai_cleared_by END,
		       ai_cleared_at = CASE WHEN body = $5 AND language = $4 AND parameters = $6::jsonb
		                            THEN ai_cleared_at END
		WHERE id=$1 AND archived_at IS NULL`,
		id, name, description, language, body, parameters, category, tags, byArg)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	keep, err := GetScriptKeepVersions(ctx, tx)
	if err != nil {
		return err
	}
	return PruneScriptVersions(ctx, tx, &id, keep)
}

// SetScriptAIClearance approves (cleared=true) or revokes AI use of a
// script, recording who did it. Archived scripts cannot be changed.
func SetScriptAIClearance(ctx context.Context, tx pgx.Tx, id uuid.UUID, cleared bool, by uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE scripts SET ai_cleared = $2,
		       ai_cleared_by = CASE WHEN $2 THEN $3::uuid END,
		       ai_cleared_at = CASE WHEN $2 THEN now() END
		WHERE id = $1 AND archived_at IS NULL`, id, cleared, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func ArchiveScript(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx,
		`UPDATE scripts SET archived_at=now() WHERE id=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

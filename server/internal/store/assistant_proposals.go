package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RunProposal is a one-time run of a script that the AI assistant
// proposed in a chat and the user approves or rejects there. It belongs to
// the user it was proposed to; every accessor filters on that user.
type RunProposal struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	ConversationID *uuid.UUID
	ScriptID       uuid.UUID
	ScriptVersion  int
	DeviceID       uuid.UUID
	Parameters     json.RawMessage
	TimeoutS       int
	Reason         string
	Status         string // pending | approved | rejected
	JobID          *uuid.UUID
	CreatedAt      time.Time
	ExpiresAt      time.Time
	DecidedAt      *time.Time
}

const runProposalSelect = `SELECT id, user_id, conversation_id, script_id, script_version, device_id,
    parameters, timeout_s, reason, status, job_id, created_at, expires_at, decided_at
    FROM assistant_run_proposals`

func scanRunProposal(row pgx.Row) (RunProposal, error) {
	var p RunProposal
	err := row.Scan(&p.ID, &p.UserID, &p.ConversationID, &p.ScriptID, &p.ScriptVersion, &p.DeviceID,
		&p.Parameters, &p.TimeoutS, &p.Reason, &p.Status, &p.JobID, &p.CreatedAt, &p.ExpiresAt, &p.DecidedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// CreateRunProposal stores a pending proposal and returns it.
func CreateRunProposal(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p RunProposal) (RunProposal, error) {
	if len(p.Parameters) == 0 || string(p.Parameters) == "null" {
		p.Parameters = json.RawMessage("{}")
	}
	return scanRunProposal(tx.QueryRow(ctx, `
		INSERT INTO assistant_run_proposals
		    (tenant_id, user_id, conversation_id, script_id, script_version, device_id,
		     parameters, timeout_s, reason, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING id, user_id, conversation_id, script_id, script_version, device_id,
		    parameters, timeout_s, reason, status, job_id, created_at, expires_at, decided_at`,
		tenantID, p.UserID, p.ConversationID, p.ScriptID, p.ScriptVersion, p.DeviceID,
		p.Parameters, p.TimeoutS, p.Reason, p.ExpiresAt))
}

// GetRunProposal returns the user's proposal, or ErrNotFound if it doesn't
// exist or was proposed to someone else. forUpdate locks the row, so two
// approvals of the same proposal cannot both run it.
func GetRunProposal(ctx context.Context, tx pgx.Tx, id, userID uuid.UUID, forUpdate bool) (RunProposal, error) {
	q := runProposalSelect + " WHERE id = $1 AND user_id = $2"
	if forUpdate {
		q += " FOR UPDATE"
	}
	return scanRunProposal(tx.QueryRow(ctx, q, id, userID))
}

// DecideRunProposal records the user's decision on a pending proposal.
func DecideRunProposal(ctx context.Context, tx pgx.Tx, id uuid.UUID, status string, jobID *uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE assistant_run_proposals SET status = $2, job_id = $3, decided_at = now()
		WHERE id = $1 AND status = 'pending'`, id, status, jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

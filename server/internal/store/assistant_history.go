package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AssistantConversation is one saved chat with the AI assistant. It
// belongs to a single user; every accessor filters on that user.
type AssistantConversation struct {
	ID        uuid.UUID
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AssistantStoredMessage is one turn of a saved conversation.
type AssistantStoredMessage struct {
	ID        int64
	Role      string // "user" | "assistant"
	Content   string
	ToolCalls json.RawMessage // [{name, input}]
	IsError   bool
	CreatedAt time.Time
}

func CreateAssistantConversation(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, title string) (AssistantConversation, error) {
	var c AssistantConversation
	err := tx.QueryRow(ctx, `
		INSERT INTO assistant_conversations (tenant_id, user_id, title)
		VALUES ($1, $2, $3)
		RETURNING id, title, created_at, updated_at`, tenantID, userID, title).
		Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// GetAssistantConversation returns the user's conversation, or
// ErrNotFound if it doesn't exist or belongs to someone else.
func GetAssistantConversation(ctx context.Context, tx pgx.Tx, id, userID uuid.UUID) (AssistantConversation, error) {
	var c AssistantConversation
	err := tx.QueryRow(ctx, `
		SELECT id, title, created_at, updated_at FROM assistant_conversations
		WHERE id = $1 AND user_id = $2`, id, userID).
		Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ListAssistantConversations returns the user's conversations, most
// recently active first.
func ListAssistantConversations(ctx context.Context, tx pgx.Tx, userID uuid.UUID, limit int) ([]AssistantConversation, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, title, created_at, updated_at FROM assistant_conversations
		WHERE user_id = $1 ORDER BY updated_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssistantConversation
	for rows.Next() {
		var c AssistantConversation
		if err := rows.Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListAssistantMessages returns a conversation's messages, oldest first.
// Callers must have checked ownership with GetAssistantConversation.
func ListAssistantMessages(ctx context.Context, tx pgx.Tx, conversationID uuid.UUID) ([]AssistantStoredMessage, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, role, content, tool_calls, is_error, created_at FROM assistant_messages
		WHERE conversation_id = $1 ORDER BY id`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssistantStoredMessage
	for rows.Next() {
		var m AssistantStoredMessage
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &m.ToolCalls, &m.IsError, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AppendAssistantMessage adds a message and marks the conversation active.
func AppendAssistantMessage(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID,
	role, content string, toolCalls json.RawMessage, isError bool) error {
	if len(toolCalls) == 0 || string(toolCalls) == "null" {
		toolCalls = json.RawMessage("[]")
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO assistant_messages (tenant_id, conversation_id, role, content, tool_calls, is_error)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		tenantID, conversationID, role, content, toolCalls, isError); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE assistant_conversations SET updated_at = now() WHERE id = $1`, conversationID)
	return err
}

// DeleteAssistantConversation removes the user's conversation and its
// messages.
func DeleteAssistantConversation(ctx context.Context, tx pgx.Tx, id, userID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM assistant_conversations WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

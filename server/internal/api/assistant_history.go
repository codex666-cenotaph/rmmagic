package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Assistant chat history ("memory"). When a chat request carries a single
// new `message` (optionally with a `conversation_id`), the server keeps the
// conversation in the database: it loads the earlier turns itself, stores
// the user's message and the assistant's reply, and returns the
// conversation ID. A page refresh can then resume the chat.

// assistantHistoryLimit bounds how many stored messages are sent back to
// the model each turn, to keep requests (and cost) bounded.
const assistantHistoryLimit = 40

// assistantBusyWindow is how long a conversation whose last message is an
// unanswered user message counts as "still being answered". After that the
// turn is assumed lost (e.g. server restart) and the user may continue.
const assistantBusyWindow = assistantTurnTimeout + 30*time.Second

var errAssistantBusy = errors.New("the assistant is still answering the previous message in this conversation")

// processStarted is when this server process started. Turns run in the
// process that received them, so a user message stored before this process
// started cannot still be answered: its turn died with the old process
// (e.g. a redeploy). Such a message is unanswered, not pending, and the
// user can carry on in the same conversation.
var processStarted = time.Now()

// awaitingReply reports whether a conversation's last stored message is a
// user message whose turn may still be running.
func awaitingReply(stored []store.AssistantStoredMessage) bool {
	n := len(stored)
	if n == 0 || stored[n-1].Role != "user" {
		return false
	}
	at := stored[n-1].CreatedAt
	return at.After(processStarted) && time.Since(at) < assistantBusyWindow
}

// conversationTitle derives a short title from the first user message.
func conversationTitle(msg string) string {
	t := strings.Join(strings.Fields(msg), " ")
	if utf8.RuneCountInString(t) > 60 {
		r := []rune(t)
		t = strings.TrimSpace(string(r[:60])) + "…"
	}
	return t
}

// modelHistory turns stored messages into the history sent to the model:
// the most recent assistantHistoryLimit messages, starting with a user
// message, with consecutive same-role messages merged (a lost turn can
// leave two user messages in a row, which some providers reject).
func modelHistory(stored []store.AssistantStoredMessage) []assistantMessage {
	if len(stored) > assistantHistoryLimit {
		stored = stored[len(stored)-assistantHistoryLimit:]
	}
	var out []assistantMessage
	for _, m := range stored {
		if m.Content == "" {
			continue
		}
		if len(out) == 0 && m.Role != "user" {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			out[n-1].Content += "\n\n" + m.Content
			continue
		}
		out = append(out, assistantMessage{Role: m.Role, Content: m.Content})
	}
	return out
}

// beginAssistantTurn loads (or creates) the user's conversation, refuses a
// second concurrent turn, stores the new user message, and returns the
// history to send to the model.
func (s *Server) beginAssistantTurn(ctx context.Context, p *auth.Principal,
	conversationID *uuid.UUID, message string) (uuid.UUID, []assistantMessage, error) {
	var (
		convID  uuid.UUID
		history []assistantMessage
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var stored []store.AssistantStoredMessage
		if conversationID != nil {
			conv, err := store.GetAssistantConversation(ctx, tx, *conversationID, p.UserID)
			if err != nil {
				return err
			}
			convID = conv.ID
			if stored, err = store.ListAssistantMessages(ctx, tx, convID); err != nil {
				return err
			}
			if awaitingReply(stored) {
				return errAssistantBusy
			}
		} else {
			conv, err := store.CreateAssistantConversation(ctx, tx, p.TenantID, p.UserID, conversationTitle(message))
			if err != nil {
				return err
			}
			convID = conv.ID
		}
		if err := store.AppendAssistantMessage(ctx, tx, p.TenantID, convID, "user", message, nil, false); err != nil {
			return err
		}
		history = modelHistory(append(stored, store.AssistantStoredMessage{Role: "user", Content: message}))
		return nil
	})
	return convID, history, err
}

// saveAssistantReply stores the assistant's reply (or error) for a turn.
func (s *Server) saveAssistantReply(ctx context.Context, p *auth.Principal, convID uuid.UUID,
	content string, calls []assistantToolCall, isError bool) {
	tc, _ := json.Marshal(calls)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		return store.AppendAssistantMessage(ctx, tx, p.TenantID, convID, "assistant", content, tc, isError)
	})
	if err != nil {
		s.Log.Error("saving assistant reply failed", "error", err, "conversation", convID)
	}
}

// --- conversation endpoints ---

type assistantConversationJSON struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type assistantStoredMessageJSON struct {
	ID        int64           `json:"id"`
	Role      string          `json:"role"`
	Content   string          `json:"content"`
	ToolCalls json.RawMessage `json:"tool_calls"`
	IsError   bool            `json:"is_error"`
	CreatedAt time.Time       `json:"created_at"`
}

func toConversationJSON(c store.AssistantConversation) assistantConversationJSON {
	return assistantConversationJSON{ID: c.ID, Title: c.Title, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

func (s *Server) handleListAssistantConversations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var convs []store.AssistantConversation
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		convs, err = store.ListAssistantConversations(ctx, tx, p.UserID, 100)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out := make([]assistantConversationJSON, 0, len(convs))
	for _, c := range convs {
		out = append(out, toConversationJSON(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": out})
}

func (s *Server) handleGetAssistantConversation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var (
		conv store.AssistantConversation
		msgs []store.AssistantStoredMessage
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if conv, err = store.GetAssistantConversation(ctx, tx, id, p.UserID); err != nil {
			return err
		}
		msgs, err = store.ListAssistantMessages(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out := make([]assistantStoredMessageJSON, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, assistantStoredMessageJSON{ID: m.ID, Role: m.Role, Content: m.Content,
			ToolCalls: m.ToolCalls, IsError: m.IsError, CreatedAt: m.CreatedAt})
	}
	// pending: the last message is a user message that is still being
	// answered (the turn survives a page refresh).
	pending := awaitingReply(msgs)
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation": toConversationJSON(conv),
		"messages":     out,
		"pending":      pending,
	})
}

func (s *Server) handleDeleteAssistantConversation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		return store.DeleteAssistantConversation(ctx, tx, id, p.UserID)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

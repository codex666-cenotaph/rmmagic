package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// maxAssistantTurns bounds the agentic loop so a misbehaving model can't
// spin forever; each turn is one model call plus any tool executions.
const maxAssistantTurns = 12

// assistantTurnTimeout bounds one chat request end to end. It must stay
// below the reverse proxy's read timeout for /api/v1/assistant/chat (300s
// in web/nginx.conf) so the user gets a readable reply, not a 504.
const assistantTurnTimeout = 270 * time.Second

const assistantStepLimitMsg = "I wasn't able to finish that within the allowed number of steps. Please narrow the request and try again."

// assistantChatReq is the request body: the running conversation as a flat
// list of user/assistant text turns. The client keeps the history; the
// server is stateless.
//
// Preferred form: {"message": "...", "conversation_id": "..."} — the server
// keeps the history in the database (omit conversation_id to start a new
// conversation). Legacy form: {"messages": [...]} with the full history,
// which is not stored.
type assistantChatReq struct {
	Messages       []assistantMessage `json:"messages"`
	Message        string             `json:"message"`
	ConversationID *uuid.UUID         `json:"conversation_id"`
}

type assistantMessage struct {
	Role    string `json:"role"`    // "user" | "assistant"
	Content string `json:"content"` // plain text
}

// assistantToolCall records one tool the assistant invoked, returned to
// the UI for transparency.
type assistantToolCall struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	// ProposalID is set on a propose_script_run call that created a run
	// proposal, so the chat can show its approval card.
	ProposalID *uuid.UUID `json:"proposal_id,omitempty"`
}

// resolveProvider determines the effective assistant configuration for the
// tenant: per-tenant DB settings take precedence, falling back to the
// environment-configured default. It also returns the system prompt (the
// built-in one plus the tenant's own instructions). It returns a nil
// provider when the assistant is not configured/enabled for this tenant.
func (s *Server) resolveProvider(ctx context.Context, p *auth.Principal) (provider, string, error) {
	var (
		settings store.AssistantSettings
		found    bool
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var e error
		settings, found, e = store.GetAssistantSettings(ctx, tx)
		return e
	})
	if err != nil {
		return nil, "", err
	}
	prompt := buildSystemPrompt(settings.CustomPrompt)
	if s.testProvider != nil {
		return s.testProvider, prompt, nil
	}

	if found && settings.Enabled {
		apiKey := ""
		if len(settings.APIKeyEnc) > 0 {
			plain, err := s.Box.Open(settings.APIKeyEnc, assistantAD(p.TenantID))
			if err != nil {
				return nil, "", err
			}
			apiKey = string(plain)
		}
		if apiKey == "" {
			return nil, "", nil
		}
		prov, err := newProvider(settings.Provider, apiKey, settings.Model)
		return prov, prompt, err
	}

	// Environment fallback (Anthropic key from RMM_ANTHROPIC_API_KEY).
	if s.Assistant != nil && s.Assistant.APIKey != "" {
		prov, err := newProvider(s.Assistant.Provider, s.Assistant.APIKey, s.Assistant.Model)
		return prov, prompt, err
	}
	return nil, "", nil
}

func (s *Server) handleAssistantChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	prov, systemPrompt, err := s.resolveProvider(ctx, p)
	if err != nil {
		s.Log.Error("assistant provider setup failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if prov == nil {
		writeError(w, http.StatusServiceUnavailable, "assistant is not configured")
		return
	}

	var req assistantChatReq
	if !decodeJSON(w, r, &req) {
		return
	}
	// Stored conversation: load history and save the new user message.
	var convID uuid.UUID
	persist := strings.TrimSpace(req.Message) != ""
	if persist {
		if p.UserID == uuid.Nil {
			writeError(w, http.StatusBadRequest, "conversation history needs a user session")
			return
		}
		var err error
		convID, req.Messages, err = s.beginAssistantTurn(ctx, p, req.ConversationID, strings.TrimSpace(req.Message))
		if errors.Is(err, errAssistantBusy) {
			writeError(w, http.StatusConflict, errAssistantBusy.Error())
			return
		}
		if err != nil {
			writeStoreError(w, err)
			return
		}
		// Keep the turn running if the user refreshes or closes the page:
		// its reply is saved and shown when they come back.
		ctx = context.WithoutCancel(ctx)
		ctx = context.WithValue(ctx, ctxAssistantConversation, convID)
	}
	hasContent := false
	for _, m := range req.Messages {
		if m.Content != "" {
			hasContent = true
			break
		}
	}
	if !hasContent {
		writeError(w, http.StatusBadRequest, "message required")
		return
	}

	// polls counts, per job, how often this turn looked at a job that had
	// not finished yet, so the model can be stopped from busy-polling.
	polls := map[string]int{}

	// proposals records, per tool run (in call order), the run proposal it
	// created, so the proposal can be attached to its tool call.
	var (
		execN     int
		proposals = map[int]uuid.UUID{}
	)

	// Tool set + executor bound to this user's principal.
	tools := assistantTools()
	byName := make(map[string]assistantTool, len(tools))
	for _, t := range tools {
		byName[t.def.name] = t
	}
	var exec toolExecutor = func(ctx context.Context, name string, input json.RawMessage) (string, bool) {
		t, ok := byName[name]
		if !ok {
			return "unknown tool: " + name, true
		}
		var args map[string]any
		if len(input) > 0 {
			_ = json.Unmarshal(input, &args)
		}
		if args == nil {
			args = map[string]any{}
		}
		method, path, body, err := t.build(args)
		if err != nil {
			return err.Error(), true
		}
		if name == "get_job" || name == "get_job_output" {
			if msg, isErr, handled := s.jobPollCheck(ctx, p, polls, argString(args, "job_id")); handled {
				return msg, isErr
			}
		}
		status, respBody := s.executeInternal(ctx, p, method, path, body)
		if status < 200 || status >= 300 {
			return string(respBody), status >= 400
		}
		if name == "propose_script_run" {
			var res struct {
				Proposal struct {
					ID uuid.UUID `json:"id"`
				} `json:"proposal"`
			}
			if json.Unmarshal(respBody, &res) == nil && res.Proposal.ID != uuid.Nil {
				proposals[execN-1] = res.Proposal.ID
			}
		}
		return string(respBody), false
	}
	// Report each tool run to the progress stream (no-op when not streaming).
	run := exec
	exec = func(ctx context.Context, name string, input json.RawMessage) (string, bool) {
		execN++
		reportProgress(ctx, assistantEvent{Type: "tool_start", Name: name, Input: input})
		out, isErr := run(ctx, name, input)
		reportProgress(ctx, assistantEvent{Type: "tool_end", Name: name, IsError: boolPtr(isErr)})
		return out, isErr
	}

	// Responders for the final result: one JSON body, or the last event of
	// the progress stream.
	var convOut *uuid.UUID
	if persist {
		convOut = &convID
	}
	finish := func(reply string, calls []assistantToolCall) {
		writeJSON(w, http.StatusOK, map[string]any{"reply": reply, "tool_calls": calls, "conversation_id": convOut})
	}
	fail := func(status int, msg string) { writeError(w, status, msg) }
	if wantsAssistantStream(r) {
		st := startAssistantStream(w)
		if convOut != nil {
			st.send(assistantEvent{Type: "conversation", ConversationID: convOut})
		}
		ctx = withProgress(ctx, st.send)
		finish = func(reply string, calls []assistantToolCall) {
			st.close()
			st.send(assistantEvent{Type: "done", Reply: reply, ToolCalls: calls, ConversationID: convOut})
		}
		fail = func(status int, msg string) {
			st.close()
			st.send(assistantEvent{Type: "error", Status: status, Error: msg, ConversationID: convOut})
		}
	}
	if persist {
		// Save the outcome before responding, so a reload right after the
		// reply always finds it.
		respond, respondErr := finish, fail
		finish = func(reply string, calls []assistantToolCall) {
			s.saveAssistantReply(ctx, p, convID, reply, calls, false)
			respond(reply, calls)
		}
		fail = func(status int, msg string) {
			s.saveAssistantReply(ctx, p, convID, "Sorry — "+msg+".", nil, true)
			respondErr(status, msg)
		}
	}

	turnCtx, cancel := context.WithTimeout(ctx, assistantTurnTimeout)
	defer cancel()
	reply, calls, err := prov.chat(turnCtx, systemPrompt, tools, req.Messages, exec)
	calls = attachProposals(calls, proposals)
	if err != nil && errors.Is(turnCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		// The turn ran out of time, but tools may already have had effects
		// (e.g. a dispatched script). Report what happened instead of failing.
		s.Log.Warn("assistant turn timed out", "tool_calls", len(calls))
		finish(assistantIncompleteReply("That took longer than allowed", calls), calls)
		return
	}
	if err == nil && reply == assistantStepLimitMsg {
		s.Log.Warn("assistant turn hit step limit", "tool_calls", len(calls))
		reply = assistantIncompleteReply("I ran out of steps for this request", calls)
	}
	if err != nil {
		s.Log.Error("assistant chat failed", "error", err)
		// Surface a trimmed upstream detail so the operator can tell a rate
		// limit from a bad key from a model error.
		fail(http.StatusBadGateway, "assistant request failed: "+clip(err.Error(), 300))
		return
	}
	finish(reply, calls)
}

// attachProposals sets ProposalID on the propose_script_run calls that
// created a proposal. Providers record each call just before running it,
// so the i-th tool run is calls[i].
func attachProposals(calls []assistantToolCall, proposals map[int]uuid.UUID) []assistantToolCall {
	for i, id := range proposals {
		if i >= 0 && i < len(calls) && calls[i].Name == "propose_script_run" {
			id := id
			calls[i].ProposalID = &id
		}
	}
	return calls
}

// assistantIncompleteReply explains a turn that stopped early (time or
// step limit), naming the tools that already ran so the user knows whether
// e.g. a script was published or dispatched.
func assistantIncompleteReply(reason string, calls []assistantToolCall) string {
	if len(calls) == 0 {
		return reason + " — the AI provider did not finish responding. Please try again."
	}
	names := make([]string, len(calls))
	for i, c := range calls {
		names[i] = c.Name
	}
	return fmt.Sprintf("%s, so I stopped before finishing. Steps already completed: %s. "+
		"If a script was dispatched it keeps running on the device — ask me to check the job output in a moment.",
		reason, strings.Join(names, ", "))
}

// jobTerminal reports whether a job status is final.
func jobTerminal(status string) bool {
	switch status {
	case "succeeded", "failed", "timed_out", "expired":
		return true
	}
	return false
}

// jobPollCheck intercepts get_job/get_job_output for a job that has not
// finished yet. The output endpoint answers 404 until the agent reports
// back, which models misread and retry in a loop until the step limit.
// Instead it returns an explicit "still running" result, and a hard stop
// once the same job was already seen unfinished in this turn. handled is
// false when the job is finished (or can't be read), so the normal tool
// call proceeds.
func (s *Server) jobPollCheck(ctx context.Context, p *auth.Principal, polls map[string]int, jobID string) (msg string, isErr, handled bool) {
	if jobID == "" {
		return "", false, false
	}
	status, body := s.executeInternal(ctx, p, "GET", "/api/v1/jobs/"+jobID, nil)
	if status != http.StatusOK {
		return "", false, false
	}
	var j struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &j) != nil || j.Status == "" || jobTerminal(j.Status) {
		return "", false, false
	}
	return jobPendingResult(polls, jobID, j.Status)
}

// jobPendingResult builds the tool result for an unfinished job and
// records the poll.
func jobPendingResult(polls map[string]int, jobID, status string) (string, bool, bool) {
	polls[jobID]++
	if polls[jobID] > 1 {
		return fmt.Sprintf("STOP POLLING: job %s is still %q and will not finish within this reply. "+
			"Do not call get_job or get_job_output for it again now. Tell the user the job ID, that it is "+
			"still running, and that they can ask you to check the output shortly.", jobID, status), true, true
	}
	out, _ := json.Marshal(map[string]any{
		"job_id":   jobID,
		"status":   status,
		"finished": false,
		"note": "The job has not finished yet, so no output is available. Check at most once more; " +
			"if it is still not finished, tell the user it is running and stop.",
	})
	return string(out), false, true
}

// clip truncates s to at most n characters for safe inclusion in an error.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

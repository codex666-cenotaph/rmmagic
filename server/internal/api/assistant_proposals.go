package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// One-time run proposals.
//
// The assistant may only dispatch scripts a person cleared for AI. When no
// cleared script fits, it can instead propose ONE run of a script on ONE
// device (propose_script_run). The chat shows the proposal as a card with
// the exact script version, device and parameters, and the user approves
// or rejects it there. Approving runs the script once, as the user; the
// script stays uncleared, so the assistant still cannot run it by itself.
//
// Safety:
//   - approve and reject are HumanOnly routes: the in-process assistant
//     bridge never sees them, and API tokens (the MCP server) are refused.
//   - a proposal belongs to the user it was made for; nobody else can see
//     or approve it.
//   - it pins the script version: if the script is edited or archived after
//     the proposal, approval is refused and the assistant must propose again.
//   - it can be decided once (the row is locked while approving) and
//     expires after runProposalTTL.
//   - approval checks scripts.execute on the device again, at that moment.

// runProposalTTL is how long a proposal can be approved.
const runProposalTTL = 24 * time.Hour

// runProposalJobExpiry is how long the approved job waits for an offline
// device, as for a dispatch from the dashboard.
const runProposalJobExpiry = 24 * time.Hour

type runProposalScriptJSON struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Language string    `json:"language"`
	// Body is the script the user approves; empty once the script changed
	// (status outdated), since that version is no longer what would run.
	Body           string          `json:"body,omitempty"`
	Parameters     json.RawMessage `json:"parameters,omitempty"`
	Version        int             `json:"version"`
	CurrentVersion int             `json:"current_version"`
	AICleared      bool            `json:"ai_cleared"`
}

type runProposalJSON struct {
	ID             uuid.UUID             `json:"id"`
	ConversationID *uuid.UUID            `json:"conversation_id,omitempty"`
	Status         string                `json:"status"` // pending | approved | rejected | expired | outdated
	Script         runProposalScriptJSON `json:"script"`
	DeviceID       uuid.UUID             `json:"device_id"`
	DeviceHostname string                `json:"device_hostname"`
	Parameters     json.RawMessage       `json:"parameters"`
	TimeoutS       int                   `json:"timeout_s"`
	Reason         string                `json:"reason"`
	JobID          *uuid.UUID            `json:"job_id,omitempty"`
	CreatedAt      time.Time             `json:"created_at"`
	ExpiresAt      time.Time             `json:"expires_at"`
	DecidedAt      *time.Time            `json:"decided_at,omitempty"`
}

// runProposalStatus is the proposal's effective status: a pending proposal
// that can no longer be approved shows why.
func runProposalStatus(p store.RunProposal, sc store.Script, now time.Time) string {
	if p.Status != "pending" {
		return p.Status
	}
	if sc.ArchivedAt != nil || sc.Version != p.ScriptVersion {
		return "outdated"
	}
	if !now.Before(p.ExpiresAt) {
		return "expired"
	}
	return "pending"
}

func toRunProposalJSON(p store.RunProposal, sc store.Script, hostname string) runProposalJSON {
	out := runProposalJSON{
		ID:             p.ID,
		ConversationID: p.ConversationID,
		Status:         runProposalStatus(p, sc, time.Now()),
		Script: runProposalScriptJSON{
			ID: sc.ID, Name: sc.Name, Language: sc.Language,
			Version: p.ScriptVersion, CurrentVersion: sc.Version, AICleared: sc.AICleared,
		},
		DeviceID:       p.DeviceID,
		DeviceHostname: hostname,
		Parameters:     p.Parameters,
		TimeoutS:       p.TimeoutS,
		Reason:         p.Reason,
		JobID:          p.JobID,
		CreatedAt:      p.CreatedAt,
		ExpiresAt:      p.ExpiresAt,
		DecidedAt:      p.DecidedAt,
	}
	if sc.Version == p.ScriptVersion {
		out.Script.Body = sc.Body
		out.Script.Parameters = sc.Parameters
	}
	return out
}

// loadRunProposalView reads the script and device a proposal refers to.
// The device is read without a permission check: the proposal was made for
// this user after checking scripts.execute on it, and only the hostname is
// shown. Approval checks the permission again.
func loadRunProposalView(ctx context.Context, tx pgx.Tx, p store.RunProposal) (runProposalJSON, error) {
	sc, err := store.GetScript(ctx, tx, p.ScriptID)
	if err != nil {
		return runProposalJSON{}, err
	}
	hostname := ""
	if d, err := store.GetDevice(ctx, tx, p.DeviceID); err == nil {
		hostname = d.Hostname
	} else if !errors.Is(err, store.ErrNotFound) {
		return runProposalJSON{}, err
	}
	return toRunProposalJSON(p, sc, hostname), nil
}

type createRunProposalReq struct {
	ScriptID   uuid.UUID       `json:"script_id"`
	DeviceID   uuid.UUID       `json:"device_id"`
	Parameters json.RawMessage `json:"parameters"`
	TimeoutS   int             `json:"timeout_s"`
	Reason     string          `json:"reason"`
}

// handleCreateRunProposal records a proposal. Only the assistant makes
// proposals: a person can simply run the script from the dashboard.
func (s *Server) handleCreateRunProposal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if via, _ := ctx.Value(ctxVia).(string); via != "assistant" {
		writeError(w, http.StatusBadRequest, "run proposals are made by the assistant; run the script directly instead")
		return
	}
	if p.UserID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "run proposals need a user session")
		return
	}
	var req createRunProposalReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ScriptID == uuid.Nil || req.DeviceID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "script_id and device_id are required")
		return
	}
	if req.TimeoutS <= 0 {
		req.TimeoutS = 300
	}
	if req.TimeoutS > 86400 {
		writeError(w, http.StatusBadRequest, "timeout_s must be at most 86400")
		return
	}
	if len(bytes.TrimSpace(req.Parameters)) == 0 || string(bytes.TrimSpace(req.Parameters)) == "null" {
		req.Parameters = json.RawMessage("{}")
	}
	var params map[string]any
	if err := json.Unmarshal(req.Parameters, &params); err != nil {
		writeError(w, http.StatusBadRequest, "parameters must be a JSON object")
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if len([]rune(req.Reason)) > 500 {
		req.Reason = string([]rune(req.Reason)[:500])
	}
	convID, _ := ctx.Value(ctxAssistantConversation).(uuid.UUID)

	var view runProposalJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		sc, err := store.GetScript(ctx, tx, req.ScriptID)
		if err != nil {
			return err
		}
		if sc.ArchivedAt != nil {
			return store.ErrNotFound
		}
		devices, err := resolveAuthorizedTarget(ctx, tx,
			store.JobTarget{DeviceIDs: []uuid.UUID{req.DeviceID}}, auth.PermScriptsExecute)
		if err != nil {
			return err
		}
		if len(devices) == 0 {
			return errNoTargetDevices
		}
		prop := store.RunProposal{
			UserID: p.UserID, ScriptID: sc.ID, ScriptVersion: sc.Version, DeviceID: req.DeviceID,
			Parameters: req.Parameters, TimeoutS: req.TimeoutS, Reason: req.Reason,
			ExpiresAt: time.Now().Add(runProposalTTL),
		}
		if convID != uuid.Nil {
			prop.ConversationID = &convID
		}
		if prop, err = store.CreateRunProposal(ctx, tx, p.TenantID, prop); err != nil {
			return err
		}
		if view, err = loadRunProposalView(ctx, tx, prop); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "assistant.run_proposal", "script", sc.ID, map[string]any{
			"proposal_id": prop.ID, "device_id": req.DeviceID, "version": sc.Version, "name": sc.Name,
		})
	})
	if errors.Is(err, errNoTargetDevices) {
		writeError(w, http.StatusBadRequest, errNoTargetDevices.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// The body is what the user reviews in the card; the model already
	// knows it, so leave it out of the tool result.
	view.Script.Body = ""
	writeJSON(w, http.StatusCreated, map[string]any{
		"proposal": view,
		"note": "The user now sees an approval card for this one run in the chat. Do not call dispatch_script " +
			"for it and do not propose it again. Tell the user briefly what the script does and that it runs " +
			"once they click Approve; you will hear from them when it has started.",
	})
}

func (s *Server) handleGetRunProposal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var view runProposalJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prop, err := store.GetRunProposal(ctx, tx, id, p.UserID, false)
		if err != nil {
			return err
		}
		view, err = loadRunProposalView(ctx, tx, prop)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// errProposalConflict reports why a proposal can no longer be decided.
type errProposalConflict struct{ msg string }

func (e errProposalConflict) Error() string { return e.msg }

// refuseNonHuman answers 403 for a call replayed by the assistant or made
// with an API token: only a person signed in to the dashboard decides.
func refuseNonHuman(w http.ResponseWriter, r *http.Request) bool {
	p, _ := auth.PrincipalFrom(r.Context())
	if via, _ := r.Context().Value(ctxVia).(string); via != "" || p == nil || p.APITokenID != nil || p.UserID == uuid.Nil {
		writeError(w, http.StatusForbidden, "only a person signed in to the dashboard can decide on a run proposal")
		return true
	}
	return false
}

// handleApproveRunProposal runs the proposed script once, as the user.
func (s *Server) handleApproveRunProposal(w http.ResponseWriter, r *http.Request) {
	if refuseNonHuman(w, r) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var (
		view runProposalJSON
		jobs []createdJob
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prop, err := store.GetRunProposal(ctx, tx, id, p.UserID, true)
		if err != nil {
			return err
		}
		sc, err := store.GetScript(ctx, tx, prop.ScriptID)
		if err != nil {
			return err
		}
		switch runProposalStatus(prop, sc, time.Now()) {
		case "approved":
			return errProposalConflict{"this run was already approved"}
		case "rejected":
			return errProposalConflict{"this run was rejected"}
		case "expired":
			return errProposalConflict{"this proposal has expired; ask the assistant to propose the run again"}
		case "outdated":
			return errProposalConflict{"the script was changed or archived after this proposal; " +
				"ask the assistant to propose the run again"}
		}
		target := store.JobTarget{DeviceIDs: []uuid.UUID{prop.DeviceID}}
		devices, err := resolveAuthorizedTarget(ctx, tx, target, auth.PermScriptsExecute)
		if err != nil {
			return err
		}
		if len(devices) == 0 {
			return errNoTargetDevices
		}
		jobID, commandID, err := store.CreateJob(ctx, tx, p.TenantID, sc.ID, prop.DeviceID, &p.UserID, nil,
			prop.TimeoutS, time.Now().Add(runProposalJobExpiry), prop.Parameters, sc.Body, sc.Language)
		if err != nil {
			return err
		}
		jobs = append(jobs, createdJob{JobID: jobID, DeviceID: prop.DeviceID, CommandID: commandID})
		if err := store.DecideRunProposal(ctx, tx, prop.ID, "approved", &jobID); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "job.dispatch", "script", sc.ID, map[string]any{
			"target": target, "device_count": 1, "proposal_id": prop.ID, "version": sc.Version,
			"approved_from": "assistant_proposal",
		}); err != nil {
			return err
		}
		if prop, err = store.GetRunProposal(ctx, tx, id, p.UserID, false); err != nil {
			return err
		}
		view, err = loadRunProposalView(ctx, tx, prop)
		return err
	})
	if !s.writeProposalError(w, err) {
		return
	}
	s.deliverJobs(ctx, p.TenantID, jobs)
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleRejectRunProposal(w http.ResponseWriter, r *http.Request) {
	if refuseNonHuman(w, r) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var view runProposalJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prop, err := store.GetRunProposal(ctx, tx, id, p.UserID, true)
		if err != nil {
			return err
		}
		if prop.Status != "pending" {
			return errProposalConflict{"this proposal was already " + prop.Status}
		}
		if err := store.DecideRunProposal(ctx, tx, prop.ID, "rejected", nil); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "assistant.run_proposal_reject", "script", prop.ScriptID,
			map[string]any{"proposal_id": prop.ID}); err != nil {
			return err
		}
		if prop, err = store.GetRunProposal(ctx, tx, id, p.UserID, false); err != nil {
			return err
		}
		view, err = loadRunProposalView(ctx, tx, prop)
		return err
	})
	if !s.writeProposalError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// writeProposalError writes the response for err and reports whether the
// caller may go on (err is nil).
func (s *Server) writeProposalError(w http.ResponseWriter, err error) bool {
	var conflict errProposalConflict
	switch {
	case err == nil:
		return true
	case errors.As(err, &conflict):
		writeError(w, http.StatusConflict, conflict.msg)
	case errors.Is(err, errNoTargetDevices):
		writeError(w, http.StatusBadRequest, errNoTargetDevices.Error())
	default:
		writeStoreError(w, err)
	}
	return false
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

var errScheduleScriptChange = errors.New("script_id of an existing schedule can't be changed; create a new schedule instead")

// errScheduleTargetTenantWide refuses a tag or OS target to a principal
// without a tenant-wide grant.
var errScheduleTargetTenantWide = errors.New("a schedule that targets a tag or an OS picks up matching devices anywhere in the organization when it fires: it needs scripts.execute for the whole organization")

// authorizeScheduleTarget checks perm on what a schedule's target can
// reach whenever it fires, not only on the devices it matches now: the
// worker resolves the target again at every run. A site or customer
// target needs perm there (an empty site of another customer is still
// out of scope); a tag or OS target can come to match any device in the
// tenant, so it needs perm tenant-wide. Device-ID targets cannot grow;
// resolveAuthorizedTarget checks their sites.
func authorizeScheduleTarget(ctx context.Context, tx pgx.Tx, target store.JobTarget, perm auth.Permission) error {
	switch {
	case target.SiteID != nil:
		return requireInTx(ctx, tx, perm, auth.Scope{Type: auth.ScopeSite, ID: *target.SiteID})
	case target.CustomerID != nil:
		return requireInTx(ctx, tx, perm, auth.Scope{Type: auth.ScopeCustomer, ID: *target.CustomerID})
	case target.Tag != "", target.OS != "":
		if requireInTx(ctx, tx, perm, auth.TenantScope()) != nil {
			return errScheduleTargetTenantWide
		}
	}
	return nil
}

// authorizeExistingSchedule checks that the caller may act on every
// device the schedule's current target can reach, so a scoped principal
// can neither change nor delete another customer's schedule.
func authorizeExistingSchedule(ctx context.Context, tx pgx.Tx, sch store.Schedule) error {
	var target store.JobTarget
	if err := json.Unmarshal(sch.Target, &target); err != nil {
		// An unreadable target can't be scoped: only a tenant-wide grant may touch it.
		return requireInTx(ctx, tx, auth.PermScriptsExecute, auth.TenantScope())
	}
	if err := authorizeScheduleTarget(ctx, tx, target, auth.PermScriptsExecute); err != nil {
		// Hide schedules outside the caller's scope (404, not 403).
		return auth.ErrForbidden
	}
	_, err := resolveAuthorizedTarget(ctx, tx, target, auth.PermScriptsExecute)
	return err
}

// Schedules fire in UTC: cron expressions are evaluated against UTC
// wall-clock time by the worker.

type scheduleJSON struct {
	ID               uuid.UUID       `json:"id"`
	ScriptID         uuid.UUID       `json:"script_id"`
	ScriptName       string          `json:"script_name"`
	Name             string          `json:"name"`
	Cron             string          `json:"cron"`
	Target           json.RawMessage `json:"target"`
	Parameters       json.RawMessage `json:"parameters"`
	TimeoutS         int             `json:"timeout_s"`
	ExpiresInS       int             `json:"expires_in_s"`
	Enabled          bool            `json:"enabled"`
	CheckType        string          `json:"check_type"`
	WarningExitCodes []int32         `json:"warning_exit_codes"`
	// RequiresAIClearance: set up by the AI assistant; only fires while
	// the script is cleared for AI.
	RequiresAIClearance bool `json:"requires_ai_clearance"`
	// PausedNotCleared: requires AI clearance but the script currently
	// isn't cleared, so the worker skips it.
	PausedNotCleared bool       `json:"paused_not_cleared"`
	NextRunAt        time.Time  `json:"next_run_at"`
	LastRunAt        *time.Time `json:"last_run_at"`
	CreatedAt        time.Time  `json:"created_at"`
}

func toScheduleJSON(s store.Schedule) scheduleJSON {
	codes := s.WarningExitCodes
	if codes == nil {
		codes = []int32{}
	}
	return scheduleJSON{
		ID: s.ID, ScriptID: s.ScriptID, ScriptName: s.ScriptName,
		Name: s.Name, Cron: s.Cron, Target: s.Target, Parameters: s.Parameters,
		TimeoutS: s.TimeoutS, ExpiresInS: s.ExpiresInS, Enabled: s.Enabled,
		CheckType: s.CheckType, WarningExitCodes: codes,
		RequiresAIClearance: s.RequiresAIClearance,
		PausedNotCleared:    s.RequiresAIClearance && !s.ScriptAICleared,
		NextRunAt:           s.NextRunAt, LastRunAt: s.LastRunAt, CreatedAt: s.CreatedAt,
	}
}

type scheduleBody struct {
	ScriptID         uuid.UUID       `json:"script_id"`
	Name             string          `json:"name"`
	Cron             string          `json:"cron"`
	Target           store.JobTarget `json:"target"`
	Parameters       json.RawMessage `json:"parameters"`
	TimeoutS         int             `json:"timeout_s"`
	ExpiresInS       int             `json:"expires_in_s"`
	Enabled          *bool           `json:"enabled"`
	CheckType        string          `json:"check_type"`
	WarningExitCodes []int32         `json:"warning_exit_codes"`
	ConfirmToken     string          `json:"confirm_token"`
}

// validate normalizes defaults and returns (cron schedule, error message).
func (b *scheduleBody) validate() (cron.Schedule, string) {
	if b.ScriptID == uuid.Nil {
		return nil, "script_id is required"
	}
	if len(b.Name) == 0 || len(b.Name) > 200 {
		return nil, "name is required (max 200 chars)"
	}
	sched, err := cron.ParseStandard(b.Cron)
	if err != nil {
		return nil, "cron must be a valid 5-field cron expression or @hourly/@daily/@weekly/@monthly"
	}
	if err := b.Target.Validate(); err != nil {
		return nil, err.Error()
	}
	if b.TimeoutS <= 0 {
		b.TimeoutS = 300
	}
	if b.TimeoutS > 86400 {
		return nil, "timeout_s must be at most 86400"
	}
	if b.ExpiresInS <= 0 {
		b.ExpiresInS = 86400
	}
	if b.ExpiresInS < 60 || b.ExpiresInS > 604800 {
		return nil, "expires_in_s must be between 60 and 604800"
	}
	if b.Parameters == nil {
		b.Parameters = json.RawMessage("{}")
	}
	var tmp map[string]string
	if err := json.Unmarshal(b.Parameters, &tmp); err != nil {
		return nil, "parameters must be a JSON object of string values"
	}
	if b.CheckType == "" {
		b.CheckType = store.CheckNone
	}
	switch b.CheckType {
	case store.CheckNone, store.CheckOutput:
		b.WarningExitCodes = nil
	case store.CheckExitCode:
		if b.WarningExitCodes == nil {
			b.WarningExitCodes = []int32{}
		}
	default:
		return nil, "check_type must be one of none, exit_code, output"
	}
	return sched, ""
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var schedules []store.Schedule
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		schedules, err = store.ListSchedules(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out := make([]scheduleJSON, 0, len(schedules))
	for _, sc := range schedules {
		out = append(out, toScheduleJSON(sc))
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": out})
}

func (s *Server) handleGetSchedule(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var sc store.Schedule
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		sc, err = store.GetSchedule(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toScheduleJSON(sc))
}

func (s *Server) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	s.upsertSchedule(w, r, uuid.Nil)
}

func (s *Server) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	s.upsertSchedule(w, r, id)
}

// upsertSchedule handles create (id == Nil) and full update. Both
// validate the cron expression, authorize the target, and apply the
// blast-radius safeguard against the target's current resolution.
func (s *Server) upsertSchedule(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	var req scheduleBody
	if !decodeJSON(w, r, &req) {
		return
	}
	cronSched, msg := req.validate()
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	targetJSON, _ := json.Marshal(req.Target)
	nextRun := cronSched.Next(time.Now().UTC())

	// A schedule set up by the AI assistant may only use a script a person
	// cleared for AI, and keeps that requirement when it fires.
	viaAI := false
	if via, _ := ctx.Value(ctxVia).(string); via == "assistant" {
		viaAI = true
	}

	confirmed := true
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if id != uuid.Nil {
			// Updates keep the schedule's script; it can't be swapped.
			existing, err := store.GetSchedule(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := authorizeExistingSchedule(ctx, tx, existing); err != nil {
				return err
			}
			if req.ScriptID != existing.ScriptID {
				return errScheduleScriptChange
			}
		}
		sc, err := store.GetScript(ctx, tx, req.ScriptID)
		if err != nil {
			return err
		}
		if sc.ArchivedAt != nil {
			return store.ErrNotFound
		}
		if viaAI && !sc.AICleared {
			return errScriptNotAICleared
		}
		if err := authorizeScheduleTarget(ctx, tx, req.Target, auth.PermScriptsExecute); err != nil {
			return err
		}
		devices, err := resolveAuthorizedTarget(ctx, tx, req.Target, auth.PermScriptsExecute)
		if err != nil {
			return err
		}
		// Unlike a dispatch, an empty resolution is allowed: the schedule
		// may target a site that gets devices later. The blast-radius ack
		// uses the count as of now.
		if !s.requireBlastRadiusAck(w, p.TenantID, req.ScriptID, req.Target, len(devices), req.ConfirmToken) {
			confirmed = false
			return nil
		}
		if id == uuid.Nil {
			id, err = store.CreateSchedule(ctx, tx, p.TenantID, req.ScriptID, p.UserID,
				req.Name, req.Cron, targetJSON, req.Parameters,
				req.TimeoutS, req.ExpiresInS, enabled, req.CheckType, req.WarningExitCodes, nextRun, viaAI)
			if err != nil {
				return err
			}
			return recordAudit(ctx, tx, "schedule.create", "schedule", id,
				map[string]any{"name": req.Name, "cron": req.Cron, "device_count": len(devices), "check_type": req.CheckType})
		}
		// Update: existence was checked above. A person saving the schedule
		// takes it over (clears the AI requirement); the assistant sets it.
		if err := store.UpdateSchedule(ctx, tx, id,
			req.Name, req.Cron, targetJSON, req.Parameters,
			req.TimeoutS, req.ExpiresInS, enabled, req.CheckType, req.WarningExitCodes, nextRun, viaAI); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "schedule.update", "schedule", id,
			map[string]any{"name": req.Name, "cron": req.Cron, "enabled": enabled})
	})
	switch {
	case errors.Is(err, errScriptNotAICleared):
		writeError(w, http.StatusForbidden, errScriptNotAICleared.Error())
		return
	case errors.Is(err, errScheduleScriptChange):
		writeError(w, http.StatusBadRequest, errScheduleScriptChange.Error())
		return
	case errors.Is(err, errScheduleTargetTenantWide):
		writeError(w, http.StatusForbidden, errScheduleTargetTenantWide.Error())
		return
	case err != nil:
		writeStoreError(w, err)
		return
	}
	if !confirmed {
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"id": id, "next_run_at": nextRun})
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		existing, err := store.GetSchedule(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := authorizeExistingSchedule(ctx, tx, existing); err != nil {
			return err
		}
		if err := store.DeleteSchedule(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "schedule.delete", "schedule", id, nil)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

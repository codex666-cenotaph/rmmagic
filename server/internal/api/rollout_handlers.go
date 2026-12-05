package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/rollout"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Rolling agent updates: one job per tenant walks every outdated agent
// one at a time (see package rollout). It acts on all of the tenant's
// devices, so managing it needs agent.update tenant-wide.

type rolloutJSON struct {
	ID               uuid.UUID   `json:"id"`
	Status           string      `json:"status"`
	CurrentDeviceID  *uuid.UUID  `json:"current_device_id"`
	CurrentVersion   string      `json:"current_version,omitempty"`
	CurrentStartedAt *time.Time  `json:"current_started_at"`
	PausedDeviceID   *uuid.UUID  `json:"paused_device_id"`
	PausedReason     string      `json:"paused_reason,omitempty"`
	SkippedDeviceIDs []uuid.UUID `json:"skipped_device_ids"`
	UpdatedCount     int         `json:"updated_count"`
	CreatedAt        time.Time   `json:"created_at"`
	UpdatedAt        time.Time   `json:"updated_at"`
	FinishedAt       *time.Time  `json:"finished_at"`
}

func toRolloutJSON(r store.AgentRollout) *rolloutJSON {
	skipped := r.SkippedDeviceIDs
	if skipped == nil {
		skipped = []uuid.UUID{}
	}
	return &rolloutJSON{ID: r.ID, Status: r.Status, CurrentDeviceID: r.CurrentDeviceID,
		CurrentVersion: r.CurrentVersion, CurrentStartedAt: r.CurrentStartedAt,
		PausedDeviceID: r.PausedDeviceID, PausedReason: r.PausedReason,
		SkippedDeviceIDs: skipped, UpdatedCount: r.UpdatedCount,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt}
}

type outdatedJSON struct {
	DeviceID      uuid.UUID `json:"device_id"`
	Hostname      string    `json:"hostname"`
	Platform      string    `json:"platform"`
	AgentVersion  string    `json:"agent_version"`
	TargetVersion string    `json:"target_version"`
	Online        bool      `json:"online"`
	Phase         string    `json:"phase,omitempty"`
}

func (s *Server) deviceOnline(d store.RolloutDevice) bool {
	if s.Gateway != nil {
		return s.Gateway.Connected(d.ID)
	}
	return d.LastSeenAt != nil && time.Since(*d.LastSeenAt) < onlineWindow
}

// handleGetRollout returns the latest rolling update and the agents that
// are still outdated.
func (s *Server) handleGetRollout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var latest *store.AgentRollout
	var devs []store.RolloutDevice
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		ro, err := store.LatestRollout(ctx, tx)
		if err == nil {
			latest = &ro
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		devs, err = store.ListRolloutDevices(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	outdated := []outdatedJSON{}
	upToDate := 0
	for _, d := range devs {
		if d.ReleaseID == nil {
			continue
		}
		if !rollout.Outdated(d) {
			upToDate++
			continue
		}
		phase := ""
		if d.OfferedVersion == d.TargetVersion {
			phase = d.Phase
		}
		outdated = append(outdated, outdatedJSON{DeviceID: d.ID, Hostname: d.Hostname,
			Platform: d.OS + "/" + d.Arch, AgentVersion: d.AgentVersion,
			TargetVersion: d.TargetVersion, Online: s.deviceOnline(d), Phase: phase})
	}
	out := map[string]any{"rollout": nil, "outdated": outdated, "up_to_date": upToDate}
	if latest != nil {
		out["rollout"] = toRolloutJSON(*latest)
	}
	writeJSON(w, http.StatusOK, out)
}

func requireTenantWideUpdate(w http.ResponseWriter, p *auth.Principal) bool {
	if !p.HasTenantWide(auth.PermAgentUpdate) {
		writeError(w, http.StatusForbidden, "a rolling update covers every device: it needs agent.update for the whole organization")
		return false
	}
	return true
}

func (s *Server) handleStartRollout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !requireTenantWideUpdate(w, p) {
		return
	}
	var ro store.AgentRollout
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if ro, err = store.CreateRollout(ctx, tx, p.TenantID, &p.UserID); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "agent_rollout.start", "agent_rollout", ro.ID, nil)
	})
	if errors.Is(err, store.ErrRolloutActive) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"rollout": toRolloutJSON(ro)})
}

type rolloutActionReq struct {
	// resume only: leave the device that failed out of this job
	SkipFailed bool `json:"skip_failed"`
}

// handleRolloutAction pauses, resumes or cancels the rolling update.
func (s *Server) handleRolloutAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		p, _ := auth.PrincipalFrom(ctx)
		if !requireTenantWideUpdate(w, p) {
			return
		}
		id, ok := pathUUID(w, r, "id")
		if !ok {
			return
		}
		var req rolloutActionReq
		if r.ContentLength > 0 && !decodeJSON(w, r, &req) {
			return
		}
		var ro store.AgentRollout
		var conflict string
		err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
			var err error
			if ro, err = store.GetRolloutForUpdate(ctx, tx, id); err != nil {
				return err
			}
			switch action {
			case "pause":
				if ro.Status != "running" {
					conflict = "only a running update can be paused"
					return nil
				}
				// The device being updated finishes on its own; on resume
				// the job follows it again if it's still going.
				ro.Status, ro.PausedReason, ro.PausedDeviceID = "paused", "Paused by a user", nil
				ro.CurrentDeviceID, ro.CurrentVersion, ro.CurrentStartedAt = nil, "", nil
			case "resume":
				if ro.Status != "paused" {
					conflict = "only a paused update can be resumed"
					return nil
				}
				if req.SkipFailed && ro.PausedDeviceID != nil {
					ro.SkippedDeviceIDs = append(ro.SkippedDeviceIDs, *ro.PausedDeviceID)
				}
				ro.Status, ro.PausedReason, ro.PausedDeviceID = "running", "", nil
			case "cancel":
				if !ro.Active() {
					conflict = "this update has already ended"
					return nil
				}
				now := time.Now()
				ro.Status, ro.FinishedAt = "cancelled", &now
				ro.CurrentDeviceID, ro.CurrentVersion, ro.CurrentStartedAt = nil, "", nil
			}
			if err := store.SaveRollout(ctx, tx, ro); err != nil {
				return err
			}
			return recordAudit(ctx, tx, "agent_rollout."+action, "agent_rollout", ro.ID,
				map[string]any{"skip_failed": req.SkipFailed})
		})
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if conflict != "" {
			writeError(w, http.StatusConflict, conflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rollout": toRolloutJSON(ro)})
	}
}

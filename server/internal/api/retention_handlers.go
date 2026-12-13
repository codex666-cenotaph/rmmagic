package api

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Log retention settings: how long finished job history (RMM jobs and
// CloudManager tasks, with output) is kept. 0 = keep everything.

type logRetentionJSON struct {
	JobLogDays int `json:"job_log_days"`
	MinDays    int `json:"min_days"`
	MaxDays    int `json:"max_days"`
}

func (s *Server) handleGetLogRetention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var days int
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		days, err = store.GetJobLogDays(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, logRetentionJSON{JobLogDays: days, MinDays: store.MinJobLogDays, MaxDays: store.MaxJobLogDays})
}

func (s *Server) handleUpdateLogRetention(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermTenantManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		JobLogDays *int `json:"job_log_days"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.JobLogDays == nil {
		writeError(w, http.StatusBadRequest, "job_log_days is required")
		return
	}
	days := *req.JobLogDays
	if days != 0 && (days < store.MinJobLogDays || days > store.MaxJobLogDays) {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("job_log_days must be 0 (keep everything) or between %d and %d", store.MinJobLogDays, store.MaxJobLogDays))
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.SaveJobLogDays(ctx, tx, p.TenantID, days); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "settings.log_retention.update", "tenant", p.TenantID,
			map[string]any{"job_log_days": days})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, logRetentionJSON{JobLogDays: days, MinDays: store.MinJobLogDays, MaxDays: store.MaxJobLogDays})
}

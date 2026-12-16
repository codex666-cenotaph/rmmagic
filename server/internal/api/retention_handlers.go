package api

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Log retention settings: how long finished job history (RMM jobs and
// CloudManager tasks, with output) is kept (0 = keep everything), and how
// long monitoring pack history is kept for reports.

type logRetentionJSON struct {
	JobLogDays int `json:"job_log_days"`
	MinDays    int `json:"min_days"`
	MaxDays    int `json:"max_days"`
	// Monitoring pack history (rule state changes, hourly values) for
	// pack reports; always bounded.
	PackHistoryDays    int `json:"pack_history_days"`
	PackHistoryMinDays int `json:"pack_history_min_days"`
	PackHistoryMaxDays int `json:"pack_history_max_days"`
}

func retentionJSON(jobDays, packDays int) logRetentionJSON {
	return logRetentionJSON{JobLogDays: jobDays, MinDays: store.MinJobLogDays, MaxDays: store.MaxJobLogDays,
		PackHistoryDays: packDays, PackHistoryMinDays: store.MinPackHistoryDays, PackHistoryMaxDays: store.MaxPackHistoryDays}
}

func (s *Server) handleGetLogRetention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var days, packDays int
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if days, err = store.GetJobLogDays(ctx, tx); err != nil {
			return err
		}
		packDays, err = store.GetPackHistoryDays(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, retentionJSON(days, packDays))
}

func (s *Server) handleUpdateLogRetention(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermTenantManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		JobLogDays      *int `json:"job_log_days"`
		PackHistoryDays *int `json:"pack_history_days"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.JobLogDays == nil && req.PackHistoryDays == nil {
		writeError(w, http.StatusBadRequest, "job_log_days or pack_history_days is required")
		return
	}
	if d := req.JobLogDays; d != nil && *d != 0 && (*d < store.MinJobLogDays || *d > store.MaxJobLogDays) {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("job_log_days must be 0 (keep everything) or between %d and %d", store.MinJobLogDays, store.MaxJobLogDays))
		return
	}
	if d := req.PackHistoryDays; d != nil && (*d < store.MinPackHistoryDays || *d > store.MaxPackHistoryDays) {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("pack_history_days must be between %d and %d", store.MinPackHistoryDays, store.MaxPackHistoryDays))
		return
	}
	var days, packDays int
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		details := map[string]any{}
		if req.JobLogDays != nil {
			if err := store.SaveJobLogDays(ctx, tx, p.TenantID, *req.JobLogDays); err != nil {
				return err
			}
			details["job_log_days"] = *req.JobLogDays
		}
		if req.PackHistoryDays != nil {
			if err := store.SavePackHistoryDays(ctx, tx, p.TenantID, *req.PackHistoryDays); err != nil {
				return err
			}
			details["pack_history_days"] = *req.PackHistoryDays
		}
		var err error
		if days, err = store.GetJobLogDays(ctx, tx); err != nil {
			return err
		}
		if packDays, err = store.GetPackHistoryDays(ctx, tx); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "settings.log_retention.update", "tenant", p.TenantID, details)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, retentionJSON(days, packDays))
}

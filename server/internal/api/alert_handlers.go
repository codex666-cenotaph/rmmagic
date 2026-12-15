package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	status := r.URL.Query().Get("status")
	limitStr := r.URL.Query().Get("limit")
	limit := 200
	if limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	var deviceID *uuid.UUID
	if v := r.URL.Query().Get("device_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid device_id")
			return
		}
		deviceID = &id
	}

	// Scope-filter in SQL (before LIMIT): a customer- or site-scoped
	// principal sees only alerts on devices in its granted customers or
	// sites, mirroring visibleDevices / handleListJobs.
	var scope *store.AlertScope
	if !p.HasTenantWide(auth.PermAlertsRead) {
		scope = &store.AlertScope{
			CustomerIDs: p.CustomerIDsWith(auth.PermAlertsRead),
			SiteIDs:     p.SiteIDsWith(auth.PermAlertsRead),
		}
	}

	als := []store.Alert{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		list, err := store.ListAlerts(ctx, tx, status, deviceID, scope, limit)
		if err != nil {
			return err
		}
		if list != nil {
			als = list
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		for i := range als {
			store.NameAlert(set.All, &als[i])
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": als})
}

func (s *Server) handleGetAlert(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	// The alert plus the knowledge of its rule (docs/PACKS.md).
	var out struct {
		store.Alert
		Knowledge string `json:"knowledge"`
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		al, err := getAuthorizedAlert(ctx, tx, auth.PermAlertsRead, id)
		if err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		store.NameAlert(set.All, &al)
		out.Alert = al
		out.Knowledge, _ = alertKnowledge(set, al)["knowledge"].(string)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedAlert(ctx, tx, auth.PermAlertsManage, id); err != nil {
			return err
		}
		return store.AckAlert(ctx, tx, id, p.UserID)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getAuthorizedAlert resolves the alert under RLS and checks perm at its
// device's site scope; alerts outside the caller's grants surface as
// auth.ErrForbidden, which writeStoreError maps to 404 (same as
// getAuthorizedDevice) so their existence is not revealed.
func getAuthorizedAlert(ctx context.Context, tx pgx.Tx, perm auth.Permission, id uuid.UUID) (store.Alert, error) {
	al, err := store.GetAlert(ctx, tx, id)
	if err != nil {
		return al, err
	}
	if err := requireInTx(ctx, tx, perm, auth.Scope{Type: auth.ScopeSite, ID: al.SiteID}); err != nil {
		return store.Alert{}, err
	}
	return al, nil
}

package api

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func rawOr(v json.RawMessage, def string) json.RawMessage {
	if len(v) == 0 {
		return json.RawMessage(def)
	}
	return v
}

func (s *Server) handleGetInventory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var inv store.Inventory
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id); err != nil {
			return err
		}
		var err error
		inv, err = store.GetInventory(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hw":                  rawOr(inv.HW, "null"),
		"hw_collected_at":     inv.HWCollectedAt,
		"packages":            rawOr(inv.Packages, "[]"),
		"sw_collected_at":     inv.SWCollectedAt,
		"services":            rawOr(inv.Services, "[]"),
		"services_updated_at": inv.ServicesUpdatedAt,
	})
}

// handleRefreshInventory asks a connected agent to re-collect now.
func (s *Server) handleRefreshInventory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		_, err := getAuthorizedDevice(r, tx, auth.PermDevicesManage, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	sent := false
	if s.Gateway != nil {
		sent = s.Gateway.RequestInventoryRefresh(ctx, id)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"requested": sent})
}

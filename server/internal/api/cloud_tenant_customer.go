package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// checkCloudCustomer verifies an optional customer id names a customer of
// this tenant. The lookup runs under RLS: the foreign key alone would
// accept another tenant's customer.
func checkCloudCustomer(ctx context.Context, tx pgx.Tx, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	_, err := store.GetCustomer(ctx, tx, *id)
	if errors.Is(err, store.ErrNotFound) {
		return errBadRequest{"unknown customer"}
	}
	return err
}

// handleSetCloudTenantCustomer assigns a CloudManager tenant to an RMM
// customer, or unassigns it (customer_id null).
func (s *Server) handleSetCloudTenantCustomer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		CustomerID *uuid.UUID `json:"customer_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		if err := checkCloudCustomer(ctx, tx, req.CustomerID); err != nil {
			return err
		}
		name := ""
		if req.CustomerID != nil {
			c, err := store.GetCustomer(ctx, tx, *req.CustomerID)
			if err != nil {
				return err
			}
			name = c.Name
		}
		if err := store.SetCloudTenantCustomer(ctx, tx, id, req.CustomerID); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.customer", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "customer": name})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

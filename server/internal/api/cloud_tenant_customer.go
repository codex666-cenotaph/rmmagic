package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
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
		// Links only connect a customer's own tenants.
		if _, err := store.DeleteCloudTenantLinksAcrossCustomers(ctx, tx, id); err != nil {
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

// handleSetCloudTenantLinks links uses of a tenant's template to tenants
// of the same customer that provide them: {links: {KEY: tenant id | null}}.
// Running stacks get the change by a reconfigure (the worker pushes it),
// and the host firewall opens the provider's ports to the consumer.
func (s *Server) handleSetCloudTenantLinks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Links map[string]*uuid.UUID `json:"links"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Links) == 0 || len(req.Links) > 10 {
		writeError(w, http.StatusBadRequest, "links: name 1-10 uses")
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		spec, _, err := cloud.TenantSpec(ctx, tx, t, false)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(req.Links))
		for k := range req.Links {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		audit := map[string]string{}
		for _, key := range keys {
			target := req.Links[key]
			use, ok := spec.Use(key)
			if !ok {
				return errBadRequest{key + " is not a link of this tenant's template"}
			}
			if target != nil {
				if *target == t.ID {
					return errBadRequest{"a tenant can't be linked to itself"}
				}
				pt, _, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudRead, *target, false)
				if errors.Is(err, store.ErrNotFound) {
					return errBadRequest{"unknown tenant for " + use.Label}
				}
				if err != nil {
					return err
				}
				if !cloud.SameCustomer(t, pt) {
					return errBadRequest{"links connect tenants of the same customer: assign both to it first"}
				}
				pspec, _, err := cloud.TenantSpec(ctx, tx, pt, false)
				if err != nil {
					return err
				}
				if _, ok := pspec.Provide(use.Provides); !ok {
					return errBadRequest{pt.DisplayName + " doesn't provide " + use.Provides}
				}
				audit[key] = pt.Name
			} else {
				audit[key] = ""
			}
			if err := store.SetCloudTenantLink(ctx, tx, p.TenantID, t.ID, key, target); err != nil {
				return err
			}
		}
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+audit[k])
		}
		return recordAudit(ctx, tx, "cloud.tenant.links", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "links": strings.Join(parts, " ")})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// cloudCustomerSettingsJSON is what a customer's tenants share.
type cloudCustomerSettingsJSON struct {
	CustomerID   uuid.UUID `json:"customer_id"`
	CustomerName string    `json:"customer_name"`
	Domain       string    `json:"domain"`
	AdminEmail   string    `json:"admin_email"`
}

func toCloudCustomerSettingsJSON(c store.CloudCustomerSettings) cloudCustomerSettingsJSON {
	return cloudCustomerSettingsJSON{CustomerID: c.CustomerID, CustomerName: c.CustomerName,
		Domain: c.Domain, AdminEmail: c.AdminEmail}
}

// handleListCloudCustomerSettings lists the customers with CloudManager
// settings.
func (s *Server) handleListCloudCustomerSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []cloudCustomerSettingsJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		list, err := store.ListCloudCustomerSettings(ctx, tx)
		for _, c := range list {
			// A customer- or site-scoped principal sees only its own customers.
			if requireInTx(ctx, tx, auth.PermCloudRead, auth.Scope{Type: auth.ScopeCustomer, ID: c.CustomerID}) != nil {
				continue
			}
			out = append(out, toCloudCustomerSettingsJSON(c))
		}
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"customers": out})
}

func (s *Server) handleGetCloudCustomerSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudCustomerSettingsJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireInTx(ctx, tx, auth.PermCloudRead, auth.Scope{Type: auth.ScopeCustomer, ID: id}); err != nil {
			return err
		}
		c, err := store.GetCloudCustomerSettings(ctx, tx, id)
		out = toCloudCustomerSettingsJSON(c)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSetCloudCustomerSettings stores a customer's shared settings:
// the domain its tenants live under and the admin email new tenants get.
// Deployed stacks see the domain as CUSTOMER_DOMAIN (pushed by a
// reconfigure where the template uses it).
func (s *Server) handleSetCloudCustomerSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Domain     string `json:"domain"`
		AdminEmail string `json:"admin_email"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(req.Domain)), ".")
	req.AdminEmail = strings.TrimSpace(req.AdminEmail)
	if req.Domain != "" {
		d, err := cloud.NormalizeHostname(req.Domain)
		if err != nil || !strings.Contains(d, ".") {
			writeError(w, http.StatusBadRequest, "domain must be a domain name like customer.example")
			return
		}
		req.Domain = d
	}
	if req.AdminEmail != "" && (!cloud.EmailRe.MatchString(req.AdminEmail) || len(req.AdminEmail) > 256 ||
		strings.ContainsAny(req.AdminEmail, `'\`)) {
		writeError(w, http.StatusBadRequest, "admin email must be a valid email address")
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireInTx(ctx, tx, auth.PermCloudManage, auth.Scope{Type: auth.ScopeCustomer, ID: id}); err != nil {
			return err
		}
		c, err := store.GetCloudCustomerSettings(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := store.SetCloudCustomerSettings(ctx, tx, p.TenantID, store.CloudCustomerSettings{
			CustomerID: id, Domain: req.Domain, AdminEmail: req.AdminEmail}); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.customer.settings", "customer", id,
			map[string]any{"name": c.CustomerName, "domain": req.Domain, "admin_email": req.AdminEmail})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

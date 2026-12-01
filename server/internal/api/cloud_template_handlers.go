package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Environment template library. A template is the setup a customer
// environment (cloud tenant) is deployed from: compose stack, ports,
// variables and post-install hook. Reading needs cloud.read; changing the
// library needs a tenant-wide cloud.manage grant, like Cloud Settings,
// because a template's compose file and hook run as root on every cloud
// server a tenant is deployed to.

type cloudTemplateJSON struct {
	ID          uuid.UUID `json:"id"`
	BuiltinKey  *string   `json:"builtin_key"`
	Version     int       `json:"version"`
	TenantCount int       `json:"tenant_count"`
	cloud.Template
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toCloudTemplateJSON(st store.CloudTemplate) (cloudTemplateJSON, error) {
	t, err := cloud.FromStore(st)
	if err != nil {
		return cloudTemplateJSON{}, err
	}
	return cloudTemplateJSON{
		ID: st.ID, BuiltinKey: st.BuiltinKey, Version: st.Version, TenantCount: st.TenantCount,
		Template: t, CreatedAt: st.CreatedAt, UpdatedAt: st.UpdatedAt,
	}, nil
}

func (s *Server) handleListCloudTemplates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []cloudTemplateJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := cloud.EnsureBuiltinTemplates(ctx, tx, p.TenantID); err != nil {
			return err
		}
		list, err := store.ListCloudTemplates(ctx, tx)
		if err != nil {
			return err
		}
		for _, st := range list {
			j, err := toCloudTemplateJSON(st)
			if err != nil {
				return err
			}
			out = append(out, j)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out, "builtins": cloud.Builtins()})
}

func (s *Server) handleGetCloudTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudTemplateJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		st, err := store.GetCloudTemplate(ctx, tx, id)
		if err != nil {
			return err
		}
		out, err = toCloudTemplateJSON(st)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type cloudTemplateReq struct {
	cloud.Template
	// FromBuiltin creates the template from a built-in definition (slug
	// and name may still be given to override the built-in's).
	FromBuiltin string `json:"from_builtin"`
}

func (s *Server) handleCreateCloudTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !p.HasTenantWide(auth.PermCloudManage) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	var req cloudTemplateReq
	if !decodeJSON(w, r, &req) {
		return
	}
	tpl := req.Template
	var builtinKey *string
	if req.FromBuiltin != "" {
		b, ok := cloud.BuiltinByKey(req.FromBuiltin)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown built-in template")
			return
		}
		slug, name := strings.TrimSpace(tpl.Slug), strings.TrimSpace(tpl.Name)
		tpl = b.Template
		if slug != "" {
			tpl.Slug = slug
		}
		if name != "" {
			tpl.Name = name
		}
		key := b.Key
		builtinKey = &key
	}
	if err := tpl.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	in, err := cloud.ToStore(tpl, builtinKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	var id uuid.UUID
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if free, err := store.CloudTemplateSlugFree(ctx, tx, tpl.Slug); err != nil {
			return err
		} else if !free {
			return errCloudConflict{"a template with this slug already exists"}
		}
		if id, err = store.CreateCloudTemplate(ctx, tx, p.TenantID, in); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.template.create", "cloud_template", id,
			map[string]any{"slug": tpl.Slug, "name": tpl.Name, "from_builtin": req.FromBuiltin})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleUpdateCloudTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !p.HasTenantWide(auth.PermCloudManage) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req cloud.Template
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	in, err := cloud.ToStore(req, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	var version int
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cur, err := store.GetCloudTemplate(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.Slug != req.Slug {
			if free, err := store.CloudTemplateSlugFree(ctx, tx, req.Slug); err != nil {
				return err
			} else if !free {
				return errCloudConflict{"a template with this slug already exists"}
			}
		}
		if err := store.UpdateCloudTemplate(ctx, tx, id, in); err != nil {
			return err
		}
		version = cur.Version + 1
		return recordAudit(ctx, tx, "cloud.template.update", "cloud_template", id,
			map[string]any{"slug": req.Slug, "name": req.Name, "version": version, "tenants": cur.TenantCount})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version})
}

func (s *Server) handleDeleteCloudTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !p.HasTenantWide(auth.PermCloudManage) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cur, err := store.GetCloudTemplate(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := store.DeleteCloudTemplate(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.template.delete", "cloud_template", id,
			map[string]any{"slug": cur.Slug, "name": cur.Name})
	})
	if errors.Is(err, store.ErrTemplateInUse) {
		writeError(w, http.StatusConflict, "the template is used by tenants; deprovision and delete them first")
		return
	}
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

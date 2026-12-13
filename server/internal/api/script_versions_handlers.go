package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Script version history: every edit keeps the version it replaces, up to
// the tenant's keep_versions per script. Restoring a version saves its
// content as a new version, so the history only ever grows forward.

type scriptVersionJSON struct {
	Version     int             `json:"version"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Category    string          `json:"category"`
	Tags        []string        `json:"tags"`
	Language    string          `json:"language"`
	Body        string          `json:"body"`
	Parameters  json.RawMessage `json:"parameters"`
	Author      string          `json:"author"`
	WrittenAt   time.Time       `json:"written_at"`
	ReplacedAt  *time.Time      `json:"replaced_at,omitempty"`
}

func (s *Server) handleListScriptVersions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var (
		cur      store.Script
		author   string
		versions []store.ScriptVersion
		keep     int
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if cur, err = store.GetScript(ctx, tx, id); err != nil {
			return err
		}
		if author, err = store.ScriptAuthorEmail(ctx, tx, id); err != nil {
			return err
		}
		if versions, err = store.ListScriptVersions(ctx, tx, id); err != nil {
			return err
		}
		keep, err = store.GetScriptKeepVersions(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	tags := cur.Tags
	if tags == nil {
		tags = []string{}
	}
	out := struct {
		Current      scriptVersionJSON   `json:"current"`
		Versions     []scriptVersionJSON `json:"versions"`
		KeepVersions int                 `json:"keep_versions"`
	}{
		Current: scriptVersionJSON{
			Version: cur.Version, Name: cur.Name, Description: cur.Description, Category: cur.Category,
			Tags: tags, Language: cur.Language, Body: cur.Body, Parameters: cur.Parameters,
			Author: author, WrittenAt: cur.UpdatedAt,
		},
		Versions:     []scriptVersionJSON{},
		KeepVersions: keep,
	}
	for _, v := range versions {
		rep := v.ReplacedAt
		vt := v.Tags
		if vt == nil {
			vt = []string{}
		}
		out.Versions = append(out.Versions, scriptVersionJSON{
			Version: v.Version, Name: v.Name, Description: v.Description, Category: v.Category,
			Tags: vt, Language: v.Language, Body: v.Body, Parameters: v.Parameters,
			Author: v.AuthorEmail, WrittenAt: v.WrittenAt, ReplacedAt: &rep,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRestoreScriptVersion(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermScriptsManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || version < 1 {
		writeError(w, http.StatusBadRequest, "invalid version")
		return
	}
	var newVersion int
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cur, err := store.GetScript(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.ArchivedAt != nil {
			return errBadRequest{"archived scripts can't be restored to an earlier version"}
		}
		v, err := store.GetScriptVersion(ctx, tx, id, version)
		if errors.Is(err, store.ErrNotFound) {
			return errBadRequest{fmt.Sprintf("version %d is not in this script's history", version)}
		}
		if err != nil {
			return err
		}
		tags := v.Tags
		if tags == nil {
			tags = []string{}
		}
		if err := store.UpdateScript(ctx, tx, id, p.UserID, v.Name, v.Description, &v.Category, tags,
			v.Language, v.Body, v.Parameters); err != nil {
			return err
		}
		newVersion = cur.Version + 1
		return recordAudit(ctx, tx, "script.restore", "script", id,
			map[string]any{"name": v.Name, "restored_version": version, "new_version": newVersion})
	})
	var br errBadRequest
	if errors.As(err, &br) {
		writeError(w, http.StatusBadRequest, br.msg)
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": newVersion})
}

type scriptVersionSettingsJSON struct {
	KeepVersions int `json:"keep_versions"`
	Min          int `json:"min"`
	Max          int `json:"max"`
}

func scriptVersionSettings(keep int) scriptVersionSettingsJSON {
	return scriptVersionSettingsJSON{KeepVersions: keep, Min: store.MinScriptKeepVersions, Max: store.MaxScriptKeepVersions}
}

func (s *Server) handleGetScriptVersionSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var keep int
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		keep, err = store.GetScriptKeepVersions(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, scriptVersionSettings(keep))
}

func (s *Server) handleUpdateScriptVersionSettings(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermTenantManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		KeepVersions *int `json:"keep_versions"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.KeepVersions == nil || *req.KeepVersions < store.MinScriptKeepVersions || *req.KeepVersions > store.MaxScriptKeepVersions {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("keep_versions must be between %d and %d",
			store.MinScriptKeepVersions, store.MaxScriptKeepVersions))
		return
	}
	keep := *req.KeepVersions
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.SaveScriptKeepVersions(ctx, tx, p.TenantID, keep); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "settings.script_versions.update", "tenant", p.TenantID,
			map[string]any{"keep_versions": keep})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, scriptVersionSettings(keep))
}

package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// ScreenConnectPlaceholder in the URL template is replaced by the device's
// name in ScreenConnect (its hostname) when the dashboard builds the link.
const ScreenConnectPlaceholder = "{$INVENTORY_NUMBER}"

type remoteAccessJSON struct {
	ScreenConnectURL     string `json:"screenconnect_url"`
	ScreenConnectDefault string `json:"screenconnect_url_default"`
	Placeholder          string `json:"placeholder"`
}

// handleGetRemoteAccess returns the remote-access settings. Readable by
// anyone who can see devices: the dashboard needs the template to render
// the remote control button.
func (s *Server) handleGetRemoteAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var u string
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		u, err = store.GetScreenConnectURL(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, remoteAccessJSON{
		ScreenConnectURL: u, ScreenConnectDefault: store.DefaultScreenConnectURL,
		Placeholder: ScreenConnectPlaceholder,
	})
}

// validScreenConnectURL accepts "" (disabled) or an absolute http(s) URL
// containing the placeholder.
func validScreenConnectURL(u string) string {
	if u == "" {
		return ""
	}
	if len(u) > 2048 {
		return "URL is too long"
	}
	if !strings.Contains(u, ScreenConnectPlaceholder) {
		return "URL must contain " + ScreenConnectPlaceholder + " where the device name goes"
	}
	parsed, err := url.Parse(strings.ReplaceAll(u, ScreenConnectPlaceholder, "x"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "URL must be an absolute http(s) URL"
	}
	return ""
}

func (s *Server) handleUpdateRemoteAccess(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermTenantManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		ScreenConnectURL string `json:"screenconnect_url"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.ScreenConnectURL = strings.TrimSpace(req.ScreenConnectURL)
	if msg := validScreenConnectURL(req.ScreenConnectURL); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.SaveScreenConnectURL(ctx, tx, p.TenantID, req.ScreenConnectURL); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "settings.remote_access.update", "tenant", p.TenantID,
			map[string]any{"screenconnect_url": req.ScreenConnectURL})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

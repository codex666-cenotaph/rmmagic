package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/winget"
)

// appPackageReq is the create/update body for a centrally-managed app
// package. InstallMethod picks what the install job does:
//   - "packages" (default): install Packages with the OS package manager;
//   - "script": run library script ScriptID with ScriptParameters (merged
//     over the script's defaults), e.g. a vendor installer;
//   - "winget" (Windows): install Winget with winget. The server generates
//     Install/Update/Uninstall PowerShell scripts in the script library
//     and rules run the install one.
//
// DetectionMethod / DetectionNames say how inventory proves the app is
// installed (store.Detect*). For package installs empty names mean "detect
// by the install package names"; script installs must name what to find.
type appPackageReq struct {
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	OS               string            `json:"os"`
	InstallMethod    string            `json:"install_method"`
	Packages         []string          `json:"packages"`
	ScriptID         *uuid.UUID        `json:"script_id"`
	ScriptParameters map[string]string `json:"script_parameters"`
	DetectionMethod  string            `json:"detection_method"`
	DetectionNames   []string          `json:"detection_names"`
	TimeoutS         int               `json:"timeout_s"`
	Winget           *wingetReq        `json:"winget"`
}

// wingetReq is the winget package of an install_method winget package.
type wingetReq struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Scope   string `json:"scope"`
}

func (w *wingetReq) spec() winget.Spec {
	return winget.Spec{ID: w.ID, Name: w.Name, Version: w.Version, Scope: w.Scope}
}

// wingetScriptCategory is the script library category of generated
// winget scripts.
const wingetScriptCategory = "App deployment"

const (
	maxDetectionNameLen = 200
	maxScriptParamLen   = 4096
)

// validateAppPackageReq checks everything that needs no database and
// returns the detection JSON to store plus an error message (empty on
// success). Script installs are resolved in-transaction by
// resolveAppInstall.
func validateAppPackageReq(req *appPackageReq) (detection json.RawMessage, msg string) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 120 {
		return nil, "name required (max 120 chars)"
	}
	switch req.OS {
	case "linux", "windows", "darwin":
	default:
		return nil, "os must be linux, windows, or darwin"
	}
	if req.InstallMethod == "" {
		req.InstallMethod = store.InstallPackages
	}
	switch req.InstallMethod {
	case store.InstallPackages:
		if len(req.Packages) == 0 {
			return nil, "at least one package is required"
		}
		if len(req.Packages) > maxPackagesPerJob {
			return nil, "too many packages"
		}
		for _, name := range req.Packages {
			if !packageNameRe.MatchString(name) {
				return nil, "invalid package name: " + name
			}
		}
		if req.ScriptID != nil || len(req.ScriptParameters) > 0 {
			return nil, "script_id/script_parameters only apply to install_method script"
		}
		if req.Winget != nil {
			return nil, "winget only applies to install_method winget"
		}
	case store.InstallScript:
		if req.ScriptID == nil || *req.ScriptID == uuid.Nil {
			return nil, "script_id is required for install_method script"
		}
		if len(req.Packages) > 0 {
			return nil, "packages only apply to install_method packages"
		}
		for k, v := range req.ScriptParameters {
			if len(v) > maxScriptParamLen {
				return nil, "script parameter " + k + " is too long"
			}
		}
		if req.Winget != nil {
			return nil, "winget only applies to install_method winget"
		}
	case store.InstallWinget:
		if req.OS != "windows" {
			return nil, "winget packages are for windows"
		}
		if req.Winget == nil {
			return nil, "winget (the package id) is required for install_method winget"
		}
		if len(req.Packages) > 0 || req.ScriptID != nil || len(req.ScriptParameters) > 0 {
			return nil, "packages/script_id/script_parameters don't apply to install_method winget"
		}
		spec := req.Winget.spec()
		if err := spec.Validate(); err != nil {
			return nil, err.Error()
		}
		if len(spec.Name) > 120 || strings.ContainsFunc(spec.Name, unicode.IsControl) {
			return nil, "invalid winget package name"
		}
		*req.Winget = wingetReq{ID: spec.ID, Name: spec.Name, Version: spec.Version, Scope: spec.Scope}
		// Installed apps show up in inventory under their display name,
		// which is what the catalog calls them.
		if req.DetectionMethod == "" && len(req.DetectionNames) == 0 {
			req.DetectionMethod = store.DetectPackageContains
			req.DetectionNames = []string{spec.Name}
		}
	default:
		return nil, "install_method must be packages, script or winget"
	}

	if req.DetectionMethod == "" {
		req.DetectionMethod = store.DetectPackageName
	}
	names := []string{}
	for _, n := range req.DetectionNames {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	if len(names) > maxPackagesPerJob {
		return nil, "too many detection names"
	}
	switch req.DetectionMethod {
	case store.DetectPackageName:
		for _, name := range names {
			if !packageNameRe.MatchString(name) {
				return nil, "invalid detection name: " + name
			}
		}
	case store.DetectPackageContains, store.DetectServiceContains:
		for _, name := range names {
			if len(name) > maxDetectionNameLen || strings.ContainsFunc(name, unicode.IsControl) {
				return nil, "invalid detection name: " + name
			}
		}
	default:
		return nil, "detection_method must be package_name, package_contains or service_contains"
	}
	if req.InstallMethod != store.InstallPackages && len(names) == 0 {
		// Nothing to fall back on: without detection a rule would rerun
		// the installer forever.
		return nil, "script installs need detection names (what proves the app is installed)"
	}
	detection, _ = json.Marshal(store.AppDetection{Method: req.DetectionMethod, Names: names})
	return detection, ""
}

// errAppPackage carries a 400 message out of a transaction.
type errAppPackage struct{ msg string }

func (e errAppPackage) Error() string { return e.msg }

// resolveAppInstall builds the install JSON. Script installs are checked
// against the library: the script must be live, runnable on the package
// OS, and have every required parameter. Binding a script to rules runs it
// unattended anywhere in the tenant, so the caller must hold
// scripts.execute tenant-wide.
//
// prev is the package's current install (nil on create): winget packages
// regenerate the scripts they already own instead of adding new ones.
func resolveAppInstall(ctx context.Context, tx pgx.Tx, p *auth.Principal, req *appPackageReq, prev *store.AppInstall) (json.RawMessage, error) {
	if req.InstallMethod == store.InstallPackages {
		install, _ := json.Marshal(store.AppInstall{Method: store.InstallPackages, Packages: req.Packages})
		return install, nil
	}
	if req.InstallMethod == store.InstallWinget {
		return resolveWingetInstall(ctx, tx, p, req, prev)
	}
	if !p.HasTenantWide(auth.PermScriptsExecute) {
		return nil, errAppPackage{"script-based packages require the scripts.execute permission tenant-wide"}
	}
	sc, err := store.GetScript(ctx, tx, *req.ScriptID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && sc.ArchivedAt != nil) {
		return nil, errAppPackage{"script not found"}
	}
	if err != nil {
		return nil, err
	}
	if !store.ScriptLanguageFits(sc.Language, req.OS) {
		return nil, errAppPackage{fmt.Sprintf("a %s script can't run on %s devices", sc.Language, req.OS)}
	}
	_, unknown, missing := store.ResolveScriptParams(sc.Parameters, req.ScriptParameters)
	if len(unknown) > 0 {
		return nil, errAppPackage{"unknown script parameter(s): " + strings.Join(unknown, ", ")}
	}
	if len(missing) > 0 {
		return nil, errAppPackage{"missing required script parameter(s): " + strings.Join(missing, ", ")}
	}
	params := req.ScriptParameters
	if params == nil {
		params = map[string]string{}
	}
	install, _ := json.Marshal(store.AppInstall{Method: store.InstallScript, ScriptID: req.ScriptID, Parameters: params})
	return install, nil
}

// resolveWingetInstall writes the package's Install, Update and Uninstall
// scripts to the script library and returns the install JSON. Scripts the
// package already owns are updated in place (keeping their ids and
// history); missing or archived ones are created anew.
func resolveWingetInstall(ctx context.Context, tx pgx.Tx, p *auth.Principal, req *appPackageReq, prev *store.AppInstall) (json.RawMessage, error) {
	if !p.HasTenantWide(auth.PermScriptsExecute) || !p.HasTenantWide(auth.PermScriptsManage) {
		return nil, errAppPackage{"winget packages require the scripts.manage and scripts.execute permissions tenant-wide"}
	}
	spec := req.Winget.spec()
	var owned [3]*uuid.UUID
	if prev != nil && prev.Method == store.InstallWinget {
		owned = [3]*uuid.UUID{prev.ScriptID, prev.UpdateScriptID, prev.UninstallScriptID}
	}
	var ids [3]*uuid.UUID
	for i, action := range winget.Actions {
		body, err := winget.Script(action, spec)
		if err != nil {
			return nil, errAppPackage{err.Error()}
		}
		name := winget.ScriptName(action, req.Name)
		desc := winget.ScriptDescription(action, spec)
		tags := []string{"winget"}
		if t := winget.Tag(spec.ID); t != "" && t != "winget" {
			tags = append(tags, t)
			sort.Strings(tags) // as normalizeTags stores them
		}
		id, err := saveGeneratedScript(ctx, tx, p, owned[i], name, desc, tags, body)
		if err != nil {
			return nil, err
		}
		ids[i] = &id
	}
	install, _ := json.Marshal(store.AppInstall{
		Method: store.InstallWinget, ScriptID: ids[0], Parameters: map[string]string{},
		Winget:         &store.WingetInstall{ID: spec.ID, Name: spec.Name, Version: spec.Version, Scope: spec.Scope},
		UpdateScriptID: ids[1], UninstallScriptID: ids[2],
	})
	return install, nil
}

// saveGeneratedScript updates script *existing when it is still live and
// differs, or creates the script, and returns its id.
func saveGeneratedScript(ctx context.Context, tx pgx.Tx, p *auth.Principal, existing *uuid.UUID,
	name, desc string, tags []string, body string) (uuid.UUID, error) {
	const lang = "powershell"
	params := json.RawMessage("[]")
	if existing != nil {
		sc, err := store.GetScript(ctx, tx, *existing)
		switch {
		case err == nil && sc.ArchivedAt == nil:
			if sc.Name == name && sc.Description == desc && sc.Body == body && sc.Language == lang {
				return sc.ID, nil
			}
			category := wingetScriptCategory
			if err := store.UpdateScript(ctx, tx, sc.ID, p.UserID, name, desc, &category, tags, lang, body, params); err != nil {
				return uuid.Nil, err
			}
			return sc.ID, recordAudit(ctx, tx, "script.update", "script", sc.ID,
				map[string]any{"name": name, "generated_by": "winget"})
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return uuid.Nil, err
		}
	}
	id, err := store.CreateScript(ctx, tx, p.TenantID, p.UserID, name, desc, wingetScriptCategory, tags, lang, body, params)
	if err != nil {
		return uuid.Nil, err
	}
	return id, recordAudit(ctx, tx, "script.create", "script", id,
		map[string]any{"name": name, "generated_by": "winget"})
}

func writeAppPackageError(w http.ResponseWriter, err error) {
	var e errAppPackage
	if errors.As(err, &e) {
		writeError(w, http.StatusBadRequest, e.msg)
		return
	}
	writeStoreError(w, err)
}

// withScriptNames fills ScriptName for script-based packages.
func withScriptNames(ctx context.Context, tx pgx.Tx, pkgs []store.AppPackage) error {
	for i := range pkgs {
		in, err := store.ParseAppInstall(pkgs[i].Install)
		if err != nil || !in.RunsScript() || in.ScriptID == nil {
			continue
		}
		sc, err := store.GetScript(ctx, tx, *in.ScriptID)
		if errors.Is(err, store.ErrNotFound) {
			pkgs[i].ScriptName = "(deleted script)"
			continue
		}
		if err != nil {
			return err
		}
		pkgs[i].ScriptName = sc.Name
		if sc.ArchivedAt != nil {
			pkgs[i].ScriptName += " (archived)"
		}
	}
	return nil
}

func (s *Server) handleListAppPackages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	includeArchived := r.URL.Query().Get("archived") == "true"
	var pkgs []store.AppPackage
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if pkgs, err = store.ListAppPackages(ctx, tx, includeArchived); err != nil {
			return err
		}
		return withScriptNames(ctx, tx, pkgs)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

func (s *Server) handleGetAppPackage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var pkg store.AppPackage
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if pkg, err = store.GetAppPackage(ctx, tx, id); err != nil {
			return err
		}
		one := []store.AppPackage{pkg}
		if err := withScriptNames(ctx, tx, one); err != nil {
			return err
		}
		pkg = one[0]
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pkg)
}

func (s *Server) handleCreateAppPackage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req appPackageReq
	if !decodeJSON(w, r, &req) {
		return
	}
	detection, msg := validateAppPackageReq(&req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if req.TimeoutS <= 0 {
		req.TimeoutS = 600
	}
	if req.TimeoutS > 86400 {
		writeError(w, http.StatusBadRequest, "timeout_s must be at most 86400")
		return
	}
	pkg := store.AppPackage{
		Name: req.Name, Description: req.Description, OS: req.OS,
		Detection: detection, TimeoutS: req.TimeoutS,
	}
	var id uuid.UUID
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if pkg.Install, err = resolveAppInstall(ctx, tx, p, &req, nil); err != nil {
			return err
		}
		id, err = store.CreateAppPackage(ctx, tx, p.TenantID, pkg, &p.UserID)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "app_package.create", "app_package", id,
			map[string]any{"name": req.Name, "os": req.OS, "install_method": req.InstallMethod,
				"packages": req.Packages, "script_id": req.ScriptID, "winget": req.Winget})
	})
	if err != nil {
		writeAppPackageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleUpdateAppPackage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req appPackageReq
	if !decodeJSON(w, r, &req) {
		return
	}
	detection, msg := validateAppPackageReq(&req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if req.TimeoutS <= 0 {
		req.TimeoutS = 600
	}
	if req.TimeoutS > 86400 {
		writeError(w, http.StatusBadRequest, "timeout_s must be at most 86400")
		return
	}
	pkg := store.AppPackage{
		ID: id, Name: req.Name, Description: req.Description, OS: req.OS,
		Detection: detection, TimeoutS: req.TimeoutS,
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cur, err := store.GetAppPackage(ctx, tx, id)
		if err != nil {
			return err
		}
		var prev *store.AppInstall
		if in, err := store.ParseAppInstall(cur.Install); err == nil {
			prev = &in
		}
		if pkg.Install, err = resolveAppInstall(ctx, tx, p, &req, prev); err != nil {
			return err
		}
		if err := store.UpdateAppPackage(ctx, tx, pkg); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "app_package.update", "app_package", id,
			map[string]any{"name": req.Name, "os": req.OS, "install_method": req.InstallMethod,
				"script_id": req.ScriptID, "winget": req.Winget})
	})
	if err != nil {
		writeAppPackageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleArchiveAppPackage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.ArchiveAppPackage(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "app_package.archive", "app_package", id, map[string]any{})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleWingetSearch searches the winget community catalog for the app
// package wizard. The catalog is downloaded on first use, so the first
// search can take a few seconds.
func (s *Server) handleWingetSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 100 {
		writeError(w, http.StatusBadRequest, "query too long")
		return
	}
	limit := 25
	if v := r.URL.Query().Get("limit"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &limit); err != nil || limit < 1 || limit > 100 {
			writeError(w, http.StatusBadRequest, "limit must be 1-100")
			return
		}
	}
	pkgs, status, err := s.Winget.Search(r.Context(), q, limit)
	if errors.Is(err, winget.ErrUnavailable) {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if pkgs == nil {
		pkgs = []winget.Package{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs, "catalog": status})
}

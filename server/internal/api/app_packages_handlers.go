package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// appPackageReq is the create/update body for a centrally-managed app
// package. InstallMethod picks what the install job does:
//   - "packages" (default): install Packages with the OS package manager;
//   - "script": run library script ScriptID with ScriptParameters (merged
//     over the script's defaults), e.g. a vendor installer.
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
}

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
	default:
		return nil, "install_method must be packages or script"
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
	if req.InstallMethod == store.InstallScript && len(names) == 0 {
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
func resolveAppInstall(ctx context.Context, tx pgx.Tx, p *auth.Principal, req *appPackageReq) (json.RawMessage, error) {
	if req.InstallMethod == store.InstallPackages {
		install, _ := json.Marshal(store.AppInstall{Method: store.InstallPackages, Packages: req.Packages})
		return install, nil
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
		if err != nil || in.Method != store.InstallScript || in.ScriptID == nil {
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
		if pkg.Install, err = resolveAppInstall(ctx, tx, p, &req); err != nil {
			return err
		}
		id, err = store.CreateAppPackage(ctx, tx, p.TenantID, pkg, &p.UserID)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "app_package.create", "app_package", id,
			map[string]any{"name": req.Name, "os": req.OS, "install_method": req.InstallMethod,
				"packages": req.Packages, "script_id": req.ScriptID})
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
		var err error
		if pkg.Install, err = resolveAppInstall(ctx, tx, p, &req); err != nil {
			return err
		}
		if err := store.UpdateAppPackage(ctx, tx, pkg); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "app_package.update", "app_package", id,
			map[string]any{"name": req.Name, "os": req.OS, "install_method": req.InstallMethod,
				"script_id": req.ScriptID})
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

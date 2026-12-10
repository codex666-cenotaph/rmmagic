package worker

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/winget"
)

const (
	// dueRuleClaims caps deployment rules reconciled per tenant per tick.
	dueRuleClaims = 100
	// deployJobExpiry is the queue window for a reconciliation-created
	// install job: an offline device has this long to come back and run it.
	deployJobExpiry = 24 * time.Hour
)

// reconcileDeployments claims due deployment rules (at most hourly each)
// and, for every device in scope that passes the rule's filters and does
// not already have the app, creates a package_install job. Jobs are
// created in the claiming transaction; delivery to online agents happens
// after commit, mirroring schedule firing.
func (w *Worker) reconcileDeployments(ctx context.Context, tenantID uuid.UUID) error {
	var created []store.PendingJob
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		// Winget packages from before the shared scripts move onto them.
		if n, err := winget.MigratePackages(ctx, tx, tenantID); err != nil {
			return err
		} else if n > 0 {
			w.Log.Info("winget packages moved to the generic scripts", "tenant_id", tenantID, "packages", n)
		}
		rules, err := store.ClaimDueDeploymentRules(ctx, tx, dueRuleClaims)
		if err != nil {
			return err
		}
		for _, rule := range rules {
			jobs, err := w.reconcileRule(ctx, tx, tenantID, rule)
			if err != nil {
				return err
			}
			created = append(created, jobs...)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if w.Gateway != nil {
		for _, j := range created {
			if sent := w.Gateway.DispatchJob(ctx, tenantID, j.DeviceID, j.JobID, j.CommandID); sent {
				_ = w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
					return store.MarkJobSent(ctx, tx, j.JobID)
				})
			}
		}
	}
	return nil
}

func (w *Worker) reconcileRule(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, rule store.DeploymentRule) ([]store.PendingJob, error) {
	pkg, err := store.GetAppPackage(ctx, tx, rule.PackageID)
	if err != nil || pkg.Archived {
		// Package vanished or was archived between claim and read; skip.
		return nil, nil
	}

	install, err := store.ParseAppInstall(pkg.Install)
	if err != nil {
		w.Log.Warn("deployment rule: package has an invalid install spec", "rule_id", rule.ID, "package_id", pkg.ID)
		return nil, nil
	}
	var detection store.AppDetection
	_ = json.Unmarshal(pkg.Detection, &detection)

	// What each install job runs.
	var newJob func(deviceID uuid.UUID, expiresAt time.Time) (uuid.UUID, string, error)
	var inFlight func(deviceID uuid.UUID) (bool, error)
	switch install.Method {
	case store.InstallPackages:
		if len(install.Packages) == 0 {
			w.Log.Warn("deployment rule: package has no install spec", "rule_id", rule.ID, "package_id", pkg.ID)
			return nil, nil
		}
		// Empty detection list means "detect by the install package names".
		if len(detection.Names) == 0 {
			detection = store.AppDetection{Method: store.DetectPackageName, Names: install.Packages}
		}
		spec, _ := json.Marshal(store.PackageSpecJSON{Packages: install.Packages})
		newJob = func(deviceID uuid.UUID, expiresAt time.Time) (uuid.UUID, string, error) {
			return store.CreatePackageJob(ctx, tx, tenantID, deviceID, nil, nil,
				"package_install", pkg.TimeoutS, expiresAt, spec)
		}
		inFlight = func(deviceID uuid.UUID) (bool, error) {
			return store.DeviceHasInstallInFlight(ctx, tx, deviceID, install.Packages)
		}
	case store.InstallScript, store.InstallWinget:
		if install.ScriptID == nil || len(detection.Names) == 0 {
			w.Log.Warn("deployment rule: script package lacks script or detection", "rule_id", rule.ID, "package_id", pkg.ID)
			return nil, nil
		}
		sc, err := store.GetScript(ctx, tx, *install.ScriptID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && sc.ArchivedAt != nil) {
			w.Log.Warn("deployment rule: package script is missing or archived", "rule_id", rule.ID, "package_id", pkg.ID)
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !store.ScriptLanguageFits(sc.Language, pkg.OS) {
			w.Log.Warn("deployment rule: script language doesn't fit package OS", "rule_id", rule.ID, "language", sc.Language, "os", pkg.OS)
			return nil, nil
		}
		// Parameters resolve against the script as it is now, so new
		// defaults apply; a newly required parameter blocks the rule.
		params, _, missing := store.ResolveScriptParams(sc.Parameters, install.Parameters)
		if len(missing) > 0 {
			w.Log.Warn("deployment rule: script parameters missing", "rule_id", rule.ID, "missing", missing)
			return nil, nil
		}
		rawParams, _ := json.Marshal(params)
		scriptID := sc.ID
		newJob = func(deviceID uuid.UUID, expiresAt time.Time) (uuid.UUID, string, error) {
			return store.CreateJob(ctx, tx, tenantID, scriptID, deviceID, nil, nil,
				pkg.TimeoutS, expiresAt, rawParams, sc.Body, sc.Language)
		}
		match := installMatch(install)
		inFlight = func(deviceID uuid.UUID) (bool, error) {
			return store.DeviceHasScriptInstallInFlight(ctx, tx, deviceID, scriptID, match)
		}
	default:
		w.Log.Warn("deployment rule: unknown install method", "rule_id", rule.ID, "method", install.Method)
		return nil, nil
	}

	var filters store.DeploymentFilters
	_ = json.Unmarshal(rule.Filters, &filters)
	var hostRe *regexp.Regexp
	if filters.HostnameRegex != "" {
		hostRe, err = regexp.Compile(filters.HostnameRegex)
		if err != nil {
			w.Log.Warn("deployment rule: invalid hostname_regex", "rule_id", rule.ID, "error", err)
			return nil, nil
		}
	}

	devices, err := store.DevicesInScope(ctx, tx, rule.ScopeType, rule.ScopeID)
	if err != nil {
		return nil, err
	}

	expiresAt := time.Now().Add(deployJobExpiry)
	var created []store.PendingJob
	for _, dev := range devices {
		if !deviceMatchesRule(dev, pkg.OS, filters, hostRe) {
			continue
		}
		// Already installed? Inventory is the source of truth.
		installed, err := deviceHasApp(ctx, tx, dev.ID, detection)
		if err != nil {
			return nil, err
		}
		if installed {
			continue
		}
		// Don't pile on if an install is already queued/running or just
		// succeeded (inventory may not have refreshed yet).
		busy, err := inFlight(dev.ID)
		if err != nil {
			return nil, err
		}
		if busy {
			continue
		}
		jobID, commandID, err := newJob(dev.ID, expiresAt)
		if err != nil {
			return nil, err
		}
		created = append(created, store.PendingJob{JobID: jobID, CommandID: commandID, DeviceID: dev.ID})
	}

	if len(created) > 0 {
		ruleID := rule.ID
		if err := store.InsertAudit(ctx, tx, tenantID, store.AuditEntry{
			ActorType: "system", Action: "deployment_rule.reconcile",
			TargetType: strPtr("deployment_rule"), TargetID: &ruleID,
			Details: mustJSONRaw(map[string]any{
				"rule_name": rule.Name, "package_name": pkg.Name, "jobs_created": len(created),
			}),
		}); err != nil {
			return nil, err
		}
		w.Log.Info("deployment rule reconciled", "rule_id", rule.ID, "name", rule.Name, "jobs", len(created))
	}
	return created, nil
}

// installMatch is the parameter values that tell a package's script runs
// apart: winget packages share the generic scripts and differ in PackageId.
func installMatch(in store.AppInstall) map[string]string {
	if in.Method == store.InstallWinget && in.Parameters[winget.ParamPackageID] != "" {
		return map[string]string{winget.ParamPackageID: in.Parameters[winget.ParamPackageID]}
	}
	return nil
}

// The matching helpers live in the store so the API can report per-device
// deployment status with exactly the reconciler's rules.
func deviceMatchesRule(dev store.Device, packageOS string, f store.DeploymentFilters, hostRe *regexp.Regexp) bool {
	return store.DeviceMatchesRule(dev, packageOS, f, hostRe)
}

func deviceHasApp(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, det store.AppDetection) (bool, error) {
	return store.DeviceHasApp(ctx, tx, deviceID, det)
}

func detectionMatches(have []string, det store.AppDetection) bool {
	return store.DetectionMatches(have, det)
}

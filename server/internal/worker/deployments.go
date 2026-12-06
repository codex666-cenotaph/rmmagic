package worker

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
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
		inFlight = func(deviceID uuid.UUID) (bool, error) {
			return store.DeviceHasScriptInstallInFlight(ctx, tx, deviceID, scriptID)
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

// deviceMatchesRule reports whether a device passes a rule's OS/tag/
// hostname filters. The package OS is mandatory; a rule never offers an
// app to a device of a different platform.
func deviceMatchesRule(dev store.Device, packageOS string, f store.DeploymentFilters, hostRe *regexp.Regexp) bool {
	if !strings.EqualFold(dev.OS, packageOS) {
		return false
	}
	if len(f.Tags) > 0 && !tagsMatch(dev.Tags, f.Tags, f.TagsMatch) {
		return false
	}
	if hostRe != nil && !hostRe.MatchString(dev.Hostname) {
		return false
	}
	return true
}

// tagsMatch implements the any/all semantics over a device's tag set.
func tagsMatch(deviceTags, want []string, mode string) bool {
	has := make(map[string]bool, len(deviceTags))
	for _, t := range deviceTags {
		has[t] = true
	}
	if mode == "all" {
		for _, t := range want {
			if !has[t] {
				return false
			}
		}
		return true
	}
	// default: any
	for _, t := range want {
		if has[t] {
			return true
		}
	}
	return false
}

// deviceHasApp reports whether the device's inventory satisfies the
// detection: every name must match (exactly, for package_name; as a
// case-insensitive substring of a software or service name for the
// *_contains methods). A device with no inventory is treated as not having
// the app, so the rule will offer the install.
func deviceHasApp(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, det store.AppDetection) (bool, error) {
	if len(det.Names) == 0 {
		return false, nil
	}
	inv, err := store.GetInventory(ctx, tx, deviceID)
	if err != nil {
		return false, err
	}
	var have []string
	switch det.Method {
	case store.DetectServiceContains:
		var svcs []store.ServiceState
		if len(inv.Services) > 0 {
			_ = json.Unmarshal(inv.Services, &svcs)
		}
		for _, s := range svcs {
			have = append(have, strings.ToLower(s.Name))
		}
	default:
		var pkgs []store.SoftwarePackage
		if len(inv.Packages) > 0 {
			_ = json.Unmarshal(inv.Packages, &pkgs)
		}
		for _, p := range pkgs {
			have = append(have, strings.ToLower(p.Name))
		}
	}
	if len(have) == 0 {
		return false, nil
	}
	return detectionMatches(have, det), nil
}

// detectionMatches applies the detection to lowercased inventory names.
func detectionMatches(have []string, det store.AppDetection) bool {
	for _, want := range det.Names {
		want = strings.ToLower(want)
		found := false
		for _, h := range have {
			if det.Method == store.DetectPackageName {
				found = h == want
			} else {
				found = strings.Contains(h, want)
			}
			if found {
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

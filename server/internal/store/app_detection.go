package store

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeviceMatchesRule reports whether a device passes a rule's OS/tag/
// hostname filters. The package OS is mandatory; a rule never offers an
// app to a device of a different platform.
func DeviceMatchesRule(dev Device, packageOS string, f DeploymentFilters, hostRe *regexp.Regexp) bool {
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

// DeviceHasApp reports whether the device's inventory satisfies the
// detection: every name must match (exactly, for package_name; as a
// case-insensitive substring of a software or service name for the
// *_contains methods). A device with no inventory is treated as not having
// the app, so the rule will offer the install.
func DeviceHasApp(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, det AppDetection) (bool, error) {
	if len(det.Names) == 0 {
		return false, nil
	}
	inv, err := GetInventory(ctx, tx, deviceID)
	if err != nil {
		return false, err
	}
	var have []string
	switch det.Method {
	case DetectServiceContains:
		var svcs []ServiceState
		if len(inv.Services) > 0 {
			_ = json.Unmarshal(inv.Services, &svcs)
		}
		for _, s := range svcs {
			have = append(have, strings.ToLower(s.Name))
		}
	default:
		var pkgs []SoftwarePackage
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
	return DetectionMatches(have, det), nil
}

// DetectionMatches applies the detection to lowercased inventory names.
func DetectionMatches(have []string, det AppDetection) bool {
	for _, want := range det.Names {
		want = strings.ToLower(want)
		found := false
		for _, h := range have {
			if det.Method == DetectPackageName {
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

// PackageInstallJob is the newest install job of a package on one device.
type PackageInstallJob struct {
	DeviceID   uuid.UUID
	JobID      uuid.UUID
	Status     string
	CreatedAt  time.Time
	FinishedAt *time.Time
	ExitCode   *int
	// Output tail, only for jobs that did not succeed.
	Output string
}

// LatestPackageInstallJobs returns, per device, the newest install job for
// a package: a package_install job naming any of packages, or a run of
// scriptID with (at least) the parameter values in match. Either selector
// may be empty.
func LatestPackageInstallJobs(ctx context.Context, tx pgx.Tx, packages []string, scriptID *uuid.UUID, match map[string]string) (map[uuid.UUID]PackageInstallJob, error) {
	out := map[uuid.UUID]PackageInstallJob{}
	if len(packages) == 0 && scriptID == nil {
		return out, nil
	}
	if packages == nil {
		packages = []string{}
	}
	if match == nil {
		match = map[string]string{}
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (j.device_id)
		       j.device_id, j.id, j.status, j.created_at, j.finished_at, o.exit_code,
		       CASE WHEN j.status IN ('failed', 'timed_out', 'expired')
		            THEN right(coalesce(o.output, ''), 2000) ELSE '' END
		FROM jobs j
		LEFT JOIN job_outputs o ON o.job_id = j.id
		WHERE (j.kind = 'package_install' AND cardinality($1::text[]) > 0 AND j.spec->'packages' ?| $1::text[])
		   OR ($2::uuid IS NOT NULL AND j.kind = 'script' AND j.script_id = $2 AND j.parameters @> $3::jsonb)
		ORDER BY j.device_id, j.created_at DESC`, packages, scriptID, match)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var j PackageInstallJob
		if err := rows.Scan(&j.DeviceID, &j.JobID, &j.Status, &j.CreatedAt, &j.FinishedAt, &j.ExitCode, &j.Output); err != nil {
			return nil, err
		}
		out[j.DeviceID] = j
	}
	return out, rows.Err()
}

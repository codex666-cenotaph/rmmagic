package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/osupdate"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// osUpdateActionID keys the blast-radius confirmation for OS update scans
// and installs (the confirm token is bound to an action ID).
var (
	osUpdateScanActionID    = uuid.NewSHA1(uuid.NameSpaceOID, []byte("rmmagic.os_update.scan"))
	osUpdateInstallActionID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("rmmagic.os_update.install"))
	osUpdateRebootActionID  = uuid.NewSHA1(uuid.NameSpaceOID, []byte("rmmagic.os_update.reboot"))
)

// Overall OS update state of a device, worst first.
const (
	osStateUnsupported = "unsupported"
	osStateNotScanned  = "not_scanned"
	osStateError       = "error"
	osStateSecurity    = "security_updates"
	osStateReboot      = "reboot_required"
	osStateUpdates     = "updates_available"
	osStateUpToDate    = "up_to_date"
)

type deviceOSJSON struct {
	DeviceID     uuid.UUID  `json:"device_id"`
	Hostname     string     `json:"hostname"`
	OS           string     `json:"os"`
	Arch         string     `json:"arch"`
	CustomerName string     `json:"customer_name"`
	SiteName     string     `json:"site_name"`
	Tags         []string   `json:"tags"`
	Online       bool       `json:"online"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	Supported    bool       `json:"supported"`
	// server | workstation | "" — the class policies use (tag override,
	// else detected); DetectedClass is what the OS reported.
	Class         string `json:"class"`
	DetectedClass string `json:"detected_class"`

	OSName    string `json:"os_name"`
	OSVersion string `json:"os_version"`
	OSBuild   string `json:"os_build"`
	Source    string `json:"source"`
	// The newest version the device's own update source offers ("" = it
	// sees nothing newer than what it runs).
	LatestVersion    string `json:"latest_version"`
	UpgradeAvailable bool   `json:"upgrade_available"`
	// The newest build any visible device on the same OS version reports;
	// BehindFleet is set when this device's build is older.
	FleetLatestBuild string `json:"fleet_latest_build"`
	BehindFleet      bool   `json:"behind_fleet"`

	PendingCount   int        `json:"pending_count"`
	SecurityCount  int        `json:"security_count"`
	RebootRequired bool       `json:"reboot_required"`
	Error          string     `json:"error"`
	ScannedAt      *time.Time `json:"scanned_at"`

	LastInstallAt     *time.Time `json:"last_install_at"`
	LastInstallStatus string     `json:"last_install_status"`
	LastInstallCount  int        `json:"last_install_count"`
	LastRebootAt      *time.Time `json:"last_reboot_at"`

	ScanInFlight    bool   `json:"scan_in_flight"`
	InstallInFlight bool   `json:"install_in_flight"`
	RebootInFlight  bool   `json:"reboot_in_flight"`
	State           string `json:"state"`
}

func toDeviceOSJSON(d store.Device, st *store.DeviceOSStatus, busy map[string]bool) deviceOSJSON {
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	j := deviceOSJSON{
		DeviceID: d.ID, Hostname: d.Hostname, OS: d.OS, Arch: d.Arch,
		CustomerName: d.CustomerName, SiteName: d.SiteName, Tags: tags,
		Online:     d.Status == "active" && d.LastSeenAt != nil && time.Since(*d.LastSeenAt) < onlineWindow,
		LastSeenAt: d.LastSeenAt, Supported: osupdate.Supported(d.OS),
		ScanInFlight: busy[osupdate.ActionScan], InstallInFlight: busy[osupdate.ActionInstall],
		RebootInFlight: busy[osupdate.ActionReboot],
	}
	detected := ""
	if st != nil {
		detected = st.DetectedClass
		j.DetectedClass = st.DetectedClass
		j.OSName, j.OSVersion, j.OSBuild = st.OSName, st.OSVersion, st.OSBuild
		j.Source = st.Source
		j.LatestVersion, j.UpgradeAvailable = st.LatestVersion, st.UpgradeAvailable
		j.PendingCount, j.SecurityCount = st.PendingCount, st.SecurityCount
		j.RebootRequired, j.Error, j.ScannedAt = st.RebootRequired, st.Error, st.ScannedAt
		j.LastInstallAt, j.LastInstallStatus, j.LastInstallCount = st.LastInstallAt, st.LastInstallStatus, st.LastInstallCount
		j.LastRebootAt = st.LastRebootAt
	}
	j.Class = osupdate.EffectiveClass(tags, detected)
	j.State = osState(j)
	return j
}

func osState(j deviceOSJSON) string {
	switch {
	case !j.Supported:
		return osStateUnsupported
	case j.ScannedAt == nil && j.Error != "":
		return osStateError
	case j.ScannedAt == nil:
		return osStateNotScanned
	case j.SecurityCount > 0:
		return osStateSecurity
	case j.RebootRequired:
		return osStateReboot
	case j.PendingCount > 0 || j.UpgradeAvailable:
		return osStateUpdates
	case j.Error != "":
		return osStateError
	}
	return osStateUpToDate
}

// osVersionJSON summarizes one OS version line across the fleet.
type osVersionJSON struct {
	OSName      string `json:"os_name"`
	OSVersion   string `json:"os_version"`
	LatestBuild string `json:"latest_build"`
	Devices     int    `json:"devices"`
	Behind      int    `json:"behind"`
}

// applyFleetBuilds fills FleetLatestBuild/BehindFleet: per OS name and
// version, the newest build any of the devices reports.
func applyFleetBuilds(list []deviceOSJSON) []osVersionJSON {
	type key struct{ name, version string }
	latest := map[key]string{}
	count := map[key]int{}
	for _, d := range list {
		if d.OSBuild == "" {
			continue
		}
		k := key{d.OSName, d.OSVersion}
		count[k]++
		if cur, ok := latest[k]; !ok || compareBuild(d.OSBuild, cur) > 0 {
			latest[k] = d.OSBuild
		}
	}
	behind := map[key]int{}
	for i := range list {
		d := &list[i]
		if d.OSBuild == "" {
			continue
		}
		k := key{d.OSName, d.OSVersion}
		d.FleetLatestBuild = latest[k]
		if compareBuild(d.OSBuild, latest[k]) < 0 {
			d.BehindFleet = true
			behind[k]++
		}
	}
	out := make([]osVersionJSON, 0, len(latest))
	for k, b := range latest {
		out = append(out, osVersionJSON{OSName: k.name, OSVersion: k.version,
			LatestBuild: b, Devices: count[k], Behind: behind[k]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OSName != out[j].OSName {
			return out[i].OSName < out[j].OSName
		}
		return compareBuild(out[i].OSVersion, out[j].OSVersion) > 0
	})
	return out
}

// compareBuild orders build strings naturally: runs of digits compare as
// numbers, everything else as text ("22631.4602" < "22631.4751",
// "5.15.0-105" < "5.15.0-112", "23F79" < "23G93").
func compareBuild(a, b string) int {
	pa, pb := buildParts(a), buildParts(b)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, y := pa[i], pb[i]
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
		case x != y:
			return strings.Compare(x, y)
		}
	}
	return len(pa) - len(pb)
}

func buildParts(s string) []string {
	var parts []string
	cur := ""
	digit := false
	for _, r := range s {
		isDigit := unicode.IsDigit(r)
		if !isDigit && !unicode.IsLetter(r) {
			if cur != "" {
				parts = append(parts, cur)
			}
			cur = ""
			continue
		}
		if cur != "" && isDigit != digit {
			parts = append(parts, cur)
			cur = ""
		}
		cur += string(r)
		digit = isDigit
	}
	if cur != "" {
		parts = append(parts, cur)
	}
	return parts
}

// handleListOSUpdates is the fleet view: every visible device's OS name,
// version and build, the newest version available to it, and its pending
// updates, plus a per-OS-version summary.
func (s *Server) handleListOSUpdates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var list []deviceOSJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		statuses, err := store.ListDeviceOSStatus(ctx, tx)
		if err != nil {
			return err
		}
		busy, err := store.OSUpdateJobsInFlight(ctx, tx)
		if err != nil {
			return err
		}
		for _, d := range visibleDevices(ctx, tx, p, devices) {
			if d.Status != "active" {
				continue
			}
			var st *store.DeviceOSStatus
			if v, ok := statuses[d.ID]; ok {
				st = &v
			}
			list = append(list, toDeviceOSJSON(d, st, busy[d.ID]))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if list == nil {
		list = []deviceOSJSON{}
	}
	versions := applyFleetBuilds(list)
	summary := map[string]int{"devices": len(list)}
	for _, d := range list {
		summary[d.State]++
		if d.UpgradeAvailable {
			summary["upgrade_available"]++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices": list, "os_versions": versions, "summary": summary,
	})
}

// handleDeviceOSUpdates is one device's OS status with its pending updates
// and recent OS update runs.
func (s *Server) handleDeviceOSUpdates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out deviceOSJSON
	updates := json.RawMessage(`[]`)
	var jobs []jobJSON
	var fleetLatest string
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id)
		if err != nil {
			return err
		}
		var st *store.DeviceOSStatus
		v, err := store.GetDeviceOSStatus(ctx, tx, id)
		switch {
		case err == nil:
			st = &v
			if len(v.Updates) > 0 {
				updates = v.Updates
			}
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		busy, err := store.OSUpdateInFlight(ctx, tx, id)
		if err != nil {
			return err
		}
		out = toDeviceOSJSON(d, st, busy)

		// Newest build on the same OS version among the devices the
		// caller can see.
		if out.OSBuild != "" {
			all, err := store.ListDevices(ctx, tx)
			if err != nil {
				return err
			}
			statuses, err := store.ListDeviceOSStatus(ctx, tx)
			if err != nil {
				return err
			}
			fleetLatest = out.OSBuild
			for _, od := range visibleDevices(ctx, tx, p, all) {
				o, ok := statuses[od.ID]
				if ok && o.OSName == out.OSName && o.OSVersion == out.OSVersion &&
					compareBuild(o.OSBuild, fleetLatest) > 0 {
					fleetLatest = o.OSBuild
				}
			}
		}

		if p.Has(auth.PermScriptsRead) {
			js, err := store.ListDeviceOSUpdateJobs(ctx, tx, id, 20)
			if err != nil {
				return err
			}
			for _, j := range js {
				jobs = append(jobs, toJobJSON(j))
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out.FleetLatestBuild = fleetLatest
	out.BehindFleet = fleetLatest != "" && compareBuild(out.OSBuild, fleetLatest) < 0
	if jobs == nil {
		jobs = []jobJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": out, "updates": updates, "jobs": jobs,
	})
}

type osUpdateRunReq struct {
	DeviceIDs []uuid.UUID `json:"device_ids"`
	// install only
	Include      string `json:"include"`
	AllowUpgrade bool   `json:"allow_upgrade"`
	Reboot       string `json:"reboot"`
	ConfirmToken string `json:"confirm_token"`
}

type osUpdateRunResult struct {
	DeviceID uuid.UUID  `json:"device_id"`
	Hostname string     `json:"hostname"`
	JobID    *uuid.UUID `json:"job_id,omitempty"`
	Skipped  string     `json:"skipped,omitempty"`
}

func (s *Server) handleOSUpdateScan(w http.ResponseWriter, r *http.Request) {
	s.runOSUpdate(w, r, osupdate.ActionScan)
}

func (s *Server) handleOSUpdateInstall(w http.ResponseWriter, r *http.Request) {
	s.runOSUpdate(w, r, osupdate.ActionInstall)
}

// handleOSUpdateReboot restarts devices (e.g. to finish a pending restart
// after updates). Only online devices are restarted, never one mid-install,
// and the request expires within minutes so a device that comes back later
// isn't restarted unexpectedly.
func (s *Server) handleOSUpdateReboot(w http.ResponseWriter, r *http.Request) {
	s.runOSUpdate(w, r, osupdate.ActionReboot)
}

// runOSUpdate queues a scan, an install or a restart on each requested
// device (the device page's buttons send one device). Devices that already
// have the same action queued or running are skipped.
func (s *Server) runOSUpdate(w http.ResponseWriter, r *http.Request, action string) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req osUpdateRunReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.DeviceIDs) == 0 {
		writeError(w, http.StatusBadRequest, "device_ids is required")
		return
	}
	params := osupdate.Params{Action: action}
	timeoutS, expiry, actionID := osupdate.ScanTimeoutS, osupdate.ScanExpiry, osUpdateScanActionID
	if action == osupdate.ActionInstall {
		if req.Include == "" {
			req.Include = osupdate.IncludeAll
		}
		if req.Reboot == "" {
			req.Reboot = osupdate.RebootNever
		}
		if !osupdate.ValidInclude(req.Include) {
			writeError(w, http.StatusBadRequest, "include must be all or security")
			return
		}
		if !osupdate.ValidReboot(req.Reboot) {
			writeError(w, http.StatusBadRequest, "reboot must be never, if_required or always")
			return
		}
		params.Include, params.AllowUpgrade, params.Reboot = req.Include, req.AllowUpgrade, req.Reboot
		timeoutS, expiry, actionID = osupdate.InstallTimeoutS, osupdate.ManualInstallExpiry, osUpdateInstallActionID
	}
	if action == osupdate.ActionReboot {
		timeoutS, expiry, actionID = osupdate.RebootTimeoutS, osupdate.RebootExpiry, osUpdateRebootActionID
	}
	target := store.JobTarget{DeviceIDs: req.DeviceIDs}
	expiresAt := time.Now().Add(expiry)

	var jobs []createdJob
	var results []osUpdateRunResult
	confirmed := true
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := resolveAuthorizedTarget(ctx, tx, target, auth.PermOSUpdatesInstall)
		if err != nil {
			return err
		}
		if len(devices) == 0 {
			return errNoTargetDevices
		}
		if !s.requireBlastRadiusAck(w, p.TenantID, actionID, target, len(devices), req.ConfirmToken) {
			confirmed = false
			return nil
		}
		raw := params.JSON()
		for _, td := range devices {
			dev, err := store.GetDevice(ctx, tx, td.ID)
			if err != nil {
				return err
			}
			res := osUpdateRunResult{DeviceID: dev.ID, Hostname: dev.Hostname}
			lang, body, ok := osupdate.Script(dev.OS)
			if !ok {
				res.Skipped = "OS updates aren't supported on " + dev.OS
				results = append(results, res)
				continue
			}
			busy, err := store.OSUpdateInFlight(ctx, tx, dev.ID)
			if err != nil {
				return err
			}
			if busy[action] {
				res.Skipped = "an OS update " + action + " is already queued or running"
				if action == osupdate.ActionReboot {
					res.Skipped = "a restart is already queued"
				}
				results = append(results, res)
				continue
			}
			if action == osupdate.ActionReboot {
				if busy[osupdate.ActionInstall] {
					res.Skipped = "updates are being installed; it restarts afterwards if they need it"
					results = append(results, res)
					continue
				}
				if !s.deviceConnected(dev) {
					res.Skipped = "the device is offline"
					results = append(results, res)
					continue
				}
			}
			jobID, commandID, err := store.CreateOSUpdateJob(ctx, tx, p.TenantID, dev.ID,
				&p.UserID, nil, timeoutS, expiresAt, raw, body, lang)
			if err != nil {
				return err
			}
			jobs = append(jobs, createdJob{JobID: jobID, DeviceID: dev.ID, CommandID: commandID})
			res.JobID = &jobID
			results = append(results, res)
		}
		details := map[string]any{"device_ids": req.DeviceIDs, "device_count": len(devices), "jobs": len(jobs)}
		if action == osupdate.ActionInstall {
			details["include"] = req.Include
			details["allow_upgrade"] = req.AllowUpgrade
			details["reboot"] = req.Reboot
		}
		return recordAudit(ctx, tx, "os_update."+action, "device", uuid.Nil, details)
	})
	if errors.Is(err, errNoTargetDevices) {
		writeError(w, http.StatusBadRequest, errNoTargetDevices.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !confirmed {
		return
	}
	s.deliverJobs(ctx, p.TenantID, jobs)
	writeJSON(w, http.StatusCreated, map[string]any{"results": results, "queued": len(jobs)})
}

// deviceConnected reports whether the device's agent is connected now
// (by its last check-in when this server runs no gateway).
func (s *Server) deviceConnected(d store.Device) bool {
	if d.Status != "active" {
		return false
	}
	if s.Gateway != nil {
		return s.Gateway.Connected(d.ID)
	}
	return d.LastSeenAt != nil && time.Since(*d.LastSeenAt) < onlineWindow
}

// --- policies ------------------------------------------------------------------

type osPolicyJSON struct {
	ID              uuid.UUID  `json:"id"`
	Name            string     `json:"name"`
	Enabled         bool       `json:"enabled"`
	ScopeType       string     `json:"scope_type"`
	ScopeID         *uuid.UUID `json:"scope_id"`
	DeviceClass     string     `json:"device_class"`
	OSFilter        []string   `json:"os_filter"`
	ScheduleKind    string     `json:"schedule_kind"`
	DaysOfWeek      []int      `json:"days_of_week"`
	StartTime       string     `json:"start_time"`
	DurationMinutes int        `json:"duration_minutes"`
	Timezone        string     `json:"timezone"`
	Include         string     `json:"include"`
	AllowUpgrades   bool       `json:"allow_upgrades"`
	Reboot          string     `json:"reboot"`
	LastWindowAt    *time.Time `json:"last_window_at"`
	LastRunAt       *time.Time `json:"last_run_at"`
	LastJobCount    int        `json:"last_job_count"`
	// The start of the next window (or of the open one, when it hasn't
	// fired yet); null for a disabled policy.
	NextWindowAt *time.Time `json:"next_window_at"`
	WindowOpen   bool       `json:"window_open"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

func toOSPolicyJSON(p store.OSUpdatePolicy, now time.Time) osPolicyJSON {
	days := p.DaysOfWeek
	if days == nil {
		days = []int{}
	}
	j := osPolicyJSON{
		ID: p.ID, Name: p.Name, Enabled: p.Enabled, ScopeType: p.ScopeType, ScopeID: p.ScopeID,
		DeviceClass: p.DeviceClass, OSFilter: p.OSFilter, ScheduleKind: p.ScheduleKind,
		DaysOfWeek: days, StartTime: p.StartTime, DurationMinutes: p.DurationMinutes,
		Timezone: p.Timezone, Include: p.Include, AllowUpgrades: p.AllowUpgrades, Reboot: p.Reboot,
		LastWindowAt: p.LastWindowAt, LastRunAt: p.LastRunAt, LastJobCount: p.LastJobCount,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	if sched, err := osupdate.NewSchedule(p.ScheduleKind, p.DaysOfWeek, p.StartTime, p.DurationMinutes, p.Timezone); err == nil {
		if start, _, open := sched.Current(now); open {
			j.WindowOpen = true
			if p.LastWindowAt == nil || p.LastWindowAt.Before(start) {
				if p.Enabled {
					j.NextWindowAt = &start
				}
			}
		}
		if j.NextWindowAt == nil && p.Enabled {
			next := sched.Next(now)
			if !next.IsZero() {
				j.NextWindowAt = &next
			}
		}
	}
	return j
}

type osPolicyReq struct {
	Name            string     `json:"name"`
	Enabled         bool       `json:"enabled"`
	ScopeType       string     `json:"scope_type"`
	ScopeID         *uuid.UUID `json:"scope_id"`
	DeviceClass     string     `json:"device_class"`
	OSFilter        []string   `json:"os_filter"`
	ScheduleKind    string     `json:"schedule_kind"`
	DaysOfWeek      []int      `json:"days_of_week"`
	StartTime       string     `json:"start_time"`
	DurationMinutes int        `json:"duration_minutes"`
	Timezone        string     `json:"timezone"`
	Include         string     `json:"include"`
	AllowUpgrades   bool       `json:"allow_upgrades"`
	Reboot          string     `json:"reboot"`
}

// validateOSPolicyReq normalizes the request into a policy; msg is the
// client error ("" when valid).
func validateOSPolicyReq(req osPolicyReq) (store.OSUpdatePolicy, string) {
	p := store.OSUpdatePolicy{
		Name: strings.TrimSpace(req.Name), Enabled: req.Enabled,
		ScopeType: req.ScopeType, ScopeID: req.ScopeID,
		DeviceClass: req.DeviceClass, ScheduleKind: req.ScheduleKind,
		StartTime: req.StartTime, DurationMinutes: req.DurationMinutes,
		Timezone: strings.TrimSpace(req.Timezone), Include: req.Include,
		AllowUpgrades: req.AllowUpgrades, Reboot: req.Reboot,
	}
	if p.Name == "" || len(p.Name) > 120 {
		return p, "name required (max 120 chars)"
	}
	switch p.ScopeType {
	case "tenant":
		if p.ScopeID != nil {
			return p, "scope_id must be omitted for a tenant scope"
		}
	case "customer", "site", "device":
		if p.ScopeID == nil {
			return p, "scope_id required for non-tenant scope"
		}
	default:
		return p, "scope_type must be tenant, customer, site, or device"
	}
	if p.DeviceClass == "" {
		p.DeviceClass = osupdate.ClassAll
	}
	switch p.DeviceClass {
	case osupdate.ClassAll, osupdate.ClassServer, osupdate.ClassWorkstation:
	default:
		return p, "device_class must be all, server or workstation"
	}
	p.OSFilter = []string{}
	seen := map[string]bool{}
	for _, o := range req.OSFilter {
		if !osupdate.Supported(o) {
			return p, "os_filter entries must be linux, windows or darwin"
		}
		if !seen[o] {
			seen[o] = true
			p.OSFilter = append(p.OSFilter, o)
		}
	}
	if p.DurationMinutes == 0 {
		p.DurationMinutes = 180
	}
	if p.Timezone == "" {
		p.Timezone = "UTC"
	}
	sched, err := osupdate.NewSchedule(p.ScheduleKind, req.DaysOfWeek, p.StartTime, p.DurationMinutes, p.Timezone)
	if err != nil {
		return p, err.Error()
	}
	p.DaysOfWeek = sched.Days
	if p.DaysOfWeek == nil {
		p.DaysOfWeek = []int{}
	}
	if p.Include == "" {
		p.Include = osupdate.IncludeAll
	}
	if !osupdate.ValidInclude(p.Include) {
		return p, "include must be all or security"
	}
	if p.Reboot == "" {
		p.Reboot = osupdate.RebootIfRequired
	}
	if !osupdate.ValidReboot(p.Reboot) {
		return p, "reboot must be never, if_required or always"
	}
	return p, ""
}

// requireOSPolicyManage: a policy installs updates unattended on every
// device it matches, so editing one needs osupdates.manage tenant-wide.
func requireOSPolicyManage(w http.ResponseWriter, p *auth.Principal) bool {
	if !p.HasTenantWide(auth.PermOSUpdatesManage) {
		writeError(w, http.StatusForbidden, "OS update policies require the osupdates.manage permission tenant-wide")
		return false
	}
	return true
}

func (s *Server) handleListOSUpdatePolicies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var list []store.OSUpdatePolicy
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		list, err = store.ListOSUpdatePolicies(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	now := time.Now()
	out := make([]osPolicyJSON, 0, len(list))
	for _, pol := range list {
		out = append(out, toOSPolicyJSON(pol, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": out})
}

func (s *Server) handleGetOSUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var pol store.OSUpdatePolicy
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		pol, err = store.GetOSUpdatePolicy(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toOSPolicyJSON(pol, time.Now()))
}

func (s *Server) handleCreateOSUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !requireOSPolicyManage(w, p) {
		return
	}
	var req osPolicyReq
	if !decodeJSON(w, r, &req) {
		return
	}
	pol, msg := validateOSPolicyReq(req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	var id uuid.UUID
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		id, err = store.CreateOSUpdatePolicy(ctx, tx, p.TenantID, pol, &p.UserID)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "os_update_policy.create", "os_update_policy", id, osPolicyAudit(pol))
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleUpdateOSUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !requireOSPolicyManage(w, p) {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req osPolicyReq
	if !decodeJSON(w, r, &req) {
		return
	}
	pol, msg := validateOSPolicyReq(req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	pol.ID = id
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.UpdateOSUpdatePolicy(ctx, tx, pol); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "os_update_policy.update", "os_update_policy", id, osPolicyAudit(pol))
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteOSUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !requireOSPolicyManage(w, p) {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.DeleteOSUpdatePolicy(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "os_update_policy.delete", "os_update_policy", id, map[string]any{})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func osPolicyAudit(p store.OSUpdatePolicy) map[string]any {
	return map[string]any{
		"name": p.Name, "enabled": p.Enabled, "scope_type": p.ScopeType,
		"device_class": p.DeviceClass, "schedule_kind": p.ScheduleKind,
		"days_of_week": p.DaysOfWeek, "start_time": p.StartTime,
		"duration_minutes": p.DurationMinutes, "timezone": p.Timezone,
		"include": p.Include, "allow_upgrades": p.AllowUpgrades, "reboot": p.Reboot,
	}
}

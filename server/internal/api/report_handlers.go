package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Service reports (Reports page): everything that happened on a
// customer's endpoints over a period — inventory, availability, alerts,
// automation, patching and changes — in one response the dashboard turns
// into a report and its PDF, Excel and CSV exports.
//
// With ?customer= the caller needs devices.read on the whole customer (a
// site-scoped user cannot produce a report that claims to cover it).
// Without it the report covers every device the caller can see.

const (
	reportMaxSpan     = 366 * 24 * time.Hour
	reportMaxAlerts   = 20_000
	reportMaxJobs     = 50_000
	reportMaxSoftware = 2_000
	reportMaxAudit    = 5_000
	// Telemetry is read raw; beyond this the load figures cover only the
	// most recent part of the period (load_since says from when).
	reportMaxLoadSpan = 93 * 24 * time.Hour
)

type reportCustomerJSON struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type reportSiteJSON struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	CustomerName string    `json:"customer_name"`
	Timezone     string    `json:"timezone"`
	Devices      int       `json:"devices"`
}

type reportPatchJSON struct {
	State             string     `json:"state"`
	Pending           int        `json:"pending"`
	Security          int        `json:"security"`
	RebootRequired    bool       `json:"reboot_required"`
	UpgradeAvailable  bool       `json:"upgrade_available"`
	LatestVersion     string     `json:"latest_version"`
	ScannedAt         *time.Time `json:"scanned_at"`
	LastInstallAt     *time.Time `json:"last_install_at"`
	LastInstallStatus string     `json:"last_install_status"`
	LastInstallCount  int        `json:"last_install_count"`
}

type reportDeviceJSON struct {
	ID           uuid.UUID  `json:"id"`
	Hostname     string     `json:"hostname"`
	CustomerName string     `json:"customer_name"`
	SiteName     string     `json:"site_name"`
	OS           string     `json:"os"`
	OSName       string     `json:"os_name"`
	OSVersion    string     `json:"os_version"`
	Class        string     `json:"class"`
	Arch         string     `json:"arch"`
	AgentVersion string     `json:"agent_version"`
	Status       string     `json:"status"`
	Online       bool       `json:"online"`
	Health       string     `json:"health"`
	Tags         []string   `json:"tags"`
	EnrolledAt   time.Time  `json:"enrolled_at"`
	LastSeenAt   *time.Time `json:"last_seen_at"`

	// Hardware inventory ("" / 0 when not reported).
	Vendor    string `json:"vendor"`
	Model     string `json:"model"`
	Serial    string `json:"serial"`
	CPUModel  string `json:"cpu_model"`
	CPUCores  int    `json:"cpu_cores"`
	MemTotal  int64  `json:"mem_total"`
	DiskTotal int64  `json:"disk_total"`
	Apps      int    `json:"apps"`

	// Over the period. UptimePct is the share of minutes the agent
	// reported in, from enrollment (or the start of the load window) to
	// the end of the period; nil without telemetry.
	UptimePct *float64 `json:"uptime_pct"`
	CPUAvg    *float64 `json:"cpu_avg"`
	CPUMax    *float64 `json:"cpu_max"`
	MemAvg    *float64 `json:"mem_avg"`
	MemMax    *float64 `json:"mem_max"`
	DiskPct   *float64 `json:"disk_pct"`

	Alerts         int `json:"alerts"`
	CriticalAlerts int `json:"critical_alerts"`
	Jobs           int `json:"jobs"`
	JobsFailed     int `json:"jobs_failed"`

	Patch reportPatchJSON `json:"patch"`
}

type reportAlertJSON struct {
	ID         uuid.UUID  `json:"id"`
	DeviceID   uuid.UUID  `json:"device_id"`
	Hostname   string     `json:"hostname"`
	RuleType   string     `json:"rule_type"`
	PackID     *string    `json:"pack_id"` // null outside packs (cloud_vip)
	RuleID     *string    `json:"rule_id"`
	Instance   string     `json:"instance"`
	PackName   *string    `json:"pack_name"` // from the tenant's packs; null when unknown
	RuleName   *string    `json:"rule_name"`
	Severity   string     `json:"severity"`
	Message    string     `json:"message"`
	Status     string     `json:"status"`
	FiredAt    time.Time  `json:"fired_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
	AckedAt    *time.Time `json:"acked_at"`
	AckedBy    string     `json:"acked_by"`
	// Seconds from firing to resolution (or to the end of the period
	// while still open).
	DurationS int64 `json:"duration_s"`
}

type reportJobJSON struct {
	ID         uuid.UUID  `json:"id"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	DeviceID   uuid.UUID  `json:"device_id"`
	Hostname   string     `json:"hostname"`
	Status     string     `json:"status"`
	Scheduled  bool       `json:"scheduled"`
	ExitCode   *int       `json:"exit_code"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

type reportDayJSON struct {
	Day        string   `json:"day"` // YYYY-MM-DD (UTC)
	CPUAvg     *float64 `json:"cpu_avg"`
	MemAvg     *float64 `json:"mem_avg"`
	Reporting  int      `json:"reporting"`
	Alerts     int      `json:"alerts"`
	Critical   int      `json:"critical"`
	Jobs       int      `json:"jobs"`
	JobsFailed int      `json:"jobs_failed"`
}

type reportSoftwareJSON struct {
	Name     string   `json:"name"`
	Vendor   string   `json:"vendor"`
	Versions []string `json:"versions"`
	Devices  int      `json:"devices"`
}

type reportActivityJSON struct {
	At         time.Time       `json:"at"`
	Actor      string          `json:"actor"`
	Via        string          `json:"via"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	Target     string          `json:"target"`
	Details    json.RawMessage `json:"details"`
}

type reportPackHealthJSON struct {
	PackID   string                  `json:"pack_id"`
	PackName string                  `json:"pack_name"`
	Rules    []packs.StateSummaryRow `json:"rules"`
}

type serviceReportJSON struct {
	GeneratedAt time.Time            `json:"generated_at"`
	From        time.Time            `json:"from"`
	To          time.Time            `json:"to"`
	LoadSince   time.Time            `json:"load_since"`
	Customer    *reportCustomerJSON  `json:"customer"`
	Sites       []reportSiteJSON     `json:"sites"`
	Devices     []reportDeviceJSON   `json:"devices"`
	Alerts      []reportAlertJSON    `json:"alerts"`
	Jobs        []reportJobJSON      `json:"jobs"`
	Daily       []reportDayJSON      `json:"daily"`
	Software    []reportSoftwareJSON `json:"software"`
	// nil when the caller may not read the audit log.
	Activity []reportActivityJSON `json:"activity"`

	// Monitoring pack health over the period: per pack that monitored
	// any device in scope, time per state of each rule (docs/PACKS.md
	// "Reports"). Packs without history in the period are left out.
	PackHealth []reportPackHealthJSON `json:"pack_health"`

	AlertsTruncated   bool `json:"alerts_truncated"`
	JobsTruncated     bool `json:"jobs_truncated"`
	ActivityTruncated bool `json:"activity_truncated"`
}

// parseReportPeriod reads from/to (RFC 3339 or YYYY-MM-DD; to exclusive).
// The default is the last 30 days.
func parseReportPeriod(r *http.Request, now time.Time) (from, to time.Time, msg string) {
	parse := func(v string) (time.Time, bool) {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t, true
		}
		if t, err := time.Parse("2006-01-02", v); err == nil {
			return t, true
		}
		return time.Time{}, false
	}
	to = now
	if v := r.URL.Query().Get("to"); v != "" {
		t, ok := parse(v)
		if !ok {
			return from, to, "to must be RFC 3339 or YYYY-MM-DD"
		}
		to = t
	}
	from = to.Add(-30 * 24 * time.Hour)
	if v := r.URL.Query().Get("from"); v != "" {
		t, ok := parse(v)
		if !ok {
			return from, to, "from must be RFC 3339 or YYYY-MM-DD"
		}
		from = t
	}
	if !from.Before(to) {
		return from, to, "from must be before to"
	}
	if to.Sub(from) > reportMaxSpan {
		return from, to, "the period can be at most 366 days"
	}
	return from.UTC(), to.UTC(), ""
}

func (s *Server) handleServiceReport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	now := time.Now().UTC()

	from, to, msg := parseReportPeriod(r, now)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	var customerID *uuid.UUID
	if v := r.URL.Query().Get("customer"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid customer")
			return
		}
		customerID = &id
	}

	// Telemetry stops at now; the load window is the period's last
	// reportMaxLoadSpan at most.
	loadTo := to
	if loadTo.After(now) {
		loadTo = now
	}
	loadFrom := from
	if loadTo.Sub(loadFrom) > reportMaxLoadSpan {
		loadFrom = loadTo.Add(-reportMaxLoadSpan)
	}

	out := serviceReportJSON{
		GeneratedAt: now, From: from, To: to, LoadSince: loadFrom,
		Sites: []reportSiteJSON{}, Devices: []reportDeviceJSON{},
		Alerts: []reportAlertJSON{}, Jobs: []reportJobJSON{},
		Daily: []reportDayJSON{}, Software: []reportSoftwareJSON{}, PackHealth: []reportPackHealthJSON{},
	}

	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		all, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		var devices []store.Device
		var sites []store.Site
		if customerID != nil {
			c, err := store.GetCustomer(ctx, tx, *customerID)
			if err != nil {
				return err
			}
			if err := requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeCustomer, ID: c.ID}); err != nil {
				return err
			}
			out.Customer = &reportCustomerJSON{c.ID, c.Name, c.CreatedAt}
			if sites, err = store.ListSites(ctx, tx, c.ID); err != nil {
				return err
			}
			for _, d := range all {
				if d.CustomerID == c.ID {
					devices = append(devices, d)
				}
			}
		} else {
			devices = visibleDevices(ctx, tx, p, all)
		}
		// Devices enrolled after the period are not part of it.
		kept := devices[:0]
		for _, d := range devices {
			if d.CreatedAt.Before(to) {
				kept = append(kept, d)
			}
		}
		devices = kept

		ids := make([]uuid.UUID, len(devices))
		for i, d := range devices {
			ids[i] = d.ID
		}

		health, err := store.DeviceHealthMap(ctx, tx)
		if err != nil {
			return err
		}
		osStatus, err := store.ListDeviceOSStatus(ctx, tx)
		if err != nil {
			return err
		}
		hw, err := store.ReportHardware(ctx, tx, ids)
		if err != nil {
			return err
		}
		apps, err := store.ReportSoftwareCounts(ctx, tx, ids)
		if err != nil {
			return err
		}
		loads, err := store.ReportDeviceLoads(ctx, tx, ids, loadFrom, loadTo)
		if err != nil {
			return err
		}
		alerts, err := store.ReportAlerts(ctx, tx, ids, from, to, reportMaxAlerts+1)
		if err != nil {
			return err
		}
		packSet, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		if len(alerts) > reportMaxAlerts {
			alerts, out.AlertsTruncated = alerts[:reportMaxAlerts], true
		}
		jobs, err := store.ReportJobs(ctx, tx, ids, from, to, reportMaxJobs+1)
		if err != nil {
			return err
		}
		if len(jobs) > reportMaxJobs {
			jobs, out.JobsTruncated = jobs[:reportMaxJobs], true
		}
		days, err := store.ReportDailyLoad(ctx, tx, ids, loadFrom, loadTo)
		if err != nil {
			return err
		}
		software, err := store.ReportSoftware(ctx, tx, ids, reportMaxSoftware)
		if err != nil {
			return err
		}

		// Devices, with their share of alerts and jobs.
		byDevice := map[uuid.UUID]*reportDeviceJSON{}
		siteCount := map[uuid.UUID]int{}
		for _, d := range devices {
			siteCount[d.SiteID]++
			st, ok := osStatus[d.ID]
			var stp *store.DeviceOSStatus
			if ok {
				stp = &st
			}
			osj := toDeviceOSJSON(d, stp, nil)
			dj := toDeviceJSON(d, health[d.ID])
			rd := reportDeviceJSON{
				ID: d.ID, Hostname: d.Hostname, CustomerName: d.CustomerName, SiteName: d.SiteName,
				OS: d.OS, OSName: osj.OSName, OSVersion: osj.OSVersion, Class: osj.Class,
				Arch: d.Arch, AgentVersion: d.AgentVersion, Status: d.Status, Online: dj.Online,
				Health: dj.Health, Tags: dj.Tags, EnrolledAt: d.CreatedAt, LastSeenAt: d.LastSeenAt,
				Apps: apps[d.ID],
				Patch: reportPatchJSON{
					State: osj.State, Pending: osj.PendingCount, Security: osj.SecurityCount,
					RebootRequired: osj.RebootRequired, UpgradeAvailable: osj.UpgradeAvailable,
					LatestVersion: osj.LatestVersion, ScannedAt: osj.ScannedAt,
					LastInstallAt: osj.LastInstallAt, LastInstallStatus: osj.LastInstallStatus,
					LastInstallCount: osj.LastInstallCount,
				},
			}
			applyReportHardware(&rd, hw[d.ID])
			if l, ok := loads[d.ID]; ok && l.Samples > 0 {
				cpuAvg, cpuMax := l.CPUAvg, l.CPUMax
				rd.CPUAvg, rd.CPUMax, rd.MemAvg, rd.MemMax = &cpuAvg, &cpuMax, l.MemAvg, l.MemMax
				rd.DiskPct = l.DiskPct
			}
			rd.UptimePct = reportUptime(d, loads[d.ID].Minutes, loadFrom, loadTo)
			out.Devices = append(out.Devices, rd)
		}
		sort.Slice(out.Devices, func(i, j int) bool {
			a, b := out.Devices[i], out.Devices[j]
			if a.CustomerName != b.CustomerName {
				return a.CustomerName < b.CustomerName
			}
			if a.SiteName != b.SiteName {
				return a.SiteName < b.SiteName
			}
			return strings.ToLower(a.Hostname) < strings.ToLower(b.Hostname)
		})
		for i := range out.Devices {
			byDevice[out.Devices[i].ID] = &out.Devices[i]
		}

		// Sites: the customer's (empty ones included), else those the
		// visible devices are on.
		if customerID != nil {
			for _, st := range sites {
				out.Sites = append(out.Sites, reportSiteJSON{st.ID, st.Name, out.Customer.Name, st.Timezone, siteCount[st.ID]})
			}
		} else {
			seen := map[uuid.UUID]bool{}
			for _, d := range devices {
				if !seen[d.SiteID] {
					seen[d.SiteID] = true
					out.Sites = append(out.Sites, reportSiteJSON{d.SiteID, d.SiteName, d.CustomerName, "", siteCount[d.SiteID]})
				}
			}
			sort.Slice(out.Sites, func(i, j int) bool {
				if out.Sites[i].CustomerName != out.Sites[j].CustomerName {
					return out.Sites[i].CustomerName < out.Sites[j].CustomerName
				}
				return out.Sites[i].Name < out.Sites[j].Name
			})
		}

		// Daily series over the whole period (load only within its window).
		dayIndex := map[string]int{}
		for d := from.Truncate(24 * time.Hour); d.Before(to); d = d.Add(24 * time.Hour) {
			key := d.Format("2006-01-02")
			dayIndex[key] = len(out.Daily)
			out.Daily = append(out.Daily, reportDayJSON{Day: key})
		}
		for _, d := range days {
			if i, ok := dayIndex[d.Day.UTC().Format("2006-01-02")]; ok {
				cpu := d.CPUAvg
				out.Daily[i].CPUAvg, out.Daily[i].MemAvg, out.Daily[i].Reporting = &cpu, d.MemAvg, d.Reporting
			}
		}

		for _, a := range alerts {
			end := to
			if a.ResolvedAt != nil && a.ResolvedAt.Before(end) {
				end = *a.ResolvedAt
			}
			if end.After(now) {
				end = now
			}
			dur := int64(end.Sub(a.FiredAt).Seconds())
			if dur < 0 {
				dur = 0
			}
			named := store.Alert{PackID: optStr(a.PackID), RuleID: optStr(a.RuleID)}
			store.NameAlert(packSet.All, &named)
			out.Alerts = append(out.Alerts, reportAlertJSON{
				ID: a.ID, DeviceID: a.DeviceID, Hostname: a.Hostname, RuleType: a.RuleType,
				PackID: optStr(a.PackID), RuleID: optStr(a.RuleID), Instance: a.Instance,
				PackName: named.PackName, RuleName: named.RuleName,
				Severity: a.Severity, Message: a.Message, Status: a.Status, FiredAt: a.FiredAt,
				ResolvedAt: a.ResolvedAt, AckedAt: a.AckedAt, AckedBy: a.AckedBy, DurationS: dur,
			})
			if rd := byDevice[a.DeviceID]; rd != nil {
				rd.Alerts++
				if a.Severity == "critical" {
					rd.CriticalAlerts++
				}
			}
			if !a.FiredAt.Before(from) {
				if i, ok := dayIndex[a.FiredAt.UTC().Format("2006-01-02")]; ok {
					out.Daily[i].Alerts++
					if a.Severity == "critical" {
						out.Daily[i].Critical++
					}
				}
			}
		}

		for _, j := range jobs {
			failed := isFailedJobStatus(j.Status)
			out.Jobs = append(out.Jobs, reportJobJSON{
				ID: j.ID, Kind: j.Kind, Name: reportJobName(j), DeviceID: j.DeviceID, Hostname: j.Hostname,
				Status: j.Status, Scheduled: j.Scheduled, ExitCode: j.ExitCode,
				CreatedAt: j.CreatedAt, StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
			})
			if rd := byDevice[j.DeviceID]; rd != nil {
				rd.Jobs++
				if failed {
					rd.JobsFailed++
				}
			}
			if i, ok := dayIndex[j.CreatedAt.UTC().Format("2006-01-02")]; ok {
				out.Daily[i].Jobs++
				if failed {
					out.Daily[i].JobsFailed++
				}
			}
		}

		for _, it := range software {
			out.Software = append(out.Software, reportSoftwareJSON(it))
		}

		if out.PackHealth, err = servicePackHealth(ctx, tx, packSet, devices, from, to, now); err != nil {
			return err
		}

		// Activity: audit entries on the customer, its sites and devices,
		// for callers who may read the audit log.
		if customerID != nil && requireInTx(ctx, tx, auth.PermAuditRead, auth.TenantScope()) == nil {
			targets := append([]uuid.UUID{*customerID}, ids...)
			names := map[uuid.UUID]string{*customerID: out.Customer.Name}
			for _, st := range sites {
				targets = append(targets, st.ID)
				names[st.ID] = st.Name
			}
			for _, d := range devices {
				names[d.ID] = d.Hostname
			}
			entries, err := store.ReportAudit(ctx, tx, targets, from, to, reportMaxAudit+1)
			if err != nil {
				return err
			}
			if len(entries) > reportMaxAudit {
				entries, out.ActivityTruncated = entries[:reportMaxAudit], true
			}
			actors, err := store.AuditActorNames(ctx, tx, entries)
			if err != nil {
				return err
			}
			out.Activity = []reportActivityJSON{}
			for _, e := range entries {
				a := reportActivityJSON{At: e.CreatedAt, Action: e.Action, Details: e.Details}
				if e.ActorID != nil {
					a.Actor = actors[*e.ActorID]
				}
				if a.Actor == "" {
					a.Actor = e.ActorType
				}
				var det map[string]any
				if json.Unmarshal(e.Details, &det) == nil {
					if v, ok := det["via"].(string); ok {
						a.Via = v
					}
				}
				if e.TargetType != nil {
					a.TargetType = *e.TargetType
				}
				if e.TargetID != nil {
					a.Target = names[*e.TargetID]
				}
				if len(a.Details) == 0 {
					a.Details = json.RawMessage("{}")
				}
				out.Activity = append(out.Activity, a)
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// reportUptime is the share of minutes with telemetry between the later
// of enrollment and the window start, and the earlier of decommissioning
// (approximated by last contact) and the window end.
func reportUptime(d store.Device, minutes int, from, to time.Time) *float64 {
	start := from
	if d.CreatedAt.After(start) {
		start = d.CreatedAt
	}
	end := to
	if d.Status == "decommissioned" && d.LastSeenAt != nil && d.LastSeenAt.Before(end) {
		end = *d.LastSeenAt
	}
	span := end.Sub(start).Minutes()
	if span < 5 {
		return nil
	}
	pct := float64(minutes) / span * 100
	if pct > 100 {
		pct = 100
	}
	return &pct
}

// applyReportHardware copies the asset fields from a hardware inventory
// document (see the agent's hardware report).
func applyReportHardware(rd *reportDeviceJSON, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var h struct {
		CPUModel     string `json:"cpu_model"`
		CPUCores     int    `json:"cpu_cores"`
		MemTotal     int64  `json:"mem_total"`
		SystemVendor string `json:"system_vendor"`
		SystemModel  string `json:"system_model"`
		SystemSerial string `json:"system_serial"`
		Disks        []struct {
			Total int64 `json:"total"`
		} `json:"disks"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return
	}
	rd.CPUModel, rd.CPUCores, rd.MemTotal = h.CPUModel, h.CPUCores, h.MemTotal
	rd.Vendor, rd.Model, rd.Serial = h.SystemVendor, h.SystemModel, h.SystemSerial
	for _, d := range h.Disks {
		rd.DiskTotal += d.Total
	}
}

// reportJobName names a job for people: the script, the packages, or the
// kind of maintenance it was.
func reportJobName(j store.ReportJob) string {
	switch j.Kind {
	case "package_install", "package_remove":
		verb := "Install"
		if j.Kind == "package_remove" {
			verb = "Remove"
		}
		if pk := specPackages(j.Spec); pk != "" {
			return verb + " " + pk
		}
	case "os_update":
		switch j.Action {
		case "scan":
			return "OS update scan"
		case "install":
			return "OS update install"
		case "reboot":
			return "Reboot"
		}
	}
	return jobDisplayName(j.Kind, j.ScriptName)
}

// specPackages lists a package job's packages ("a, b"), "" when the spec
// has none it can read.
func specPackages(spec json.RawMessage) string {
	var s struct {
		Packages []json.RawMessage `json:"packages"`
		Winget   *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"winget"`
	}
	if json.Unmarshal(spec, &s) != nil {
		return ""
	}
	var names []string
	for _, p := range s.Packages {
		var name string
		if json.Unmarshal(p, &name) == nil && name != "" {
			names = append(names, name)
			continue
		}
		var obj struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(p, &obj) == nil && obj.Name != "" {
			names = append(names, obj.Name)
		}
	}
	if len(names) == 0 && s.Winget != nil {
		if s.Winget.Name != "" {
			return s.Winget.Name
		}
		return s.Winget.ID
	}
	return strings.Join(names, ", ")
}

// optStr is nil for "".
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// servicePackHealth computes a state summary per pack for the service
// report: every pack with history (state changes or current results) on
// the devices in the period.
func servicePackHealth(ctx context.Context, tx pgx.Tx, set store.PackSet, devices []store.Device, from, to, now time.Time) ([]reportPackHealthJSON, error) {
	out := []reportPackHealthJSON{}
	if len(devices) == 0 || len(devices) > packReportMaxDevices {
		return out, nil
	}
	for _, pk := range set.All.List() {
		rep := &packs.Report{ID: "health", Name: "Health", Sections: []packs.ReportSection{{Type: packs.SectionStateSummary}}}
		res, _, err := runPackReport(ctx, tx, set, pk, rep, devices, from, to, now)
		if err != nil {
			return nil, err
		}
		sec := res.Sections[0]
		if sec.Empty {
			continue
		}
		out = append(out, reportPackHealthJSON{PackID: pk.ID, PackName: pk.Name, Rules: sec.States})
	}
	return out, nil
}

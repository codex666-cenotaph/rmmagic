package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Pack reports (docs/PACKS.md, "Reports"): report definitions of the
// tenant's packs, run over the recorded history for a scope (tenant,
// customer, site or device; the visibility rules of the service report)
// and a period (the service report's period handling), and the rule
// state history of one device.

const (
	// packReportMaxDevices bounds the devices one report reads.
	packReportMaxDevices = 5000
	// packReportMaxTransitions bounds the state changes one report reads.
	packReportMaxTransitions = 200_000
	// packReportMaxBuckets bounds the value buckets one section reads.
	packReportMaxBuckets = 200_000
	// packReportMaxAlerts bounds the alerts one report reads.
	packReportMaxAlerts = 20_000
)

type packReportsEntryJSON struct {
	PackID   string          `json:"pack_id"`
	PackName string          `json:"pack_name"`
	Kind     string          `json:"kind"`
	Source   string          `json:"source"`
	Reports  []packs.Report  `json:"reports"`
	Invalid  []string        `json:"invalid_reports"`
	Usable   bool            `json:"usable"`
	Rules    []packRuleRefJS `json:"rules"`
}

// packRuleRefJS names a pack's rules for rendering report sections.
type packRuleRefJS struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func reportDefs(p *packs.Pack) []packs.Report {
	out := append([]packs.Report{}, p.ReportDefs()...)
	for i := range out {
		if out[i].Sections == nil {
			out[i].Sections = []packs.ReportSection{}
		}
	}
	return out
}

// handleListPackReports lists every pack's report definitions
// (GET /pack-reports; devices.read, like running them).
func (s *Server) handleListPackReports(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []packReportsEntryJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		for _, pk := range set.All.List() {
			_, usable := set.Usable.Get(pk.ID)
			e := packReportsEntryJSON{PackID: pk.ID, PackName: pk.Name, Kind: pk.Kind, Source: "builtin",
				Reports: reportDefs(pk), Invalid: append([]string{}, pk.InvalidReports()...), Usable: usable || pk.Builtin(),
				Rules: []packRuleRefJS{}}
			if !pk.Builtin() {
				e.Source = "imported"
			}
			for _, ru := range pk.Rules {
				e.Rules = append(e.Rules, packRuleRefJS{ru.ID, ru.Name})
			}
			out = append(out, e)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packs": out})
}

// handlePackReports lists one pack's report definitions
// (GET /packs/{pack_id}/reports; policies.read).
func (s *Server) handlePackReports(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if !s.withPack(w, r, func(_ pgx.Tx, _ store.PackSet, p *packs.Pack, _ *store.ImportedPack) error {
		out = map[string]any{"reports": reportDefs(p), "invalid_reports": append([]string{}, p.InvalidReports()...)}
		return nil
	}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// reportScope is the resolved scope of a pack report.
type reportScope struct {
	Type    string     `json:"type"` // tenant | customer | site | device
	ID      *uuid.UUID `json:"id"`
	Name    string     `json:"name"`
	devices []store.Device
}

// resolveReportScope reads ?scope= and ?scope_id= and returns the devices
// the report covers. tenant: every device the caller can see (like the
// service report without a customer); customer / site: devices.read on
// that whole customer or site; device: devices.read on the device.
func resolveReportScope(ctx context.Context, tx pgx.Tx, p *auth.Principal, scope, rawID string, to time.Time) (reportScope, error) {
	out := reportScope{Type: scope}
	if scope == "" {
		out.Type = "tenant"
	}
	var id uuid.UUID
	if out.Type != "tenant" {
		var err error
		if id, err = uuid.Parse(rawID); err != nil {
			return out, badRequest("scope_id must be a uuid")
		}
		out.ID = &id
	} else if rawID != "" {
		return out, badRequest("scope_id must be omitted for the tenant scope")
	}
	all, err := store.ListDevices(ctx, tx)
	if err != nil {
		return out, err
	}
	var devices []store.Device
	switch out.Type {
	case "tenant":
		out.Name = "All devices"
		devices = visibleDevices(ctx, tx, p, all)
	case "customer":
		c, err := store.GetCustomer(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if err := requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeCustomer, ID: c.ID}); err != nil {
			return out, err
		}
		out.Name = c.Name
		for _, d := range all {
			if d.CustomerID == c.ID {
				devices = append(devices, d)
			}
		}
	case "site":
		st, err := store.GetSite(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if err := requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeSite, ID: st.ID}); err != nil {
			return out, err
		}
		out.Name = st.Name
		for _, d := range all {
			if d.SiteID == st.ID {
				devices = append(devices, d)
			}
		}
	case "device":
		d, err := store.GetDevice(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if err := requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeSite, ID: d.SiteID}); err != nil {
			return out, err
		}
		out.Name = d.Hostname
		devices = []store.Device{d}
	default:
		return out, badRequest("scope must be tenant, customer, site or device")
	}
	// Devices enrolled after the period are not part of it.
	for _, d := range devices {
		if d.CreatedAt.Before(to) {
			out.devices = append(out.devices, d)
		}
	}
	if len(out.devices) > packReportMaxDevices {
		return out, badRequest(fmt.Sprintf("the scope has more than %d devices; choose a customer or site", packReportMaxDevices))
	}
	sort.Slice(out.devices, func(i, j int) bool { return out.devices[i].Hostname < out.devices[j].Hostname })
	return out, nil
}

// badRequestError carries a 400 message out of a transaction.
type badRequestError struct{ msg string }

func (e badRequestError) Error() string { return e.msg }
func badRequest(msg string) error       { return badRequestError{msg} }

func writeReportError(w http.ResponseWriter, err error) {
	var br badRequestError
	if errors.As(err, &br) {
		writeError(w, http.StatusBadRequest, br.msg)
		return
	}
	writeStoreError(w, err)
}

// packReportJSON is a run report.
type packReportJSON struct {
	PackID      string                `json:"pack_id"`
	PackName    string                `json:"pack_name"`
	PackVersion string                `json:"pack_version"`
	Report      packs.Report          `json:"report"`
	Scope       reportScope           `json:"scope"`
	From        time.Time             `json:"from"`
	To          time.Time             `json:"to"`
	GeneratedAt time.Time             `json:"generated_at"`
	Devices     int                   `json:"devices"`
	HistoryDays int                   `json:"history_days"` // retention: nothing older is kept
	Truncated   bool                  `json:"truncated"`    // inputs hit a limit
	Sections    []packs.SectionResult `json:"sections"`
}

// deviceThresholds returns, per device, the effective thresholds of the
// pack's threshold rules.
func deviceThresholds(reg *packs.Registry, assignments []store.PackAssignment, packID string, d store.Device) map[string]packs.Thresholds {
	scope := store.DeviceScope{DeviceID: d.ID, SiteID: d.SiteID, CustomerID: d.CustomerID, Tags: d.Tags}
	var scoped []packs.ScopedAssignment
	for _, a := range assignments {
		if !a.Enabled || a.PackID != packID || !a.AppliesTo(scope) {
			continue
		}
		var ov map[string]packs.Override
		if len(a.Overrides) > 0 && json.Unmarshal(a.Overrides, &ov) != nil {
			continue
		}
		scoped = append(scoped, packs.ScopedAssignment{ID: a.ID, PackID: a.PackID, ScopeRank: packs.ScopeRank(a.ScopeType), Overrides: ov})
	}
	ep := packs.Merge(reg, scoped).Pack(packID)
	if ep == nil {
		return nil
	}
	out := map[string]packs.Thresholds{}
	for _, er := range ep.Rules {
		if er.Rule.Kind == packs.RuleThreshold && er.Err == "" {
			out[er.Rule.ID] = er.Thresholds
		}
	}
	return out
}

// awayPeriods loads the devices' offline periods (docs/PACKS.md
// "Offline devices") overlapping the period.
func awayPeriods(ctx context.Context, tx pgx.Tx, ids []uuid.UUID, from, to time.Time) (map[uuid.UUID][]packs.AwayPeriod, error) {
	rows, err := store.ListAwayPeriods(ctx, tx, ids, from, to)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]packs.AwayPeriod{}
	for _, r := range rows {
		p := packs.AwayPeriod{Start: r.Start}
		if r.End != nil {
			p.End = *r.End
		}
		out[r.DeviceID] = append(out[r.DeviceID], p)
	}
	return out, nil
}

// runPackReport loads the history a report needs and computes it.
func runPackReport(ctx context.Context, tx pgx.Tx, set store.PackSet, pk *packs.Pack, rep *packs.Report,
	devices []store.Device, from, to, now time.Time) (packs.ReportResult, bool, error) {
	ids := make([]uuid.UUID, len(devices))
	in := packs.ReportInput{Pack: pk, Report: rep, From: from, To: to, Now: now, Values: map[string][]packs.ValueBucket{}}
	var truncated bool
	need := map[string]bool{}
	thresholds := false
	for _, s := range rep.Sections {
		need[s.Type] = true
		thresholds = thresholds || (s.Type == packs.SectionTimeseries && s.Rule != "")
	}
	var assignments []store.PackAssignment
	if thresholds {
		var err error
		if assignments, err = store.ListPackAssignments(ctx, tx, pk.ID); err != nil {
			return packs.ReportResult{}, false, err
		}
	}
	for i, d := range devices {
		ids[i] = d.ID
		rd := packs.ReportDevice{ID: d.ID, Hostname: d.Hostname}
		if thresholds {
			rd.Thresholds = deviceThresholds(set.All, assignments, pk.ID, d)
		}
		in.Devices = append(in.Devices, rd)
	}
	var err error
	f := store.HistoryFilter{DeviceIDs: ids, PackID: pk.ID, From: from, To: to}
	if need[packs.SectionStateSummary] || need[packs.SectionAvailability] || need[packs.SectionTopInstances] {
		tr, cut, err := store.LoadRuleTransitions(ctx, tx, f, packReportMaxTransitions)
		if err != nil {
			return packs.ReportResult{}, false, err
		}
		in.Transitions, truncated = tr, truncated || cut
	}
	if in.Current, err = store.LoadCurrentRuleResults(ctx, tx, ids, pk.ID, ""); err != nil {
		return packs.ReportResult{}, false, err
	}
	if in.Away, err = awayPeriods(ctx, tx, ids, from, to); err != nil {
		return packs.ReportResult{}, false, err
	}
	bucket := packs.BucketSize(from, to)
	in.BucketS = int(bucket.Seconds())
	for _, s := range rep.Sections {
		if s.Monitor == "" || s.Value == "" {
			continue
		}
		key := packs.ValueKey(s.Monitor, s.Value)
		if _, done := in.Values[key]; done {
			continue
		}
		b, cut, err := store.LoadValueBuckets(ctx, tx, f, s.Monitor, s.Value, bucket, packReportMaxBuckets)
		if err != nil {
			return packs.ReportResult{}, false, err
		}
		in.Values[key], truncated = b, truncated || cut
	}
	if need[packs.SectionAlerts] {
		al, err := store.ReportPackAlerts(ctx, tx, ids, pk.ID, from, to, packReportMaxAlerts+1)
		if err != nil {
			return packs.ReportResult{}, false, err
		}
		if len(al) > packReportMaxAlerts {
			al, in.AlertsTruncated, truncated = al[:packReportMaxAlerts], true, true
		}
		in.Alerts = al
	}
	return packs.RunReport(in), truncated, nil
}

// handleRunPackReport runs one report
// (GET /packs/{pack_id}/reports/{report_id}?scope=&scope_id=&from=&to=).
func (s *Server) handleRunPackReport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	now := time.Now().UTC()
	from, to, msg := parseReportPeriod(r, now)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	q := r.URL.Query()
	var out packReportJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		pk, ok := set.All.Get(r.PathValue("pack_id"))
		if !ok {
			return store.ErrNotFound
		}
		rep := pk.Report(r.PathValue("report_id"))
		if rep == nil {
			return store.ErrNotFound
		}
		scope, err := resolveReportScope(ctx, tx, p, q.Get("scope"), q.Get("scope_id"), to)
		if err != nil {
			return err
		}
		res, truncated, err := runPackReport(ctx, tx, set, pk, rep, scope.devices, from, to, now)
		if err != nil {
			return err
		}
		days, err := store.GetPackHistoryDays(ctx, tx)
		if err != nil {
			return err
		}
		out = packReportJSON{PackID: pk.ID, PackName: pk.Name, PackVersion: pk.Version, Report: *rep, Scope: scope,
			From: from, To: to, GeneratedAt: now, Devices: len(scope.devices), HistoryDays: days,
			Truncated: truncated, Sections: res.Sections}
		return nil
	})
	if err != nil {
		writeReportError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ruleHistoryJSON is one rule result's history on a device.
type ruleHistoryJSON struct {
	DeviceID  uuid.UUID             `json:"device_id"`
	PackID    string                `json:"pack_id"`
	RuleID    string                `json:"rule_id"`
	RuleName  string                `json:"rule_name"`
	Instance  string                `json:"instance"`
	From      time.Time             `json:"from"`
	To        time.Time             `json:"to"`
	Intervals []packs.StateInterval `json:"intervals"`
	Seconds   packs.StateSeconds    `json:"seconds"`
	// Changes in the period, oldest first (at most 1000).
	Changes []ruleChangeJSON `json:"changes"`
	// Numeric threshold rules: the value per bucket and the levels.
	Series *ruleSeriesJSON `json:"series"`
}

type ruleChangeJSON struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	To   string    `json:"to"`
}

type ruleSeriesJSON struct {
	MonitorID string        `json:"monitor_id"`
	Value     string        `json:"value"`
	Unit      string        `json:"unit"`
	Format    string        `json:"format"`
	BucketS   int           `json:"bucket_s"`
	Points    []packs.Point `json:"points"`
	Operator  string        `json:"operator"`
	Warning   *float64      `json:"warning"`
	Critical  *float64      `json:"critical"`
}

// handleRuleHistory serves GET /devices/{id}/rule-history?pack_id=&rule_id=&instance=&from=&to=
// (devices.read on the device; default period: the last 7 days).
func (s *Server) handleRuleHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	now := time.Now().UTC()
	q := r.URL.Query()
	if q.Get("from") == "" && q.Get("to") == "" {
		qq := r.URL.Query()
		qq.Set("from", now.Add(-7*24*time.Hour).Format(time.RFC3339))
		r.URL.RawQuery = qq.Encode()
	}
	from, to, msg := parseReportPeriod(r, now)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	packID, ruleID, instance := q.Get("pack_id"), q.Get("rule_id"), q.Get("instance")
	if packID == "" || ruleID == "" {
		writeError(w, http.StatusBadRequest, "pack_id and rule_id are required")
		return
	}
	var out ruleHistoryJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id)
		if err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		pk, ok := set.All.Get(packID)
		if !ok || pk.Rule(ruleID) == nil {
			return store.ErrNotFound
		}
		rule := pk.Rule(ruleID)
		f := store.HistoryFilter{DeviceIDs: []uuid.UUID{d.ID}, PackID: pk.ID, RuleID: ruleID, Instance: &instance, From: from, To: to}
		tr, _, err := store.LoadRuleTransitions(ctx, tx, f, 1000)
		if err != nil {
			return err
		}
		sort.SliceStable(tr, func(i, j int) bool { return tr[i].At.Before(tr[j].At) })
		curs, err := store.LoadCurrentRuleResults(ctx, tx, []uuid.UUID{d.ID}, pk.ID, ruleID)
		if err != nil {
			return err
		}
		var cur *packs.CurrentResult
		for i := range curs {
			if curs[i].Instance == instance {
				cur = &curs[i]
			}
		}
		out = ruleHistoryJSON{DeviceID: d.ID, PackID: pk.ID, RuleID: ruleID, RuleName: rule.Name, Instance: instance,
			From: from, To: to, Changes: []ruleChangeJSON{}}
		away, err := awayPeriods(ctx, tx, []uuid.UUID{d.ID}, from, to)
		if err != nil {
			return err
		}
		out.Intervals = packs.ResultIntervals(from, to, now, tr, cur, away[d.ID])
		for _, iv := range out.Intervals {
			switch iv.State {
			case "healthy":
				out.Seconds.Healthy += iv.To.Sub(iv.From).Seconds()
			case "warning":
				out.Seconds.Warning += iv.To.Sub(iv.From).Seconds()
			case "critical":
				out.Seconds.Critical += iv.To.Sub(iv.From).Seconds()
			case "unknown":
				out.Seconds.Unknown += iv.To.Sub(iv.From).Seconds()
			case packs.HistoryOffline:
				out.Seconds.Offline += iv.To.Sub(iv.From).Seconds()
			}
		}
		for _, t := range packs.EffectiveChanges(tr) {
			if !t.At.Before(from) {
				out.Changes = append(out.Changes, ruleChangeJSON{At: t.At, From: t.From, To: t.To})
			}
		}
		if rule.Kind == packs.RuleThreshold {
			m := pk.Monitor(rule.Monitor)
			var spec *packs.ValueSpec
			for _, v := range m.ValueSpecs() {
				if v.Name == rule.Value {
					v := v
					spec = &v
				}
			}
			if spec != nil && spec.Type == packs.ValueNumber {
				bucket := packs.BucketSize(from, to)
				b, _, err := store.LoadValueBuckets(ctx, tx, f, rule.Monitor, rule.Value, bucket, 5000)
				if err != nil {
					return err
				}
				se := &ruleSeriesJSON{MonitorID: rule.Monitor, Value: rule.Value, Unit: spec.Unit, Format: spec.Format,
					BucketS: int(bucket.Seconds()), Points: []packs.Point{}, Operator: rule.Operator}
				for _, x := range b {
					se.Points = append(se.Points, packs.Point{T: x.Start, Min: x.Min, Max: x.Max, Avg: x.Sum / float64(x.N)})
				}
				assignments, err := store.ListPackAssignments(ctx, tx, pk.ID)
				if err != nil {
					return err
				}
				th, ok := deviceThresholds(set.All, assignments, pk.ID, d)[ruleID]
				if !ok {
					th = packs.Thresholds{Warning: rule.Warning, Critical: rule.Critical}
				}
				if th.Warning != nil && !th.Warning.IsStr {
					v := th.Warning.Num
					se.Warning = &v
				}
				if th.Critical != nil && !th.Critical.IsStr {
					v := th.Critical.Num
					se.Critical = &v
				}
				out.Series = se
			}
		}
		return nil
	})
	if err != nil {
		writeReportError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

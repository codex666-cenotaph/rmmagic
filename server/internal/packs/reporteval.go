package packs

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Report evaluation: pure functions over the recorded history of one pack
// on the devices of a scope. The API loads the inputs (store) and serves
// the result as JSON; the dashboard renders each section by its type.

// ReportDevice is a device in the report's scope.
type ReportDevice struct {
	ID       uuid.UUID
	Hostname string
	// Thresholds holds the effective thresholds of the pack's threshold
	// rules for the device (rule id -> levels); a rule that is not
	// configured for the device is absent.
	Thresholds map[string]Thresholds
}

// HistoryTransition is a stored rule state change.
type HistoryTransition struct {
	DeviceID uuid.UUID
	ResultKey
	At       time.Time
	From, To string
}

// CurrentResult is a stored latest rule result (device_rule_states).
type CurrentResult struct {
	DeviceID uuid.UUID
	ResultKey
	State   string
	Message string
	Value   *Scalar
	Since   time.Time
}

// ValueBucket is one device's numeric value over one bucket of the
// period (aggregated from the hourly rollups).
type ValueBucket struct {
	DeviceID uuid.UUID
	Instance string
	Start    time.Time
	Min, Max float64
	Sum      float64
	N        int
	Last     float64
	LastAt   time.Time
}

// ReportAlertIn is an alert of the pack that overlaps the period.
type ReportAlertIn struct {
	ID         uuid.UUID
	DeviceID   uuid.UUID
	Hostname   string
	RuleID     string
	Instance   string
	Severity   string
	Message    string
	Status     string
	FiredAt    time.Time
	AckedAt    *time.Time
	ResolvedAt *time.Time
}

// ValueKey names a value series input: "<monitor>/<value>".
func ValueKey(monitor, value string) string { return monitor + "/" + value }

// ReportInput is everything RunReport reads.
type ReportInput struct {
	Pack     *Pack
	Report   *Report
	From, To time.Time // period, To exclusive
	Now      time.Time // nothing is counted after now
	Devices  []ReportDevice
	// Transitions in [From, To) plus, per result, the last one before
	// From (its state holds at From).
	Transitions []HistoryTransition
	Current     []CurrentResult
	Values      map[string][]ValueBucket // by ValueKey
	BucketS     int                      // value bucket size in seconds
	Alerts      []ReportAlertIn
	// AlertsTruncated: the store returned only the newest alerts.
	AlertsTruncated bool
	// Away holds the devices' offline periods as an end-user device
	// (docs/PACKS.md "Offline devices"). Rule time inside them counts as
	// "offline" (no data): neither good, bad nor unknown, so time in
	// state and availability are computed over online time. The Agent
	// pack is exempt: being offline is what its rules measure.
	Away map[uuid.UUID][]AwayPeriod
}

// AwayPeriod is one offline period of an end-user device; End is zero
// while it lasts.
type AwayPeriod struct {
	Start, End time.Time
}

// HistoryOffline is the state of rule time inside an offline period.
const HistoryOffline = "offline"

// StateSeconds is time per state in seconds. Time without a result (the
// pack not assigned or not detected, before history) is not in it.
type StateSeconds struct {
	Healthy  float64 `json:"healthy"`
	Warning  float64 `json:"warning"`
	Critical float64 `json:"critical"`
	Unknown  float64 `json:"unknown"`
	// Offline is time the device was offline as an end-user device: no
	// data, not part of total or assessed time.
	Offline float64 `json:"offline"`
}

func (s *StateSeconds) add(state string, d float64) {
	switch state {
	case string(StateHealthy):
		s.Healthy += d
	case string(StateWarning):
		s.Warning += d
	case string(StateCritical):
		s.Critical += d
	case string(StateUnknown):
		s.Unknown += d
	case HistoryOffline:
		s.Offline += d
	}
}

func (s *StateSeconds) plus(o StateSeconds) {
	s.Healthy += o.Healthy
	s.Warning += o.Warning
	s.Critical += o.Critical
	s.Unknown += o.Unknown
	s.Offline += o.Offline
}

func (s StateSeconds) assessed() float64 { return s.Healthy + s.Warning + s.Critical }
func (s StateSeconds) bad() float64      { return s.Warning + s.Critical }
func (s StateSeconds) total() float64    { return s.assessed() + s.Unknown }

// availability is healthy / assessed time in percent; nil without
// assessed time.
func (s StateSeconds) availability() *float64 {
	if s.assessed() <= 0 {
		return nil
	}
	v := round2(s.Healthy / s.assessed() * 100)
	return &v
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// ReportResult is a computed report, shaped for rendering.
type ReportResult struct {
	Sections []SectionResult `json:"sections"`
}

// SectionResult is one computed section; which fields are set depends
// on Type.
type SectionResult struct {
	Type  string `json:"type"`
	Title string `json:"title"`

	RuleID   string `json:"rule_id,omitempty"`
	RuleName string `json:"rule_name,omitempty"`
	// Value sections: monitor, value and how to format it.
	MonitorID string  `json:"monitor_id,omitempty"`
	Value     string  `json:"value,omitempty"`
	Unit      string  `json:"unit,omitempty"`
	Format    string  `json:"format,omitempty"`
	Decimals  *int    `json:"decimals,omitempty"`
	By        string  `json:"by,omitempty"`
	Stat      string  `json:"stat,omitempty"`
	Label     string  `json:"instance_label,omitempty"`
	Truncated bool    `json:"truncated"`
	Note      string  `json:"note,omitempty"`
	Empty     bool    `json:"empty"`
	PeriodS   float64 `json:"period_s"`

	States       []StateSummaryRow `json:"states,omitempty"`       // state_summary
	Availability *AvailabilityData `json:"availability,omitempty"` // availability
	Instances    []TopInstanceRow  `json:"instances,omitempty"`    // top_instances
	Series       *SeriesData       `json:"series,omitempty"`       // timeseries
	Alerts       *AlertsData       `json:"alerts,omitempty"`       // alerts
	Current      []CurrentRow      `json:"current,omitempty"`      // current_state
}

// StateSummaryRow: time per state of one rule (summaries), all devices.
type StateSummaryRow struct {
	RuleID     string       `json:"rule_id"`
	RuleName   string       `json:"rule_name"`
	Devices    int          `json:"devices"` // devices with a result in the period
	Seconds    StateSeconds `json:"seconds"`
	HealthyPct *float64     `json:"healthy_pct"` // of assessed time
	Incidents  int          `json:"incidents"`   // changes into warning or critical
}

// AvailabilityData: share of assessed time a rule was healthy.
type AvailabilityData struct {
	Pct         *float64          `json:"pct"`
	MonitoredS  float64           `json:"monitored_s"` // assessed time, all devices
	Seconds     StateSeconds      `json:"seconds"`
	Incidents   int               `json:"incidents"`
	Daily       []AvailabilityDay `json:"daily"`
	Devices     []AvailabilityRow `json:"devices"`
	Unmonitored int               `json:"unmonitored_devices"` // in scope, no assessed time
}

type AvailabilityDay struct {
	Day     string       `json:"day"` // YYYY-MM-DD, UTC
	Pct     *float64     `json:"pct"`
	Seconds StateSeconds `json:"seconds"`
}

type AvailabilityRow struct {
	DeviceID  uuid.UUID    `json:"device_id"`
	Hostname  string       `json:"hostname"`
	Pct       *float64     `json:"pct"`
	Seconds   StateSeconds `json:"seconds"`
	DownS     float64      `json:"down_s"` // warning + critical
	Incidents int          `json:"incidents"`
}

// TopInstanceRow: one instance of one device.
type TopInstanceRow struct {
	DeviceID uuid.UUID `json:"device_id"`
	Hostname string    `json:"hostname"`
	Instance string    `json:"instance"`
	// by bad_time
	BadS      float64       `json:"bad_s"`
	Seconds   *StateSeconds `json:"seconds,omitempty"`
	Incidents int           `json:"incidents"`
	State     string        `json:"state,omitempty"` // current state, "" when none
	// by value
	V   *float64 `json:"value,omitempty"` // the ranking statistic
	Min *float64 `json:"min,omitempty"`
	Avg *float64 `json:"avg,omitempty"`
	Max *float64 `json:"max,omitempty"`
	Lst *float64 `json:"last,omitempty"`
}

// SeriesData: value series with min/avg/max per bucket.
type SeriesData struct {
	BucketS    int           `json:"bucket_s"`
	Series     []Series      `json:"series"`
	Aggregate  *Series       `json:"aggregate"` // all series together; nil with one series
	Thresholds *ThresholdSet `json:"thresholds"`
	Total      int           `json:"total_series"`
}

type Series struct {
	DeviceID *uuid.UUID `json:"device_id"`
	Hostname string     `json:"hostname"`
	Instance string     `json:"instance"`
	Label    string     `json:"label"`
	Points   []Point    `json:"points"`
}

type Point struct {
	T   time.Time `json:"t"`
	Min float64   `json:"min"`
	Avg float64   `json:"avg"`
	Max float64   `json:"max"`
}

// ThresholdSet: the levels to draw. Source "effective": every device in
// scope runs the rule with these; "default": the pack's defaults
// (devices differ, or none runs the rule).
type ThresholdSet struct {
	Operator string   `json:"operator"`
	Warning  *float64 `json:"warning"`
	Critical *float64 `json:"critical"`
	Source   string   `json:"source"`
}

// AlertsData: the pack's alerts overlapping the period.
type AlertsData struct {
	Total          int            `json:"total"`
	Critical       int            `json:"critical"`
	Warning        int            `json:"warning"`
	Open           int            `json:"open"`
	Acknowledged   int            `json:"acknowledged"`
	MeanAckS       *float64       `json:"mean_ack_s"`
	MeanResolveS   *float64       `json:"mean_resolve_s"`
	MedianResolveS *float64       `json:"median_resolve_s"`
	ByRule         []AlertRuleRow `json:"by_rule"`
	Rows           []AlertRow     `json:"rows"`
}

type AlertRuleRow struct {
	RuleID   string `json:"rule_id"`
	RuleName string `json:"rule_name"`
	Count    int    `json:"count"`
	Critical int    `json:"critical"`
}

type AlertRow struct {
	ID         uuid.UUID  `json:"id"`
	DeviceID   uuid.UUID  `json:"device_id"`
	Hostname   string     `json:"hostname"`
	RuleID     string     `json:"rule_id"`
	RuleName   string     `json:"rule_name"`
	Instance   string     `json:"instance"`
	Severity   string     `json:"severity"`
	Message    string     `json:"message"`
	Status     string     `json:"status"`
	FiredAt    time.Time  `json:"fired_at"`
	AckedAt    *time.Time `json:"acked_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
	AckS       *float64   `json:"ack_s"`
	ResolveS   *float64   `json:"resolve_s"`
}

// CurrentRow: a latest rule result.
type CurrentRow struct {
	DeviceID uuid.UUID `json:"device_id"`
	Hostname string    `json:"hostname"`
	RuleID   string    `json:"rule_id"`
	RuleName string    `json:"rule_name"`
	Instance string    `json:"instance"`
	State    string    `json:"state"`
	Message  string    `json:"message"`
	Value    *Scalar   `json:"value"`
	Since    time.Time `json:"since"`
}

// interval is a span of one state.
type interval struct {
	start, end time.Time
	state      string
}

type devKey struct {
	dev uuid.UUID
	ResultKey
}

// history indexes the inputs by result.
type history struct {
	in      *ReportInput
	end     time.Time
	trans   map[devKey][]HistoryTransition
	current map[devKey]CurrentResult
	host    map[uuid.UUID]string
}

func newHistory(in *ReportInput) *history {
	h := &history{in: in, end: in.To, trans: map[devKey][]HistoryTransition{}, current: map[devKey]CurrentResult{}, host: map[uuid.UUID]string{}}
	if in.Now.Before(h.end) {
		h.end = in.Now
	}
	for _, d := range in.Devices {
		h.host[d.ID] = d.Hostname
	}
	for _, t := range in.Transitions {
		if _, ok := h.host[t.DeviceID]; !ok || t.PackID != in.Pack.ID {
			continue
		}
		k := devKey{t.DeviceID, t.ResultKey}
		h.trans[k] = append(h.trans[k], t)
	}
	for k := range h.trans {
		ts := h.trans[k]
		sort.SliceStable(ts, func(a, b int) bool { return ts[a].At.Before(ts[b].At) })
	}
	for _, c := range in.Current {
		if _, ok := h.host[c.DeviceID]; !ok || c.PackID != in.Pack.ID {
			continue
		}
		h.current[devKey{c.DeviceID, c.ResultKey}] = c
	}
	return h
}

// intervals returns the states of one result over [From, end). The
// state at From is the last change before it; when history holds none
// (pruned, or recorded only since this server version) the first change
// in the period says what it changed from; with no change at all the
// stored current result holds since its state_since.
func (h *history) intervals(k devKey) []interval {
	iv := h.rawIntervals(k)
	if k.PackID == CoreAgent || len(h.in.Away[k.dev]) == 0 {
		return iv
	}
	return cutAway(iv, h.in.Away[k.dev], h.end)
}

// cutAway replaces the parts of intervals that fall in offline periods
// with HistoryOffline (only where the result existed: "none" stays).
func cutAway(iv []interval, away []AwayPeriod, end time.Time) []interval {
	var out []interval
	for _, x := range iv {
		if x.state == HistoryNone {
			out = append(out, x)
			continue
		}
		cur := x.start
		for _, a := range away {
			aEnd := a.End
			if aEnd.IsZero() || aEnd.After(end) {
				aEnd = end
			}
			s, e := maxTime(a.Start, cur), minTime(aEnd, x.end)
			if !s.Before(e) {
				continue
			}
			if cur.Before(s) {
				out = append(out, interval{cur, s, x.state})
			}
			out = append(out, interval{s, e, HistoryOffline})
			cur = e
		}
		if cur.Before(x.end) {
			out = append(out, interval{cur, x.end, x.state})
		}
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (h *history) rawIntervals(k devKey) []interval {
	from, end := h.in.From, h.end
	if !from.Before(end) {
		return nil
	}
	ts := h.trans[k]
	state := HistoryNone
	i := 0
	for i < len(ts) && !ts[i].At.After(from) {
		state = ts[i].To
		i++
	}
	var out []interval
	cur := from
	if i == 0 {
		switch {
		case len(ts) > 0:
			state = ts[0].From
		default:
			if c, ok := h.current[k]; ok {
				if c.Since.After(from) {
					if !c.Since.Before(end) {
						return []interval{{from, end, HistoryNone}}
					}
					out = append(out, interval{from, c.Since, HistoryNone})
					cur = c.Since
				}
				state = c.State
			}
		}
	}
	for ; i < len(ts) && ts[i].At.Before(end); i++ {
		if ts[i].At.After(cur) {
			out = append(out, interval{cur, ts[i].At, state})
			cur = ts[i].At
		}
		state = ts[i].To
	}
	if cur.Before(end) {
		out = append(out, interval{cur, end, state})
	}
	return out
}

func secondsOf(iv []interval) StateSeconds {
	var s StateSeconds
	for _, x := range iv {
		s.add(x.state, x.end.Sub(x.start).Seconds())
	}
	return s
}

// incidents counts changes into warning or critical from a good state
// within the period. The state before a change is the previous change's
// target (a recorded "from" can be stale: history that started with a
// change from "none", or a pruned predecessor).
func (h *history) incidents(k devKey) int {
	n := 0
	prev := ""
	for i, t := range h.trans[k] {
		before := t.From
		if i > 0 {
			before = prev
		}
		prev = t.To
		if !t.At.Before(h.in.From) && t.At.Before(h.end) && badState(t.To) && !badState(before) {
			n++
		}
	}
	return n
}

// EffectiveChanges drops recorded changes that did not change the state
// (the target equals the previous change's target), for display.
func EffectiveChanges(trans []HistoryTransition) []HistoryTransition {
	var out []HistoryTransition
	for i, t := range trans {
		if i > 0 && trans[i-1].To == t.To {
			continue
		}
		out = append(out, t)
	}
	return out
}

// instanceKeys lists the instances of a rule seen on a device in the
// inputs.
func (h *history) instanceKeys(rule string) []devKey {
	seen := map[devKey]bool{}
	var out []devKey
	add := func(k devKey) {
		if k.RuleID == rule && k.Instance != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range h.trans {
		add(k)
	}
	for k := range h.current {
		add(k)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].dev != out[b].dev {
			return h.host[out[a].dev] < h.host[out[b].dev]
		}
		return out[a].Instance < out[b].Instance
	})
	return out
}

// RunReport computes a report definition over the inputs.
func RunReport(in ReportInput) ReportResult {
	h := newHistory(&in)
	out := ReportResult{Sections: []SectionResult{}}
	for i := range in.Report.Sections {
		out.Sections = append(out.Sections, h.section(&in.Report.Sections[i]))
	}
	return out
}

func (h *history) ruleName(id string) string {
	if r := h.in.Pack.Rule(id); r != nil {
		return r.Name
	}
	return id
}

func (h *history) sectionRules(s *ReportSection) []string {
	if len(s.Rules) > 0 {
		return s.Rules
	}
	ids := make([]string, 0, len(h.in.Pack.Rules))
	for _, r := range h.in.Pack.Rules {
		ids = append(ids, r.ID)
	}
	return ids
}

func defaultTitle(s *ReportSection, p *Pack) string {
	if s.Title != "" {
		return s.Title
	}
	switch s.Type {
	case SectionStateSummary:
		return "Time per state"
	case SectionAvailability:
		return "Availability"
	case SectionTopInstances:
		return "Top instances"
	case SectionTimeseries:
		if m := p.Monitor(s.Monitor); m != nil && m.Name != "" {
			return m.Name
		}
		return s.Value
	case SectionAlerts:
		return "Alerts"
	}
	return "Current state"
}

func (h *history) section(s *ReportSection) SectionResult {
	r := SectionResult{Type: s.Type, Title: defaultTitle(s, h.in.Pack)}
	if h.end.After(h.in.From) {
		r.PeriodS = h.end.Sub(h.in.From).Seconds()
	}
	switch s.Type {
	case SectionStateSummary:
		h.stateSummary(s, &r)
	case SectionAvailability:
		h.availability(s, &r)
	case SectionTopInstances:
		if s.ByOrDefault() == ByValue {
			h.topByValue(s, &r)
		} else {
			h.topByBadTime(s, &r)
		}
	case SectionTimeseries:
		h.timeseries(s, &r)
	case SectionAlerts:
		h.alerts(s, &r)
	case SectionCurrentState:
		h.currentState(s, &r)
	}
	return r
}

func (h *history) stateSummary(s *ReportSection, r *SectionResult) {
	for _, id := range h.sectionRules(s) {
		row := StateSummaryRow{RuleID: id, RuleName: h.ruleName(id)}
		for _, d := range h.in.Devices {
			k := devKey{d.ID, ResultKey{h.in.Pack.ID, id, ""}}
			sec := secondsOf(h.intervals(k))
			if sec.total() > 0 {
				row.Devices++
			}
			row.Seconds.plus(sec)
			row.Incidents += h.incidents(k)
		}
		row.HealthyPct = row.Seconds.availability()
		r.States = append(r.States, row)
	}
	r.Empty = true
	for _, row := range r.States {
		if row.Seconds.total() > 0 {
			r.Empty = false
		}
	}
}

func dayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

func (h *history) availability(s *ReportSection, r *SectionResult) {
	r.RuleID, r.RuleName = s.Rule, h.ruleName(s.Rule)
	a := &AvailabilityData{Daily: []AvailabilityDay{}, Devices: []AvailabilityRow{}}
	days := map[string]*AvailabilityDay{}
	for d := h.in.From.UTC().Truncate(24 * time.Hour); d.Before(h.in.To); d = d.Add(24 * time.Hour) {
		a.Daily = append(a.Daily, AvailabilityDay{Day: dayKey(d)})
	}
	for i := range a.Daily {
		days[a.Daily[i].Day] = &a.Daily[i]
	}
	for _, d := range h.in.Devices {
		k := devKey{d.ID, ResultKey{h.in.Pack.ID, s.Rule, ""}}
		iv := h.intervals(k)
		sec := secondsOf(iv)
		// Split per UTC day for the daily series.
		for _, x := range iv {
			for st := x.start; st.Before(x.end); {
				next := st.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
				if next.After(x.end) {
					next = x.end
				}
				if day := days[dayKey(st)]; day != nil {
					day.Seconds.add(x.state, next.Sub(st).Seconds())
				}
				st = next
			}
		}
		a.Seconds.plus(sec)
		inc := h.incidents(k)
		a.Incidents += inc
		if sec.assessed() <= 0 {
			a.Unmonitored++
			continue
		}
		a.Devices = append(a.Devices, AvailabilityRow{DeviceID: d.ID, Hostname: d.Hostname, Pct: sec.availability(),
			Seconds: sec, DownS: sec.bad(), Incidents: inc})
	}
	for i := range a.Daily {
		a.Daily[i].Pct = a.Daily[i].Seconds.availability()
	}
	a.Pct, a.MonitoredS = a.Seconds.availability(), a.Seconds.assessed()
	sort.SliceStable(a.Devices, func(i, j int) bool {
		x, y := a.Devices[i], a.Devices[j]
		if *x.Pct != *y.Pct {
			return *x.Pct < *y.Pct
		}
		if x.DownS != y.DownS {
			return x.DownS > y.DownS
		}
		return x.Hostname < y.Hostname
	})
	if lim := s.EffectiveLimit(); len(a.Devices) > lim {
		a.Devices, r.Truncated = a.Devices[:lim], true
	}
	r.Empty = a.MonitoredS <= 0
	r.Availability = a
}

func (h *history) topByBadTime(s *ReportSection, r *SectionResult) {
	r.RuleID, r.RuleName, r.By = s.Rule, h.ruleName(s.Rule), ByBadTime
	rule := h.in.Pack.Rule(s.Rule)
	r.Label = h.in.Pack.Monitor(rule.Monitor).instanceLabel()
	rows := []TopInstanceRow{}
	for _, k := range h.instanceKeys(s.Rule) {
		sec := secondsOf(h.intervals(k))
		if sec.bad() <= 0 {
			continue
		}
		row := TopInstanceRow{DeviceID: k.dev, Hostname: h.host[k.dev], Instance: k.Instance, BadS: sec.bad(),
			Seconds: &sec, Incidents: h.incidents(k)}
		if c, ok := h.current[k]; ok {
			row.State = c.State
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].BadS != rows[j].BadS {
			return rows[i].BadS > rows[j].BadS
		}
		return rows[i].Incidents > rows[j].Incidents
	})
	if lim := s.EffectiveLimit(); len(rows) > lim {
		rows, r.Truncated = rows[:lim], true
	}
	r.Instances, r.Empty = rows, len(rows) == 0
	if r.Empty {
		r.Note = "No instance was in a warning or critical state in this period."
	}
}

func (h *history) valueMeta(s *ReportSection, r *SectionResult) *Monitor {
	m := h.in.Pack.Monitor(s.Monitor)
	r.MonitorID, r.Value = s.Monitor, s.Value
	if spec := m.valueSpec(s.Value); spec != nil {
		r.Unit, r.Format, r.Decimals = spec.Unit, spec.Format, spec.Decimals
	}
	r.Label = m.instanceLabel()
	return m
}

type seriesKey struct {
	dev      uuid.UUID
	instance string
}

// aggregate of one series over the whole period.
type seriesAgg struct {
	min, max, sum float64
	n             int
	last          float64
	lastAt        time.Time
}

func (h *history) seriesOf(key string) (map[seriesKey][]ValueBucket, []seriesKey, map[seriesKey]*seriesAgg) {
	by := map[seriesKey][]ValueBucket{}
	for _, b := range h.in.Values[key] {
		if _, ok := h.host[b.DeviceID]; !ok || b.N <= 0 {
			continue
		}
		k := seriesKey{b.DeviceID, b.Instance}
		by[k] = append(by[k], b)
	}
	aggs := map[seriesKey]*seriesAgg{}
	keys := make([]seriesKey, 0, len(by))
	for k, bs := range by {
		sort.Slice(bs, func(a, b int) bool { return bs[a].Start.Before(bs[b].Start) })
		a := &seriesAgg{min: math.Inf(1), max: math.Inf(-1)}
		for _, b := range bs {
			a.min, a.max = math.Min(a.min, b.Min), math.Max(a.max, b.Max)
			a.sum += b.Sum
			a.n += b.N
			if !b.LastAt.Before(a.lastAt) {
				a.last, a.lastAt = b.Last, b.LastAt
			}
		}
		aggs[k] = a
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].dev != keys[b].dev {
			return h.host[keys[a].dev] < h.host[keys[b].dev]
		}
		return keys[a].instance < keys[b].instance
	})
	return by, keys, aggs
}

func fp(v float64) *float64 { v = round2(v); return &v }

func (h *history) topByValue(s *ReportSection, r *SectionResult) {
	h.valueMeta(s, r)
	r.By, r.Stat = ByValue, s.StatOrDefault()
	_, keys, aggs := h.seriesOf(ValueKey(s.Monitor, s.Value))
	rows := []TopInstanceRow{}
	for _, k := range keys {
		a := aggs[k]
		row := TopInstanceRow{DeviceID: k.dev, Hostname: h.host[k.dev], Instance: k.instance,
			Min: fp(a.min), Max: fp(a.max), Avg: fp(a.sum / float64(a.n)), Lst: fp(a.last)}
		switch r.Stat {
		case StatAvg:
			row.V = row.Avg
		case StatMin:
			row.V = row.Min
		case StatLast:
			row.V = row.Lst
		default:
			row.V = row.Max
		}
		rows = append(rows, row)
	}
	asc := r.Stat == StatMin
	sort.SliceStable(rows, func(i, j int) bool {
		if asc {
			return *rows[i].V < *rows[j].V
		}
		return *rows[i].V > *rows[j].V
	})
	if lim := s.EffectiveLimit(); len(rows) > lim {
		rows, r.Truncated = rows[:lim], true
	}
	r.Instances, r.Empty = rows, len(rows) == 0
}

func (h *history) timeseries(s *ReportSection, r *SectionResult) {
	h.valueMeta(s, r)
	by, keys, aggs := h.seriesOf(ValueKey(s.Monitor, s.Value))
	sd := &SeriesData{BucketS: h.in.BucketS, Series: []Series{}, Total: len(keys)}
	// The series with the highest maximum first.
	ranked := append([]seriesKey(nil), keys...)
	sort.SliceStable(ranked, func(a, b int) bool { return aggs[ranked[a]].max > aggs[ranked[b]].max })
	if lim := s.EffectiveLimit(); len(ranked) > lim {
		ranked, r.Truncated = ranked[:lim], true
	}
	multiDevice := len(h.in.Devices) > 1
	for _, k := range ranked {
		dev := k.dev
		label := k.instance
		if multiDevice || label == "" {
			label = strings.TrimSpace(h.host[k.dev] + " " + k.instance)
		}
		se := Series{DeviceID: &dev, Hostname: h.host[k.dev], Instance: k.instance, Label: label, Points: []Point{}}
		for _, b := range by[k] {
			se.Points = append(se.Points, Point{T: b.Start, Min: round2(b.Min), Avg: round2(b.Sum / float64(b.N)), Max: round2(b.Max)})
		}
		sd.Series = append(sd.Series, se)
	}
	if len(keys) > 1 {
		type acc struct {
			min, max, sum float64
			n             int
		}
		buckets := map[time.Time]*acc{}
		for _, k := range keys {
			for _, b := range by[k] {
				a := buckets[b.Start]
				if a == nil {
					a = &acc{min: math.Inf(1), max: math.Inf(-1)}
					buckets[b.Start] = a
				}
				a.min, a.max = math.Min(a.min, b.Min), math.Max(a.max, b.Max)
				a.sum += b.Sum
				a.n += b.N
			}
		}
		ag := &Series{Label: "All", Points: []Point{}}
		for t, a := range buckets {
			ag.Points = append(ag.Points, Point{T: t, Min: round2(a.min), Avg: round2(a.sum / float64(a.n)), Max: round2(a.max)})
		}
		sort.Slice(ag.Points, func(i, j int) bool { return ag.Points[i].T.Before(ag.Points[j].T) })
		sd.Aggregate = ag
	}
	if s.Rule != "" {
		sd.Thresholds = h.thresholds(s.Rule)
	}
	r.Series, r.Empty = sd, len(keys) == 0
	if r.Series.Thresholds != nil {
		r.RuleID, r.RuleName = s.Rule, h.ruleName(s.Rule)
	}
}

// thresholds draws the effective levels when every device in scope that
// runs the rule has the same ones, else the pack's defaults.
func (h *history) thresholds(ruleID string) *ThresholdSet {
	rule := h.in.Pack.Rule(ruleID)
	num := func(s *Scalar) *float64 {
		if s == nil || s.IsStr {
			return nil
		}
		v := s.Num
		return &v
	}
	out := &ThresholdSet{Operator: rule.Operator, Warning: num(rule.Warning), Critical: num(rule.Critical), Source: "default"}
	var first *Thresholds
	same := true
	for _, d := range h.in.Devices {
		t, ok := d.Thresholds[ruleID]
		if !ok {
			continue
		}
		if first == nil {
			first = &t
			continue
		}
		if !scalarEq(first.Warning, t.Warning) || !scalarEq(first.Critical, t.Critical) {
			same = false
		}
	}
	if first != nil && same {
		out.Warning, out.Critical, out.Source = num(first.Warning), num(first.Critical), "effective"
	}
	return out
}

func scalarEq(a, b *Scalar) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (h *history) alerts(s *ReportSection, r *SectionResult) {
	rules := map[string]bool{}
	for _, id := range s.Rules {
		rules[id] = true
	}
	a := &AlertsData{ByRule: []AlertRuleRow{}, Rows: []AlertRow{}}
	byRule := map[string]*AlertRuleRow{}
	var ackSum, resSum float64
	var resolves []float64
	for _, al := range h.in.Alerts {
		if _, ok := h.host[al.DeviceID]; !ok {
			continue
		}
		if len(rules) > 0 && !rules[al.RuleID] {
			continue
		}
		a.Total++
		if al.Severity == string(SeverityCritical) {
			a.Critical++
		} else {
			a.Warning++
		}
		if al.Status == "firing" {
			a.Open++
		}
		row := AlertRow{ID: al.ID, DeviceID: al.DeviceID, Hostname: al.Hostname, RuleID: al.RuleID, RuleName: h.ruleName(al.RuleID),
			Instance: al.Instance, Severity: al.Severity, Message: al.Message, Status: al.Status, FiredAt: al.FiredAt,
			AckedAt: al.AckedAt, ResolvedAt: al.ResolvedAt}
		if al.AckedAt != nil {
			v := math.Max(0, al.AckedAt.Sub(al.FiredAt).Seconds())
			row.AckS = &v
			a.Acknowledged++
			ackSum += v
		}
		if al.ResolvedAt != nil {
			v := math.Max(0, al.ResolvedAt.Sub(al.FiredAt).Seconds())
			row.ResolveS = &v
			resSum += v
			resolves = append(resolves, v)
		}
		br := byRule[al.RuleID]
		if br == nil {
			br = &AlertRuleRow{RuleID: al.RuleID, RuleName: row.RuleName}
			byRule[al.RuleID] = br
		}
		br.Count++
		if al.Severity == string(SeverityCritical) {
			br.Critical++
		}
		if len(a.Rows) < s.EffectiveLimit() {
			a.Rows = append(a.Rows, row)
		} else {
			r.Truncated = true
		}
	}
	if a.Acknowledged > 0 {
		a.MeanAckS = fp(ackSum / float64(a.Acknowledged))
	}
	if len(resolves) > 0 {
		a.MeanResolveS = fp(resSum / float64(len(resolves)))
		sort.Float64s(resolves)
		m := resolves[len(resolves)/2]
		if len(resolves)%2 == 0 {
			m = (resolves[len(resolves)/2-1] + m) / 2
		}
		a.MedianResolveS = fp(m)
	}
	for _, br := range byRule {
		a.ByRule = append(a.ByRule, *br)
	}
	sort.Slice(a.ByRule, func(i, j int) bool {
		if a.ByRule[i].Count != a.ByRule[j].Count {
			return a.ByRule[i].Count > a.ByRule[j].Count
		}
		return a.ByRule[i].RuleID < a.ByRule[j].RuleID
	})
	if h.in.AlertsTruncated {
		r.Truncated = true
		r.Note = "The period holds more alerts than one report carries; the oldest are left out."
	}
	r.Alerts, r.Empty = a, a.Total == 0
}

func (h *history) currentState(s *ReportSection, r *SectionResult) {
	want := map[string]bool{}
	for _, id := range h.sectionRules(s) {
		want[id] = true
	}
	// Instance rows where a rule has them, else its summary.
	hasInst := map[devKey]bool{}
	for k := range h.current {
		if k.Instance != "" {
			hasInst[devKey{k.dev, ResultKey{k.PackID, k.RuleID, ""}}] = true
		}
	}
	rows := []CurrentRow{}
	for k, c := range h.current {
		if !want[k.RuleID] || (k.Instance == "" && hasInst[k]) {
			continue
		}
		rows = append(rows, CurrentRow{DeviceID: k.dev, Hostname: h.host[k.dev], RuleID: k.RuleID, RuleName: h.ruleName(k.RuleID),
			Instance: k.Instance, State: c.State, Message: c.Message, Value: c.Value, Since: c.Since})
	}
	sort.Slice(rows, func(i, j int) bool {
		x, y := rows[i], rows[j]
		if rx, ry := State(x.State).Rank(), State(y.State).Rank(); rx != ry {
			return rx > ry
		}
		if x.Hostname != y.Hostname {
			return x.Hostname < y.Hostname
		}
		if x.RuleID != y.RuleID {
			return x.RuleID < y.RuleID
		}
		return x.Instance < y.Instance
	})
	if lim := s.EffectiveLimit(); len(rows) > lim {
		rows, r.Truncated = rows[:lim], true
	}
	r.Current, r.Empty = rows, len(rows) == 0
}

// BucketSize picks the value bucket for a period: whole hours, at most
// about 240 buckets (1 h for 10 days, 3 h for a month, a day for a year).
func BucketSize(from, to time.Time) time.Duration {
	hours := to.Sub(from).Hours()
	for _, b := range []int{1, 2, 3, 6, 12, 24} {
		if hours/float64(b) <= 240 {
			return time.Duration(b) * time.Hour
		}
	}
	return 48 * time.Hour
}

// StateInterval is a span of one state of a rule result (JSON for the
// device rule history).
type StateInterval struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	State string    `json:"state"`
}

// ResultIntervals returns the states of one rule result over [from,
// min(to, now)) from its transitions (in the period, plus the last one
// before it) and its current stored result (nil when none), with the
// same rules as reports. Adjacent spans of one state are merged.
func ResultIntervals(from, to, now time.Time, trans []HistoryTransition, cur *CurrentResult, away []AwayPeriod) []StateInterval {
	k := devKey{}
	if len(trans) > 0 {
		k = devKey{trans[0].DeviceID, trans[0].ResultKey}
	} else if cur != nil {
		k = devKey{cur.DeviceID, cur.ResultKey}
	}
	in := &ReportInput{Pack: &Pack{ID: k.PackID}, From: from, To: to, Now: now,
		Devices: []ReportDevice{{ID: k.dev}}, Transitions: trans, Away: map[uuid.UUID][]AwayPeriod{k.dev: away}}
	if cur != nil {
		in.Current = []CurrentResult{*cur}
	}
	out := []StateInterval{}
	for _, iv := range newHistory(in).intervals(k) {
		if n := len(out); n > 0 && out[n-1].State == iv.state {
			out[n-1].To = iv.end
			continue
		}
		out = append(out, StateInterval{From: iv.start, To: iv.end, State: iv.state})
	}
	return out
}

// MarshalJSON writes whole seconds (sums of spans carry float noise).
func (s StateSeconds) MarshalJSON() ([]byte, error) {
	type plain StateSeconds
	return json.Marshal(plain{math.Round(s.Healthy), math.Round(s.Warning), math.Round(s.Critical), math.Round(s.Unknown),
		math.Round(s.Offline)})
}

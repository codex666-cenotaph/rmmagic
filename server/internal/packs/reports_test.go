package packs

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func manifestWithReports(reports string) string {
	return `{"format_version":1,"id":"acme.q","name":"Q","version":"1.0.0","kind":"app","parent":"os",
	"detection":{"probes":[{"type":"always"}]},
	"monitors":[{"id":"depth","name":"Depth","source":"script","scripts":[{"os":"linux","language":"bash","body":"echo"}],
	  "interval_s":60,"timeout_s":10,"instances":{"label":"Queue"},
	  "values":[{"name":"n","type":"number","unit":"msgs"},{"name":"state","type":"string"}]}],
	"rules":[{"id":"depth","name":"Depth","kind":"threshold","monitor":"depth","value":"n","operator":">=","warning":10,"critical":20,
	          "message":"Queue {instance} holds {value} {unit}"},
	         {"id":"state","name":"State","kind":"threshold","monitor":"depth","value":"state","operator":"!=","critical":"ok"}],
	"reports":` + reports + `}`
}

func TestReportValidation(t *testing.T) {
	ok := []string{
		`[{"id":"a","name":"A","sections":[{"type":"state_summary"},{"type":"alerts","rules":["depth"],"limit":5},
		  {"type":"availability","rule":"state"},{"type":"top_instances","rule":"depth"},
		  {"type":"top_instances","by":"value","monitor":"depth","value":"n","stat":"avg"},
		  {"type":"timeseries","monitor":"depth","value":"n","rule":"depth"},{"type":"current_state"}]}]`,
	}
	for _, r := range ok {
		p, err := Parse([]byte(manifestWithReports(r)))
		if err != nil {
			t.Fatalf("valid report refused: %v", err)
		}
		if len(p.ReportDefs()) != 1 || len(p.ReportDefs()[0].Sections) != 7 {
			t.Fatalf("defs: %+v", p.ReportDefs())
		}
	}
	bad := map[string]string{
		`[{"id":"a","name":"A"}]`:                                                                                                   "sections",
		`[{"id":"a","name":"A","sections":[{"type":"pie"}]}]`:                                                                       "type must be",
		`[{"id":"a","name":"A","sections":[{"type":"availability"}]}]`:                                                              "rule required",
		`[{"id":"a","name":"A","sections":[{"type":"availability","rule":"nope"}]}]`:                                                "unknown rule",
		`[{"id":"a","name":"A","sections":[{"type":"timeseries","monitor":"depth","value":"state"}]}]`:                              "not a number",
		`[{"id":"a","name":"A","sections":[{"type":"timeseries","monitor":"depth","value":"n","rule":"state"}]}]`:                   "threshold rule on",
		`[{"id":"a","name":"A","sections":[{"type":"state_summary","limit":5}]}]`:                                                   "limit",
		`[{"id":"a","name":"A","sections":[{"type":"alerts","limit":5000}]}]`:                                                       "limit must be",
		`[{"id":"a","name":"A","sections":[{"type":"state_summary","monitor":"depth"}]}]`:                                           "not apply",
		`[{"id":"a","name":"A","sections":[{"type":"current_state","query":"x"}]}]`:                                                 "unknown field",
		`[{"id":"a","name":"A","sections":[{"type":"top_instances","by":"value","monitor":"depth","value":"n","stat":"p95"}]}]`:     "stat must be",
		`[{"id":"a","name":"A","sections":[{"type":"state_summary"}]},{"id":"a","name":"B","sections":[{"type":"state_summary"}]}]`: "duplicate",
	}
	for r, want := range bad {
		_, err := Parse([]byte(manifestWithReports(r)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", r, err, want)
		}
	}
}

// A manifest stored before reports were interpreted keeps working: its
// legacy entries are ignored (and listed), the digest does not change,
// and a new import refuses them.
func TestParseStoredLegacyReports(t *testing.T) {
	m := manifestWithReports(`[{"id":"inventory","name":"Inventory","columns":["a"]},
		{"id":"ok","name":"OK","sections":[{"type":"current_state"}]}]`)
	if _, err := Parse([]byte(m)); err == nil {
		t.Fatal("strict parse accepted a legacy report")
	}
	p, err := ParseStored([]byte(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ReportDefs()) != 1 || p.ReportDefs()[0].ID != "ok" || len(p.InvalidReports()) != 1 {
		t.Fatalf("defs %+v invalid %v", p.ReportDefs(), p.InvalidReports())
	}
	if _, err := Builtin().With(p); err != nil {
		t.Fatalf("registry refused a stored pack: %v", err)
	}
	q, _ := ParseStored([]byte(m))
	if p.Digest() != q.Digest() || !strings.Contains(string(jsonOf(p)), `"columns"`) {
		t.Fatal("stored reports must be kept verbatim")
	}
	// Not even the reserved shape: refused in both modes.
	if _, err := ParseStored([]byte(manifestWithReports(`[{"name":"x"}]`))); err == nil {
		t.Fatal("report without id accepted")
	}
}

func TestBuiltinPacksHaveReports(t *testing.T) {
	for _, p := range Builtin().List() {
		if len(p.ReportDefs()) == 0 {
			t.Errorf("%s has no report", p.ID)
		}
		if len(p.InvalidReports()) > 0 {
			t.Errorf("%s: %v", p.ID, p.InvalidReports())
		}
	}
}

func TestHealthyMessages(t *testing.T) {
	id := uuid.New()
	st := healthyState(id)
	st.Services = map[string]string{"nginx.service": "running", "cron.service": "running"}
	eff := Merge(Builtin(), []ScopedAssignment{
		assign(CoreAgent, 0, nil), assign(CoreDisk, 0, nil),
		assign(CoreOS, 0, map[string]Override{"service_down": {Params: json.RawMessage(`{"services":["nginx.service","cron.service"]}`)}}),
	})
	res := Evaluate(testNow, eff, st)
	want := map[string]string{
		"core.agent/offline":   "Device online, last seen 10s ago",
		"core.disk/usage":      "All 2 mounts OK",
		"core.os/service_down": "All 2 watched services running",
	}
	for _, r := range res.Rules {
		if w, ok := want[RuleKey(r.PackID, r.RuleID)]; ok && r.Instance == "" && r.Message != w {
			t.Errorf("%s/%s: %q, want %q", r.PackID, r.RuleID, r.Message, w)
		}
	}
	// Firing messages are unchanged.
	seen := testNow.Add(-2 * time.Hour)
	st.LastSeenAt = &seen
	res = Evaluate(testNow, eff, st)
	if len(res.Findings) == 0 || !strings.Contains(res.Findings[0].Message, "is offline (last seen 2h0m0s ago)") {
		t.Fatalf("offline finding: %+v", res.Findings)
	}
}

func TestBuiltinSummaryCounts(t *testing.T) {
	o := outcome{all: true, instances: []string{"a", "b", "c", "d"}, conds: []condition{{instance: "c", key: "container:c"}}}
	if got := builtinSummary(EvalDocker, o); got != "1 of 4 containers with a problem" {
		t.Fatal(got)
	}
	if got := builtinSummary(EvalDocker, outcome{all: true, instances: []string{"a"}}); got != "Daemon up, 1 container OK" {
		t.Fatal(got)
	}
	if got := builtinSummary(EvalServiceState, outcome{all: true}); got != "No services watched" {
		t.Fatal(got)
	}
}

func TestMessageTemplateSpacing(t *testing.T) {
	p, err := Parse([]byte(manifestWithReports(`[]`)))
	if err != nil {
		t.Fatal(err)
	}
	r := p.Rule("depth")
	spec := p.Monitor("depth").valueSpec("n")
	got := renderMessage(r, spec, "h", "q1", Num(60), Num(20), SeverityCritical)
	if got != "Queue q1 holds 60 msgs" {
		t.Fatalf("%q", got)
	}
}

func TestHistorySamples(t *testing.T) {
	id := uuid.New()
	st := healthyState(id)
	for i := 0; i < 30; i++ {
		st.Disks = append(st.Disks, DiskUsage{Mount: "/m" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Used: 1, Total: 10})
	}
	eff := Merge(Builtin(), []ScopedAssignment{assign(CoreCPU, 0, nil), assign(CoreDisk, 0, nil), assign(CoreDocker, 0, nil)})
	det := map[string]string{CoreCPU: DetectPositive, CoreDisk: DetectPositive, CoreDocker: DetectUnknown}
	s := HistorySamples(testNow, eff, st, det)
	byValue := map[string]map[string]bool{}
	for _, x := range s {
		if x.PackID == CoreDocker {
			t.Fatal("undetected pack recorded")
		}
		k := x.PackID + "/" + x.Value
		if byValue[k] == nil {
			byValue[k] = map[string]bool{}
		}
		byValue[k][x.Instance] = true
	}
	if len(byValue["core.disk/usage_pct"]) != MaxValueInstances || len(byValue["core.disk/used_bytes"]) != MaxValueInstances {
		t.Fatalf("disk series not capped: %d", len(byValue["core.disk/usage_pct"]))
	}
	if !byValue["core.cpu/usage_pct"][""] || byValue["core.disk/total_bytes"] != nil {
		t.Fatalf("wrong values recorded: %v", byValue)
	}
	// Stale stats: nothing.
	st.HasRecentStats = false
	if n := len(HistorySamples(testNow, eff, st, det)); n != 0 {
		t.Fatalf("stale stats recorded %d samples", n)
	}
}

func TestRuleTransitions(t *testing.T) {
	old := map[ResultKey]string{
		{"core.disk", "usage", ""}:  "healthy",
		{"core.disk", "usage", "/"}: "healthy",
		{"core.cpu", "usage", ""}:   "warning",
	}
	var results []RuleResult
	results = append(results, RuleResult{PackID: "core.disk", RuleID: "usage", State: StateWarning},
		RuleResult{PackID: "core.disk", RuleID: "usage", Instance: "/", State: StateWarning})
	for i := 0; i < 60; i++ {
		results = append(results, RuleResult{PackID: "core.disk", RuleID: "usage", Instance: "/z" + string(rune('a'+i/26)) + string(rune('a'+i%26)), State: StateHealthy})
	}
	// Instance 60 (beyond the cap) goes critical: still recorded.
	results[len(results)-1].State = StateCritical
	tr, dropped := RuleTransitions(old, results)
	if dropped != 0 {
		t.Fatal(dropped)
	}
	got := map[ResultKey][2]string{}
	for _, x := range tr {
		got[x.ResultKey] = [2]string{x.From, x.To}
	}
	if got[ResultKey{"core.disk", "usage", ""}] != [2]string{"healthy", "warning"} ||
		got[ResultKey{"core.disk", "usage", "/"}] != [2]string{"healthy", "warning"} ||
		got[ResultKey{"core.cpu", "usage", ""}] != [2]string{"warning", HistoryNone} {
		t.Fatalf("%v", got)
	}
	last := results[len(results)-1]
	if got[ResultKey{"core.disk", "usage", last.Instance}] != [2]string{HistoryNone, "critical"} {
		t.Fatal("bad instance beyond the cap not recorded")
	}
	// 1 (/) + 49 tracked new healthy instances + the critical one + 2 summaries.
	if len(tr) != 2+1+49+1 {
		t.Fatalf("%d transitions", len(tr))
	}
	if tr[0].Instance != "" {
		t.Fatal("summaries go first")
	}
}

func TestResultIntervalsAndReport(t *testing.T) {
	p, _ := Builtin().Get(CoreAgent)
	dev := uuid.New()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(48 * time.Hour)
	k := ResultKey{CoreAgent, "offline", ""}
	tr := []HistoryTransition{
		{DeviceID: dev, ResultKey: k, At: from.Add(-time.Hour), From: "none", To: "healthy"},
		{DeviceID: dev, ResultKey: k, At: from.Add(10 * time.Hour), From: "healthy", To: "warning"},
		{DeviceID: dev, ResultKey: k, At: from.Add(11 * time.Hour), From: "warning", To: "critical"},
		{DeviceID: dev, ResultKey: k, At: from.Add(12 * time.Hour), From: "critical", To: "healthy"},
	}
	iv := ResultIntervals(from, to, to.Add(time.Hour), tr, nil, nil)
	if len(iv) != 4 || iv[0].State != "healthy" || iv[1].State != "warning" || !iv[3].To.Equal(to) {
		t.Fatalf("%+v", iv)
	}
	in := ReportInput{Pack: p, Report: p.Report("availability"), From: from, To: to, Now: to.Add(time.Hour),
		Devices: []ReportDevice{{ID: dev, Hostname: "web-1"}}, Transitions: tr,
		Current: []CurrentResult{{DeviceID: dev, ResultKey: k, State: "healthy", Since: from.Add(12 * time.Hour)}}}
	res := RunReport(in)
	a := res.Sections[0].Availability
	if a == nil || *a.Pct != round2(46.0/48*100) || a.Incidents != 1 || len(a.Daily) != 2 || *a.Daily[1].Pct != 100 {
		t.Fatalf("%+v", a)
	}
	ss := res.Sections[1].States[0]
	if ss.Seconds.Warning != 3600 || ss.Seconds.Critical != 3600 || ss.Devices != 1 {
		t.Fatalf("%+v", ss)
	}
	// No transitions: the current result holds since state_since; time
	// before it is not monitored. Nothing is counted after now.
	cur := &CurrentResult{DeviceID: dev, ResultKey: k, State: "critical", Since: from.Add(24 * time.Hour)}
	iv = ResultIntervals(from, to, from.Add(36*time.Hour), nil, cur, nil)
	if len(iv) != 2 || iv[0].State != HistoryNone || iv[1].State != "critical" || !iv[1].To.Equal(from.Add(36*time.Hour)) {
		t.Fatalf("%+v", iv)
	}
	// Pruned history: the first change in the period says what held before.
	iv = ResultIntervals(from, to, to, tr[1:], nil, nil)
	if iv[0].State != "healthy" || !iv[0].From.Equal(from) {
		t.Fatalf("%+v", iv)
	}
}

func TestReportValuesAndThresholds(t *testing.T) {
	p, _ := Builtin().Get(CoreDisk)
	d1, d2 := uuid.New(), uuid.New()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(3 * time.Hour)
	w80, c90 := NumPtr(80), NumPtr(90)
	var vals []ValueBucket
	for h := 0; h < 3; h++ {
		at := from.Add(time.Duration(h) * time.Hour)
		vals = append(vals,
			ValueBucket{DeviceID: d1, Instance: "/", Start: at, Min: 50, Max: 60 + float64(h), Sum: 110, N: 2, Last: 60 + float64(h), LastAt: at},
			ValueBucket{DeviceID: d2, Instance: "/var", Start: at, Min: 80, Max: 95, Sum: 170, N: 2, Last: 90, LastAt: at})
	}
	in := ReportInput{Pack: p, Report: p.Report("capacity"), From: from, To: to, Now: to,
		Devices: []ReportDevice{{ID: d1, Hostname: "a", Thresholds: map[string]Thresholds{"usage": {Warning: w80, Critical: c90}}},
			{ID: d2, Hostname: "b", Thresholds: map[string]Thresholds{"usage": {Warning: w80, Critical: c90}}}},
		Values: map[string][]ValueBucket{ValueKey("volumes", "usage_pct"): vals}, BucketS: 3600}
	res := RunReport(in)
	ts := res.Sections[0].Series
	if ts == nil || len(ts.Series) != 2 || ts.Series[0].Hostname != "b" || ts.Aggregate == nil || len(ts.Aggregate.Points) != 3 {
		t.Fatalf("%+v", ts)
	}
	if ts.Thresholds.Source != "effective" || *ts.Thresholds.Warning != 80 {
		t.Fatalf("%+v", ts.Thresholds)
	}
	top := res.Sections[1].Instances
	if len(top) != 2 || top[0].Instance != "/var" || *top[0].V != 90 || *top[1].V != 62 {
		t.Fatalf("%+v", top)
	}
	// Devices disagree: the pack default is drawn.
	in.Devices[1].Thresholds["usage"] = Thresholds{Critical: c90}
	if th := RunReport(in).Sections[0].Series.Thresholds; th.Source != "default" || *th.Warning != 85 {
		t.Fatalf("%+v", th)
	}
}

func jsonOf(v any) []byte { b, _ := json.Marshal(v); return b }

// A change recorded from "none" after earlier history (history that
// started later, or a duplicate) is no new incident and no change.
func TestIncidentsUseThePreviousState(t *testing.T) {
	p, _ := Builtin().Get(CoreDocker)
	dev := uuid.New()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	k := ResultKey{CoreDocker, "health", "db"}
	tr := []HistoryTransition{
		{DeviceID: dev, ResultKey: k, At: from.Add(time.Hour), From: "healthy", To: "critical"},
		{DeviceID: dev, ResultKey: k, At: from.Add(2 * time.Hour), From: "none", To: "critical"},
	}
	in := ReportInput{Pack: p, Report: p.Report("containers"), From: from, To: from.Add(24 * time.Hour), Now: from.Add(24 * time.Hour),
		Devices: []ReportDevice{{ID: dev, Hostname: "d"}}, Transitions: tr}
	rows := RunReport(in).Sections[0].Instances
	if len(rows) != 1 || rows[0].Incidents != 1 || rows[0].BadS != 23*3600 {
		t.Fatalf("%+v", rows)
	}
	if n := len(EffectiveChanges(tr)); n != 1 {
		t.Fatalf("effective changes %d", n)
	}
}

package packs

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var testNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func assign(packID string, rank int, ov map[string]Override) ScopedAssignment {
	return ScopedAssignment{ID: uuid.New(), PackID: packID, ScopeRank: rank, Overrides: ov}
}

func allCore() []ScopedAssignment {
	var out []ScopedAssignment
	for _, p := range Builtin().List() {
		out = append(out, assign(p.ID, 0, nil))
	}
	return out
}

func healthyState(id uuid.UUID) DeviceState {
	seen := testNow.Add(-10 * time.Second)
	return DeviceState{
		DeviceID: id, Hostname: "web-1", OS: "linux", LastSeenAt: &seen,
		HasRecentStats: true, AvgCPUPct: 50, MemUsedPct: 50,
		Disks:         []DiskUsage{{Mount: "/", Used: 50, Total: 100}, {Mount: "/data", Used: 10, Total: 100}},
		ServicesFresh: true, Services: map[string]string{"nginx.service": "running"},
	}
}

func findingKeys(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.DedupKey)
	}
	sort.Strings(out)
	return out
}

func TestEvaluateThresholdLevels(t *testing.T) {
	id := uuid.New()
	eff := Merge(Builtin(), []ScopedAssignment{assign(CoreCPU, 0, nil), assign(CoreDisk, 0, nil)})
	cases := []struct {
		cpu   float64
		state State
	}{{50, StateHealthy}, {90, StateWarning}, {97.9, StateWarning}, {98, StateCritical}}
	for _, c := range cases {
		st := healthyState(id)
		st.AvgCPUPct = c.cpu
		res := Evaluate(testNow, eff, st)
		var cpu RuleResult
		for _, r := range res.Rules {
			if r.PackID == CoreCPU {
				cpu = r
			}
		}
		if cpu.State != c.state || !cpu.Evaluated {
			t.Fatalf("cpu %v: state %s evaluated %v", c.cpu, cpu.State, cpu.Evaluated)
		}
		if c.state == StateHealthy {
			if len(res.Findings) != 0 {
				t.Fatalf("cpu %v: findings %v", c.cpu, res.Findings)
			}
			continue
		}
		f := res.Findings[0]
		if f.DedupKey != id.String()+":core.cpu/usage" || string(f.Severity) != string(c.state) {
			t.Fatalf("finding %+v", f)
		}
	}

	// The legacy message format is kept for the built-in packs.
	st := healthyState(id)
	st.AvgCPUPct = 98.6
	res := Evaluate(testNow, eff, st)
	if got, want := res.Findings[0].Message, "CPU usage on web-1 is 99% (threshold 98%)"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
}

func TestEvaluateDiskInstances(t *testing.T) {
	id := uuid.New()
	st := healthyState(id)
	st.Disks = []DiskUsage{{Mount: "/", Used: 96, Total: 100}, {Mount: "/data", Used: 86, Total: 100}, {Mount: "/proc", Used: 0, Total: 0}}
	eff := Merge(Builtin(), []ScopedAssignment{assign(CoreDisk, 0, nil)})
	res := Evaluate(testNow, eff, st)
	want := []string{id.String() + ":core.disk/usage:/", id.String() + ":core.disk/usage:/data"}
	if got := findingKeys(res.Findings); !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	disk := res.Tree.Children[0]
	if disk.PackID != CoreDisk || disk.State != StateCritical || len(disk.Children) != 2 {
		t.Fatalf("disk node %+v", disk)
	}
	if disk.Children[0].Instance != "/" || disk.Children[0].State != StateCritical || disk.Children[0].Label != "Mount" ||
		disk.Children[1].State != StateWarning {
		t.Fatalf("instances %+v %+v", disk.Children[0], disk.Children[1])
	}
	if disk.Rules[0].Message != "Disk usage: 2 of 2 mounts with a problem" {
		t.Fatalf("summary %q", disk.Rules[0].Message)
	}

	// Instance filter (legacy disk_pct.mounts).
	eff = Merge(Builtin(), []ScopedAssignment{assign(CoreDisk, 0, map[string]Override{
		"usage": {Params: json.RawMessage(`{"instances":["/data"]}`)}})})
	res = Evaluate(testNow, eff, st)
	if got := findingKeys(res.Findings); !slices.Equal(got, want[1:]) {
		t.Fatalf("filtered keys %v", got)
	}
	// The whole rule was evaluated, so an alert on / (no longer watched) resolves.
	if !Resolvable(res.Evaluated, CoreDisk, "usage", want[0]) {
		t.Fatal("rule-level evaluation must cover unwatched mounts")
	}
}

func TestEvaluateStaleIsUnknownAndHeld(t *testing.T) {
	id := uuid.New()
	st := healthyState(id)
	st.HasRecentStats, st.ServicesFresh = false, false
	st.AvgCPUPct = 100
	eff := Merge(Builtin(), []ScopedAssignment{
		assign(CoreCPU, 0, nil), assign(CoreMemory, 0, nil), assign(CoreDisk, 0, nil),
		assign(CoreOS, 0, map[string]Override{"service_down": {Params: json.RawMessage(`{"services":["cron.service"]}`)}}),
	})
	res := Evaluate(testNow, eff, st)
	if len(res.Findings) != 0 || len(res.Evaluated) != 0 {
		t.Fatalf("stale data must be skipped: %v %v", res.Findings, res.Evaluated)
	}
	for _, n := range res.Tree.Children {
		if n.State != StateUnknown {
			t.Errorf("%s: state %s, want unknown", n.ID, n.State)
		}
	}
	if res.Tree.State != StateUnknown {
		t.Fatalf("device %s", res.Tree.State)
	}
}

func TestEvaluateOffline(t *testing.T) {
	id := uuid.New()
	eff := Merge(Builtin(), []ScopedAssignment{assign(CoreAgent, 0, nil), assign(CoreCPU, 0, nil)})
	st := healthyState(id)
	long := testNow.Add(-2 * time.Hour)
	st.LastSeenAt, st.HasRecentStats = &long, false
	res := Evaluate(testNow, eff, st)
	if len(res.Findings) != 1 || res.Findings[0].Severity != SeverityCritical {
		t.Fatalf("findings %+v", res.Findings)
	}
	if got := res.Findings[0].Message; got != "Device web-1 is offline (last seen 2h0m0s ago)" {
		t.Fatalf("message %q", got)
	}
	// Agent critical, CPU unknown (stale) -> device critical.
	if res.Tree.State != StateCritical || res.Tree.Children[0].State != StateCritical || res.Tree.Children[1].State != StateUnknown {
		t.Fatalf("tree %+v", res.Tree)
	}

	// Never seen: evaluated (nothing to resolve wrongly), no alert, unknown.
	st.LastSeenAt = nil
	res = Evaluate(testNow, eff, st)
	if len(res.Findings) != 0 || !Resolvable(res.Evaluated, CoreAgent, "offline", "x") || res.Rules[0].State != StateUnknown {
		t.Fatalf("never seen: %+v", res)
	}
}

func TestTreeShape(t *testing.T) {
	id := uuid.New()
	st := healthyState(id)
	st.Software = SoftwareState{
		Evaluated: map[string]bool{"docker": true, "kubernetes": true},
		Installed: map[string]bool{"docker": true},
		Docker: &MonitorState[DockerData]{Data: DockerData{Containers: []DockerContainer{
			{Name: "web", State: "running"}, {Name: "db", State: "running", Health: "unhealthy"},
		}}},
	}
	res := Evaluate(testNow, Merge(Builtin(), allCore()), st)

	var ids []string
	for _, n := range res.Tree.Children {
		ids = append(ids, n.ID)
	}
	// Hardware (no BMC) and Kubernetes (uninstalled) are left out.
	if want := []string{CoreAgent, CoreOS, CoreCPU, CoreMemory, CoreDisk}; !slices.Equal(ids, want) {
		t.Fatalf("device children %v, want %v", ids, want)
	}
	osNode := res.Tree.Children[1]
	// The OS node holds its service instances (none configured) and Docker.
	if len(osNode.Children) != 1 || osNode.Children[0].ID != CoreDocker {
		t.Fatalf("os children %+v", osNode.Children)
	}
	docker := osNode.Children[0]
	if docker.State != StateWarning || len(docker.Children) != 2 || docker.Children[0].Instance != "db" ||
		docker.Children[0].State != StateWarning || docker.Children[1].State != StateHealthy {
		t.Fatalf("docker node %+v", docker)
	}
	if osNode.State != StateWarning || res.Tree.State != StateWarning || res.Tree.Name != "web-1" {
		t.Fatalf("roll-up: os %s device %s", osNode.State, res.Tree.State)
	}
	b, err := json.Marshal(res.Tree)
	if err != nil || !strings.Contains(string(b), `"id":"core.docker:db"`) {
		t.Fatalf("tree JSON: %s %v", b, err)
	}
}

func TestTreeImplicitOSNode(t *testing.T) {
	st := healthyState(uuid.New())
	st.Software.Installed = map[string]bool{"docker": true}
	eff := Merge(Builtin(), []ScopedAssignment{assign(CoreAgent, 0, nil), assign(CoreCPU, 0, nil), assign(CoreDocker, 0, nil)})
	res := Evaluate(testNow, eff, st)
	if len(res.Tree.Children) != 3 || res.Tree.Children[1].ID != CoreOS || res.Tree.Children[1].AssignmentID != nil {
		t.Fatalf("children %+v", res.Tree.Children)
	}
	// Docker detected (installed) but no fresh snapshot: unknown.
	if d := res.Tree.Children[1].Children[0]; d.ID != CoreDocker || d.State != StateUnknown {
		t.Fatalf("docker %+v", d)
	}
	if res.Tree.Children[1].State != StateUnknown {
		t.Fatal("implicit OS node rolls up its children")
	}
}

func TestEmptyTree(t *testing.T) {
	res := Evaluate(testNow, Effective{}, healthyState(uuid.New()))
	if res.Tree.State != StateNone || len(res.Tree.Children) != 0 {
		t.Fatalf("tree %+v", res.Tree)
	}
}

func TestDetection(t *testing.T) {
	mk := func(match string, probes ...Probe) *Pack {
		return &Pack{ID: "x.y", Detection: Detection{Match: match, Probes: probes}}
	}
	win := Probe{Type: ProbeOS, OS: []string{"windows"}}
	svc := Probe{Type: ProbeService, Name: "MSSQLSERVER"}
	file := Probe{Type: ProbeFile, Path: "/etc/x"}
	st := DeviceState{OS: "windows", ServicesFresh: true, Services: map[string]string{"MSSQLSERVER": "running"}}
	cases := []struct {
		name string
		p    *Pack
		st   DeviceState
		want detection
	}{
		{"os match", mk("", win), st, detectPositive},
		{"os mismatch", mk("", win), DeviceState{OS: "linux"}, detectNegative},
		{"os unknown", mk("", win), DeviceState{}, detectUnknown},
		{"service stale", mk("", svc), DeviceState{}, detectUnknown},
		{"all positive", mk("all", win, svc), st, detectPositive},
		{"all one negative", mk("all", win, svc), DeviceState{OS: "linux"}, detectNegative},
		{"any with unknown agent probe", mk("any", file), st, detectUnknown},
		{"any: positive beats unknown", mk("any", file, svc), st, detectPositive},
		{"any: unknown beats negative", mk("any", file, Probe{Type: ProbeOS, OS: []string{"darwin"}}), st, detectUnknown},
		{"agent probe reported", mk("", file), DeviceState{Detections: map[string]bool{"x.y#0": true}}, detectPositive},
		{"agent probe negative", mk("", file), DeviceState{Detections: map[string]bool{"x.y#0": false}}, detectNegative},
		{"bmc", mk("", Probe{Type: ProbeBMC}), DeviceState{Hardware: &HardwareState{}}, detectPositive},
		{"no bmc", mk("", Probe{Type: ProbeBMC}), DeviceState{}, detectNegative},
	}
	for _, c := range cases {
		if got := detect(c.p, c.st); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEvaluateImportedScriptPack(t *testing.T) {
	p, err := Parse(readExample(t))
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := Builtin().With(p)
	id := uuid.New()
	eff := Merge(reg, []ScopedAssignment{assign(p.ID, 0, map[string]Override{
		"log_usage": {Thresholds: thr(NumPtr(70), nil)},
	})})
	st := DeviceState{DeviceID: id, Hostname: "sql-1", OS: "windows", ServicesFresh: true,
		Services: map[string]string{"MSSQLSERVER": "running", "SQLSERVERAGENT": "stopped"}}

	// No script result yet: the script rules are unknown, the service rule runs.
	res := Evaluate(testNow, eff, st)
	if got := findingKeys(res.Findings); !slices.Equal(got, []string{id.String() + ":example.sqlserver/engine_service:SQLSERVERAGENT"}) {
		t.Fatalf("keys %v", got)
	}
	if Resolvable(res.Evaluated, p.ID, "log_usage", "") {
		t.Fatal("rule without script result must not be evaluated")
	}

	out, err := ParseScriptOutput(p.Monitor("databases"), []byte(
		`{"instances":[{"name":"master","values":{"state":"ONLINE","log_used_pct":12}},{"name":"shop","values":{"state":"SUSPECT","log_used_pct":75.4}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	st.ScriptResults = map[string]ScriptResult{MonitorKey(p.ID, "databases"): {CollectedAt: testNow.Add(-time.Minute), Output: out}}
	res = Evaluate(testNow, eff, st)
	byKey := map[string]Finding{}
	for _, f := range res.Findings {
		byKey[f.DedupKey] = f
	}
	shopState := byKey[id.String()+":example.sqlserver/database_online:shop"]
	if shopState.Severity != SeverityCritical || shopState.Message != "Database shop on sql-1 is SUSPECT" {
		t.Fatalf("database_online %+v", shopState)
	}
	logUse := byKey[id.String()+":example.sqlserver/log_usage:shop"]
	// Override: warning 70, no critical level.
	if logUse.Severity != SeverityWarning || logUse.Message != "Transaction log usage shop on sql-1 is 75% (warning threshold 70%)" {
		t.Fatalf("log_usage %+v", logUse)
	}
	if len(res.Findings) != 3 {
		t.Fatalf("findings %v", findingKeys(res.Findings))
	}
	// Placed under the (implicit) OS node, instances merged across rules.
	sql := res.Tree.Children[0].Children[0]
	if sql.ID != p.ID || sql.State != StateCritical || len(sql.Children) != 4 {
		t.Fatalf("sql node %+v", sql)
	}

	// Stale script result (older than 3 intervals): unknown again.
	st.ScriptResults[MonitorKey(p.ID, "databases")] = ScriptResult{CollectedAt: testNow.Add(-16 * time.Minute), Output: out}
	res = Evaluate(testNow, eff, st)
	if len(res.Findings) != 1 {
		t.Fatalf("stale script: %v", findingKeys(res.Findings))
	}

	// Service gone and the agent's registry probe unreported: unknown,
	// nothing is evaluated.
	st.Services = map[string]string{"sshd": "running"}
	res = Evaluate(testNow, eff, st)
	if len(res.Evaluated) != 0 || len(res.Tree.Children) != 0 {
		t.Fatalf("unknown detection: %+v", res)
	}
	// Both probes negative: not detected, everything resolves.
	st.Detections = map[string]bool{ProbeKey(p.ID, 1): false}
	res = Evaluate(testNow, eff, st)
	if len(res.Findings) != 0 || !Resolvable(res.Evaluated, p.ID, "log_usage", "") || len(res.Tree.Children) != 0 {
		t.Fatalf("not detected: %+v", res)
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		op   string
		v, t Scalar
		want bool
	}{
		{">=", Num(5), Num(5), true}, {">", Num(5), Num(5), false},
		{"<=", Num(4), Num(5), true}, {"<", Num(5), Num(5), false},
		{"==", Num(1), Num(1), true}, {"!=", Num(1), Num(2), true},
		{"==", Str("a"), Str("a"), true}, {"!=", Str("a"), Str("a"), false},
		{">=", Str("b"), Str("a"), false}, {"==", Str("1"), Num(1), false},
	}
	for _, c := range cases {
		if got := compare(c.op, c.v, c.t); got != c.want {
			t.Errorf("%v %s %v = %v", c.v, c.op, c.t, got)
		}
	}
}

// A duration value carries its unit in the formatted text ("1h2m0s"):
// the unit is not appended again (it read "Device offline: 0ss").
func TestDurationHasNoUnitSuffix(t *testing.T) {
	spec := &ValueSpec{Name: "offline_s", Type: ValueNumber, Unit: "s", Format: "duration"}
	if got := formatValue(spec, Num(3720)) + unitSuffix(spec); got != "1h2m0s" {
		t.Fatalf("got %q", got)
	}
	pct := &ValueSpec{Name: "usage_pct", Type: ValueNumber, Unit: "%"}
	if got := formatValue(pct, Num(85)) + unitSuffix(pct); got != "85%" {
		t.Fatalf("got %q", got)
	}
}

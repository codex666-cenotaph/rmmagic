package packs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// exampleDigestBeforeTags is the digest of testdata/example.sqlserver.json
// computed by the server before automatic tags existed (commit 4f85dc9).
// Approvals bind to digests: adding the optional tags/role/chassis fields
// must not change the canonical form of packs that do not use them.
const exampleDigestBeforeTags = "6714b65cf6653933ea29bfa7052674c9237f45aed552f6d336ffcc1c2966ae23"

func TestDigestUnchangedWithoutTags(t *testing.T) {
	raw := readExample(t)
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Digest(); got != exampleDigestBeforeTags {
		t.Fatalf("digest of a pack without tags changed: %s", got)
	}
	out, _ := json.Marshal(p)
	for _, k := range []string{`"tags"`, `"role"`, `"chassis"`} {
		if strings.Contains(string(out), k) {
			t.Fatalf("canonical form carries %s for a pack that does not use it", k)
		}
	}
	// An explicit empty list is the same pack.
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["tags"] = []any{}
	b, _ := json.Marshal(m)
	p2, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if p2.Digest() != exampleDigestBeforeTags || p2.NeedsApproval() != p.HasScripts() {
		t.Fatal("tags: [] changed the digest or the approval rule")
	}
}

// tagPack is a minimal imported pack with the given tags (JSON).
func tagPack(t *testing.T, tags string) (*Pack, error) {
	t.Helper()
	return Parse([]byte(`{"format_version":1,"id":"acme.tags","name":"Tags","version":"1.0.0","kind":"app","parent":"os",
	  "detection":{"probes":[{"type":"software","name":"docker"}]},
	  "monitors":[{"id":"services","source":"builtin","builtin":"services"}],
	  "rules":[{"id":"svc","name":"Svc","kind":"builtin","evaluator":"service_state","monitor":"services","params":{"services":[]}}],
	  "tags":` + tags + `}`))
}

func TestTagValidation(t *testing.T) {
	ok := []string{
		`[{"tag":"docker-host"}]`,
		`[{"tag":"web_server","description":"x","condition":{"match":"all","probes":[{"type":"os_name","match":"server"},{"type":"chassis","chassis":["server","virtual"]}]}}]`,
		`[{"tag":"server","condition":{"probes":[{"type":"device_role","role":"server"}]}},{"tag":"workstation","condition":{"probes":[{"type":"device_role","role":"workstation"}]}}]`,
		`[{"tag":"has-sql","condition":{"probes":[{"type":"registry","key":"HKLM\\SOFTWARE\\Microsoft\\Microsoft SQL Server"}]}}]`,
	}
	for _, s := range ok {
		if _, err := tagPack(t, s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	bad := map[string]string{
		`[{"tag":"docker host"}]`:                     "invalid",
		`[{"tag":"Docker"}]`:                          "invalid",
		`[{"tag":""}]`:                                "invalid",
		`[{"tag":"a"},{"tag":"a"}]`:                   "duplicate",
		`[{"tag":"x","unknown":1}]`:                   "unknown field",
		`[{"tag":"x","condition":{"probes":[]}}]`:     "probes: 1-20",
		`[{"tag":"x","condition":{"probes":[{"type":"device_role","role":"laptop"}]}}]`: "device_role",
		`[{"tag":"x","condition":{"probes":[{"type":"chassis","chassis":["tower"]}]}}]`: "unknown chassis",
		`[{"tag":"x","condition":{"probes":[{"type":"os_name","match":"("}]}}]`:         "os_name match",
		`[{"tag":"x","condition":{"probes":[{"type":"os","os":["linux"],"role":"server"}]}}]`: "takes no chassis or role",
		`[{"tag":"x","description":"` + strings.Repeat("d", 301) + `"}]`:                     "description",
	}
	for s, want := range bad {
		if _, err := tagPack(t, s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", s, err, want)
		}
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = `{"tag":"t` + string(rune('a'+i)) + `"}`
	}
	if _, err := tagPack(t, "["+strings.Join(many, ",")+"]"); err == nil {
		t.Error("11 tags accepted")
	}
	p, _ := tagPack(t, `[{"tag":"docker-host"}]`)
	if p.HasScripts() || !p.NeedsApproval() {
		t.Error("a pack with tags needs approval even without scripts")
	}
	s, _ := tagPack(t, `[{"tag":"x","condition":{"probes":[{"type":"script","scripts":[{"os":"linux","language":"bash","body":"true"}]}]}}]`)
	if !s.HasScripts() {
		t.Error("a script probe in a tag condition is a script")
	}
}

func boolPtr(b bool) *bool { return &b }

func TestDeviceRole(t *testing.T) {
	cases := []struct {
		name string
		st   DeviceState
		want string
	}{
		{"win product server", DeviceState{OS: "windows", Facts: DeviceFacts{ProductType: "ServerNT", OSName: "Microsoft Windows 11 Pro"}}, RoleServer},
		{"win product dc", DeviceState{OS: "windows", Facts: DeviceFacts{ProductType: "LanmanNT"}}, RoleServer},
		{"win product client", DeviceState{OS: "windows", Facts: DeviceFacts{ProductType: "WinNT", OSName: "Microsoft Windows Server 2022"}}, RoleWorkstation},
		{"win scan", DeviceState{OS: "windows", Facts: DeviceFacts{DetectedClass: "server"}}, RoleServer},
		{"win name server", DeviceState{OS: "windows", Facts: DeviceFacts{OSName: "Microsoft Windows Server 2019 Standard"}}, RoleServer},
		{"win name 11", DeviceState{OS: "windows", Facts: DeviceFacts{OSName: "Microsoft Windows 11 Pro"}}, RoleWorkstation},
		{"win name 10 ltsc", DeviceState{OS: "windows", Facts: DeviceFacts{OSName: "Microsoft Windows 10 Enterprise LTSC"}}, RoleWorkstation},
		{"win nothing", DeviceState{OS: "windows"}, ""},
		{"win odd name", DeviceState{OS: "windows", Facts: DeviceFacts{OSName: "Microsoft Windows Embedded POSReady"}}, ""},
		{"mac", DeviceState{OS: "darwin"}, RoleWorkstation},
		{"no os", DeviceState{}, ""},
		{"linux rack", DeviceState{OS: "linux", Facts: DeviceFacts{ChassisType: "23", Graphical: boolPtr(true)}}, RoleServer},
		{"linux bmc", DeviceState{OS: "linux", Hardware: &HardwareState{}}, RoleServer},
		{"linux laptop docker", DeviceState{OS: "linux", Facts: DeviceFacts{ChassisType: "10"}, Software: SoftwareState{Installed: map[string]bool{"docker": true}}}, RoleWorkstation},
		{"linux k8s", DeviceState{OS: "linux", Facts: DeviceFacts{Graphical: boolPtr(true)}, Software: SoftwareState{Installed: map[string]bool{"kubernetes": true}}}, RoleServer},
		{"linux headless vm", DeviceState{OS: "linux", Facts: DeviceFacts{Virtualization: "guest", Graphical: boolPtr(false)}}, RoleServer},
		{"linux headless scan", DeviceState{OS: "linux", Facts: DeviceFacts{DetectedClass: "server"}}, RoleServer},
		{"linux desktop", DeviceState{OS: "linux", Facts: DeviceFacts{ChassisType: "3", Graphical: boolPtr(true)}}, RoleWorkstation},
		{"linux graphical vm", DeviceState{OS: "linux", Facts: DeviceFacts{Virtualization: "guest", Graphical: boolPtr(true)}}, ""},
		{"linux docker vm", DeviceState{OS: "linux", Facts: DeviceFacts{Virtualization: "guest"}, Software: SoftwareState{Installed: map[string]bool{"docker": true}}}, RoleServer},
		{"linux old agent", DeviceState{OS: "linux", Facts: DeviceFacts{OSName: "ubuntu 22.04"}}, ""},
		{"linux physical docker no facts", DeviceState{OS: "linux", Software: SoftwareState{Installed: map[string]bool{"docker": true}}}, ""},
	}
	for _, c := range cases {
		got, why := DeviceRole(c.st)
		if got != c.want || why == "" {
			t.Errorf("%s: role %q (%s), want %q", c.name, got, why, c.want)
		}
	}
}

// builtinTagObs evaluates the built-in packs' tags on a device.
func builtinTagObs(st DeviceState) map[string]string {
	out := map[string]string{}
	for _, o := range EvaluateTags(Builtin(), st) {
		out[o.Tag] = o.Outcome
	}
	return out
}

func TestBuiltinTagsNeverBothRoles(t *testing.T) {
	states := []DeviceState{
		{OS: "windows", Facts: DeviceFacts{ProductType: "ServerNT"}},
		{OS: "windows", Facts: DeviceFacts{ProductType: "WinNT"}},
		{OS: "windows"},
		{OS: "linux", Facts: DeviceFacts{Graphical: boolPtr(true), Virtualization: "guest"}},
		{OS: "linux", Facts: DeviceFacts{ChassisType: "9"}},
		{OS: "linux", Facts: DeviceFacts{Graphical: boolPtr(false)}},
		{OS: "darwin"},
		{},
	}
	for i, st := range states {
		o := builtinTagObs(st)
		if o[TagServer] == DetectPositive && o[TagWorkstation] == DetectPositive {
			t.Errorf("state %d: both role tags positive", i)
		}
		role, _ := DeviceRole(st)
		if role == "" && (o[TagServer] != DetectUnknown || o[TagWorkstation] != DetectUnknown) {
			t.Errorf("state %d: unknown role must leave both role tags unknown, got %v", i, o)
		}
	}
	// Docker host: only on servers.
	laptop := DeviceState{OS: "linux", Facts: DeviceFacts{ChassisType: "10"}, Software: SoftwareState{Installed: map[string]bool{"docker": true}, Evaluated: map[string]bool{"docker": true}}}
	if o := builtinTagObs(laptop); o["docker-host"] != DetectNegative || o[TagWorkstation] != DetectPositive {
		t.Errorf("laptop with docker: %v", o)
	}
	vm := DeviceState{OS: "linux", Facts: DeviceFacts{Graphical: boolPtr(false), Virtualization: "guest"}, Software: SoftwareState{Installed: map[string]bool{"docker": true}, Evaluated: map[string]bool{"docker": true}}}
	if o := builtinTagObs(vm); o["docker-host"] != DetectPositive || o[TagServer] != DetectPositive {
		t.Errorf("docker vm: %v", o)
	}
	k8s := DeviceState{OS: "linux", Software: SoftwareState{Installed: map[string]bool{"kubernetes": true}}}
	if o := builtinTagObs(k8s); o["kubernetes-node"] != DetectPositive || o[TagServer] != DetectPositive {
		t.Errorf("k8s: %v", o)
	}
	if o := builtinTagObs(DeviceState{OS: "linux", Hardware: &HardwareState{}}); o["bmc-managed"] != DetectPositive {
		t.Errorf("bmc: %v", o)
	}
	if o := builtinTagObs(DeviceState{OS: "linux"}); o["bmc-managed"] != DetectNegative || o["kubernetes-node"] != DetectUnknown {
		t.Errorf("plain: %v", o)
	}
}

func TestStepTagHysteresis(t *testing.T) {
	h := DefaultTagHysteresis
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	pos := TagObservation{Outcome: DetectPositive, Reason: "r"}
	neg := TagObservation{Outcome: DetectNegative, Reason: "n"}
	unk := TagObservation{Outcome: DetectUnknown}
	step := func(s TagGrantState, o TagObservation, at time.Duration) (TagGrantState, string, bool) {
		return StepTag(s, o, t0.Add(at), h)
	}
	var s TagGrantState
	var ch string
	var keep bool
	// Three positive passes, but only one minute apart: not yet.
	for i := 0; i < 3; i++ {
		s, ch, keep = step(s, pos, time.Duration(i)*time.Minute)
		if ch != "" || s.Granted || !keep {
			t.Fatalf("pass %d: added too early (%+v, %q)", i, s, ch)
		}
	}
	// Unknown breaks the streak: it starts over.
	s, ch, _ = step(s, unk, 3*time.Minute)
	if s.Streak != 0 || ch != "" {
		t.Fatalf("unknown did not reset the streak: %+v", s)
	}
	for i := 4; i <= 8; i++ {
		s, ch, _ = step(s, pos, time.Duration(i)*time.Minute)
		if s.Granted {
			t.Fatalf("granted after %d min of streak", i-4)
		}
	}
	s, ch, keep = step(s, pos, 9*time.Minute)
	if !s.Granted || ch != TagAdded || !keep {
		t.Fatalf("not granted after 5 minutes and 6 passes: %+v %q", s, ch)
	}
	// Unknown never removes; a flapping probe never removes.
	for i := 10; i < 60; i++ {
		o := neg
		if i%2 == 0 {
			o = pos
		}
		if i%7 == 0 {
			o = unk
		}
		s, ch, _ = step(s, o, time.Duration(i)*time.Minute)
		if !s.Granted || ch != "" {
			t.Fatalf("minute %d: a flapping or unknown observation changed the grant", i)
		}
	}
	s, _, _ = step(s, pos, 59*time.Minute)
	// Steady negative: removed after 15 minutes and 3 passes.
	for i := 60; i < 75; i++ {
		s, ch, _ = step(s, neg, time.Duration(i)*time.Minute)
		if !s.Granted {
			t.Fatalf("removed after %d minutes", i-60)
		}
	}
	s, ch, keep = step(s, neg, 75*time.Minute)
	if s.Granted || ch != TagRemoved || keep {
		t.Fatalf("not removed: %+v %q keep=%v", s, ch, keep)
	}
}

func TestEffectiveTags(t *testing.T) {
	ts := EffectiveTags([]string{"pos"}, map[string][]string{"server": {"core.os"}, "docker-host": {"core.docker", "acme.d"}}, nil)
	if !slices.Equal(ts.Tags, []string{"docker-host", "pos", "server"}) || len(ts.Auto["docker-host"]) != 2 {
		t.Fatalf("plain: %+v", ts)
	}
	// Suppressed: off, whatever grants it.
	ts = EffectiveTags(nil, map[string][]string{"server": {"core.os", "acme.x"}}, map[string]bool{"server": true})
	if len(ts.Tags) != 0 || ts.Blocked["server"] != BlockSuppressed {
		t.Fatalf("suppressed: %+v", ts)
	}
	// Manual wins over a suppression (a person set it).
	ts = EffectiveTags([]string{"server"}, map[string][]string{"server": {"core.os"}}, map[string]bool{"server": true})
	if !slices.Equal(ts.Tags, []string{"server"}) {
		t.Fatalf("manual: %+v", ts)
	}
	// Never both roles from grants: a conflict leaves both off.
	ts = EffectiveTags(nil, map[string][]string{"server": {"core.os"}, "workstation": {"acme.ws"}}, nil)
	if len(ts.Tags) != 0 || ts.Blocked["server"] != BlockRoleConflict || ts.Blocked["workstation"] != BlockRoleConflict {
		t.Fatalf("conflict: %+v", ts)
	}
	// A manual role blocks the other automatic role.
	ts = EffectiveTags([]string{"workstation"}, map[string][]string{"server": {"core.os"}}, nil)
	if !slices.Equal(ts.Tags, []string{"workstation"}) || ts.Blocked["server"] != BlockRoleConflict {
		t.Fatalf("manual role: %+v", ts)
	}
	// A suppressed other role does not block.
	ts = EffectiveTags(nil, map[string][]string{"server": {"core.os"}, "workstation": {"acme.ws"}}, map[string]bool{"workstation": true})
	if !slices.Equal(ts.Tags, []string{"server"}) {
		t.Fatalf("suppressed other role: %+v", ts)
	}
	// Several packs: stays while any grants it.
	ts = EffectiveTags(nil, map[string][]string{"docker-host": {"acme.d"}}, nil)
	if !slices.Equal(ts.Tags, []string{"docker-host"}) {
		t.Fatalf("one of two packs left: %+v", ts)
	}
}

func TestAwayKeepsLastKnownTree(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	reg := Builtin()
	// Workstations: offline off, not_seen on.
	ws := Merge(reg, []ScopedAssignment{
		{ID: uuid.New(), PackID: CoreAgent, ScopeRank: 0},
		{ID: uuid.New(), PackID: CoreAgent, ScopeRank: 3, Overrides: map[string]Override{
			RuleOffline: {Enabled: boolPtr(false)}, RuleNotSeen: {Enabled: boolPtr(true)}}},
		{ID: uuid.New(), PackID: CoreDisk, ScopeRank: 0},
		{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 0},
	})
	seen := now.Add(-2 * time.Hour)
	if !Away(now, &seen, ws) {
		t.Fatal("offline workstation is not away")
	}
	recent := now.Add(-time.Minute)
	if Away(now, &recent, ws) {
		t.Fatal("a device seen a minute ago is away")
	}
	srv := Merge(reg, []ScopedAssignment{{ID: uuid.New(), PackID: CoreAgent, ScopeRank: 0}})
	if Away(now, &seen, srv) {
		t.Fatal("a device that runs the offline rule is never away")
	}
	// Last known: disk at warning, while online.
	online := DeviceState{DeviceID: uuid.New(), Hostname: "laptop-7", OS: "windows", LastSeenAt: &recent, HasRecentStats: true,
		AvgCPUPct: 10, Disks: []DiskUsage{{Mount: "C:\\", Used: 88, Total: 100}}}
	prev := Evaluate(now.Add(-2*time.Hour), ws, online)
	if prev.Tree.State != StateWarning {
		t.Fatalf("setup: tree %s", prev.Tree.State)
	}
	// Now offline: stats stale, evaluation says unknown.
	off := DeviceState{DeviceID: online.DeviceID, Hostname: "laptop-7", OS: "windows", LastSeenAt: &seen}
	cur := Evaluate(now, ws, off)
	tree, rules := KeepTree(prev.Tree, cur, ws)
	if tree.State != StateWarning {
		t.Fatalf("kept tree state %s, want warning (last known)", tree.State)
	}
	var sawDisk, sawNotSeen bool
	for _, r := range rules {
		if r.State == StateUnknown {
			t.Errorf("kept rule %s/%s is unknown", r.PackID, r.RuleID)
		}
		sawDisk = sawDisk || (r.PackID == CoreDisk && r.Instance == "C:\\" && r.State == StateWarning)
		sawNotSeen = sawNotSeen || (r.PackID == CoreAgent && r.RuleID == RuleNotSeen && r.Evaluated && r.State == StateHealthy)
	}
	if !sawDisk || !sawNotSeen {
		t.Fatalf("kept rules: disk warning %v, live not_seen %v: %+v", sawDisk, sawNotSeen, rules)
	}
	// An unassigned pack leaves the kept tree.
	ws2 := Merge(reg, []ScopedAssignment{{ID: uuid.New(), PackID: CoreAgent, ScopeRank: 3, Overrides: map[string]Override{
		RuleOffline: {Enabled: boolPtr(false)}, RuleNotSeen: {Enabled: boolPtr(true)}}}})
	tree, _ = KeepTree(prev.Tree, Evaluate(now, ws2, off), ws2)
	for _, c := range tree.Children {
		if c.PackID == CoreDisk {
			t.Fatal("unassigned pack kept")
		}
	}
	// Not seen fires after 14 days, also while away.
	long := now.Add(-15 * 24 * time.Hour)
	res := Evaluate(now, ws, DeviceState{DeviceID: online.DeviceID, Hostname: "laptop-7", OS: "windows", LastSeenAt: &long})
	if len(res.Findings) != 1 || res.Findings[0].RuleID != RuleNotSeen || res.Findings[0].Severity != SeverityWarning ||
		res.Findings[0].Message != "Device laptop-7 has not been seen for 15d 0h" {
		t.Fatalf("not seen findings: %+v", res.Findings)
	}
}

func TestReportCountsOfflineAsNoData(t *testing.T) {
	dev := uuid.New()
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(10 * time.Hour)
	disk := Builtin()
	pk, _ := disk.Get(CoreDisk)
	rep := &Report{ID: "x", Name: "x", Sections: []ReportSection{
		{Type: SectionAvailability, Rule: "usage"}, {Type: SectionStateSummary}}}
	// healthy 0-2h, warning 2-10h; away (laptop closed at warning) 4-9h.
	in := ReportInput{Pack: pk, Report: rep, From: from, To: to, Now: to,
		Devices: []ReportDevice{{ID: dev, Hostname: "laptop"}},
		Transitions: []HistoryTransition{
			{DeviceID: dev, ResultKey: ResultKey{PackID: CoreDisk, RuleID: "usage"}, At: from, From: HistoryNone, To: "healthy"},
			{DeviceID: dev, ResultKey: ResultKey{PackID: CoreDisk, RuleID: "usage"}, At: from.Add(2 * time.Hour), From: "healthy", To: "warning"},
		},
		Away: map[uuid.UUID][]AwayPeriod{dev: {{Start: from.Add(4 * time.Hour), End: from.Add(9 * time.Hour)}}},
	}
	res := RunReport(in)
	a := res.Sections[0].Availability
	if a.Seconds.Healthy != 7200 || a.Seconds.Warning != 3*3600 || a.Seconds.Offline != 5*3600 || a.Seconds.Unknown != 0 {
		t.Fatalf("seconds: %+v", a.Seconds)
	}
	if *a.Pct != 40 {
		t.Fatalf("availability over online time: %v, want 40", *a.Pct)
	}
	// The Agent pack is exempt: its rules measure being offline.
	agent, _ := disk.Get(CoreAgent)
	in.Pack = agent
	in.Report = &Report{ID: "y", Name: "y", Sections: []ReportSection{{Type: SectionStateSummary, Rules: []string{RuleNotSeen}}}}
	in.Transitions = []HistoryTransition{{DeviceID: dev, ResultKey: ResultKey{PackID: CoreAgent, RuleID: RuleNotSeen}, At: from, From: HistoryNone, To: "healthy"}}
	if s := RunReport(in).Sections[0].States[0].Seconds; s.Healthy != 36000 || s.Offline != 0 {
		t.Fatalf("agent pack seconds: %+v", s)
	}
	// Device history shows the gap.
	iv := ResultIntervals(from, to, to, in.Transitions[:0:0], &CurrentResult{DeviceID: dev,
		ResultKey: ResultKey{PackID: CoreDisk, RuleID: "usage"}, State: "warning", Since: from}, in.Away[dev])
	if len(iv) != 3 || iv[1].State != HistoryOffline {
		t.Fatalf("intervals: %+v", iv)
	}
}

func TestAgentBundleTagProbes(t *testing.T) {
	p, err := Parse([]byte(`{"format_version":1,"id":"acme.sql","name":"SQL","version":"1.0.0","kind":"app","parent":"os",
	  "detection":{"probes":[{"type":"service","name":"MSSQLSERVER"}]},
	  "monitors":[{"id":"db","source":"script","scripts":[{"os":"windows","language":"powershell","body":"x"}],"interval_s":300,"timeout_s":60,"values":[{"name":"v","type":"number"}]}],
	  "rules":[{"id":"r","name":"R","kind":"threshold","monitor":"db","value":"v","operator":">=","warning":1}],
	  "tags":[{"tag":"sql-server","condition":{"match":"any","probes":[{"type":"registry","key":"HKLM\\SOFTWARE\\Microsoft\\Microsoft SQL Server","value":"InstalledInstances"},{"type":"device_role","role":"server"}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := Builtin().With(p)
	if err != nil {
		t.Fatal(err)
	}
	st := DeviceState{OS: "windows", Facts: DeviceFacts{ProductType: "ServerNT"}}
	// Not assigned: probes only (the agent-side tag probe), no monitor,
	// a placeholder detection probe.
	out := AgentBundle(BundleInput{Effective: Merge(reg, nil), Usable: reg, Tags: true, State: st})
	if len(out) != 1 || out[0].PackID != "acme.sql" || len(out[0].Monitors) != 0 {
		t.Fatalf("unassigned bundle: %+v", out)
	}
	if len(out[0].TagProbes) != 1 || out[0].TagProbes[0].Index != TagProbeIndex(0, 0) || out[0].TagProbes[0].Type != ProbeRegistry {
		t.Fatalf("tag probes: %+v", out[0].TagProbes)
	}
	if len(out[0].Probes) != 1 || out[0].Probes[0].Type != ProbeAlways {
		t.Fatalf("placeholder detection: %+v", out[0].Probes)
	}
	if err := (&packbundle.Payload{Packs: out}).Validate(); err != nil {
		t.Fatalf("bundle invalid for agents: %v", err)
	}
	// Tagging off: nothing.
	if out := AgentBundle(BundleInput{Effective: Merge(reg, nil), Usable: reg, Tags: false, State: st}); len(out) != 0 {
		t.Fatalf("tagging off still delivers: %+v", out)
	}
	// Assigned: monitors as before plus the tag probes.
	eff := Merge(reg, []ScopedAssignment{{ID: uuid.New(), PackID: "acme.sql"}})
	out = AgentBundle(BundleInput{Effective: eff, Usable: reg, Tags: true, State: st})
	if len(out) != 1 || len(out[0].Monitors) != 1 || len(out[0].TagProbes) != 1 || out[0].Probes[0].Type != ProbeService {
		t.Fatalf("assigned bundle: %+v", out)
	}
	// Inventory probes are resolved by the server for the agent.
	q, _ := Parse([]byte(`{"format_version":1,"id":"acme.winsrv","name":"WS","version":"1.0.0","kind":"os","parent":"os",
	  "detection":{"match":"all","probes":[{"type":"device_role","role":"server"},{"type":"file","path":"C:\\x"}]},
	  "monitors":[{"id":"m","source":"script","scripts":[{"os":"windows","language":"powershell","body":"x"}],"interval_s":300,"timeout_s":60,"values":[{"name":"v","type":"number"}]}],
	  "rules":[{"id":"r","name":"R","kind":"threshold","monitor":"m","value":"v","operator":">=","warning":1}]}`))
	reg2, _ := Builtin().With(q)
	eff2 := Merge(reg2, []ScopedAssignment{{ID: uuid.New(), PackID: "acme.winsrv"}})
	for role, want := range map[string]string{"ServerNT": ProbeAlways, "WinNT": ProbeOS, "": ProbeBMC} {
		out := AgentBundle(BundleInput{Effective: eff2, State: DeviceState{OS: "windows", Facts: DeviceFacts{ProductType: role}}})
		if out[0].Probes[0].Type != want {
			t.Errorf("product type %q: probe sent as %s, want %s", role, out[0].Probes[0].Type, want)
		}
		if err := (&packbundle.Payload{Packs: out}).Validate(); err != nil {
			t.Errorf("product type %q: %v", role, err)
		}
	}
}

func TestEvaluateTagsUsesAgentResults(t *testing.T) {
	p, _ := tagPack(t, `[{"tag":"has-conf","condition":{"probes":[{"type":"file","path":"/etc/acme.conf"}]}},{"tag":"docker-thing"}]`)
	reg, _ := Builtin().With(p)
	st := DeviceState{OS: "linux"}
	obs := map[string]TagObservation{}
	for _, o := range EvaluateTags(reg, st) {
		obs[o.Tag] = o
	}
	if obs["has-conf"].Outcome != DetectUnknown || obs["docker-thing"].Outcome != DetectUnknown {
		t.Fatalf("no data: %+v", obs)
	}
	st.Detections = map[string]bool{ProbeKey("acme.tags", TagProbeIndex(0, 0)): true}
	st.Software = SoftwareState{Evaluated: map[string]bool{"docker": true}, Installed: map[string]bool{}}
	for _, o := range EvaluateTags(reg, st) {
		obs[o.Tag] = o
	}
	if obs["has-conf"].Outcome != DetectPositive || obs["docker-thing"].Outcome != DetectNegative {
		t.Fatalf("with data: %+v", obs)
	}
	if !NeedsAgentForTags(p) {
		t.Fatal("a file probe in a tag condition needs the agent")
	}
}

package packs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func bptr(b bool) *bool { return &b }

func thr(w, c *Scalar) *Thresholds { return &Thresholds{Warning: w, Critical: c} }

func TestMergeNearestScopeWinsPerRule(t *testing.T) {
	tenant := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: ScopeRank("tenant"),
		Overrides:  map[string]Override{"usage": {Thresholds: thr(NumPtr(80), NumPtr(95))}},
		ChannelIDs: []uuid.UUID{uuid.New()}}
	customer := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: ScopeRank("customer"),
		Overrides: map[string]Override{"usage": {Thresholds: thr(nil, NumPtr(99))}}}
	// A device assignment without an entry for the rule does not claim it.
	device := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: ScopeRank("device")}
	site := ScopedAssignment{ID: uuid.New(), PackID: CoreDisk, ScopeRank: ScopeRank("site")}

	// Order must not matter across ranks.
	eff := Merge(Builtin(), []ScopedAssignment{device, site, tenant, customer})

	cpu := eff.Rule(CoreCPU, "usage")
	if cpu == nil || cpu.AssignmentID != customer.ID {
		t.Fatalf("cpu usage should come from the customer assignment: %+v", cpu)
	}
	// Thresholds replace as a unit: no warning level at customer scope.
	if cpu.Thresholds.Warning != nil || cpu.Thresholds.Critical.Num != 99 {
		t.Fatalf("thresholds = %+v", cpu.Thresholds)
	}
	if p := eff.Pack(CoreCPU); p.AssignmentID != device.ID {
		t.Fatalf("pack attribution should be the nearest assignment, got %v", p.AssignmentID)
	}
	// Disk runs with the pack defaults, attributed to the site assignment.
	disk := eff.Rule(CoreDisk, "usage")
	if disk == nil || disk.AssignmentID != site.ID || disk.Thresholds.Warning.Num != 85 || disk.Thresholds.Critical.Num != 95 {
		t.Fatalf("disk defaults: %+v", disk)
	}
	if eff.Configured(CoreMemory, "usage") || eff.Pack(CoreAgent) != nil {
		t.Fatal("unassigned packs must not be configured")
	}
	// Tree order.
	if eff.Packs[0].Pack.ID != CoreCPU || eff.Packs[1].Pack.ID != CoreDisk {
		t.Fatalf("order: %s, %s", eff.Packs[0].Pack.ID, eff.Packs[1].Pack.ID)
	}
}

func TestMergeEmptyOverrideClaimsDefaults(t *testing.T) {
	tenant := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 0,
		Overrides: map[string]Override{"usage": {Thresholds: thr(nil, NumPtr(50))}}}
	device := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 4,
		Overrides: map[string]Override{"usage": {}}}
	cpu := Merge(Builtin(), []ScopedAssignment{tenant, device}).Rule(CoreCPU, "usage")
	if cpu.AssignmentID != device.ID || cpu.Thresholds.Warning.Num != 90 || cpu.Thresholds.Critical.Num != 98 {
		t.Fatalf("{} should reset to pack defaults at device scope: %+v", cpu)
	}
}

func TestMergeSameRankLaterWins(t *testing.T) {
	older := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 2,
		Overrides: map[string]Override{"usage": {Thresholds: thr(NumPtr(95), nil)}}}
	newer := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 2,
		Overrides: map[string]Override{"usage": {Thresholds: thr(NumPtr(70), nil)}}}
	if got := Merge(Builtin(), []ScopedAssignment{older, newer}).Rule(CoreCPU, "usage"); got.AssignmentID != newer.ID {
		t.Fatal("at equal rank the later assignment must win")
	}
}

func TestMergeDisableAndParams(t *testing.T) {
	tenant := ScopedAssignment{ID: uuid.New(), PackID: CoreDocker, ScopeRank: 0,
		Overrides: map[string]Override{"health": {Params: json.RawMessage(`{"containers":["web"],"severity":"critical"}`)}}}
	tag := ScopedAssignment{ID: uuid.New(), PackID: CoreDocker, ScopeRank: 3,
		Overrides: map[string]Override{"health": {Params: json.RawMessage(`{"ignore":["x-*"]}`)}}}
	r := Merge(Builtin(), []ScopedAssignment{tenant, tag}).Rule(CoreDocker, "health")
	// The tag entry replaces the tenant entry entirely (no layering
	// across scopes), merged over the pack defaults only.
	p := r.params.(DockerParams)
	if len(p.Containers) != 0 || p.Severity != "" || len(p.Ignore) != 1 {
		t.Fatalf("params = %+v", p)
	}

	off := ScopedAssignment{ID: uuid.New(), PackID: CoreDocker, ScopeRank: 4,
		Overrides: map[string]Override{"health": {Enabled: bptr(false)}}}
	eff := Merge(Builtin(), []ScopedAssignment{tenant, off})
	if eff.Configured(CoreDocker, "health") || eff.Pack(CoreDocker) != nil {
		t.Fatal("rule disabled at device scope must not be configured")
	}

	// A null param falls back to the evaluator default.
	os := ScopedAssignment{ID: uuid.New(), PackID: CoreOS, ScopeRank: 0,
		Overrides: map[string]Override{"service_down": {Params: json.RawMessage(`{"services":["a"],"severity":null}`)}}}
	sp := Merge(Builtin(), []ScopedAssignment{os}).Rule(CoreOS, "service_down").params.(ServiceParams)
	if sp.Severity != "" || len(sp.Services) != 1 {
		t.Fatalf("service params = %+v", sp)
	}
}

func TestMergeIgnoresUnknown(t *testing.T) {
	eff := Merge(Builtin(), []ScopedAssignment{
		{ID: uuid.New(), PackID: "gone.pack", ScopeRank: 0},
		{ID: uuid.New(), PackID: CoreCPU, ScopeRank: -1},
		{ID: uuid.New(), PackID: CoreMemory, ScopeRank: 0, Overrides: map[string]Override{"removed_rule": {}}},
	})
	if len(eff.Packs) != 1 || eff.Packs[0].Pack.ID != CoreMemory {
		t.Fatalf("packs = %+v", eff.Packs)
	}
}

func TestMergeInvalidConfigIsHeld(t *testing.T) {
	// Stored before a pack upgrade tightened validation: the rule stays
	// configured (alerts are held) but is not evaluated.
	a := ScopedAssignment{ID: uuid.New(), PackID: CoreCPU, ScopeRank: 0,
		Overrides: map[string]Override{"usage": {Thresholds: thr(NumPtr(150), nil)}}}
	eff := Merge(Builtin(), []ScopedAssignment{a})
	r := eff.Rule(CoreCPU, "usage")
	if r == nil || r.Err == "" {
		t.Fatalf("want Err, got %+v", r)
	}
	st := DeviceState{DeviceID: uuid.New(), Hostname: "h", HasRecentStats: true, AvgCPUPct: 99}
	res := Evaluate(testNow, eff, st)
	if len(res.Findings) != 0 || len(res.Evaluated) != 0 || res.Rules[0].State != StateUnknown {
		t.Fatalf("invalid config: %+v", res)
	}
}

func TestValidateOverrides(t *testing.T) {
	reg := Builtin()
	cpu, _ := reg.Get(CoreCPU)
	docker, _ := reg.Get(CoreDocker)
	cases := []struct {
		name string
		pack *Pack
		ov   map[string]Override
		want string
	}{
		{"ok", cpu, map[string]Override{"usage": {Thresholds: thr(NumPtr(80), NumPtr(90))}}, ""},
		{"ok empty", cpu, map[string]Override{"usage": {}}, ""},
		{"ok off", cpu, map[string]Override{"usage": {Enabled: bptr(false)}}, ""},
		{"unknown rule", cpu, map[string]Override{"nope": {}}, "no rule"},
		{"out of range", cpu, map[string]Override{"usage": {Thresholds: thr(nil, NumPtr(101))}}, "within"},
		{"inverted", cpu, map[string]Override{"usage": {Thresholds: thr(NumPtr(95), NumPtr(90))}}, "above critical"},
		{"string threshold", cpu, map[string]Override{"usage": {Thresholds: &Thresholds{Warning: &Scalar{Str: "x", IsStr: true}}}}, "number"},
		{"params on pack-level", cpu, map[string]Override{"usage": {Params: json.RawMessage(`{"instances":["/"]}`)}}, "instances"},
		{"thresholds on builtin", docker, map[string]Override{"health": {Thresholds: thr(NumPtr(1), nil)}}, "threshold rules only"},
		{"bad glob", docker, map[string]Override{"health": {Params: json.RawMessage(`{"containers":["["]}`)}}, "pattern"},
		{"params not object", docker, map[string]Override{"health": {Params: json.RawMessage(`[1]`)}}, "object"},
	}
	for _, c := range cases {
		err := ValidateOverrides(c.pack, c.ov)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestOverrideJSON(t *testing.T) {
	var ov map[string]Override
	raw := `{"usage":{"enabled":true,"thresholds":{"critical":95},"params":{"instances":["/"]}}}`
	if err := json.Unmarshal([]byte(raw), &ov); err != nil {
		t.Fatal(err)
	}
	u := ov["usage"]
	if !*u.Enabled || u.Thresholds.Warning != nil || u.Thresholds.Critical.Num != 95 || string(u.Params) != `{"instances":["/"]}` {
		t.Fatalf("decoded %+v", u)
	}
	b, _ := json.Marshal(ov)
	if string(b) != raw {
		t.Fatalf("round trip:\n got  %s\n want %s", b, raw)
	}
}

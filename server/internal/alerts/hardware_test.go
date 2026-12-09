package alerts

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

func f64(v float64) *float64 { return &v }

func TestHardwareRuleValidate(t *testing.T) {
	good := []HardwareRule{
		{},
		{MinHealth: "critical", Kinds: []string{"fan", "drive"}, Ignore: []string{"Temp 3*"}, IML: true, StaleAfterS: 600},
	}
	for _, r := range good {
		if err := (Rules{Hardware: &r}).Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := []HardwareRule{
		{MinHealth: "ok"},
		{Kinds: []string{"gpu"}},
		{Ignore: []string{"["}},
		{StaleAfterS: 60},
		{Severity: "info"},
	}
	for _, r := range bad {
		if err := (Rules{Hardware: &r}).Validate(); err == nil {
			t.Errorf("%+v should be invalid", r)
		}
	}
}

func TestEvaluateHardware(t *testing.T) {
	now := time.Now()
	dev := uuid.New()
	pol := uuid.New()
	key := func(extra string) string { return DedupKey(dev, RuleHardware, extra) }
	snap := hardware.Snapshot{
		Components: []hardware.Component{
			{Kind: "fan", Name: "Fan 1", Health: "OK", State: "Enabled"},
			{Kind: "fan", Name: "Fan 3", Health: "Critical", State: "Enabled", Reading: f64(0), Units: "%"},
			{Kind: "power_supply", Name: "PSU 2", Health: "Warning", State: "Enabled"},
			{Kind: "drive", Name: "Bay 4", Health: "Critical", State: "Absent"},
			{Kind: "temperature", Name: "Temp 30 Sys", Health: "Warning", Reading: f64(71), Units: "Cel"},
		},
		Events: []hardware.Event{
			{ID: "12", Severity: "Critical", Message: "Uncorrectable memory error"},
			{ID: "13", Severity: "Critical", Message: "PSU lost input", Repaired: true},
		},
	}
	state := func(hw *HardwareState) DeviceState {
		return DeviceState{DeviceID: dev, Hostname: "dl380-01", Hardware: hw}
	}
	eff := func(r HardwareRule) *RuleWithSource[HardwareRule] {
		return &RuleWithSource[HardwareRule]{Rule: r, PolicyID: pol}
	}

	t.Run("components", func(t *testing.T) {
		f, ev := evaluateHardware(now, eff(HardwareRule{Ignore: []string{"Temp *"}}),
			state(&HardwareState{TargetName: "ilo-01", CollectedAt: now, Data: snap}))
		want := []string{key("component:fan:Fan 3"), key("component:power_supply:PSU 2")}
		if got := keysOf(f); !slices.Equal(got, want) {
			t.Fatalf("keys = %v, want %v", got, want)
		}
		if !slices.Equal(ev, []string{RuleHardware}) {
			t.Fatalf("evaluated = %v", ev)
		}
		for _, x := range f {
			if strings.Contains(x.DedupKey, "Fan 3") && x.Severity != SeverityCritical {
				t.Errorf("critical fan severity = %s", x.Severity)
			}
			if strings.Contains(x.DedupKey, "PSU") && x.Severity != SeverityWarning {
				t.Errorf("warning PSU severity = %s", x.Severity)
			}
			if x.Details["bmc"] != "ilo-01" {
				t.Errorf("details lack bmc: %v", x.Details)
			}
		}
	})

	t.Run("critical only, kinds, iml", func(t *testing.T) {
		f, _ := evaluateHardware(now, eff(HardwareRule{MinHealth: "critical", Kinds: []string{"fan"}, IML: true}),
			state(&HardwareState{TargetName: "ilo-01", CollectedAt: now, Data: snap}))
		want := []string{key("component:fan:Fan 3"), key("iml:12")}
		if got := keysOf(f); !slices.Equal(got, want) {
			t.Fatalf("keys = %v, want %v", got, want)
		}
	})

	t.Run("fixed severity", func(t *testing.T) {
		f, _ := evaluateHardware(now, eff(HardwareRule{Severity: SeverityCritical}),
			state(&HardwareState{CollectedAt: now, Data: snap}))
		for _, x := range f {
			if x.Severity != SeverityCritical {
				t.Errorf("%s severity = %s", x.DedupKey, x.Severity)
			}
		}
	})

	t.Run("poll error keeps component alerts", func(t *testing.T) {
		f, ev := evaluateHardware(now, eff(HardwareRule{}),
			state(&HardwareState{TargetName: "ilo-01", CollectedAt: now, Error: "connection refused"}))
		if got := keysOf(f); !slices.Equal(got, []string{key("bmc")}) {
			t.Fatalf("keys = %v", got)
		}
		if Resolvable(ev, RuleHardware, key("component:fan:Fan 3")) {
			t.Fatal("component alert must stay open while the BMC cannot be polled")
		}
		if !Resolvable(ev, RuleHardware, key("stale")) {
			t.Fatal("stale alert should resolve once data is fresh again")
		}
	})

	t.Run("stale", func(t *testing.T) {
		f, ev := evaluateHardware(now, eff(HardwareRule{StaleAfterS: 600}),
			state(&HardwareState{TargetName: "ilo-01", CollectedAt: now.Add(-15 * time.Minute), Data: snap}))
		if got := keysOf(f); !slices.Equal(got, []string{key("stale")}) {
			t.Fatalf("keys = %v", got)
		}
		if Resolvable(ev, RuleHardware, key("bmc")) || Resolvable(ev, RuleHardware, key("component:fan:Fan 3")) {
			t.Fatal("stale data must not resolve other hardware alerts")
		}
	})

	t.Run("no bmc linked", func(t *testing.T) {
		f, ev := evaluateHardware(now, eff(HardwareRule{}), state(nil))
		if len(f) != 0 || !Resolvable(ev, RuleHardware, key("component:fan:Fan 3")) {
			t.Fatalf("findings %v, evaluated %v", f, ev)
		}
	})
}

func TestMergeHardware(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	eff := Merge([]ScopedPolicy{
		{ID: a, ScopeRank: 0, Rules: Rules{Hardware: &HardwareRule{}}},
		{ID: b, ScopeRank: 2, Rules: Rules{Hardware: &HardwareRule{MinHealth: "critical"}}},
	})
	if eff.Hardware == nil || eff.Hardware.PolicyID != b || eff.Hardware.Rule.MinHealth != "critical" {
		t.Fatalf("merge = %+v", eff.Hardware)
	}
}

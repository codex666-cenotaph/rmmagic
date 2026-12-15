package packs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// Ported from alerts/hardware_test.go through the hardware pack.

func f64(v float64) *float64 { return &v }

func TestHardwareParamsValidate(t *testing.T) {
	good := []string{``, `{"min_health":"critical","kinds":["fan","drive"],"ignore":["Temp 3*"],"iml":true,"stale_after_s":600}`}
	for _, p := range good {
		if _, err := decodeParams[HardwareParams]([]byte(p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	bad := []string{`{"min_health":"ok"}`, `{"kinds":["gpu"]}`, `{"ignore":["["]}`, `{"stale_after_s":60}`, `{"severity":"info"}`}
	for _, p := range bad {
		if _, err := decodeParams[HardwareParams]([]byte(p)); err == nil {
			t.Errorf("%s should be invalid", p)
		}
	}
}

func TestEvaluateHardware(t *testing.T) {
	now := testNow
	dev := uuid.New()
	key := func(extra string) string { return DedupKey(dev, CoreHardware, "health", extra) }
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
	eval := func(params string, hw *HardwareState) Result {
		return evalPack(t, CoreHardware, "health", params, state(hw))
	}

	t.Run("components", func(t *testing.T) {
		res := eval(`{"ignore":["Temp *"]}`, &HardwareState{TargetName: "ilo-01", CollectedAt: now, Data: snap})
		want := []string{key("component:fan:Fan 3"), key("component:power_supply:PSU 2")}
		if got := findingKeys(res.Findings); !slices.Equal(got, want) {
			t.Fatalf("keys = %v, want %v", got, want)
		}
		if !slices.Equal(res.Evaluated, []string{RuleKey(CoreHardware, "health")}) {
			t.Fatalf("evaluated = %v", res.Evaluated)
		}
		for _, x := range res.Findings {
			if strings.Contains(x.DedupKey, "Fan 3") && (x.Severity != SeverityCritical || x.Instance != "fan:Fan 3") {
				t.Errorf("critical fan = %+v", x)
			}
			if strings.Contains(x.DedupKey, "PSU") && x.Severity != SeverityWarning {
				t.Errorf("warning PSU severity = %s", x.Severity)
			}
			if x.Details["bmc"] != "ilo-01" {
				t.Errorf("details lack bmc: %v", x.Details)
			}
		}
		// Tree: non-absent, non-ignored components; Fan 1 healthy.
		hwNode := res.Tree.Children[0]
		if len(hwNode.Children) != 3 || hwNode.State != StateCritical {
			t.Fatalf("hardware node %+v", hwNode)
		}
	})

	t.Run("critical only, kinds, iml", func(t *testing.T) {
		res := eval(`{"min_health":"critical","kinds":["fan"],"iml":true}`, &HardwareState{TargetName: "ilo-01", CollectedAt: now, Data: snap})
		want := []string{key("component:fan:Fan 3"), key("iml:12")}
		if got := findingKeys(res.Findings); !slices.Equal(got, want) {
			t.Fatalf("keys = %v, want %v", got, want)
		}
	})

	t.Run("fixed severity", func(t *testing.T) {
		res := eval(`{"severity":"critical"}`, &HardwareState{CollectedAt: now, Data: snap})
		for _, x := range res.Findings {
			if x.Severity != SeverityCritical {
				t.Errorf("%s severity = %s", x.DedupKey, x.Severity)
			}
		}
	})

	t.Run("poll error keeps component alerts", func(t *testing.T) {
		res := eval(``, &HardwareState{TargetName: "ilo-01", CollectedAt: now, Error: "connection refused"})
		if got := findingKeys(res.Findings); !slices.Equal(got, []string{key("bmc")}) {
			t.Fatalf("keys = %v", got)
		}
		if Resolvable(res.Evaluated, CoreHardware, "health", key("component:fan:Fan 3")) {
			t.Fatal("component alert must stay open while the BMC cannot be polled")
		}
		if !Resolvable(res.Evaluated, CoreHardware, "health", key("stale")) {
			t.Fatal("stale alert should resolve once data is fresh again")
		}
	})

	t.Run("stale", func(t *testing.T) {
		res := eval(`{"stale_after_s":600}`, &HardwareState{TargetName: "ilo-01", CollectedAt: now.Add(-15 * time.Minute), Data: snap})
		if got := findingKeys(res.Findings); !slices.Equal(got, []string{key("stale")}) {
			t.Fatalf("keys = %v", got)
		}
		if Resolvable(res.Evaluated, CoreHardware, "health", key("bmc")) || Resolvable(res.Evaluated, CoreHardware, "health", key("component:fan:Fan 3")) {
			t.Fatal("stale data must not resolve other hardware alerts")
		}
	})

	t.Run("no bmc linked", func(t *testing.T) {
		res := eval(``, nil)
		if len(res.Findings) != 0 || !Resolvable(res.Evaluated, CoreHardware, "health", key("component:fan:Fan 3")) {
			t.Fatalf("findings %v, evaluated %v", res.Findings, res.Evaluated)
		}
		if len(res.Tree.Children) != 0 {
			t.Fatal("no BMC: the hardware pack is not in the tree")
		}
	})
}

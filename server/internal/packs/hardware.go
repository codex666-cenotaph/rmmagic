package packs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// HardwareParams (the alerts package's HardwareRule, unchanged):
//
// Always: the BMC cannot be polled (Error), and no fresh data for
// StaleAfterS (collector down or cut off).
// Components whose Redfish health is at least MinHealth ("warning" or
// "critical"; default warning), limited to Kinds (empty = all) and
// excluding names matching Ignore.
// IML: also unrepaired Integrated Management Log entries at least
// MinHealth.
// Severity: fixed alert severity; empty follows the component health
// (Critical -> critical, Warning -> warning).
type HardwareParams struct {
	MinHealth   string   `json:"min_health,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	Ignore      []string `json:"ignore,omitempty"`
	IML         bool     `json:"iml,omitempty"`
	StaleAfterS int      `json:"stale_after_s,omitempty"`
	Severity    Severity `json:"severity,omitempty"`
}

const defaultHardwareStale = 30 * time.Minute

func (r *HardwareParams) validate() error {
	switch r.MinHealth {
	case "", "warning", "critical":
	default:
		return errors.New("min_health must be warning or critical")
	}
	for _, k := range r.Kinds {
		if !slices.Contains(hardware.Kinds, k) {
			return fmt.Errorf("kinds: unknown kind %q", k)
		}
	}
	if err := validateGlobs("ignore", r.Ignore); err != nil {
		return err
	}
	if r.StaleAfterS != 0 && (r.StaleAfterS < 300 || r.StaleAfterS > 86400) {
		return errors.New("stale_after_s must be between 300 and 86400")
	}
	if !validSeverity(r.Severity) {
		return errors.New("severity must be warning or critical")
	}
	return nil
}

func healthRank(h string) int {
	switch strings.ToLower(h) {
	case "warning":
		return 1
	case "critical":
		return 2
	}
	return 0
}

// evalHardware only runs where a BMC is linked (the pack's bmc probe);
// "no BMC linked any more" is a negative detection, which lets every
// hardware alert resolve, as before.
func evalHardware(now time.Time, params any, st DeviceState) outcome {
	rule := params.(HardwareParams)
	hw := st.Hardware
	if hw == nil {
		return outcome{all: true}
	}
	minRank := 1
	if rule.MinHealth == "critical" {
		minRank = 2
	}
	sevFor := func(health string) Severity {
		if rule.Severity != "" {
			return rule.Severity
		}
		if healthRank(health) >= 2 {
			return SeverityCritical
		}
		return SeverityWarning
	}
	mk := func(key, instance, msg string, sev Severity, details map[string]any) condition {
		if details == nil {
			details = map[string]any{}
		}
		details["bmc"] = hw.TargetName
		return condition{key: key, instance: instance, severity: sev, message: msg, details: details}
	}

	staleAfter := defaultHardwareStale
	if rule.StaleAfterS > 0 {
		staleAfter = time.Duration(rule.StaleAfterS) * time.Second
	}
	if age := now.Sub(hw.CollectedAt); age > staleAfter {
		// Component state is unknown: only the staleness is assessed.
		return outcome{keys: []string{"stale"}, conds: []condition{mk("stale", "",
			fmt.Sprintf("No hardware data for %s from BMC %s for %s", st.Hostname, hw.TargetName, age.Round(time.Minute)),
			sevFor(""), map[string]any{"collected_at": hw.CollectedAt})}}
	}
	if hw.Error != "" {
		return outcome{keys: []string{"stale", "bmc"}, conds: []condition{mk("bmc", "",
			fmt.Sprintf("BMC %s of %s cannot be polled: %s", hw.TargetName, st.Hostname, hw.Error),
			sevFor(""), map[string]any{"error": hw.Error})}}
	}

	o := outcome{all: true}
	for _, c := range hw.Data.Components {
		if strings.EqualFold(c.State, "Absent") {
			continue
		}
		if len(rule.Kinds) > 0 && !slices.Contains(rule.Kinds, c.Kind) {
			continue
		}
		if matchAny(rule.Ignore, c.Name) {
			continue
		}
		instance := c.Kind + ":" + c.Name
		o.instances = append(o.instances, instance)
		if healthRank(c.Health) < minRank {
			continue
		}
		details := map[string]any{"kind": c.Kind, "component": c.Name, "health": c.Health, "state": c.State}
		desc := ""
		if c.Reading != nil {
			details["reading"], details["units"] = *c.Reading, c.Units
			desc = fmt.Sprintf(" (%g %s)", *c.Reading, c.Units)
		}
		if c.Detail != "" {
			details["detail"] = c.Detail
		}
		o.conds = append(o.conds, mk("component:"+instance, instance,
			fmt.Sprintf("Hardware %s %s on %s is %s%s", kindLabel(c.Kind), c.Name, st.Hostname, c.Health, desc),
			sevFor(c.Health), details))
	}
	if rule.IML {
		for _, e := range hw.Data.Events {
			if e.Repaired || healthRank(e.Severity) < minRank {
				continue
			}
			o.conds = append(o.conds, mk("iml:"+e.ID, "",
				fmt.Sprintf("Integrated Management Log on %s: %s", st.Hostname, e.Message),
				sevFor(e.Severity), map[string]any{"event_id": e.ID, "severity": e.Severity, "created": e.Created}))
		}
	}
	return o
}

func kindLabel(kind string) string {
	switch kind {
	case hardware.KindPowerSupply:
		return "power supply"
	case hardware.KindStorageController:
		return "storage controller"
	}
	return kind
}

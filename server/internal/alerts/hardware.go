package alerts

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// RuleHardware alerts on out-of-band hardware health reported by a
// BMC (HPE iLO via Redfish, polled by an rmmcollector). It applies to
// devices whose BMC target is linked to them; devices without one are
// never evaluated.
const RuleHardware = "hardware"

// HardwareRule:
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
type HardwareRule struct {
	MinHealth   string   `json:"min_health,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	Ignore      []string `json:"ignore,omitempty"`
	IML         bool     `json:"iml,omitempty"`
	StaleAfterS int      `json:"stale_after_s,omitempty"`
	Severity    Severity `json:"severity,omitempty"`
}

const defaultHardwareStale = 30 * time.Minute

func (r *HardwareRule) validate() error {
	switch r.MinHealth {
	case "", "warning", "critical":
	default:
		return errors.New("hardware.min_health must be warning or critical")
	}
	for _, k := range r.Kinds {
		if !slices.Contains(hardware.Kinds, k) {
			return fmt.Errorf("hardware.kinds: unknown kind %q", k)
		}
	}
	if err := validateGlobs("hardware.ignore", r.Ignore); err != nil {
		return err
	}
	if r.StaleAfterS != 0 && (r.StaleAfterS < 300 || r.StaleAfterS > 86400) {
		return errors.New("hardware.stale_after_s must be between 300 and 86400")
	}
	if !validSeverity(r.Severity) {
		return errors.New("hardware.severity must be warning or critical")
	}
	return nil
}

// HardwareState is the latest BMC snapshot linked to the device.
type HardwareState struct {
	TargetName  string
	Error       string
	CollectedAt time.Time
	Data        hardware.Snapshot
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

func evaluateHardware(now time.Time, eff *RuleWithSource[HardwareRule], st DeviceState) (findings []Finding, evaluated []string) {
	hw := st.Hardware
	if hw == nil {
		// No BMC linked (any more): nothing can hold, every hardware
		// alert of the device may resolve.
		return nil, []string{RuleHardware}
	}
	rule := eff.Rule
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
	mk := func(extra, msg string, sev Severity, details map[string]any) Finding {
		if details == nil {
			details = map[string]any{}
		}
		details["bmc"] = hw.TargetName
		return Finding{
			PolicyID: eff.PolicyID, ChannelIDs: eff.ChannelIDs, RuleType: RuleHardware,
			DedupKey: DedupKey(st.DeviceID, RuleHardware, extra),
			Severity: sev, Message: msg, Details: details,
		}
	}
	staleKey := DedupKey(st.DeviceID, RuleHardware, "stale")
	bmcKey := DedupKey(st.DeviceID, RuleHardware, "bmc")

	staleAfter := defaultHardwareStale
	if rule.StaleAfterS > 0 {
		staleAfter = time.Duration(rule.StaleAfterS) * time.Second
	}
	if age := now.Sub(hw.CollectedAt); age > staleAfter {
		// Component state is unknown: only the staleness is assessed.
		findings = append(findings, mk("stale",
			fmt.Sprintf("No hardware data for %s from BMC %s for %s", st.Hostname, hw.TargetName, age.Round(time.Minute)),
			sevFor(""), map[string]any{"collected_at": hw.CollectedAt}))
		return findings, []string{staleKey}
	}
	if hw.Error != "" {
		findings = append(findings, mk("bmc",
			fmt.Sprintf("BMC %s of %s cannot be polled: %s", hw.TargetName, st.Hostname, hw.Error),
			sevFor(""), map[string]any{"error": hw.Error}))
		return findings, []string{staleKey, bmcKey}
	}

	for _, c := range hw.Data.Components {
		if strings.EqualFold(c.State, "Absent") || healthRank(c.Health) < minRank {
			continue
		}
		if len(rule.Kinds) > 0 && !slices.Contains(rule.Kinds, c.Kind) {
			continue
		}
		if matchAny(rule.Ignore, c.Name) {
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
		findings = append(findings, mk("component:"+c.Kind+":"+c.Name,
			fmt.Sprintf("Hardware %s %s on %s is %s%s", kindLabel(c.Kind), c.Name, st.Hostname, c.Health, desc),
			sevFor(c.Health), details))
	}
	if rule.IML {
		for _, e := range hw.Data.Events {
			if e.Repaired || healthRank(e.Severity) < minRank {
				continue
			}
			findings = append(findings, mk("iml:"+e.ID,
				fmt.Sprintf("Integrated Management Log on %s: %s", st.Hostname, e.Message),
				sevFor(e.Severity), map[string]any{"event_id": e.ID, "severity": e.Severity, "created": e.Created}))
		}
	}
	return findings, []string{RuleHardware}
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

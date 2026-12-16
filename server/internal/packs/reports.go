package packs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Report definitions (docs/PACKS.md, "Reports"). A report is declarative
// and small on purpose: an id, a name, a description and an ordered list
// of sections chosen from a fixed set. Each section names the rules,
// monitor or value it reads; the server computes it over the history the
// worker records (rule state changes and hourly value rollups) for a
// scope and a period. There is no query language.

// Section types.
const (
	// SectionStateSummary: time healthy / warning / critical / unknown per
	// rule (rule summaries), summed over the devices in scope.
	SectionStateSummary = "state_summary"
	// SectionAvailability: percent of monitored time a rule's summary was
	// healthy, overall, per day and per device.
	SectionAvailability = "availability"
	// SectionTopInstances: the worst instances (mounts, containers, ...)
	// by time in a bad state of a rule, or by a numeric value.
	SectionTopInstances = "top_instances"
	// SectionTimeseries: a numeric monitor value over time (min/avg/max
	// per bucket), optionally with the thresholds of a threshold rule.
	SectionTimeseries = "timeseries"
	// SectionAlerts: the pack's alerts in the period with time to
	// acknowledge and resolve.
	SectionAlerts = "alerts"
	// SectionCurrentState: the latest result of the rules per device and
	// instance.
	SectionCurrentState = "current_state"
)

// SectionTypes lists the section types in documentation order.
var SectionTypes = []string{SectionStateSummary, SectionAvailability, SectionTopInstances, SectionTimeseries, SectionAlerts, SectionCurrentState}

// Top-instance orderings and value statistics.
const (
	ByBadTime = "bad_time" // time warning + critical
	ByValue   = "value"

	StatMax  = "max"
	StatAvg  = "avg"
	StatMin  = "min"
	StatLast = "last"
)

// Report is one report definition of a pack.
type Report struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Sections    []ReportSection `json:"sections"`
}

// ReportSection is one block of a report. Which fields apply depends on
// Type (see validate); the others must be left out.
type ReportSection struct {
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	// state_summary, alerts, current_state: limit to these rules (empty:
	// every rule of the pack).
	Rules []string `json:"rules,omitempty"`
	// availability, top_instances (by bad_time): the rule; timeseries:
	// optional threshold rule whose levels are drawn.
	Rule string `json:"rule,omitempty"`
	// timeseries, top_instances (by value): a numeric monitor value.
	Monitor string `json:"monitor,omitempty"`
	Value   string `json:"value,omitempty"`
	// top_instances: bad_time (default) or value; Stat for value: max
	// (default), avg, min or last.
	By   string `json:"by,omitempty"`
	Stat string `json:"stat,omitempty"`
	// Rows (top_instances, alerts, current_state) or series (timeseries)
	// at most; 0 = the type's default.
	Limit int `json:"limit,omitempty"`
}

// Section limits: default and maximum per type.
var sectionLimits = map[string][2]int{
	SectionTopInstances: {10, 50},
	SectionTimeseries:   {8, 20},
	SectionAlerts:       {200, 1000},
	SectionCurrentState: {100, 1000},
	SectionAvailability: {50, 500}, // device rows
}

// EffectiveLimit is the section's limit with the type's default applied.
func (s *ReportSection) EffectiveLimit() int {
	l := sectionLimits[s.Type]
	if s.Limit <= 0 {
		return l[0]
	}
	return s.Limit
}

// StatOrDefault is Stat with its default (max).
func (s *ReportSection) StatOrDefault() string {
	if s.Stat == "" {
		return StatMax
	}
	return s.Stat
}

// ByOrDefault is By with its default (bad_time).
func (s *ReportSection) ByOrDefault() string {
	if s.By == "" {
		return ByBadTime
	}
	return s.By
}

const (
	maxReports        = 50
	maxReportSections = 20
)

// ReportDefs returns the pack's valid report definitions, in manifest
// order.
func (p *Pack) ReportDefs() []Report { return p.reports }

// Report returns the report definition with the given id.
func (p *Pack) Report(id string) *Report {
	for i := range p.reports {
		if p.reports[i].ID == id {
			return &p.reports[i]
		}
	}
	return nil
}

// InvalidReports lists the report entries of a stored manifest that do
// not match the report format (see ParseStored), as "reports[i]: reason".
// Always empty for packs read with Parse, which refuses them.
func (p *Pack) InvalidReports() []string { return p.reportErrs }

// ParseStored decodes and validates a manifest that was stored before:
// like Parse, except that report entries that do not match the report
// format are ignored (InvalidReports says which) instead of refusing the
// whole pack. Report definitions were reserved and stored verbatim until
// 0.1.1; a pack imported then must keep monitoring, and its digest (which
// covers the reports as written) must not change. Imports and updates
// use Parse and get the strict check.
func ParseStored(data []byte) (*Pack, error) {
	p, err := decode(data)
	if err != nil {
		return nil, err
	}
	p.lenientReports = true
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// validateReports parses and checks the reports. Strict: any invalid
// entry fails. Lenient (stored manifests): entries must still be objects
// with an id and a name (the reserved format), other problems drop the
// entry and are recorded.
//
// The parsed reports are stored on the pack only the first time (Parse,
// ParseStored, loading the built-in packs): Registry.With validates packs
// again that may already be shared between goroutines.
func (p *Pack) validateReports() error {
	reports, errs, err := p.parseReports()
	if err != nil {
		return err
	}
	if !p.reportsParsed {
		p.reports, p.reportErrs, p.reportsParsed = reports, errs, true
	}
	return nil
}

func (p *Pack) parseReports() (reports []Report, reportErrs []string, _ error) {
	if len(p.Reports) > maxReports {
		return nil, nil, fmt.Errorf("reports: at most %d", maxReports)
	}
	seen := map[string]bool{}
	for i, raw := range p.Reports {
		rep, err := decodeReport(raw)
		if err == nil {
			err = p.validateReport(&rep)
		}
		if err == nil && seen[rep.ID] {
			err = errors.New("duplicate id")
		}
		if err != nil {
			if !p.lenientReports {
				return nil, nil, fmt.Errorf("reports[%d]: %w", i, err)
			}
			var legacy struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &legacy) != nil || !localIDRe.MatchString(legacy.ID) || legacy.Name == "" {
				return nil, nil, fmt.Errorf("reports[%d]: must be an object with id and name", i)
			}
			reportErrs = append(reportErrs, fmt.Sprintf("reports[%d] (%s): %v", i, legacy.ID, err))
			continue
		}
		seen[rep.ID] = true
		reports = append(reports, rep)
	}
	return reports, reportErrs, nil
}

func decodeReport(raw json.RawMessage) (Report, error) {
	var rep Report
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rep); err != nil {
		return rep, fmt.Errorf("invalid report: %w", err)
	}
	return rep, nil
}

func (p *Pack) validateReport(rep *Report) error {
	if !localIDRe.MatchString(rep.ID) || len(rep.ID) > 64 {
		return errors.New("id must be lower-case letters, digits and _ (max 64)")
	}
	if strings.TrimSpace(rep.Name) == "" || len(rep.Name) > 120 {
		return errors.New("name required (max 120 chars)")
	}
	if len(rep.Description) > 2000 {
		return errors.New("description too long (max 2000)")
	}
	if len(rep.Sections) == 0 || len(rep.Sections) > maxReportSections {
		return fmt.Errorf("sections: 1-%d required", maxReportSections)
	}
	for i := range rep.Sections {
		if err := p.validateSection(&rep.Sections[i]); err != nil {
			return fmt.Errorf("sections[%d] (%s): %w", i, rep.Sections[i].Type, err)
		}
	}
	return nil
}

// numericValue checks that monitor/value name a numeric value of the
// pack and returns the monitor.
func (p *Pack) numericValue(monitor, value string) (*Monitor, error) {
	m := p.Monitor(monitor)
	if m == nil {
		return nil, fmt.Errorf("unknown monitor %q", monitor)
	}
	spec := m.valueSpec(value)
	if spec == nil {
		return nil, fmt.Errorf("monitor %q has no value %q", monitor, value)
	}
	if spec.Type != ValueNumber {
		return nil, fmt.Errorf("value %q is not a number", value)
	}
	return m, nil
}

func (p *Pack) validateSection(s *ReportSection) error {
	if len(s.Title) > 120 {
		return errors.New("title too long (max 120)")
	}
	limits, hasLimit := sectionLimits[s.Type]
	if s.Limit != 0 && (!hasLimit || s.Limit < 1 || s.Limit > limits[1]) {
		if !hasLimit {
			return errors.New("limit does not apply")
		}
		return fmt.Errorf("limit must be between 1 and %d", limits[1])
	}
	for _, id := range s.Rules {
		if p.Rule(id) == nil {
			return fmt.Errorf("unknown rule %q", id)
		}
	}
	if len(s.Rules) > 100 {
		return errors.New("rules: at most 100")
	}
	if s.Rule != "" && p.Rule(s.Rule) == nil {
		return fmt.Errorf("unknown rule %q", s.Rule)
	}
	// none reports fields that must be empty for the type.
	none := func(fields map[string]bool) error {
		var set []string
		for name, isSet := range fields {
			if isSet {
				set = append(set, name)
			}
		}
		if len(set) > 0 {
			slices.Sort(set)
			return fmt.Errorf("%s do(es) not apply", strings.Join(set, ", "))
		}
		return nil
	}
	switch s.Type {
	case SectionStateSummary:
		return none(map[string]bool{"rule": s.Rule != "", "monitor": s.Monitor != "", "value": s.Value != "", "by": s.By != "", "stat": s.Stat != ""})
	case SectionAlerts, SectionCurrentState:
		return none(map[string]bool{"rule": s.Rule != "", "monitor": s.Monitor != "", "value": s.Value != "", "by": s.By != "", "stat": s.Stat != ""})
	case SectionAvailability:
		if s.Rule == "" {
			return errors.New("rule required")
		}
		return none(map[string]bool{"rules": len(s.Rules) > 0, "monitor": s.Monitor != "", "value": s.Value != "", "by": s.By != "", "stat": s.Stat != ""})
	case SectionTopInstances:
		if err := none(map[string]bool{"rules": len(s.Rules) > 0}); err != nil {
			return err
		}
		switch s.ByOrDefault() {
		case ByBadTime:
			if s.Rule == "" {
				return errors.New("rule required (by bad_time)")
			}
			if p.Monitor(p.Rule(s.Rule).Monitor).instanceLabel() == "" {
				return fmt.Errorf("rule %q has no instances", s.Rule)
			}
			return none(map[string]bool{"monitor": s.Monitor != "", "value": s.Value != "", "stat": s.Stat != ""})
		case ByValue:
			m, err := p.numericValue(s.Monitor, s.Value)
			if err != nil {
				return err
			}
			if m.instanceLabel() == "" {
				return fmt.Errorf("monitor %q has no instances", s.Monitor)
			}
			if !slices.Contains([]string{StatMax, StatAvg, StatMin, StatLast}, s.StatOrDefault()) {
				return errors.New("stat must be max, avg, min or last")
			}
			return none(map[string]bool{"rule": s.Rule != ""})
		default:
			return errors.New("by must be bad_time or value")
		}
	case SectionTimeseries:
		if _, err := p.numericValue(s.Monitor, s.Value); err != nil {
			return err
		}
		if s.Rule != "" {
			r := p.Rule(s.Rule)
			if r.Kind != RuleThreshold || r.Monitor != s.Monitor || r.Value != s.Value {
				return fmt.Errorf("rule %q must be a threshold rule on %s.%s", s.Rule, s.Monitor, s.Value)
			}
		}
		return none(map[string]bool{"rules": len(s.Rules) > 0, "by": s.By != "", "stat": s.Stat != ""})
	}
	return fmt.Errorf("type must be one of %s", strings.Join(SectionTypes, ", "))
}

// recordedValues returns, per monitor id, the numeric value names the
// worker keeps history for: the values of the threshold rules enabled
// says are on (the device health tab draws them with their thresholds)
// and the values report sections read.
func (p *Pack) recordedValues(enabled func(ruleID string) bool) map[string][]string {
	out := map[string][]string{}
	add := func(monitor, value string) {
		m := p.Monitor(monitor)
		if m == nil {
			return
		}
		if spec := m.valueSpec(value); spec == nil || spec.Type != ValueNumber {
			return
		}
		if !slices.Contains(out[monitor], value) {
			out[monitor] = append(out[monitor], value)
		}
	}
	for _, r := range p.Rules {
		if r.Kind == RuleThreshold && enabled(r.ID) {
			add(r.Monitor, r.Value)
		}
	}
	for _, rep := range p.reports {
		for _, s := range rep.Sections {
			if s.Monitor != "" && s.Value != "" {
				add(s.Monitor, s.Value)
			}
		}
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out
}

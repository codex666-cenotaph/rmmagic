package packs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
)

// Thresholds are the two levels of a threshold rule. A nil level is off.
type Thresholds struct {
	Warning  *Scalar `json:"warning,omitempty"`
	Critical *Scalar `json:"critical,omitempty"`
}

// Override changes one rule of a pack for an assignment's scope. Each
// field is optional:
//
//   - Enabled: switch the rule on or off (nil = the pack's default).
//   - Thresholds: replace BOTH levels as a unit; a level left out is off
//     (nil = the pack's defaults). {"critical": 95} therefore means
//     "critical at 95, no warning level".
//   - Params: shallow-merged over the pack's default params; a key set
//     to null falls back to the evaluator's own default.
//
// An override entry that is present — even {} — claims the rule at its
// scope: per rule, the nearest assignment that has an entry wins, and it
// replaces the broader entry entirely (no field-level layering across
// scopes, exactly like policy rules).
type Override struct {
	Enabled    *bool           `json:"enabled,omitempty"`
	Thresholds *Thresholds     `json:"thresholds,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
}

// ScopedAssignment is one enabled assignment already known to apply to
// the device under evaluation (scope matched by the caller), tagged with
// its scope rank. The successor of alerts.ScopedPolicy.
type ScopedAssignment struct {
	ID         uuid.UUID
	PackID     string
	ScopeRank  int
	Overrides  map[string]Override
	ChannelIDs []uuid.UUID
}

// EffectiveRule is one enabled rule after merging, with the assignment
// it came from (alert attribution and notification routing).
type EffectiveRule struct {
	Rule         *Rule
	Thresholds   Thresholds      // threshold rules
	Params       json.RawMessage // merged params object
	AssignmentID uuid.UUID
	ChannelIDs   []uuid.UUID
	// Err is set when the merged configuration is invalid (e.g. a pack
	// upgrade removed a param an old override still sets). The rule is
	// then not evaluated: its alerts are held, its state is unknown.
	Err string

	params any // decoded params, nil when Err is set
}

// EffectivePack is a pack enabled for the device and its enabled rules.
type EffectivePack struct {
	Pack *Pack
	// AssignmentID is the nearest assignment of the pack (the node's
	// attribution in the health tree).
	AssignmentID uuid.UUID
	Rules        []EffectiveRule
}

// Effective is the per-device result of assignment resolution.
type Effective struct {
	Packs []EffectivePack // in tree order
}

// Pack returns the effective pack with the given id.
func (e Effective) Pack(id string) *EffectivePack {
	for i := range e.Packs {
		if e.Packs[i].Pack.ID == id {
			return &e.Packs[i]
		}
	}
	return nil
}

// Rule returns the effective rule, nil when the rule is not configured
// for the device (pack not assigned, or the rule disabled).
func (e Effective) Rule(packID, ruleID string) *EffectiveRule {
	p := e.Pack(packID)
	if p == nil {
		return nil
	}
	for i := range p.Rules {
		if p.Rules[i].Rule.ID == ruleID {
			return &p.Rules[i]
		}
	}
	return nil
}

// Configured reports whether a rule is configured for the device. The
// worker closes an open alert whose rule is no longer configured without
// claiming it cleared (no "resolved" notification), as it did for
// removed policy rules.
func (e Effective) Configured(packID, ruleID string) bool {
	return e.Rule(packID, ruleID) != nil
}

// Merge resolves assignments for one device. Per rule, the nearest scope
// with an override entry for the rule wins (device > tag > site >
// customer > tenant); a rule no assignment overrides runs with the
// pack's defaults and is attributed to the nearest assignment of the
// pack. Ties at the same rank go to the later assignment in the slice
// (the store returns oldest first, so the newest wins), as for policies.
//
// Assignments of packs the registry does not know (an imported pack that
// was deleted) are ignored, and so are overrides of rules the pack no
// longer has.
func Merge(reg *Registry, assignments []ScopedAssignment) Effective {
	byPack := map[string][]ScopedAssignment{}
	for _, a := range assignments {
		if a.ScopeRank < 0 || a.ScopeRank > MaxScopeRank {
			continue
		}
		if _, ok := reg.Get(a.PackID); !ok {
			continue
		}
		byPack[a.PackID] = append(byPack[a.PackID], a)
	}
	// Broadest first; stable so equal ranks keep the caller's order.
	for _, as := range byPack {
		sort.SliceStable(as, func(i, j int) bool { return as[i].ScopeRank < as[j].ScopeRank })
	}

	var eff Effective
	for packID, as := range byPack {
		pack, _ := reg.Get(packID)
		nearest := as[len(as)-1]
		ep := EffectivePack{Pack: pack, AssignmentID: nearest.ID}
		for i := range pack.Rules {
			rule := &pack.Rules[i]
			src := nearest
			var ov *Override
			for _, a := range as {
				if o, ok := a.Overrides[rule.ID]; ok {
					o := o
					src, ov = a, &o
				}
			}
			er, enabled := effectiveRule(pack, rule, ov)
			if !enabled {
				continue
			}
			er.AssignmentID, er.ChannelIDs = src.ID, src.ChannelIDs
			ep.Rules = append(ep.Rules, er)
		}
		if len(ep.Rules) > 0 {
			eff.Packs = append(eff.Packs, ep)
		}
	}
	sort.SliceStable(eff.Packs, func(i, j int) bool { return packLess(eff.Packs[i].Pack, eff.Packs[j].Pack) })
	return eff
}

// effectiveRule applies an override (nil = none) to a rule's defaults
// and validates the result.
func effectiveRule(pack *Pack, rule *Rule, ov *Override) (EffectiveRule, bool) {
	er := EffectiveRule{Rule: rule, Thresholds: Thresholds{Warning: rule.Warning, Critical: rule.Critical}, Params: rule.Params}
	enabled := rule.DefaultEnabled()
	if ov != nil {
		if ov.Enabled != nil {
			enabled = *ov.Enabled
		}
		if ov.Thresholds != nil {
			er.Thresholds = *ov.Thresholds
		}
		merged, err := mergeParams(rule.Params, ov.Params)
		if err != nil {
			er.Err = err.Error()
			return er, enabled
		}
		er.Params = merged
	}
	params, err := checkEffective(pack, rule, er.Thresholds, er.Params, ov != nil && ov.Thresholds != nil)
	if err != nil {
		er.Err = err.Error()
		return er, enabled
	}
	er.params = params
	return er, enabled
}

// checkEffective validates a rule's merged configuration and returns its
// decoded params.
func checkEffective(pack *Pack, rule *Rule, t Thresholds, params json.RawMessage, thresholdsSet bool) (any, error) {
	m := pack.Monitor(rule.Monitor)
	switch rule.Kind {
	case RuleThreshold:
		if err := rule.checkThresholds(m.valueSpec(rule.Value), t); err != nil {
			return nil, err
		}
		return decodeThresholdParams(params, m.instanceLabel() != "")
	case RuleBuiltin:
		if thresholdsSet {
			return nil, errors.New("thresholds apply to threshold rules only")
		}
		p, err := Evaluators[rule.Evaluator].decode(params)
		if err != nil {
			return nil, fmt.Errorf("params: %w", err)
		}
		return p, nil
	}
	return nil, fmt.Errorf("unknown rule kind %q", rule.Kind)
}

// mergeParams shallow-merges override params over defaults.
func mergeParams(def, ov json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(ov)) == 0 {
		return def, nil
	}
	base := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(def)) > 0 {
		if err := json.Unmarshal(def, &base); err != nil {
			return nil, fmt.Errorf("default params: %w", err)
		}
	}
	var over map[string]json.RawMessage
	if err := json.Unmarshal(ov, &over); err != nil || over == nil {
		return nil, errors.New("params must be an object")
	}
	for k, v := range over {
		if string(bytes.TrimSpace(v)) == "null" {
			delete(base, k)
			continue
		}
		base[k] = v
	}
	return json.Marshal(base)
}

// ValidateOverrides checks an assignment's overrides against its pack,
// for the API: every rule must exist and its merged configuration must
// be valid.
func ValidateOverrides(p *Pack, overrides map[string]Override) error {
	for ruleID, ov := range overrides {
		rule := p.Rule(ruleID)
		if rule == nil {
			return fmt.Errorf("overrides: pack %s has no rule %q", p.ID, ruleID)
		}
		o := ov
		er, _ := effectiveRule(p, rule, &o)
		if er.Err != "" {
			return fmt.Errorf("overrides.%s: %s", ruleID, er.Err)
		}
	}
	return nil
}

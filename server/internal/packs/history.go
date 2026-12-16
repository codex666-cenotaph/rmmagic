package packs

import (
	"slices"
	"sort"
	"time"
)

// History for reports (docs/PACKS.md, "History"): what the worker keeps
// beyond the latest rule states. Two kinds, both bounded:
//
//   - rule state changes per device / pack / rule / instance (from, to),
//     from which time in each state is computed exactly;
//   - numeric monitor values, sampled at most every SampleEvery and rolled
//     up per hour (min / avg / max / last) by the store.
//
// Only packs that are assigned (in Effective) and detected (positive) are
// recorded. These functions are pure; the worker writes their output.

const (
	// SampleEvery is the raw resolution of value history: the worker
	// samples numeric values at most this often per device.
	SampleEvery = 5 * time.Minute
	// MaxValueInstances caps value series per device, pack and monitor:
	// the first instances by name (containers come and go; a host with
	// 300 containers keeps 20 series per value).
	MaxValueInstances = 20
	// MaxTrackedInstances caps, per device, pack and rule, the instances
	// whose every state change is recorded (first by name). Changes into
	// or out of warning/critical are recorded for every instance, so time
	// in a bad state stays exact for all of them.
	MaxTrackedInstances = 50
	// MaxTransitionsPerPass caps the changes recorded per device and pass
	// (a flood guard; rule summaries go first).
	MaxTransitionsPerPass = 500
)

// HistoryNone is the history state of a rule result that does not exist:
// the pack is not assigned or not detected, the rule is off, or the
// instance is gone. Time in it is not monitored time.
const HistoryNone = "none"

// ValueSample is one numeric monitor value observed on a device.
type ValueSample struct {
	PackID    string
	MonitorID string
	Value     string
	Instance  string // "" for monitors without instances
	V         float64
}

// HistorySamples returns the numeric values to record for a device: for
// every effective pack whose detection is positive, the values its
// threshold rules (enabled for the device) and its report sections read,
// from monitors with current data. At most MaxValueInstances instances
// per monitor, the first by name.
func HistorySamples(now time.Time, eff Effective, st DeviceState, detections map[string]string) []ValueSample {
	var out []ValueSample
	for i := range eff.Packs {
		ep := &eff.Packs[i]
		if detections[ep.Pack.ID] != DetectPositive {
			continue
		}
		enabled := func(ruleID string) bool { return eff.Rule(ep.Pack.ID, ruleID) != nil }
		rec := ep.Pack.recordedValues(enabled)
		monitors := make([]string, 0, len(rec))
		for id := range rec {
			monitors = append(monitors, id)
		}
		sort.Strings(monitors)
		for _, mid := range monitors {
			m := ep.Pack.Monitor(mid)
			obs := observe(now, ep.Pack.ID, m, st)
			if !obs.fresh {
				continue
			}
			emit := func(instance string, vals map[string]Scalar) {
				for _, name := range rec[mid] {
					if v, ok := vals[name]; ok && !v.IsStr {
						out = append(out, ValueSample{PackID: ep.Pack.ID, MonitorID: mid, Value: name, Instance: instance, V: v.Num})
					}
				}
			}
			if m.instanceLabel() == "" {
				emit("", obs.values)
				continue
			}
			insts := slices.Clone(obs.instances)
			sort.Slice(insts, func(a, b int) bool { return insts[a].name < insts[b].name })
			if len(insts) > MaxValueInstances {
				insts = insts[:MaxValueInstances]
			}
			for _, in := range insts {
				emit(in.name, in.values)
			}
		}
	}
	return out
}

// ResultKey identifies one rule result on a device.
type ResultKey struct {
	PackID, RuleID, Instance string
}

// Transition is a recorded state change of one rule result.
type Transition struct {
	ResultKey
	From, To string // healthy, warning, critical, unknown or HistoryNone
	Message  string // the new result's message ("" for HistoryNone)
	Value    *Scalar
}

func badState(s string) bool { return s == string(StateWarning) || s == string(StateCritical) }

// RuleTransitions compares the stored states of a device's rule results
// (old) with this pass's results and returns the changes to record:
// every change of a rule summary; for instances, every change of the
// first MaxTrackedInstances per rule (by name) and every change into or
// out of warning/critical. A result that appeared changes from
// HistoryNone, one that disappeared to it. At most
// MaxTransitionsPerPass, summaries first; dropped counts the rest.
func RuleTransitions(old map[ResultKey]string, results []RuleResult) (out []Transition, dropped int) {
	type ruleID struct{ pack, rule string }
	names := map[ruleID][]string{}
	addName := func(k ResultKey) {
		if k.Instance == "" {
			return
		}
		r := ruleID{k.PackID, k.RuleID}
		if !slices.Contains(names[r], k.Instance) {
			names[r] = append(names[r], k.Instance)
		}
	}
	for k := range old {
		addName(k)
	}
	for _, r := range results {
		addName(ResultKey{r.PackID, r.RuleID, r.Instance})
	}
	tracked := map[ResultKey]bool{}
	for r, ns := range names {
		sort.Strings(ns)
		if len(ns) > MaxTrackedInstances {
			ns = ns[:MaxTrackedInstances]
		}
		for _, n := range ns {
			tracked[ResultKey{r.pack, r.rule, n}] = true
		}
	}
	keep := func(k ResultKey, from, to string) bool {
		return from != to && (k.Instance == "" || tracked[k] || badState(from) || badState(to))
	}
	seen := map[ResultKey]bool{}
	for _, r := range results {
		k := ResultKey{r.PackID, r.RuleID, r.Instance}
		if seen[k] {
			continue
		}
		seen[k] = true
		from, ok := old[k]
		if !ok {
			from = HistoryNone
		}
		if keep(k, from, string(r.State)) {
			out = append(out, Transition{ResultKey: k, From: from, To: string(r.State), Message: r.Message, Value: r.Value})
		}
	}
	for k, from := range old {
		if !seen[k] && keep(k, from, HistoryNone) {
			out = append(out, Transition{ResultKey: k, From: from, To: HistoryNone})
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if (x.Instance == "") != (y.Instance == "") {
			return x.Instance == ""
		}
		if x.PackID != y.PackID {
			return x.PackID < y.PackID
		}
		if x.RuleID != y.RuleID {
			return x.RuleID < y.RuleID
		}
		return x.Instance < y.Instance
	})
	if len(out) > MaxTransitionsPerPass {
		dropped = len(out) - MaxTransitionsPerPass
		out = out[:MaxTransitionsPerPass]
	}
	return out, dropped
}

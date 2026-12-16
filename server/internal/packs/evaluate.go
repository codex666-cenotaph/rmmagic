package packs

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Finding is one alert condition that currently holds for a device;
// the worker opens an alert for it unless one is open for DedupKey.
type Finding struct {
	AssignmentID uuid.UUID
	ChannelIDs   []uuid.UUID
	PackID       string
	RuleID       string
	Instance     string // tree instance, "" for pack-level conditions
	DedupKey     string
	Severity     Severity
	Message      string
	Details      map[string]any
}

// RuleResult is the state of one rule on one device: one per rule with
// Instance "" (the rule's summary, the worst over its instances), plus
// one per instance for rules on instance monitors.
type RuleResult struct {
	PackID       string         `json:"pack_id"`
	RuleID       string         `json:"rule_id"`
	RuleName     string         `json:"rule_name"`
	Instance     string         `json:"instance,omitempty"`
	State        State          `json:"state"`
	Message      string         `json:"message"`
	Value        *Scalar        `json:"value,omitempty"`
	Details      map[string]any `json:"details,omitempty"`
	AssignmentID uuid.UUID      `json:"assignment_id"`
	// Evaluated: current data was assessed. False = unknown because of
	// stale or missing data (or an invalid configuration).
	Evaluated bool `json:"evaluated"`
}

// Result is the outcome of evaluating one device.
type Result struct {
	Findings []Finding
	// Evaluated lists what was assessed this pass: RuleKey entries (every
	// condition of the rule) and dedup keys (only that condition). Pass
	// it to Resolvable; stale data is never in it.
	Evaluated []string
	Rules     []RuleResult
	Tree      Node
	// Detections holds the detection outcome of every effective pack:
	// DetectPositive, DetectNegative or DetectUnknown.
	Detections map[string]string
}

// Detection outcomes as stored and served (Result.Detections).
const (
	DetectPositive = "positive"
	DetectNegative = "negative"
	DetectUnknown  = "unknown"
)

// DedupKey identifies one alert condition:
// <device>:<pack id>/<rule id>[:<condition>]. The condition is the
// instance for threshold rules and the evaluator's key for builtin
// rules (container:web, daemon, node:w1, ...), the same suffixes the
// policy rule types used, so legacy keys map one to one.
func DedupKey(deviceID uuid.UUID, packID, ruleID, condition string) string {
	k := deviceID.String() + ":" + RuleKey(packID, ruleID)
	if condition != "" {
		k += ":" + condition
	}
	return k
}

// RuleKey names a rule across packs: <pack id>/<rule id>.
func RuleKey(packID, ruleID string) string { return packID + "/" + ruleID }

// Resolvable reports whether an open alert may be auto-resolved given the
// evaluated set: its whole rule or its exact condition was assessed.
func Resolvable(evaluated []string, packID, ruleID, dedupKey string) bool {
	return slices.Contains(evaluated, RuleKey(packID, ruleID)) || slices.Contains(evaluated, dedupKey)
}

// Detection outcomes.
type detection int

const (
	detectUnknown detection = iota
	detectPositive
	detectNegative
)

// Evaluate checks the effective packs against the device state.
//
// Per pack, detection decides first: negative -> the pack does not
// apply; every rule counts as evaluated so its open alerts resolve
// (software uninstalled, BMC unlinked), and the pack is left out of the
// tree. Unknown -> nothing is evaluated and the pack is left out of the
// tree (no evidence it is there). Positive -> its rules run; a rule
// without current data is unknown and not evaluated.
func Evaluate(now time.Time, eff Effective, st DeviceState) Result {
	res := Result{Detections: map[string]string{}}
	var nodes []*Node
	for i := range eff.Packs {
		ep := &eff.Packs[i]
		switch detect(ep.Pack, st) {
		case detectNegative:
			res.Detections[ep.Pack.ID] = DetectNegative
			for _, er := range ep.Rules {
				res.Evaluated = append(res.Evaluated, RuleKey(ep.Pack.ID, er.Rule.ID))
			}
			continue
		case detectUnknown:
			res.Detections[ep.Pack.ID] = DetectUnknown
			continue
		}
		res.Detections[ep.Pack.ID] = DetectPositive
		node := &Node{ID: ep.Pack.ID, Kind: NodePack, PackID: ep.Pack.ID, Name: ep.Pack.Name, AssignmentID: &ep.AssignmentID}
		instances := map[string]*Node{}
		instanceNode := func(name, label string) *Node {
			if n, ok := instances[name]; ok {
				return n
			}
			n := &Node{ID: ep.Pack.ID + ":" + name, Kind: NodeInstance, PackID: ep.Pack.ID, Instance: name, Name: name, Label: label}
			instances[name] = n
			return n
		}
		for j := range ep.Rules {
			er := &ep.Rules[j]
			var rr []RuleResult
			if er.Rule.Kind == RuleThreshold {
				rr = evalThreshold(now, ep.Pack, er, st, &res)
			} else {
				rr = evalBuiltin(now, ep.Pack, er, st, &res)
			}
			label := ep.Pack.Monitor(er.Rule.Monitor).instanceLabel()
			for _, r := range rr {
				r.RuleName = er.Rule.Name
				res.Rules = append(res.Rules, r)
				if r.Instance == "" {
					node.Rules = append(node.Rules, r)
				} else {
					n := instanceNode(r.Instance, label)
					n.Rules = append(n.Rules, r)
				}
			}
		}
		for _, n := range instances {
			n.State = rollup(n)
			node.Children = append(node.Children, n)
		}
		sort.Slice(node.Children, func(a, b int) bool { return node.Children[a].Instance < node.Children[b].Instance })
		node.State = rollup(node)
		nodes = append(nodes, node)
	}
	res.Tree = buildTree(st, eff, nodes)
	return res
}

// detect evaluates a pack's detection probes (tri-state logic).
func detect(p *Pack, st DeviceState) detection {
	all := p.Detection.Match == "all"
	sawUnknown := false
	for i, pr := range p.Detection.Probes {
		d := probe(p.ID, i, pr, st)
		switch {
		case d == detectPositive && !all:
			return detectPositive
		case d == detectNegative && all:
			return detectNegative
		case d == detectUnknown:
			sawUnknown = true
		}
	}
	switch {
	case sawUnknown:
		return detectUnknown
	case all:
		return detectPositive
	}
	return detectNegative
}

func probe(packID string, i int, pr Probe, st DeviceState) detection {
	yes := func(b bool) detection {
		if b {
			return detectPositive
		}
		return detectNegative
	}
	switch pr.Type {
	case ProbeAlways:
		return detectPositive
	case ProbeOS:
		if st.OS == "" {
			return detectUnknown
		}
		return yes(slices.Contains(pr.OS, st.OS))
	case ProbeBMC:
		return yes(st.Hardware != nil)
	case ProbeService:
		if !st.ServicesFresh {
			return detectUnknown
		}
		_, ok := st.Services[pr.Name]
		return yes(ok)
	case ProbeSoftware:
		sw := st.Software
		// A fresh monitor snapshot proves the software is there (the
		// worker drops snapshots of software discovery no longer finds).
		if (pr.Name == "docker" && sw.Docker != nil) || (pr.Name == "kubernetes" && sw.Kubernetes != nil) || sw.Installed[pr.Name] {
			return detectPositive
		}
		if sw.uninstalled(pr.Name) {
			return detectNegative
		}
		return detectUnknown
	default: // agent-side probes
		v, ok := st.Detections[ProbeKey(packID, i)]
		if !ok {
			return detectUnknown
		}
		return yes(v)
	}
}

// evalThreshold runs a threshold rule.
func evalThreshold(now time.Time, p *Pack, er *EffectiveRule, st DeviceState, res *Result) []RuleResult {
	rule := er.Rule
	m := p.Monitor(rule.Monitor)
	spec := m.valueSpec(rule.Value)
	summary := RuleResult{PackID: p.ID, RuleID: rule.ID, AssignmentID: er.AssignmentID}
	if er.Err != "" {
		summary.State, summary.Message = StateUnknown, "invalid configuration: "+er.Err
		return []RuleResult{summary}
	}
	obs := observe(now, p.ID, m, st)
	if !obs.fresh {
		summary.State, summary.Message = StateUnknown, noDataMessage(now, p.ID, m, st)
		return []RuleResult{summary}
	}
	res.Evaluated = append(res.Evaluated, RuleKey(p.ID, rule.ID))
	summary.Evaluated = true

	judge := func(instance string, vals map[string]Scalar) RuleResult {
		r := RuleResult{PackID: p.ID, RuleID: rule.ID, Instance: instance, AssignmentID: er.AssignmentID, Evaluated: true}
		v, ok := vals[rule.Value]
		if !ok || v.Type() != spec.Type {
			r.State, r.Message = StateUnknown, fmt.Sprintf("%s: no value", rule.Name)
			return r
		}
		r.Value = &v
		r.Details = map[string]any{}
		for k, x := range vals {
			r.Details[k] = x.any()
		}
		level, threshold := judgeThresholds(rule.Operator, v, er.Thresholds)
		if level == "" {
			r.State = StateHealthy
			r.Message = fmt.Sprintf("%s: %s%s", rule.Name, formatValue(spec, v), unitSuffix(spec))
			return r
		}
		r.State = State(level)
		r.Details["value"], r.Details["threshold"], r.Details["operator"] = v.any(), threshold.any(), rule.Operator
		if instance != "" {
			r.Details["instance"] = instance
		}
		r.Message = renderMessage(rule, spec, st.Hostname, instance, v, threshold, level)
		res.Findings = append(res.Findings, Finding{
			AssignmentID: er.AssignmentID, ChannelIDs: er.ChannelIDs,
			PackID: p.ID, RuleID: rule.ID, Instance: instance,
			DedupKey: DedupKey(st.DeviceID, p.ID, rule.ID, instance),
			Severity: level, Message: r.Message, Details: r.Details,
		})
		return r
	}

	if m.instanceLabel() == "" {
		r := judge("", obs.values)
		return []RuleResult{r}
	}
	tp, _ := er.params.(ThresholdParams)
	insts := slices.Clone(obs.instances)
	sort.Slice(insts, func(a, b int) bool { return insts[a].name < insts[b].name })
	out := []RuleResult{summary}
	worst := StateHealthy
	bad := 0
	for _, in := range insts {
		if len(tp.Instances) > 0 && !slices.Contains(tp.Instances, in.name) {
			continue
		}
		r := judge(in.name, in.values)
		if r.State == StateWarning || r.State == StateCritical {
			bad++
		}
		worst = Worst(worst, r.State)
		out = append(out, r)
	}
	out[0].State = worst
	out[0].Message = summarize(rule.Name, bad, len(out)-1, m.instanceLabel())
	return out
}

func summarize(name string, bad, total int, label string) string {
	if bad == 0 {
		return fmt.Sprintf("%s: OK (%d %s)", name, total, plural(strings.ToLower(label), total))
	}
	return fmt.Sprintf("%s: %d of %d %s with a problem", name, bad, total, plural(strings.ToLower(label), total))
}

func plural(word string, n int) string {
	if n == 1 || word == "" {
		return word
	}
	return word + "s"
}

// judgeThresholds returns the level ("" = healthy) and the threshold
// that was crossed. Critical is checked first.
func judgeThresholds(op string, v Scalar, t Thresholds) (Severity, Scalar) {
	if t.Critical != nil && compare(op, v, *t.Critical) {
		return SeverityCritical, *t.Critical
	}
	if t.Warning != nil && compare(op, v, *t.Warning) {
		return SeverityWarning, *t.Warning
	}
	return "", Scalar{}
}

func compare(op string, v, t Scalar) bool {
	if v.IsStr != t.IsStr {
		return false
	}
	if v.IsStr {
		switch op {
		case "==":
			return v.Str == t.Str
		case "!=":
			return v.Str != t.Str
		}
		return false
	}
	switch op {
	case ">=":
		return v.Num >= t.Num
	case ">":
		return v.Num > t.Num
	case "<=":
		return v.Num <= t.Num
	case "<":
		return v.Num < t.Num
	case "==":
		return v.Num == t.Num
	case "!=":
		return v.Num != t.Num
	}
	return false
}

// formatValue renders a value as its spec says (decimals, duration).
func formatValue(spec *ValueSpec, v Scalar) string {
	if v.IsStr {
		return v.Str
	}
	if spec.Format == "duration" {
		return (time.Duration(v.Num * float64(time.Second))).Round(time.Minute).String()
	}
	if spec.Decimals != nil {
		return strconv.FormatFloat(v.Num, 'f', *spec.Decimals, 64)
	}
	return strconv.FormatFloat(v.Num, 'f', -1, 64)
}

// unitSuffix is the unit after a formatted value: none for durations
// (formatValue already writes "1h2m0s"), "%" attached, others spaced.
func unitSuffix(spec *ValueSpec) string {
	if spec.Format == "duration" {
		return ""
	}
	if spec.Unit == "" || spec.Unit == "%" {
		return spec.Unit
	}
	return " " + spec.Unit
}

// renderMessage fills a threshold rule's message template.
func renderMessage(rule *Rule, spec *ValueSpec, hostname, instance string, v, threshold Scalar, level Severity) string {
	tmpl := rule.Message
	if tmpl == "" {
		tmpl = "{rule} on {hostname} is {value}{unit} ({severity} threshold {threshold}{unit})"
		if instance != "" {
			tmpl = "{rule} {instance} on {hostname} is {value}{unit} ({severity} threshold {threshold}{unit})"
		}
	}
	return strings.NewReplacer(
		"{hostname}", hostname,
		"{rule}", rule.Name,
		"{instance}", instance,
		"{value}", formatValue(spec, v),
		"{threshold}", formatValue(spec, threshold),
		"{unit}", unitSuffix(spec),
		"{severity}", string(level),
	).Replace(tmpl)
}

// evalBuiltin runs a builtin evaluator rule.
func evalBuiltin(now time.Time, p *Pack, er *EffectiveRule, st DeviceState, res *Result) []RuleResult {
	rule := er.Rule
	summary := RuleResult{PackID: p.ID, RuleID: rule.ID, AssignmentID: er.AssignmentID}
	if er.Err != "" {
		summary.State, summary.Message = StateUnknown, "invalid configuration: "+er.Err
		return []RuleResult{summary}
	}
	o := Evaluators[rule.Evaluator].eval(now, er.params, st)
	if !o.assessed() {
		summary.State, summary.Message = StateUnknown, "no current data"
		return []RuleResult{summary}
	}
	if o.all {
		res.Evaluated = append(res.Evaluated, RuleKey(p.ID, rule.ID))
	} else {
		for _, k := range o.keys {
			res.Evaluated = append(res.Evaluated, DedupKey(st.DeviceID, p.ID, rule.ID, k))
		}
	}
	summary.Evaluated = true

	// Per-instance results: healthy unless a condition names the instance.
	byInstance := map[string]*RuleResult{}
	var order []string
	for _, name := range o.instances {
		if _, ok := byInstance[name]; ok {
			continue
		}
		byInstance[name] = &RuleResult{PackID: p.ID, RuleID: rule.ID, Instance: name, State: StateHealthy,
			Message: "OK", AssignmentID: er.AssignmentID, Evaluated: true}
		order = append(order, name)
	}
	var packMsgs []string
	worst := StateHealthy
	for _, c := range o.conds {
		res.Findings = append(res.Findings, Finding{
			AssignmentID: er.AssignmentID, ChannelIDs: er.ChannelIDs,
			PackID: p.ID, RuleID: rule.ID, Instance: c.instance,
			DedupKey: DedupKey(st.DeviceID, p.ID, rule.ID, c.key),
			Severity: c.severity, Message: c.message, Details: c.details,
		})
		worst = Worst(worst, State(c.severity))
		if c.instance == "" {
			packMsgs = append(packMsgs, c.message)
			continue
		}
		r, ok := byInstance[c.instance]
		if !ok {
			r = &RuleResult{PackID: p.ID, RuleID: rule.ID, Instance: c.instance, State: StateHealthy, AssignmentID: er.AssignmentID, Evaluated: true}
			byInstance[c.instance] = r
			order = append(order, c.instance)
		}
		if r.State == StateHealthy {
			r.Message = ""
		}
		if State(c.severity).Rank() > r.State.Rank() {
			r.State = State(c.severity)
		}
		r.Message = joinMsg(r.Message, c.message)
		r.Details = c.details
	}
	summary.State = worst
	switch {
	case len(o.conds) == 0 && !o.all:
		summary.Message = rule.Name + ": OK (partially assessed)"
	case len(o.conds) == 0:
		summary.Message = rule.Name + ": OK"
	case len(packMsgs) > 0:
		summary.Message = clip(packMsgs, len(o.conds))
	default:
		summary.Message = fmt.Sprintf("%s: %d problem(s)", rule.Name, len(o.conds))
	}
	if !o.all {
		// Instances not reassessed (e.g. containers while the daemon is
		// down) are unknown rather than claimed healthy.
		order = order[:0]
	}
	sort.Strings(order)
	out := []RuleResult{summary}
	for _, name := range order {
		out = append(out, *byInstance[name])
	}
	return out
}

func joinMsg(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// clip joins up to three pack-level messages and counts the rest.
func clip(msgs []string, total int) string {
	shown := msgs
	if len(shown) > 3 {
		shown = shown[:3]
	}
	s := strings.Join(shown, "; ")
	if rest := total - len(shown); rest > 0 {
		s += fmt.Sprintf(" (+%d more)", rest)
	}
	return s
}

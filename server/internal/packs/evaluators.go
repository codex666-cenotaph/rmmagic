package packs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"time"
)

// Evaluator is a named Go rule implementation. Docker, Kubernetes,
// hardware and service states keep their hand-written logic (partial
// evaluation, "daemon down holds container alerts", restart policies)
// instead of being re-expressed in a rule language; a builtin rule picks
// one by name and parameterises it with Params.
type Evaluator struct {
	// Monitor is the catalogue monitor the rule's monitor must be.
	Monitor string
	decode  func(raw json.RawMessage) (any, error)
	eval    func(now time.Time, params any, st DeviceState) outcome
}

// Evaluator names.
const (
	EvalServiceState = "service_state"
	EvalDocker       = "docker"
	EvalKubernetes   = "kubernetes"
	EvalHardware     = "hardware"
)

// Evaluators is the registry of builtin rule evaluators.
var Evaluators = map[string]Evaluator{
	EvalServiceState: {Monitor: "services", decode: decodeParams[ServiceParams], eval: evalServices},
	EvalDocker:       {Monitor: "docker", decode: decodeParams[DockerParams], eval: evalDocker},
	EvalKubernetes:   {Monitor: "kubernetes", decode: decodeParams[KubernetesParams], eval: evalKubernetes},
	EvalHardware:     {Monitor: "bmc.hardware", decode: decodeParams[HardwareParams], eval: evalHardware},
}

// condition is one problem an evaluator found. key distinguishes
// conditions within the rule (it becomes the dedup key suffix);
// instance places it in the tree ("" = on the pack node).
type condition struct {
	key      string
	instance string
	severity Severity
	message  string
	details  map[string]any
}

// outcome is an evaluator's verdict. all: every condition of the rule
// was assessed (open alerts not in conds may resolve). Otherwise only
// the condition keys in keys were assessed; neither = no current data.
type outcome struct {
	all       bool
	keys      []string
	conds     []condition
	instances []string // instances that exist (healthy ones included), for the tree
}

func (o outcome) assessed() bool { return o.all || len(o.keys) > 0 }

type validator interface{ validate() error }

// decodeParams strictly decodes rule params into T and validates them.
func decodeParams[T any, PT interface {
	*T
	validator
}](raw json.RawMessage) (any, error) {
	var v T
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
	}
	if err := PT(&v).validate(); err != nil {
		return nil, err
	}
	return v, nil
}

func validateGlobs(field string, globs []string) error {
	if len(globs) > 100 {
		return fmt.Errorf("%s may list at most 100 entries", field)
	}
	for _, g := range globs {
		if g == "" || len(g) > 256 {
			return fmt.Errorf("%s entries must be non-empty names", field)
		}
		if _, err := path.Match(g, ""); err != nil {
			return fmt.Errorf("%s entry %q is not a valid pattern", field, g)
		}
	}
	return nil
}

func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

// --- service_state ---

// ServiceParams: each listed service must be running; a listed service
// the device does not report fires as "not found". Severity: warning
// (default) or critical.
type ServiceParams struct {
	Services []string `json:"services"`
	Severity Severity `json:"severity,omitempty"`
}

func (p *ServiceParams) validate() error {
	if len(p.Services) > 100 {
		return errors.New("services may list at most 100 services")
	}
	for _, s := range p.Services {
		if s == "" || len(s) > 256 {
			return errors.New("services entries must be non-empty unit names")
		}
	}
	if !validSeverity(p.Severity) {
		return errors.New("severity must be warning or critical")
	}
	return nil
}

func evalServices(_ time.Time, params any, st DeviceState) outcome {
	p := params.(ServiceParams)
	if !st.ServicesFresh {
		return outcome{}
	}
	o := outcome{all: true, instances: p.Services}
	for _, name := range p.Services {
		state, known := st.Services[name]
		if known && state == "running" {
			continue
		}
		if !known {
			state = "not found"
		}
		o.conds = append(o.conds, condition{
			key: name, instance: name, severity: severityOr(p.Severity),
			message: fmt.Sprintf("Service %s on %s is not running (%s)", name, st.Hostname, state),
			details: map[string]any{"service": name, "state": state},
		})
	}
	return o
}

// --- threshold params ---

// ThresholdParams are the params a threshold rule accepts: Instances
// limits a per-instance rule to these exact instance names (empty = all).
type ThresholdParams struct {
	Instances []string `json:"instances,omitempty"`
}

func (p *ThresholdParams) validate() error {
	if len(p.Instances) > 100 {
		return errors.New("instances may list at most 100 names")
	}
	for _, n := range p.Instances {
		if n == "" || len(n) > 256 {
			return errors.New("instances entries must be non-empty names")
		}
	}
	return nil
}

func decodeThresholdParams(raw json.RawMessage, perInstance bool) (ThresholdParams, error) {
	v, err := decodeParams[ThresholdParams](raw)
	if err != nil {
		return ThresholdParams{}, fmt.Errorf("params: %w", err)
	}
	tp := v.(ThresholdParams)
	if len(tp.Instances) > 0 && !perInstance {
		return ThresholdParams{}, errors.New("params: instances needs a monitor with instances")
	}
	return tp, nil
}

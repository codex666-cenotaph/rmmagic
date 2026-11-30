// Package discovery detects which well-known software is installed and
// active on the endpoint (Docker, Kubernetes, ...) and runs the matching
// monitors for whatever it finds.
//
// Detection is rule driven. A Rule is plain data (JSON-serializable)
// made of probes — "is this binary on PATH", "does this socket accept
// connections", "is this service running" — so new software is added by
// appending a Rule to the built-in list, or by dropping a JSON file into
// <state-dir>/discovery.d/ on the endpoint, without touching the engine.
// Software that needs deeper telemetry than "installed / active" also
// registers a Monitor (see monitor.go) under the rule's name.
package discovery

import (
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
)

// Probe types understood by the engine.
const (
	ProbeBinary  = "binary"  // Target is an executable name found on PATH (or the extra search dirs)
	ProbeFile    = "file"    // Target is a path or glob that must exist
	ProbeSocket  = "socket"  // Target is a unix socket path that must accept a connection
	ProbeTCP     = "tcp"     // Target is host:port that must accept a connection
	ProbeService = "service" // Target is a system service (systemd unit / Windows service); State optional
	ProbeProcess = "process" // Target is a process name that must be running
	ProbeCommand = "command" // Target + Args are executed (no shell); exit 0 and optional Match regex
)

// Probe is one piece of evidence. A probe that matches contributes its
// Variant (if any) to the detection, which is how one rule can tell
// distributions apart (k3s vs microk8s vs kubeadm).
type Probe struct {
	Type    string   `json:"type"`
	Target  string   `json:"target"`
	Args    []string `json:"args,omitempty"`
	Match   string   `json:"match,omitempty"`   // command: regex the output must match
	State   string   `json:"state,omitempty"`   // service: required state, e.g. "running"; empty = present
	Variant string   `json:"variant,omitempty"` // label recorded when this probe matches

	re *regexp.Regexp
}

// VersionProbe runs a command and extracts the version with the first
// capture group of Pattern. Probes are tried in order; first hit wins.
type VersionProbe struct {
	Command []string `json:"command"`
	Pattern string   `json:"pattern"`

	re *regexp.Regexp
}

// Rule describes how to recognise one piece of software.
//
// Installed: any matching probe means the software is present.
// Active:    any matching probe means it is running right now (an active
//
//	match also implies installed).
type Rule struct {
	Name        string         `json:"name"`         // stable id, [a-z0-9_-], e.g. "docker"
	DisplayName string         `json:"display_name"` // human label, e.g. "Docker Engine"
	Category    string         `json:"category"`     // e.g. "container_runtime", "orchestrator"
	OS          []string       `json:"os,omitempty"` // GOOS values; empty = all
	Installed   []Probe        `json:"installed"`
	Active      []Probe        `json:"active"`
	Version     []VersionProbe `json:"version,omitempty"`
	// Monitor names the registered Monitor to run while the software is
	// active. Empty means detection only.
	Monitor string `json:"monitor,omitempty"`
}

var ruleNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

var validProbeTypes = []string{
	ProbeBinary, ProbeFile, ProbeSocket, ProbeTCP, ProbeService, ProbeProcess, ProbeCommand,
}

// Validate checks the rule and compiles its regexes. Must be called
// before the rule is evaluated (the engine does this on registration).
func (r *Rule) Validate() error {
	if !ruleNameRE.MatchString(r.Name) {
		return fmt.Errorf("rule name %q must match %s", r.Name, ruleNameRE)
	}
	if r.DisplayName == "" {
		r.DisplayName = r.Name
	}
	if len(r.Installed) == 0 && len(r.Active) == 0 {
		return fmt.Errorf("rule %s: needs at least one installed or active probe", r.Name)
	}
	for _, list := range [][]Probe{r.Installed, r.Active} {
		for i := range list {
			p := &list[i]
			if !slices.Contains(validProbeTypes, p.Type) {
				return fmt.Errorf("rule %s: unknown probe type %q", r.Name, p.Type)
			}
			if p.Target == "" {
				return fmt.Errorf("rule %s: %s probe needs a target", r.Name, p.Type)
			}
			if p.Match != "" {
				re, err := regexp.Compile(p.Match)
				if err != nil {
					return fmt.Errorf("rule %s: bad match regex: %w", r.Name, err)
				}
				p.re = re
			}
		}
	}
	for i := range r.Version {
		v := &r.Version[i]
		if len(v.Command) == 0 {
			return fmt.Errorf("rule %s: version probe needs a command", r.Name)
		}
		re, err := regexp.Compile(v.Pattern)
		if err != nil {
			return fmt.Errorf("rule %s: bad version pattern: %w", r.Name, err)
		}
		if re.NumSubexp() < 1 {
			return errors.New("rule " + r.Name + ": version pattern needs a capture group")
		}
		v.re = re
	}
	return nil
}

// AppliesToOS reports whether the rule should run on this platform.
func (r *Rule) AppliesToOS() bool {
	return len(r.OS) == 0 || slices.Contains(r.OS, runtime.GOOS)
}

// Detection is the outcome of evaluating one rule. Only installed
// software is reported to the server.
type Detection struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Category    string   `json:"category"`
	Installed   bool     `json:"installed"`
	Active      bool     `json:"active"`
	Version     string   `json:"version,omitempty"`
	Variants    []string `json:"variants,omitempty"`
	Evidence    []string `json:"evidence,omitempty"`
	Monitor     string   `json:"monitor,omitempty"`
}

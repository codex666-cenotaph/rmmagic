// Package packs implements monitoring packs: SCOM-style but deliberately
// small "management packs" that describe one part of a device (the agent,
// the OS, CPU, memory, disks, BMC hardware) or an application (Docker,
// Kubernetes, later SQL Server, ...).
//
// A pack carries detection (does it apply to this device?), monitors
// (where values come from), rules (values -> healthy / warning /
// critical), knowledge (what to do when a rule fires) and reserved report
// definitions. Assignments enable a pack for a scope (tenant, customer,
// site, tag, device) with per-rule overrides; the nearest scope wins per
// rule. See docs/PACKS.md for the format and the contract with the store,
// worker, API and agent.
//
// Everything here is pure (no I/O): the worker feeds it assignments and
// device state from the store and acts on the returned findings and
// health tree, which keeps merge, threshold and roll-up semantics
// unit-testable — the same split as the alerts package it replaces.
package packs

// State is the health of a rule, an instance, a pack node or a device.
type State string

const (
	StateHealthy  State = "healthy"
	StateWarning  State = "warning"
	StateCritical State = "critical"
	// StateUnknown: the data needed to judge is missing or stale.
	StateUnknown State = "unknown"
	// StateNone: nothing is monitored (a device without packs). Worst
	// ignores it, so it never hides a real state.
	StateNone State = ""
)

// Rank orders states for roll-up: critical > warning > unknown > healthy,
// the same order store.SummarizeHealth uses for script health checks, so
// the pack tree and the checks combine with Worst.
func (s State) Rank() int {
	switch s {
	case StateCritical:
		return 3
	case StateWarning:
		return 2
	case StateUnknown:
		return 1
	case StateHealthy:
		return 0
	}
	return -1
}

// Worst returns the worst of the given states, StateNone when all are
// StateNone (or none are given).
func Worst(states ...State) State {
	out := StateNone
	for _, s := range states {
		if s.Rank() > out.Rank() {
			out = s
		}
	}
	return out
}

// Severity is the severity of an alert finding (the alerts.severity
// column): a rule in state warning or critical.
type Severity string

const (
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

func validSeverity(s Severity) bool {
	return s == "" || s == SeverityWarning || s == SeverityCritical
}

func severityOr(s Severity) Severity {
	if s == "" {
		return SeverityWarning
	}
	return s
}

// ScopeRank orders assignment scopes from broadest to most specific;
// Merge applies them in this order so the nearest scope wins per rule.
// A tag scope sits above site (a device is opted in explicitly) but
// below a device-specific assignment. Unchanged from policies.
func ScopeRank(scopeType string) int {
	switch scopeType {
	case "tenant":
		return 0
	case "customer":
		return 1
	case "site":
		return 2
	case "tag":
		return 3
	case "device":
		return 4
	default:
		return -1
	}
}

// MaxScopeRank is the highest rank ScopeRank returns.
const MaxScopeRank = 4

package packs

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Conversion of monitoring policies (the former alerts.Rules) to pack
// assignments. It is the reference for the data migration
// (migrations/0049_monitoring_packs.up.sql, which does the same in SQL;
// api/packs_migration_integration_test.go compares the two). Before the
// alerts package was removed, a randomized test proved it equivalent to
// the policy evaluator: same conditions fire with the same severity, the
// same alerts resolve, the same alerts close as "rule removed". Remove
// it together with the policies_legacy table.

// LegacyRule is where a policy rule type went.
type LegacyRule struct {
	PackID string
	RuleID string
}

// LegacyRules maps the eight policy rule types (alerts.rule_type) to
// their pack rule. cloud_vip is a system alert and stays outside packs.
var LegacyRules = map[string]LegacyRule{
	"offline":      {CoreAgent, "offline"},
	"service_down": {CoreOS, "service_down"},
	"cpu_pct":      {CoreCPU, "usage"},
	"mem_pct":      {CoreMemory, "usage"},
	"disk_pct":     {CoreDisk, "usage"},
	"hardware":     {CoreHardware, "health"},
	"docker":       {CoreDocker, "health"},
	"kubernetes":   {CoreKubernetes, "health"},
}

// legacyOrder is the order ConvertLegacyRules emits assignments in.
var legacyOrder = []string{"offline", "service_down", "cpu_pct", "mem_pct", "disk_pct", "hardware", "docker", "kubernetes"}

// Legacy JSON shapes of a policy's rules (alerts.Rules). Docker,
// Kubernetes and hardware params kept the exact same shape.
type legacyThreshold struct {
	Threshold float64  `json:"threshold"`
	Severity  Severity `json:"severity,omitempty"`
}

type legacyDisk struct {
	Threshold float64  `json:"threshold"`
	Mounts    []string `json:"mounts,omitempty"`
	Severity  Severity `json:"severity,omitempty"`
}

type legacyOffline struct {
	AfterS   int      `json:"after_s"`
	Severity Severity `json:"severity,omitempty"`
}

type legacyService struct {
	Services []string `json:"services"`
	Severity Severity `json:"severity,omitempty"`
}

type legacyRules struct {
	CPUPct      *legacyThreshold  `json:"cpu_pct,omitempty"`
	MemPct      *legacyThreshold  `json:"mem_pct,omitempty"`
	DiskPct     *legacyDisk       `json:"disk_pct,omitempty"`
	Offline     *legacyOffline    `json:"offline,omitempty"`
	ServiceDown *legacyService    `json:"service_down,omitempty"`
	Docker      *DockerParams     `json:"docker,omitempty"`
	Kubernetes  *KubernetesParams `json:"kubernetes,omitempty"`
	Hardware    *HardwareParams   `json:"hardware,omitempty"`
}

// LegacyAssignment is one assignment converted from a policy: the
// policy's scope, enabled flag, channel_ids, name and timestamps carry
// over unchanged (the caller copies them); its id is
// LegacyAssignmentID(policy id, PackID).
type LegacyAssignment struct {
	PackID    string
	Overrides map[string]Override
}

// LegacyAssignmentID is the deterministic id of the assignment converted
// from (policy, pack): the UUID made of md5("<policy uuid>:<pack id>"),
// which SQL writes as md5(policy_id::text || ':' || pack_id)::uuid. Open
// alerts keep their attribution through it.
func LegacyAssignmentID(policyID uuid.UUID, packID string) uuid.UUID {
	sum := md5.Sum([]byte(policyID.String() + ":" + packID))
	return uuid.UUID(sum)
}

// levelOf places a single legacy threshold at its severity (warning when
// unset); the other level stays off, so nothing new fires.
func levelOf(sev Severity, v float64) *Thresholds {
	s := Num(v)
	if sev == SeverityCritical {
		return &Thresholds{Critical: &s}
	}
	return &Thresholds{Warning: &s}
}

// legacySeverity is a legacy severity as the migration SQL writes it:
// critical stays critical, anything else (unset) is warning.
func legacySeverity(s Severity) Severity {
	if s == SeverityCritical {
		return SeverityCritical
	}
	return SeverityWarning
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps of plain values are marshalled here
	}
	return b
}

// ConvertLegacyRules converts one policy's rules JSON into the
// equivalent pack assignments, one per pack the policy covered, in a
// fixed order. Like the worker, it decodes leniently (unknown fields are
// ignored); JSON that does not decode is an error (the worker skipped
// such policies, so the migration converts them to nothing).
func ConvertLegacyRules(raw json.RawMessage) ([]LegacyAssignment, error) {
	var r legacyRules
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("policy rules: %w", err)
	}
	on := true
	var out []LegacyAssignment
	add := func(ruleType string, ov Override) {
		ov.Enabled = &on
		lr := LegacyRules[ruleType]
		out = append(out, LegacyAssignment{PackID: lr.PackID, Overrides: map[string]Override{lr.RuleID: ov}})
	}
	for _, rt := range legacyOrder {
		switch rt {
		case "offline":
			if x := r.Offline; x != nil {
				add(rt, Override{Thresholds: levelOf(x.Severity, float64(x.AfterS))})
			}
		case "service_down":
			if x := r.ServiceDown; x != nil {
				add(rt, Override{Params: rawJSON(map[string]any{
					"services": nonNil(x.Services), "severity": legacySeverity(x.Severity),
				})})
			}
		case "cpu_pct":
			if x := r.CPUPct; x != nil {
				add(rt, Override{Thresholds: levelOf(x.Severity, x.Threshold)})
			}
		case "mem_pct":
			if x := r.MemPct; x != nil {
				add(rt, Override{Thresholds: levelOf(x.Severity, x.Threshold)})
			}
		case "disk_pct":
			if x := r.DiskPct; x != nil {
				add(rt, Override{
					Thresholds: levelOf(x.Severity, x.Threshold),
					Params:     rawJSON(map[string]any{"instances": nonNil(x.Mounts)}),
				})
			}
		case "hardware":
			if x := r.Hardware; x != nil {
				add(rt, Override{Params: rawJSON(map[string]any{
					"min_health": x.MinHealth, "kinds": nonNil(x.Kinds), "ignore": nonNil(x.Ignore),
					"iml": x.IML, "stale_after_s": x.StaleAfterS, "severity": x.Severity,
				})})
			}
		case "docker":
			if x := r.Docker; x != nil {
				add(rt, Override{Params: rawJSON(map[string]any{
					"containers": nonNil(x.Containers), "ignore": nonNil(x.Ignore), "severity": legacySeverity(x.Severity),
				})})
			}
		case "kubernetes":
			if x := r.Kubernetes; x != nil {
				add(rt, Override{Params: rawJSON(map[string]any{
					"namespaces": nonNil(x.Namespaces), "ignore_namespaces": nonNil(x.IgnoreNamespaces),
					"restart_threshold": x.RestartThreshold, "severity": legacySeverity(x.Severity),
				})})
			}
		}
	}
	return out, nil
}

// LegacyAlert is where an alert row of a policy rule type goes.
type LegacyAlert struct {
	PackID   string
	RuleID   string
	Instance string
	DedupKey string
}

// instancePrefix: which part of a legacy condition suffix names the tree
// instance. Disk mounts and service names are the whole suffix.
var instancePrefix = map[string]string{
	"disk_pct":     "",
	"service_down": "",
	"docker":       "container:",
	"kubernetes":   "node:",
	"hardware":     "component:",
}

// ConvertLegacyAlert maps an alert row of a policy rule type (rule_type,
// dedup_key "<device>:<rule_type>[:<condition>]") to its pack rule and
// new dedup key "<device>:<pack>/<rule>[:<condition>]". The condition
// suffix is kept verbatim, so the firing alert is re-keyed in place and
// the next evaluation finds it open (no close and re-fire). ok is false
// for rule types outside packs (cloud_vip) and keys not of that form.
func ConvertLegacyAlert(ruleType, dedupKey string) (LegacyAlert, bool) {
	lr, known := LegacyRules[ruleType]
	if !known {
		return LegacyAlert{}, false
	}
	i := strings.IndexByte(dedupKey, ':')
	if i < 0 {
		return LegacyAlert{}, false
	}
	device, rest := dedupKey[:i], dedupKey[i+1:]
	if _, err := uuid.Parse(device); err != nil {
		return LegacyAlert{}, false
	}
	cond := ""
	switch {
	case rest == ruleType:
	case strings.HasPrefix(rest, ruleType+":") && len(rest) > len(ruleType)+1:
		cond = rest[len(ruleType)+1:]
	default:
		return LegacyAlert{}, false
	}
	out := LegacyAlert{PackID: lr.PackID, RuleID: lr.RuleID, DedupKey: device + ":" + RuleKey(lr.PackID, lr.RuleID)}
	if cond != "" {
		out.DedupKey += ":" + cond
	}
	if prefix, ok := instancePrefix[ruleType]; ok && strings.HasPrefix(cond, prefix) {
		out.Instance = cond[len(prefix):]
	}
	return out, true
}

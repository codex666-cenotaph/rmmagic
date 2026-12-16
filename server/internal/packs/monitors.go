package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// BuiltinMonitor is a catalogue entry for source builtin or server: data
// the server already has. Packs refer to it by name and cannot redefine
// its values.
type BuiltinMonitor struct {
	Source        string
	InstanceLabel string // non-empty: reports instances
	Values        []ValueSpec
}

func intp(v int) *int { return &v }

// BuiltinMonitors is the catalogue of non-script monitors.
var BuiltinMonitors = map[string]BuiltinMonitor{
	// Seconds since the agent was last seen; absent for a device that
	// never connected (enrollment is not an outage).
	"agent.heartbeat": {Source: SourceServer, Values: []ValueSpec{
		{Name: "offline_s", Type: ValueNumber, Unit: "s", Format: "duration"},
	}},
	// Stats uploads: CPU averaged over the worker's window, memory and
	// disks from the latest sample.
	"stats.cpu": {Source: SourceBuiltin, Values: []ValueSpec{
		{Name: "usage_pct", Type: ValueNumber, Unit: "%", Decimals: intp(0)},
	}},
	"stats.memory": {Source: SourceBuiltin, Values: []ValueSpec{
		{Name: "usage_pct", Type: ValueNumber, Unit: "%", Decimals: intp(0)},
	}},
	"stats.disk": {Source: SourceBuiltin, InstanceLabel: "Mount", Values: []ValueSpec{
		{Name: "usage_pct", Type: ValueNumber, Unit: "%", Decimals: intp(0)},
		{Name: "used_bytes", Type: ValueNumber, Unit: "B", Decimals: intp(0)},
		{Name: "total_bytes", Type: ValueNumber, Unit: "B", Decimals: intp(0)},
	}},
	// Service states reported with every stats upload.
	"services": {Source: SourceBuiltin, InstanceLabel: "Service", Values: []ValueSpec{
		{Name: "state", Type: ValueString},
	}},
	// Discovery monitor snapshots (docs/DISCOVERY.md).
	"docker": {Source: SourceBuiltin, InstanceLabel: "Container", Values: []ValueSpec{
		{Name: "state", Type: ValueString},
		{Name: "health", Type: ValueString},
		{Name: "restart_count", Type: ValueNumber, Decimals: intp(0)},
	}},
	"kubernetes": {Source: SourceBuiltin, InstanceLabel: "Node", Values: []ValueSpec{
		{Name: "ready", Type: ValueString},
	}},
	// The BMC snapshot from the collector (docs/HARDWARE.md).
	"bmc.hardware": {Source: SourceServer, InstanceLabel: "Component", Values: []ValueSpec{
		{Name: "health", Type: ValueString},
		{Name: "reading", Type: ValueNumber},
	}},
}

// MonitorOutput is the script monitor output contract (docs/PACKS.md):
// named values for the whole pack and/or per instance.
type MonitorOutput struct {
	Values    map[string]Scalar `json:"values,omitempty"`
	Instances []InstanceOutput  `json:"instances,omitempty"`
}

// InstanceOutput is one instance in script output.
type InstanceOutput struct {
	Name   string            `json:"name"`
	Values map[string]Scalar `json:"values"`
}

const (
	maxOutputInstances = 500
	maxOutputValues    = 50
)

// ParseScriptOutput decodes and checks a script monitor's stdout against
// the monitor's declaration. Undeclared values are refused so a typo in a
// script shows up as an error instead of a rule that never fires.
func ParseScriptOutput(m *Monitor, stdout []byte) (MonitorOutput, error) {
	var out MonitorOutput
	if m.Source != SourceScript {
		return out, errors.New("not a script monitor")
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		return out, fmt.Errorf("output is not the monitor JSON: %w", err)
	}
	check := func(where string, vals map[string]Scalar) error {
		if len(vals) > maxOutputValues {
			return fmt.Errorf("%s: more than %d values", where, maxOutputValues)
		}
		for k, v := range vals {
			spec := m.valueSpec(k)
			if spec == nil {
				return fmt.Errorf("%s: undeclared value %q", where, k)
			}
			if spec.Type != v.Type() {
				return fmt.Errorf("%s: value %q must be a %s", where, k, spec.Type)
			}
		}
		return nil
	}
	if err := check("values", out.Values); err != nil {
		return out, err
	}
	if len(out.Instances) > 0 && m.Instances == nil {
		return out, errors.New("monitor declares no instances")
	}
	if len(out.Instances) > maxOutputInstances {
		return out, fmt.Errorf("more than %d instances", maxOutputInstances)
	}
	seen := map[string]bool{}
	for _, in := range out.Instances {
		if in.Name == "" || len(in.Name) > 256 || seen[in.Name] {
			return out, errors.New("instances need unique non-empty names (max 256)")
		}
		seen[in.Name] = true
		if err := check("instance "+in.Name, in.Values); err != nil {
			return out, err
		}
	}
	return out, nil
}

// observation is what a monitor yields for threshold rules on one device.
type observation struct {
	// fresh: current data exists; otherwise rules on it are unknown and
	// not evaluated.
	fresh     bool
	values    map[string]Scalar
	instances []instanceObs
}

type instanceObs struct {
	name   string
	values map[string]Scalar
}

// scriptStaleAfter: a script result is current for three intervals, so
// one late or failed run does not flip rules to unknown.
func scriptStaleAfter(m *Monitor) time.Duration {
	return 3 * time.Duration(m.IntervalS) * time.Second
}

// noDataMessage explains why a monitor has no current data. Script
// monitors say whether the script never reported, failed (the stored
// error) or went stale, so a broken script is visible as such — its
// rules are unknown, never healthy.
func noDataMessage(now time.Time, packID string, m *Monitor, st DeviceState) string {
	if m.Source != SourceScript {
		return "no current data"
	}
	res, ok := st.ScriptResults[MonitorKey(packID, m.ID)]
	switch {
	case !ok:
		return "no current data: the script has not reported yet"
	case now.Sub(res.CollectedAt) > scriptStaleAfter(m):
		return "no current data: the last script result is older than " + (scriptStaleAfter(m)).String()
	case res.Error != "":
		msg := res.Error
		if len(msg) > 300 {
			msg = strings.ToValidUTF8(msg[:300], "") + "…"
		}
		return "script failed: " + msg
	}
	return "no current data"
}

// observe collects a monitor's values for threshold rules.
func observe(now time.Time, packID string, m *Monitor, st DeviceState) observation {
	switch m.Source {
	case SourceScript:
		res, ok := st.ScriptResults[MonitorKey(packID, m.ID)]
		if !ok || res.Error != "" || now.Sub(res.CollectedAt) > scriptStaleAfter(m) {
			return observation{}
		}
		obs := observation{fresh: true, values: res.Output.Values}
		for _, in := range res.Output.Instances {
			obs.instances = append(obs.instances, instanceObs{name: in.Name, values: in.Values})
		}
		return obs
	}

	switch m.Builtin {
	case "agent.heartbeat":
		obs := observation{fresh: true, values: map[string]Scalar{}}
		if st.LastSeenAt != nil {
			obs.values["offline_s"] = Num(now.Sub(*st.LastSeenAt).Seconds())
		}
		return obs
	case "stats.cpu":
		if !st.HasRecentStats {
			return observation{}
		}
		return observation{fresh: true, values: map[string]Scalar{"usage_pct": Num(st.AvgCPUPct)}}
	case "stats.memory":
		if !st.HasRecentStats {
			return observation{}
		}
		return observation{fresh: true, values: map[string]Scalar{"usage_pct": Num(st.MemUsedPct)}}
	case "stats.disk":
		if !st.HasRecentStats {
			return observation{}
		}
		obs := observation{fresh: true}
		for _, d := range st.Disks {
			if d.Total <= 0 {
				continue // no capacity reported: nothing to judge
			}
			obs.instances = append(obs.instances, instanceObs{name: d.Mount, values: map[string]Scalar{
				"usage_pct":   Num(float64(d.Used) / float64(d.Total) * 100),
				"used_bytes":  Num(float64(d.Used)),
				"total_bytes": Num(float64(d.Total)),
			}})
		}
		return obs
	case "services":
		if !st.ServicesFresh {
			return observation{}
		}
		obs := observation{fresh: true}
		for name, state := range st.Services {
			obs.instances = append(obs.instances, instanceObs{name: name, values: map[string]Scalar{"state": Str(state)}})
		}
		return obs
	case "docker":
		d := st.Software.Docker
		if d == nil || d.Error != "" {
			return observation{} // daemon down: container state unknown
		}
		obs := observation{fresh: true}
		for _, c := range d.Data.Containers {
			obs.instances = append(obs.instances, instanceObs{name: c.Name, values: map[string]Scalar{
				"state": Str(c.State), "health": Str(c.Health), "restart_count": Num(float64(c.RestartCount)),
			}})
		}
		return obs
	case "kubernetes":
		k := st.Software.Kubernetes
		if k == nil || !k.Data.ClusterAccess {
			return observation{}
		}
		obs := observation{fresh: true}
		for _, n := range k.Data.Nodes {
			ready := "false"
			if n.Ready {
				ready = "true"
			}
			obs.instances = append(obs.instances, instanceObs{name: n.Name, values: map[string]Scalar{"ready": Str(ready)}})
		}
		return obs
	case "bmc.hardware":
		hw := st.Hardware
		if hw == nil || hw.Error != "" || now.Sub(hw.CollectedAt) > defaultHardwareStale {
			return observation{}
		}
		obs := observation{fresh: true}
		for _, c := range hw.Data.Components {
			if strings.EqualFold(c.State, "Absent") {
				continue
			}
			vals := map[string]Scalar{"health": Str(c.Health)}
			if c.Reading != nil {
				vals["reading"] = Num(*c.Reading)
			}
			obs.instances = append(obs.instances, instanceObs{name: c.Kind + ":" + c.Name, values: vals})
		}
		return obs
	}
	return observation{}
}

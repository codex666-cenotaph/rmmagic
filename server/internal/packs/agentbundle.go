package packs

import (
	"slices"

	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// AgentSideProbe reports whether a probe type is run by the agent (file,
// registry, process, script) rather than judged by the server.
func AgentSideProbe(probeType string) bool { return packbundle.AgentSide(probeType) }

// AgentPacks returns what the agent of a device with the given OS has to
// run for its effective packs, without automatic tags (AgentBundle).
func AgentPacks(eff Effective, os string) []packbundle.Pack {
	return AgentBundle(BundleInput{Effective: eff, State: DeviceState{OS: os}})
}

// BundleInput is what AgentBundle needs for one device.
type BundleInput struct {
	// Effective: the packs assigned to the device, from the registry of
	// usable packs (packs with scripts or tags only at their approved
	// digest).
	Effective Effective
	// Usable is the tenant's usable registry; with Tags it supplies the
	// packs whose tag conditions need agent-side probes on every device.
	Usable *Registry
	// Tags: automatic tagging is on for the tenant.
	Tags bool
	// State is the device as the server knows it: its OS picks the
	// script variants, and the server-side inventory probes (os_name,
	// chassis, device_role) are resolved from it (agents do not know
	// these probe types).
	State DeviceState
}

// AgentBundle returns what the agent of a device has to run (docs/PACKS.md,
// "Agent phase" and "Automatic tags"):
//
//   - per assigned pack that has an agent-side probe or a script monitor in
//     use: every detection probe (so the agent can combine them as the
//     server does; the script of a script probe only in the variant for the
//     OS) and the script monitors that an enabled rule reads and that have a
//     variant for the OS;
//   - with Tags, per usable pack whose tags need agent-side probes, those
//     probes as tag_probes (indexes TagProbeIndex), also where the pack is
//     not assigned: then the entry carries no monitors at all, only the
//     detection probes when a tag without its own condition needs them
//     (else a placeholder "always" probe, which agents require).
//
// Rules, thresholds and knowledge are never included, and nothing for
// other OSes.
func AgentBundle(in BundleInput) []packbundle.Pack {
	os := in.State.OS
	var out []packbundle.Pack
	assigned := map[string]bool{}
	for _, ep := range in.Effective.Packs {
		p := ep.Pack
		assigned[p.ID] = true
		used := map[string]bool{}
		for _, er := range ep.Rules {
			used[er.Rule.Monitor] = true
		}
		bp := bundlePack(p, in.State)
		agentProbes := slices.ContainsFunc(p.Detection.Probes, func(pr Probe) bool { return AgentSideProbe(pr.Type) })
		for _, m := range p.Monitors {
			if m.Source != SourceScript || !used[m.ID] {
				continue
			}
			s := scriptFor(m.Scripts, os)
			if s == nil {
				continue
			}
			bp.Monitors = append(bp.Monitors, packbundle.Monitor{MonitorID: m.ID, Name: m.Name,
				IntervalS: m.IntervalS, TimeoutS: m.TimeoutS,
				Script: packbundle.Script{Language: s.Language, Body: s.Body}})
		}
		if in.Tags {
			bp.TagProbes = tagProbes(p, os)
		}
		if agentProbes || len(bp.Monitors) > 0 || len(bp.TagProbes) > 0 {
			out = append(out, bp)
		}
	}
	if !in.Tags || in.Usable == nil {
		return out
	}
	for _, p := range in.Usable.List() {
		if assigned[p.ID] || len(p.Tags) == 0 {
			continue
		}
		tp := tagProbes(p, os)
		needDetection := tagsUseDetection(p) && slices.ContainsFunc(p.Detection.Probes, func(pr Probe) bool { return AgentSideProbe(pr.Type) })
		if len(tp) == 0 && !needDetection {
			continue
		}
		bp := bundlePack(p, in.State)
		if !needDetection {
			bp.Probes = []packbundle.Probe{{Index: 0, Type: ProbeAlways}}
		}
		bp.TagProbes = tp
		out = append(out, bp)
	}
	return out
}

// bundlePack is a pack's bundle entry with its detection probes.
func bundlePack(p *Pack, st DeviceState) packbundle.Pack {
	bp := packbundle.Pack{PackID: p.ID, Name: p.Name, Version: p.Version, Digest: p.Digest(),
		Match: p.Detection.Match, Probes: []packbundle.Probe{}, Monitors: []packbundle.Monitor{}}
	for i, pr := range p.Detection.Probes {
		bp.Probes = append(bp.Probes, bundleProbe(i, pr, st))
	}
	return bp
}

// bundleProbe converts one probe. The server-side inventory probes are
// resolved here, because agents (also older ones, which refuse unknown
// probe types) cannot judge them: positive becomes "always", negative an
// "os" probe with no OS, unknown "bmc" (which agents treat as unknown).
func bundleProbe(i int, pr Probe, st DeviceState) packbundle.Probe {
	switch pr.Type {
	case ProbeOSName, ProbeChassis, ProbeDeviceRole:
		d, _ := probe("", i, pr, st)
		switch d {
		case detectPositive:
			return packbundle.Probe{Index: i, Type: ProbeAlways}
		case detectNegative:
			return packbundle.Probe{Index: i, Type: ProbeOS, OS: []string{}}
		}
		return packbundle.Probe{Index: i, Type: ProbeBMC}
	}
	bpr := packbundle.Probe{Index: i, Type: pr.Type, OS: slices.Clone(pr.OS), Name: pr.Name, Path: pr.Path,
		Key: pr.Key, Value: pr.Value, Match: pr.Match}
	if pr.Type == ProbeScript {
		if s := scriptFor(pr.Scripts, st.OS); s != nil {
			bpr.Script = &packbundle.Script{Language: s.Language, Body: s.Body}
		}
	}
	return bpr
}

// tagProbes lists the agent-side probes of the pack's tag conditions.
func tagProbes(p *Pack, os string) []packbundle.Probe {
	var out []packbundle.Probe
	for i, t := range p.Tags {
		if t.Condition == nil {
			continue
		}
		for j, pr := range t.Condition.Probes {
			if !AgentSideProbe(pr.Type) {
				continue
			}
			bpr := bundleProbe(TagProbeIndex(i, j), pr, DeviceState{OS: os})
			out = append(out, bpr)
		}
	}
	return out
}

// tagsUseDetection: a tag without its own condition follows detection.
func tagsUseDetection(p *Pack) bool {
	return slices.ContainsFunc(p.Tags, func(t TagGrant) bool { return t.Condition == nil })
}

// NeedsAgentForTags reports whether the pack's tags need agent-side
// probe results (from any device).
func NeedsAgentForTags(p *Pack) bool {
	for _, t := range p.Tags {
		if t.Condition == nil {
			if slices.ContainsFunc(p.Detection.Probes, func(pr Probe) bool { return AgentSideProbe(pr.Type) }) {
				return true
			}
			continue
		}
		for _, pr := range t.Condition.Probes {
			if AgentSideProbe(pr.Type) {
				return true
			}
		}
	}
	return false
}

// NeedsAgent reports whether a pack has anything the agent must run
// (agent-side probes or script monitors), whatever the device OS.
func NeedsAgent(p *Pack) bool {
	for _, pr := range p.Detection.Probes {
		if AgentSideProbe(pr.Type) {
			return true
		}
	}
	for _, m := range p.Monitors {
		if m.Source == SourceScript {
			return true
		}
	}
	return false
}

func scriptFor(scripts []Script, os string) *Script {
	for i := range scripts {
		if scripts[i].OS == os {
			return &scripts[i]
		}
	}
	return nil
}

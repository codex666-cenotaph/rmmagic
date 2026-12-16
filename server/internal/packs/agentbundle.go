package packs

import (
	"slices"

	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// AgentSideProbe reports whether a probe type is run by the agent (file,
// registry, process, script) rather than judged by the server.
func AgentSideProbe(probeType string) bool { return packbundle.AgentSide(probeType) }

// AgentPacks returns what the agent of a device with the given OS has to
// run for its effective packs (docs/PACKS.md, "Agent phase"): per pack
// that has an agent-side probe or a script monitor in use, every
// detection probe (so the agent can combine them as the server does; the
// script of a script probe only in the variant for os) and the script
// monitors that an enabled rule reads and that have a variant for os.
//
// eff must come from the registry of usable packs: packs with scripts are
// in it only when a person approved their current digest. Rules,
// thresholds and knowledge are not included, and nothing for other OSes.
func AgentPacks(eff Effective, os string) []packbundle.Pack {
	var out []packbundle.Pack
	for _, ep := range eff.Packs {
		p := ep.Pack
		used := map[string]bool{}
		for _, er := range ep.Rules {
			used[er.Rule.Monitor] = true
		}
		bp := packbundle.Pack{PackID: p.ID, Name: p.Name, Version: p.Version, Digest: p.Digest(),
			Match: p.Detection.Match, Probes: []packbundle.Probe{}, Monitors: []packbundle.Monitor{}}
		agentProbes := false
		for i, pr := range p.Detection.Probes {
			bpr := packbundle.Probe{Index: i, Type: pr.Type, OS: slices.Clone(pr.OS), Name: pr.Name, Path: pr.Path,
				Key: pr.Key, Value: pr.Value, Match: pr.Match}
			if pr.Type == ProbeScript {
				if s := scriptFor(pr.Scripts, os); s != nil {
					bpr.Script = &packbundle.Script{Language: s.Language, Body: s.Body}
				}
			}
			agentProbes = agentProbes || AgentSideProbe(pr.Type)
			bp.Probes = append(bp.Probes, bpr)
		}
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
		if agentProbes || len(bp.Monitors) > 0 {
			out = append(out, bp)
		}
	}
	return out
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

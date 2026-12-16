package packrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// Local authoring support for `rmmagent packs test`: read a pack manifest
// from a file, run its detection and script monitors once on this host,
// and show the raw results with a light check of the output contract.
// The server remains the authority (packs.Parse, packs.ParseScriptOutput);
// nothing here is used by the running agent, which only runs signed
// bundles.

// ValueDecl is a declared monitor value.
type ValueDecl struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// LocalMonitor describes a script monitor's output contract.
type LocalMonitor struct {
	Instances bool
	Values    []ValueDecl
}

type manifestScript struct {
	OS       string `json:"os"`
	Language string `json:"language"`
	Body     string `json:"body"`
}

type manifestProbe struct {
	Type    string           `json:"type"`
	OS      []string         `json:"os"`
	Name    string           `json:"name"`
	Path    string           `json:"path"`
	Key     string           `json:"key"`
	Value   string           `json:"value"`
	Match   string           `json:"match"`
	Scripts []manifestScript `json:"scripts"`
}

type localManifest struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Detection struct {
		Match  string          `json:"match"`
		Probes []manifestProbe `json:"probes"`
	} `json:"detection"`
	Tags []struct {
		Tag       string `json:"tag"`
		Condition *struct {
			Probes []manifestProbe `json:"probes"`
		} `json:"condition"`
	} `json:"tags"`
	Monitors []struct {
		ID        string           `json:"id"`
		Name      string           `json:"name"`
		Source    string           `json:"source"`
		Scripts   []manifestScript `json:"scripts"`
		IntervalS int              `json:"interval_s"`
		TimeoutS  int              `json:"timeout_s"`
		Instances *struct {
			Label string `json:"label"`
		} `json:"instances"`
		Values []ValueDecl `json:"values"`
	} `json:"monitors"`
}

// PackFromManifest turns a manifest into the bundle form for goos, as
// the server would deliver it (every script monitor, not only the ones
// enabled rules read), plus each monitor's declared output. The digest
// is the SHA-256 of the file, not the server's canonical digest.
func PackFromManifest(raw []byte, goos string) (packbundle.Pack, map[string]LocalMonitor, error) {
	var m localManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return packbundle.Pack{}, nil, fmt.Errorf("manifest: %w", err)
	}
	sum := sha256.Sum256(raw)
	pk := packbundle.Pack{PackID: m.ID, Name: m.Name, Version: m.Version, Digest: hex.EncodeToString(sum[:]),
		Match: m.Detection.Match, Probes: []packbundle.Probe{}, Monitors: []packbundle.Monitor{}}
	pick := func(ss []manifestScript) *packbundle.Script {
		for _, s := range ss {
			if s.OS == goos {
				return &packbundle.Script{Language: s.Language, Body: s.Body}
			}
		}
		return nil
	}
	conv := func(i int, pr manifestProbe) packbundle.Probe {
		bp := packbundle.Probe{Index: i, Type: pr.Type, OS: pr.OS, Name: pr.Name, Path: pr.Path, Key: pr.Key,
			Value: pr.Value, Match: pr.Match}
		switch pr.Type {
		case packbundle.ProbeScript:
			bp.Script = pick(pr.Scripts)
		case "os_name", "chassis", "device_role":
			// Judged by the server from inventory; unknown here.
			bp = packbundle.Probe{Index: i, Type: packbundle.ProbeBMC}
		}
		return bp
	}
	for i, pr := range m.Detection.Probes {
		pk.Probes = append(pk.Probes, conv(i, pr))
	}
	// Agent-side probes of tag conditions, numbered as the server does
	// (100 + tag*20 + probe).
	for i, t := range m.Tags {
		if t.Condition == nil {
			continue
		}
		for j, pr := range t.Condition.Probes {
			if packbundle.AgentSide(pr.Type) {
				pk.TagProbes = append(pk.TagProbes, conv(packbundle.TagProbeMin+i*20+j, pr))
			}
		}
	}
	decl := map[string]LocalMonitor{}
	for _, mon := range m.Monitors {
		if mon.Source != "script" {
			continue
		}
		s := pick(mon.Scripts)
		if s == nil {
			continue
		}
		pk.Monitors = append(pk.Monitors, packbundle.Monitor{MonitorID: mon.ID, Name: mon.Name,
			IntervalS: mon.IntervalS, TimeoutS: mon.TimeoutS, Script: *s})
		decl[mon.ID] = LocalMonitor{Instances: mon.Instances != nil, Values: mon.Values}
	}
	p := packbundle.Payload{Packs: []packbundle.Pack{pk}}
	if err := p.Validate(); err != nil {
		return pk, decl, err
	}
	return pk, decl, nil
}

// UseLocalPack makes the runner hold one pack WITHOUT a signature, for
// the local authoring command only. The running agent never calls it.
func (r *Runner) UseLocalPack(pk packbundle.Pack) {
	r.init()
	r.mu.Lock()
	for id, ps := range r.packs {
		if ps.cancel != nil {
			ps.cancel()
		}
		delete(r.packs, id)
	}
	r.packs[pk.PackID] = &packState{pack: pk}
	r.mu.Unlock()
}

// RunMonitorOnce runs one monitor of a held pack now, synchronously.
func (r *Runner) RunMonitorOnce(ctx context.Context, packID, monitorID string) (MonitorReport, error) {
	r.init()
	r.mu.Lock()
	ps, ok := r.packs[packID]
	r.mu.Unlock()
	if !ok {
		return MonitorReport{}, fmt.Errorf("pack %s is not held", packID)
	}
	for _, m := range ps.pack.Monitors {
		if m.MonitorID != monitorID {
			continue
		}
		started := r.Now()
		res := r.Exec(ctx, agentexec.Options{
			Spec:    agentexec.ScriptSpec{Language: m.Script.Language, Body: m.Script.Body},
			Timeout: time.Duration(m.TimeoutS) * r.unit, OutputCap: MaxStdout, Separate: true})
		return report(ps.pack, m, started, res), nil
	}
	return MonitorReport{}, fmt.Errorf("pack %s has no script monitor %s for this OS", packID, monitorID)
}

// CheckOutput is a light local check of the script output contract
// (docs/PACKS.md): one JSON object with optional "values" and
// "instances", declared names with the declared types. The server's
// packs.ParseScriptOutput is authoritative.
func CheckOutput(rep MonitorReport, decl LocalMonitor) error {
	switch {
	case rep.TimedOut:
		return errors.New("timed out")
	case rep.Error != "":
		return errors.New(rep.Error)
	case rep.ExitCode == nil || *rep.ExitCode != 0:
		return fmt.Errorf("exit code %v (must be 0)", derefInt(rep.ExitCode))
	case rep.Truncated:
		return fmt.Errorf("stdout is larger than %d bytes", MaxStdout)
	}
	var out struct {
		Values    map[string]any `json:"values"`
		Instances []struct {
			Name   string         `json:"name"`
			Values map[string]any `json:"values"`
		} `json:"instances"`
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace([]byte(rep.Stdout))))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return fmt.Errorf("stdout is not the monitor JSON: %w", err)
	}
	if dec.More() {
		return errors.New("stdout has more than one JSON value")
	}
	types := map[string]string{}
	for _, v := range decl.Values {
		types[v.Name] = v.Type
	}
	check := func(where string, vals map[string]any) error {
		for k, v := range vals {
			want, ok := types[k]
			if !ok {
				return fmt.Errorf("%s: undeclared value %q", where, k)
			}
			_, isNum := v.(float64)
			_, isStr := v.(string)
			if (want == "number" && !isNum) || (want == "string" && !isStr) {
				return fmt.Errorf("%s: value %q must be a %s", where, k, want)
			}
		}
		return nil
	}
	if err := check("values", out.Values); err != nil {
		return err
	}
	if len(out.Instances) > 0 && !decl.Instances {
		return errors.New("the monitor declares no instances")
	}
	seen := map[string]bool{}
	for _, in := range out.Instances {
		if in.Name == "" || len(in.Name) > 256 || seen[in.Name] {
			return errors.New("instances need unique non-empty names (max 256)")
		}
		seen[in.Name] = true
		if err := check("instance "+in.Name, in.Values); err != nil {
			return err
		}
	}
	return nil
}

func derefInt(p *int) any {
	if p == nil {
		return "none"
	}
	return *p
}

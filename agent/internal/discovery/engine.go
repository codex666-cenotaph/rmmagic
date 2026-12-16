package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

const (
	// RuleDirName under the agent state dir holds endpoint-local rules
	// (*.json, one Rule or an array of Rules per file). A local rule
	// with the same name as a built-in one replaces it.
	RuleDirName   = "discovery.d"
	stateFileName = "discovery-state.json"

	monitorTimeout = 45 * time.Second
)

// Report is one full discovery pass, as uploaded to the server.
type Report struct {
	RanAt time.Time `json:"ran_at"`
	// Rules lists every rule evaluated, so the server can tell "not
	// installed" apart from "this agent doesn't know that rule".
	Rules []string `json:"rules"`
	// Detections holds installed software only.
	Detections []Detection `json:"detections"`
}

// Engine evaluates rules and runs monitors for what it found.
type Engine struct {
	Log      *slog.Logger
	Env      Env
	StateDir string

	rules []Rule

	mu   sync.Mutex
	last []Detection
	// ran: a pass completed (or its result was restored from disk), so
	// last says what is installed; before that, nothing is known.
	ran bool
	// monitored holds rule names whose monitor runs. A rule joins when it
	// is seen active and stays while installed, so a daemon that goes
	// down after being discovered keeps being reported (as an error)
	// instead of silently dropping out of monitoring. Persisted so a
	// restart while the daemon is down doesn't forget it.
	monitored map[string]bool
}

// NewEngine builds an engine from the built-in rules plus any local
// rules in <stateDir>/discovery.d. Invalid local rules are logged and
// skipped; they never stop the agent.
func NewEngine(log *slog.Logger, stateDir string) *Engine {
	e := &Engine{Log: log, Env: DefaultEnv(), StateDir: stateDir, monitored: map[string]bool{}}
	rules := BuiltinRules()
	if stateDir != "" {
		local, err := LoadRuleDir(filepath.Join(stateDir, RuleDirName))
		if err != nil {
			log.Warn("discovery: local rules skipped", "error", err)
		}
		rules = MergeRules(rules, local)
	}
	if err := e.SetRules(rules); err != nil {
		log.Warn("discovery: some rules are invalid and were skipped", "error", err)
	}
	e.loadState()
	return e
}

// SetRules validates rules, keeps the ones that apply to this OS and
// returns a joined error for any it had to drop.
func (e *Engine) SetRules(rules []Rule) error {
	var errs []error
	var keep []Rule
	for _, r := range rules {
		if !r.AppliesToOS() {
			continue
		}
		if err := r.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		keep = append(keep, r)
	}
	e.rules = keep
	return errors.Join(errs...)
}

// Rules returns the active rule set (for tests and diagnostics).
func (e *Engine) Rules() []Rule { return e.rules }

// MergeRules overlays local rules on the built-ins by (name, OS
// applicability): a local rule replaces every built-in rule of the same
// name, and new names are appended.
func MergeRules(builtin, local []Rule) []Rule {
	override := map[string]bool{}
	for _, r := range local {
		override[r.Name] = true
	}
	var out []Rule
	for _, r := range builtin {
		if !override[r.Name] {
			out = append(out, r)
		}
	}
	return append(out, local...)
}

// LoadRuleDir reads *.json rule files. A missing directory is not an
// error. On unix, files writable by group or others are refused: rules
// can run commands as the agent (root), so they must be root-controlled.
func LoadRuleDir(dir string) ([]Rule, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rules []Rule
	var errs []error
	for _, ent := range entries {
		if ent.IsDir() || filepath.Ext(ent.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		fi, err := os.Stat(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
			errs = append(errs, fmt.Errorf("%s: writable by group/others; ignored", path))
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var many []Rule
		if err := json.Unmarshal(raw, &many); err != nil {
			var one Rule
			if err2 := json.Unmarshal(raw, &one); err2 != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err2))
				continue
			}
			many = []Rule{one}
		}
		rules = append(rules, many...)
	}
	return rules, errors.Join(errs...)
}

// Discover evaluates every rule once and updates the monitored set.
func (e *Engine) Discover(ctx context.Context) Report {
	pr := newProbeRun(e.Env)
	rep := Report{RanAt: time.Now().UTC(), Rules: []string{}, Detections: []Detection{}}
	seen := map[string]bool{}
	for i := range e.rules {
		r := &e.rules[i]
		if !seen[r.Name] {
			rep.Rules = append(rep.Rules, r.Name)
			seen[r.Name] = true
		}
		d := evaluate(ctx, pr, r)
		if d.Installed {
			rep.Detections = append(rep.Detections, d)
		}
	}
	sort.Strings(rep.Rules)

	e.mu.Lock()
	installed := map[string]bool{}
	for _, d := range rep.Detections {
		installed[d.Name] = true
		if d.Active && d.Monitor != "" {
			e.monitored[d.Name] = true
		}
	}
	for name := range e.monitored {
		if !installed[name] {
			delete(e.monitored, name)
		}
	}
	e.last = rep.Detections
	e.ran = true
	e.mu.Unlock()
	e.saveState()
	return rep
}

// Installed returns the names of the software the last pass found
// installed; ran is false before any pass (nothing is known yet).
func (e *Engine) Installed() (names map[string]bool, ran bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	names = map[string]bool{}
	for _, d := range e.last {
		names[d.Name] = true
	}
	return names, e.ran
}

// Last returns the detections of the most recent pass.
func (e *Engine) Last() []Detection {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Detection(nil), e.last...)
}

// CollectMonitors runs, concurrently, the monitor of every detection in
// the monitored set. Returns nil when nothing is monitored.
func (e *Engine) CollectMonitors(ctx context.Context) map[string]MonitorSnapshot {
	e.mu.Lock()
	var todo []Detection
	for _, d := range e.last {
		if e.monitored[d.Name] && d.Monitor != "" {
			todo = append(todo, d)
		}
	}
	e.mu.Unlock()
	if len(todo) == 0 {
		return nil
	}

	out := make(map[string]MonitorSnapshot, len(todo))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, d := range todo {
		m := lookupMonitor(d.Monitor)
		if m == nil {
			continue
		}
		wg.Add(1)
		go func(d Detection, m Monitor) {
			defer wg.Done()
			mctx, cancel := context.WithTimeout(ctx, monitorTimeout)
			defer cancel()
			snap := MonitorSnapshot{Status: "ok"}
			data, err := m.Collect(mctx, d)
			if err != nil {
				snap = MonitorSnapshot{Status: "error", Error: err.Error()}
			}
			snap.Data = data
			mu.Lock()
			out[d.Name] = snap
			mu.Unlock()
		}(d, m)
	}
	wg.Wait()
	return out
}

type persistedState struct {
	Monitored  []string    `json:"monitored"`
	Detections []Detection `json:"detections"`
}

func (e *Engine) statePath() string {
	if e.StateDir == "" {
		return ""
	}
	return filepath.Join(e.StateDir, stateFileName)
}

// loadState restores the monitored set and last detections so monitors
// resume immediately after a restart, before the first pass finishes.
func (e *Engine) loadState() {
	p := e.statePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range st.Monitored {
		e.monitored[n] = true
	}
	e.last = st.Detections
	e.ran = true
}

func (e *Engine) saveState() {
	p := e.statePath()
	if p == "" {
		return
	}
	e.mu.Lock()
	st := persistedState{Detections: e.last}
	for n := range e.monitored {
		st.Monitored = append(st.Monitored, n)
	}
	e.mu.Unlock()
	sort.Strings(st.Monitored)
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		e.Log.Warn("discovery: cannot persist state", "error", err)
		return
	}
	_ = os.Rename(tmp, p)
}

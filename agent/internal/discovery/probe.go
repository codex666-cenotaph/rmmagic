package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/platform"
)

// extraBinDirs are searched after PATH. The agent runs as a system
// service whose PATH is minimal, while software such as snap-installed
// microk8s or rke2 lives outside it.
var extraBinDirs = []string{
	"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin",
	"/snap/bin", "/var/lib/rancher/rke2/bin", "/opt/bin",
}

const (
	probeDialTimeout    = 2 * time.Second
	probeCommandTimeout = 10 * time.Second
	maxCommandOutput    = 64 << 10
)

// Env is the system the probes look at. Every field has a real default
// (see DefaultEnv); tests swap in fakes.
type Env struct {
	LookPath func(name string) (string, error)
	Glob     func(pattern string) ([]string, error)
	Dial     func(ctx context.Context, network, addr string) error
	// Services returns name -> state (systemd sub-state / SCM state).
	Services func(ctx context.Context) (map[string]string, error)
	// Processes returns the set of running process names.
	Processes func(ctx context.Context) (map[string]bool, error)
	// Run executes argv without a shell and returns combined output.
	Run func(ctx context.Context, argv []string) (string, error)
	// Registry reads a registry key (value "" = only check the key
	// exists) and returns the value's data as text. A missing key or
	// value is an error wrapping ErrRegistryNotFound.
	Registry func(key, value string) (string, error)
}

// ErrRegistryNotFound: the registry key or value does not exist (always
// the case off Windows).
var ErrRegistryNotFound = errors.New("registry key or value not found")

// DefaultEnv probes the real machine.
func DefaultEnv() Env {
	return Env{
		LookPath:  LookPath,
		Glob:      filepath.Glob,
		Dial:      dial,
		Services:  services,
		Processes: processes,
		Run:       run,
		Registry:  registryLookup,
	}
}

// LookPath resolves an executable via PATH and then extraBinDirs.
func LookPath(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if runtime.GOOS == "windows" || strings.ContainsRune(name, os.PathSeparator) {
		return "", exec.ErrNotFound
	}
	for _, dir := range extraBinDirs {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

func dial(ctx context.Context, network, addr string) error {
	d := net.Dialer{Timeout: probeDialTimeout}
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return err
	}
	return c.Close()
}

func services(ctx context.Context) (map[string]string, error) {
	svcs, err := platform.CollectServices(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(svcs))
	for _, s := range svcs {
		out[s.Name] = s.State
	}
	return out, nil
}

func processes(ctx context.Context) (map[string]bool, error) {
	procs, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(procs))
	for _, p := range procs {
		if name, err := p.NameWithContext(ctx); err == nil && name != "" {
			out[name] = true
		}
	}
	return out, nil
}

func run(ctx context.Context, argv []string) (string, error) {
	bin, err := LookPath(argv[0])
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, probeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if len(out) > maxCommandOutput {
		out = out[:maxCommandOutput]
	}
	return string(out), err
}

// probeRun caches the expensive whole-system snapshots (service and
// process lists) for the duration of one discovery pass.
type probeRun struct {
	env Env

	svcOnce sync.Once
	svcs    map[string]string
	svcErr  error
	procOnc sync.Once
	procs   map[string]bool
	procErr error
}

func newProbeRun(env Env) *probeRun { return &probeRun{env: env} }

// Outcome is a three-valued probe result.
type Outcome int

const (
	Negative Outcome = iota
	Positive
	// Unknown: the probe could not be judged (the service or process
	// list could not be read, a registry read failed for another reason
	// than "not found", a bad pattern).
	Unknown
)

func (o Outcome) String() string {
	switch o {
	case Positive:
		return "positive"
	case Unknown:
		return "unknown"
	}
	return "negative"
}

// ProbeResult is the outcome of one probe with a short human-readable
// detail: the evidence when positive, the reason otherwise.
type ProbeResult struct {
	Outcome Outcome
	Detail  string
}

// check evaluates one probe and returns a short evidence string when it
// matches.
func (pr *probeRun) check(ctx context.Context, p Probe) (string, bool) {
	r := pr.check3(ctx, p)
	return r.Detail, r.Outcome == Positive
}

// check3 evaluates one probe, three-valued.
func (pr *probeRun) check3(ctx context.Context, p Probe) ProbeResult {
	pos := func(ev string) ProbeResult { return ProbeResult{Positive, ev} }
	neg := func(why string) ProbeResult { return ProbeResult{Negative, why} }
	unk := func(why string) ProbeResult { return ProbeResult{Unknown, why} }
	switch p.Type {
	case ProbeBinary:
		if path, err := pr.env.LookPath(p.Target); err == nil {
			return pos("binary " + path)
		}
		return neg("binary " + p.Target + " not found")
	case ProbeFile:
		m, err := pr.env.Glob(p.Target)
		switch {
		case err != nil:
			return unk("bad path pattern " + p.Target + ": " + err.Error())
		case len(m) > 0:
			return pos("file " + m[0])
		}
		return neg("no file matches " + p.Target)
	case ProbeSocket:
		if err := pr.env.Dial(ctx, "unix", p.Target); err == nil {
			return pos("socket " + p.Target)
		}
		return neg("socket " + p.Target + " does not accept connections")
	case ProbeTCP:
		if err := pr.env.Dial(ctx, "tcp", p.Target); err == nil {
			return pos("tcp " + p.Target)
		}
		return neg("tcp " + p.Target + " does not accept connections")
	case ProbeService:
		pr.svcOnce.Do(func() { pr.svcs, pr.svcErr = pr.env.Services(ctx) })
		if pr.svcErr != nil && len(pr.svcs) == 0 {
			return unk("service list unavailable: " + pr.svcErr.Error())
		}
		state, ok := pr.svcs[p.Target]
		switch {
		case ok && (p.State == "" || p.State == state):
			return pos("service " + p.Target + " " + state)
		case ok:
			return neg("service " + p.Target + " is " + state + ", not " + p.State)
		}
		return neg("service " + p.Target + " not found")
	case ProbeProcess:
		pr.procOnc.Do(func() { pr.procs, pr.procErr = pr.env.Processes(ctx) })
		if pr.procErr != nil && len(pr.procs) == 0 {
			return unk("process list unavailable: " + pr.procErr.Error())
		}
		if pr.procs[p.Target] {
			return pos("process " + p.Target)
		}
		return neg("no process named " + p.Target)
	case ProbeCommand:
		out, err := pr.env.Run(ctx, append([]string{p.Target}, p.Args...))
		if err == nil && (p.re == nil || p.re.MatchString(out)) {
			return pos("command " + p.Target)
		}
		return neg("command " + p.Target + " did not succeed")
	case ProbeRegistry:
		if pr.env.Registry == nil {
			return neg("registry probes match on Windows only")
		}
		data, err := pr.env.Registry(p.Target, p.Value)
		what := p.Target
		if p.Value != "" {
			what += " value " + p.Value
		}
		switch {
		case errors.Is(err, ErrRegistryNotFound):
			return neg("registry " + what + " not found")
		case err != nil:
			return unk("registry " + what + ": " + err.Error())
		case p.re != nil && !p.re.MatchString(data):
			return neg(fmt.Sprintf("registry %s is %q, does not match %s", what, truncate(data, 100), p.Match))
		}
		return pos("registry " + what)
	}
	return unk("unknown probe type " + p.Type)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Checker evaluates single probes, three-valued, sharing the expensive
// whole-system snapshots (service and process lists) between them. Use
// one per pass: the snapshots are taken once.
type Checker struct{ pr *probeRun }

// NewChecker returns a Checker over env.
func NewChecker(env Env) *Checker { return &Checker{pr: newProbeRun(env)} }

// Check evaluates p, which must have been validated (Probe.Validate).
func (c *Checker) Check(ctx context.Context, p Probe) ProbeResult { return c.pr.check3(ctx, p) }

// Evaluate runs a validated rule's probes and returns the detection.
func Evaluate(ctx context.Context, env Env, r *Rule) Detection {
	return evaluate(ctx, newProbeRun(env), r)
}

func evaluate(ctx context.Context, pr *probeRun, r *Rule) Detection {
	d := Detection{
		Name:        r.Name,
		DisplayName: r.DisplayName,
		Category:    r.Category,
		Monitor:     r.Monitor,
	}
	addVariant := func(v string) {
		if v != "" && !slices.Contains(d.Variants, v) {
			d.Variants = append(d.Variants, v)
		}
	}
	// All probes run (not first-match) so evidence and variants are
	// complete — e.g. a host with both kubelet and k3s shows both.
	for _, p := range r.Active {
		if ev, ok := pr.check(ctx, p); ok {
			d.Active, d.Installed = true, true
			d.Evidence = append(d.Evidence, ev)
			addVariant(p.Variant)
		}
	}
	for _, p := range r.Installed {
		if ev, ok := pr.check(ctx, p); ok {
			d.Installed = true
			d.Evidence = append(d.Evidence, ev)
			addVariant(p.Variant)
		}
	}
	if d.Installed {
		for _, v := range r.Version {
			out, err := pr.env.Run(ctx, v.Command)
			if err != nil {
				continue
			}
			if m := v.re.FindStringSubmatch(out); len(m) > 1 && m[1] != "" {
				d.Version = strings.TrimSpace(m[1])
				break
			}
		}
	}
	return d
}

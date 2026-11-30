package discovery

import (
	"context"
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
}

// DefaultEnv probes the real machine.
func DefaultEnv() Env {
	return Env{
		LookPath:  LookPath,
		Glob:      filepath.Glob,
		Dial:      dial,
		Services:  services,
		Processes: processes,
		Run:       run,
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
	procOnc sync.Once
	procs   map[string]bool
}

func newProbeRun(env Env) *probeRun { return &probeRun{env: env} }

// check evaluates one probe and returns a short evidence string when it
// matches.
func (pr *probeRun) check(ctx context.Context, p Probe) (string, bool) {
	switch p.Type {
	case ProbeBinary:
		if path, err := pr.env.LookPath(p.Target); err == nil {
			return "binary " + path, true
		}
	case ProbeFile:
		if m, err := pr.env.Glob(p.Target); err == nil && len(m) > 0 {
			return "file " + m[0], true
		}
	case ProbeSocket:
		if err := pr.env.Dial(ctx, "unix", p.Target); err == nil {
			return "socket " + p.Target, true
		}
	case ProbeTCP:
		if err := pr.env.Dial(ctx, "tcp", p.Target); err == nil {
			return "tcp " + p.Target, true
		}
	case ProbeService:
		pr.svcOnce.Do(func() { pr.svcs, _ = pr.env.Services(ctx) })
		state, ok := pr.svcs[p.Target]
		if ok && (p.State == "" || p.State == state) {
			return "service " + p.Target + " " + state, true
		}
	case ProbeProcess:
		pr.procOnc.Do(func() { pr.procs, _ = pr.env.Processes(ctx) })
		if pr.procs[p.Target] {
			return "process " + p.Target, true
		}
	case ProbeCommand:
		out, err := pr.env.Run(ctx, append([]string{p.Target}, p.Args...))
		if err == nil && (p.re == nil || p.re.MatchString(out)) {
			return "command " + p.Target, true
		}
	}
	return "", false
}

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

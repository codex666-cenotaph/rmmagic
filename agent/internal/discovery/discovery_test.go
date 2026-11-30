package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeEnv describes a pretend machine.
type fakeEnv struct {
	bins     map[string]bool
	files    map[string]bool
	sockets  map[string]bool
	services map[string]string
	procs    map[string]bool
	cmds     map[string]string // joined argv -> output
}

func (f fakeEnv) env() Env {
	return Env{
		LookPath: func(n string) (string, error) {
			if f.bins[n] {
				return "/usr/bin/" + n, nil
			}
			return "", exec.ErrNotFound
		},
		Glob: func(p string) ([]string, error) {
			if f.files[p] {
				return []string{p}, nil
			}
			return nil, nil
		},
		Dial: func(_ context.Context, _, addr string) error {
			if f.sockets[addr] {
				return nil
			}
			return errors.New("refused")
		},
		Services:  func(context.Context) (map[string]string, error) { return f.services, nil },
		Processes: func(context.Context) (map[string]bool, error) { return f.procs, nil },
		Run: func(_ context.Context, argv []string) (string, error) {
			if out, ok := f.cmds[strings.Join(argv, " ")]; ok {
				return out, nil
			}
			return "", exec.ErrNotFound
		},
	}
}

func builtin(t *testing.T, name, goos string) *Rule {
	t.Helper()
	for _, r := range BuiltinRules() {
		if r.Name == name && slices.Contains(r.OS, goos) {
			if err := r.Validate(); err != nil {
				t.Fatal(err)
			}
			return &r
		}
	}
	t.Fatalf("no builtin rule %s/%s", name, goos)
	return nil
}

func TestBuiltinRulesValidate(t *testing.T) {
	for _, r := range BuiltinRules() {
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
	}
}

func TestDockerDetection(t *testing.T) {
	r := builtin(t, "docker", "linux")
	ctx := context.Background()

	none := Evaluate(ctx, fakeEnv{}.env(), r)
	if none.Installed || none.Active {
		t.Fatalf("empty host detected docker: %+v", none)
	}

	stopped := Evaluate(ctx, fakeEnv{
		bins:     map[string]bool{"docker": true, "dockerd": true},
		services: map[string]string{"docker": "dead"},
		cmds:     map[string]string{"dockerd --version": "Docker version 27.1.1, build cc13f95"},
	}.env(), r)
	if !stopped.Installed || stopped.Active {
		t.Fatalf("want installed-but-inactive, got %+v", stopped)
	}
	if stopped.Version != "27.1.1" {
		t.Fatalf("version fallback: got %q", stopped.Version)
	}

	running := Evaluate(ctx, fakeEnv{
		bins:     map[string]bool{"docker": true},
		sockets:  map[string]bool{"/var/run/docker.sock": true},
		services: map[string]string{"docker": "running"},
		cmds:     map[string]string{"docker version --format {{.Server.Version}}": "27.3.0\n"},
	}.env(), r)
	if !running.Installed || !running.Active || running.Version != "27.3.0" || running.Monitor != "docker" {
		t.Fatalf("want active docker 27.3.0, got %+v", running)
	}
	if !slices.Contains(running.Evidence, "socket /var/run/docker.sock") {
		t.Fatalf("evidence missing socket: %v", running.Evidence)
	}
}

func TestKubernetesVariants(t *testing.T) {
	r := builtin(t, "kubernetes", "linux")
	d := Evaluate(context.Background(), fakeEnv{
		bins:     map[string]bool{"k3s": true},
		services: map[string]string{"k3s": "running"},
		cmds:     map[string]string{"k3s --version": "k3s version v1.30.2+k3s1 (faaf2b2a)\ngo version go1.22"},
	}.env(), r)
	if !d.Active || !slices.Equal(d.Variants, []string{"k3s"}) || d.Version != "v1.30.2+k3s1" {
		t.Fatalf("k3s: %+v", d)
	}

	// A bare kubelet process is enough to call it active.
	d = Evaluate(context.Background(), fakeEnv{procs: map[string]bool{"kubelet": true}}.env(), r)
	if !d.Active || len(d.Variants) != 0 {
		t.Fatalf("kubelet process: %+v", d)
	}
}

func TestRuleValidation(t *testing.T) {
	bad := []Rule{
		{Name: "Bad Name", Installed: []Probe{{Type: ProbeBinary, Target: "x"}}},
		{Name: "noprobes"},
		{Name: "badtype", Installed: []Probe{{Type: "magic", Target: "x"}}},
		{Name: "notarget", Installed: []Probe{{Type: ProbeFile}}},
		{Name: "badre", Installed: []Probe{{Type: ProbeCommand, Target: "x", Match: "("}}},
		{Name: "nogroup", Installed: []Probe{{Type: ProbeBinary, Target: "x"}},
			Version: []VersionProbe{{Command: []string{"x"}, Pattern: "v[0-9]+"}}},
	}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("rule %q validated", r.Name)
		}
	}
}

func TestLocalRulesAndMerge(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, RuleDirName)
	if err := os.Mkdir(rulesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) {
		p := filepath.Join(rulesDir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, mode)
	}
	write("nginx.json", `{"name":"nginx","display_name":"nginx","category":"web_server",
		"installed":[{"type":"binary","target":"nginx"}],
		"active":[{"type":"service","target":"nginx","state":"running"}]}`, 0o600)
	write("many.json", `[{"name":"docker","category":"custom","installed":[{"type":"file","target":"/x"}],"active":[]},
		{"name":"redis","installed":[{"type":"tcp","target":"127.0.0.1:6379"}],"active":[]}]`, 0o644)
	write("readme.txt", "ignored", 0o600)
	if runtime.GOOS != "windows" {
		write("evil.json", `{"name":"evil","installed":[{"type":"command","target":"rm"}]}`, 0o666)
	}

	local, err := LoadRuleDir(rulesDir)
	if runtime.GOOS != "windows" && (err == nil || !strings.Contains(err.Error(), "evil.json")) {
		t.Fatalf("world-writable file not refused: %v", err)
	}
	names := []string{}
	for _, r := range local {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"docker", "nginx", "redis"}) {
		t.Fatalf("local rules: %v", names)
	}

	merged := MergeRules(BuiltinRules(), local)
	dockers := 0
	for _, r := range merged {
		if r.Name == "docker" {
			dockers++
			if r.Category != "custom" {
				t.Fatalf("local docker rule did not replace builtin: %+v", r)
			}
		}
	}
	if dockers != 1 {
		t.Fatalf("want exactly the local docker rule, got %d", dockers)
	}

	if _, err := LoadRuleDir(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing dir should be fine: %v", err)
	}
}

type stubMonitor struct {
	name  string
	err   error
	calls int
}

func (s *stubMonitor) Name() string { return s.name }
func (s *stubMonitor) Collect(context.Context, Detection) (any, error) {
	s.calls++
	return map[string]int{"calls": s.calls}, s.err
}

func TestEngineMonitoredLifecycle(t *testing.T) {
	mon := &stubMonitor{name: "stubmon"}
	RegisterMonitor(mon)
	dir := t.TempDir()

	host := fakeEnv{bins: map[string]bool{"stub": true}, services: map[string]string{"stub": "running"}}
	rule := Rule{Name: "stub", Monitor: "stubmon",
		Installed: []Probe{{Type: ProbeBinary, Target: "stub"}},
		Active:    []Probe{{Type: ProbeService, Target: "stub", State: "running"}}}

	newEngine := func() *Engine {
		e := &Engine{Log: quietLog(), Env: host.env(), StateDir: dir, monitored: map[string]bool{}}
		if err := e.SetRules([]Rule{rule}); err != nil {
			t.Fatal(err)
		}
		e.loadState()
		return e
	}
	e := newEngine()

	if got := e.CollectMonitors(context.Background()); got != nil {
		t.Fatalf("monitors ran before discovery: %v", got)
	}
	rep := e.Discover(context.Background())
	if len(rep.Detections) != 1 || !rep.Detections[0].Active || !slices.Equal(rep.Rules, []string{"stub"}) {
		t.Fatalf("report: %+v", rep)
	}
	snaps := e.CollectMonitors(context.Background())
	if snaps["stub"].Status != "ok" {
		t.Fatalf("snapshot: %+v", snaps)
	}

	// The daemon stops: still installed, so it stays monitored and the
	// monitor's error is reported rather than the host going quiet.
	host.services["stub"] = "dead"
	mon.err = errors.New("daemon down")
	e.Discover(context.Background())
	if snaps := e.CollectMonitors(context.Background()); snaps["stub"].Status != "error" || snaps["stub"].Error != "daemon down" {
		t.Fatalf("want error snapshot after stop, got %+v", snaps)
	}

	// ...and that survives an agent restart.
	e2 := newEngine()
	if snaps := e2.CollectMonitors(context.Background()); snaps["stub"].Status != "error" {
		t.Fatalf("monitored set not persisted: %+v", snaps)
	}

	// Uninstalled: monitoring stops.
	delete(host.bins, "stub")
	delete(host.services, "stub")
	rep = e2.Discover(context.Background())
	if len(rep.Detections) != 0 {
		t.Fatalf("uninstalled still detected: %+v", rep)
	}
	if snaps := e2.CollectMonitors(context.Background()); snaps != nil {
		t.Fatalf("monitor still running after uninstall: %+v", snaps)
	}

	// Installed but never seen active: detected, not monitored.
	host.bins["stub"] = true
	e3 := newEngine()
	e3.Discover(context.Background())
	if snaps := e3.CollectMonitors(context.Background()); snaps != nil {
		t.Fatalf("never-active software monitored: %+v", snaps)
	}
}

// fakeDocker serves a canned Engine API on a unix socket.
func fakeDocker(t *testing.T, handler http.Handler) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	dir, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestDockerMonitor(t *testing.T) {
	mux := http.NewServeMux()
	js := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("GET /version", js(map[string]any{"Version": "27.3.0", "ApiVersion": "1.47"}))
	mux.HandleFunc("GET /info", js(map[string]any{"Containers": 2, "ContainersRunning": 1,
		"ContainersStopped": 1, "Images": 5, "Driver": "overlay2", "Swarm": map[string]any{"LocalNodeState": "inactive"}}))
	mux.HandleFunc("GET /containers/json", js([]map[string]any{
		{"Id": "bbbbbbbbbbbbbbbbbbbb", "Names": []string{"/worker"}, "Image": "app:1", "State": "exited",
			"Status": "Exited (1) 3 minutes ago", "Labels": map[string]string{}},
		{"Id": "aaaaaaaaaaaaaaaaaaaa", "Names": []string{"/web"}, "Image": "nginx", "State": "running",
			"Status": "Up 2 hours (unhealthy)", "Labels": map[string]string{
				"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}},
	}))
	mux.HandleFunc("GET /containers/aaaaaaaaaaaaaaaaaaaa/json", js(map[string]any{
		"RestartCount": 0, "State": map[string]any{"ExitCode": 0, "StartedAt": "2026-01-01T00:00:00Z",
			"Health": map[string]any{"Status": "unhealthy"}},
		"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "always"}}}))
	mux.HandleFunc("GET /containers/bbbbbbbbbbbbbbbbbbbb/json", js(map[string]any{
		"RestartCount": 4, "State": map[string]any{"ExitCode": 1, "OOMKilled": true, "StartedAt": "0001-01-01T00:00:00Z"},
		"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "unless-stopped"}}}))
	mux.HandleFunc("GET /containers/aaaaaaaaaaaaaaaaaaaa/stats", js(map[string]any{
		"cpu_stats":    map[string]any{"cpu_usage": map[string]any{"total_usage": 300}, "system_cpu_usage": 2000, "online_cpus": 2},
		"precpu_stats": map[string]any{"cpu_usage": map[string]any{"total_usage": 100}, "system_cpu_usage": 1000},
		"memory_stats": map[string]any{"usage": 1000, "limit": 4000, "stats": map[string]any{"inactive_file": 200}},
	}))
	sock := fakeDocker(t, mux)

	out, err := (&DockerMonitor{Socket: sock}).Collect(context.Background(), Detection{})
	if err != nil {
		t.Fatal(err)
	}
	snap := out.(DockerSnapshot)
	if snap.Daemon.Version != "27.3.0" || snap.Daemon.Images != 5 || snap.Daemon.SwarmState != "" {
		t.Fatalf("daemon: %+v", snap.Daemon)
	}
	if len(snap.Containers) != 2 || snap.Containers[0].Name != "web" {
		t.Fatalf("want running container first: %+v", snap.Containers)
	}
	web, worker := snap.Containers[0], snap.Containers[1]
	if web.Health != "unhealthy" || web.ComposeProject != "shop" || web.RestartPolicy != "always" || web.ID != "aaaaaaaaaaaa" {
		t.Fatalf("web: %+v", web)
	}
	// (300-100)/(2000-1000) * 2 cpus * 100 = 40%
	if web.CPUPct != 40 || web.MemUsed != 800 || web.MemLimit != 4000 {
		t.Fatalf("web stats: cpu=%v mem=%v/%v", web.CPUPct, web.MemUsed, web.MemLimit)
	}
	if worker.ExitCode != 1 || !worker.OOMKilled || worker.RestartCount != 4 || worker.StartedAt != "" || worker.CPUPct != 0 {
		t.Fatalf("worker: %+v", worker)
	}
}

func TestDockerMonitorDaemonDown(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "nothing.sock")
	_, err := (&DockerMonitor{Socket: sock}).Collect(context.Background(), Detection{})
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("want daemon-not-reachable, got %v", err)
	}
}

func TestKubernetesMonitor(t *testing.T) {
	nodes := `{"items":[
	 {"metadata":{"name":"cp1","labels":{"node-role.kubernetes.io/control-plane":""}},
	  "status":{"conditions":[{"type":"Ready","status":"True"},{"type":"DiskPressure","status":"True"}],"nodeInfo":{"kubeletVersion":"v1.30.2"}}},
	 {"metadata":{"name":"w1","labels":{}},"spec":{"unschedulable":true},
	  "status":{"conditions":[{"type":"Ready","status":"Unknown"}],"nodeInfo":{"kubeletVersion":"v1.30.1"}}}]}`
	pods := `{"items":[
	 {"metadata":{"namespace":"default","name":"ok"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0,"state":{}}]}},
	 {"metadata":{"namespace":"default","name":"crash"},"spec":{"nodeName":"w1"},"status":{"phase":"Running",
	   "containerStatuses":[{"ready":false,"restartCount":12,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}},
	 {"metadata":{"namespace":"kube-system","name":"flaky"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":3,"state":{}}]}},
	 {"metadata":{"namespace":"jobs","name":"done"},"status":{"phase":"Succeeded"}},
	 {"metadata":{"namespace":"jobs","name":"evicted"},"status":{"phase":"Failed","reason":"Evicted"}},
	 {"metadata":{"namespace":"default","name":"stuck"},"status":{"phase":"Pending",
	   "conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable"}]}}]}`

	m := &KubernetesMonitor{
		Healthz: func(context.Context) error { return nil },
		Kubectl: func(context.Context, Detection) ([]string, error) { return []string{"kubectl"}, nil },
		Exec: func(_ context.Context, argv []string, out any) error {
			if slices.Contains(argv, "nodes") {
				return json.Unmarshal([]byte(nodes), out)
			}
			return json.Unmarshal([]byte(pods), out)
		},
	}
	out, err := m.Collect(context.Background(), Detection{Variants: []string{"k3s"}})
	if err != nil {
		t.Fatal(err)
	}
	snap := out.(KubeSnapshot)
	if snap.KubeletHealthy == nil || !*snap.KubeletHealthy || !snap.ClusterAccess || snap.Distribution != "k3s" {
		t.Fatalf("snapshot header: %+v", snap)
	}
	if len(snap.Nodes) != 2 || !snap.Nodes[0].Ready || !slices.Equal(snap.Nodes[0].Pressure, []string{"DiskPressure"}) ||
		!slices.Equal(snap.Nodes[0].Roles, []string{"control-plane"}) || snap.Nodes[1].Ready || !snap.Nodes[1].Unschedulable {
		t.Fatalf("nodes: %+v", snap.Nodes)
	}
	want := KubePodSummary{Total: 6, Running: 3, Pending: 1, Succeeded: 1, Failed: 1}
	if snap.Pods != want {
		t.Fatalf("pod summary: %+v", snap.Pods)
	}
	reasons := map[string]string{}
	for _, p := range snap.ProblemPods {
		reasons[p.Namespace+"/"+p.Name] = p.Reason
	}
	wantReasons := map[string]string{
		"default/crash": "CrashLoopBackOff", "jobs/evicted": "Evicted",
		"default/stuck": "Unschedulable", "kube-system/flaky": "",
	}
	if len(reasons) != len(wantReasons) {
		t.Fatalf("problem pods: %+v", snap.ProblemPods)
	}
	for k, v := range wantReasons {
		if got, ok := reasons[k]; !ok || got != v {
			t.Errorf("%s: reason %q (present=%v), want %q", k, got, ok, v)
		}
	}
	if snap.ProblemPods[len(snap.ProblemPods)-1].Name != "flaky" {
		t.Errorf("restart-only pods should sort last: %+v", snap.ProblemPods)
	}

	// Worker node with a dead kubelet: error status, no cluster view.
	m.Healthz = func(context.Context) error { return errors.New("connection refused") }
	m.Kubectl = func(context.Context, Detection) ([]string, error) { return nil, errors.New("no kubeconfig") }
	out, err = m.Collect(context.Background(), Detection{Variants: []string{"kubeadm"}})
	if err == nil || !strings.Contains(err.Error(), "kubelet not healthy") {
		t.Fatalf("want kubelet error, got %v", err)
	}
	if s := out.(KubeSnapshot); s.ClusterAccess || s.KubeletHealthy == nil || *s.KubeletHealthy {
		t.Fatalf("worker snapshot: %+v", s)
	}
}

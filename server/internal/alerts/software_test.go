package alerts

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func keysOf(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.DedupKey)
	}
	sort.Strings(out)
	return out
}

func mustJSON[T any](t *testing.T, raw string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSoftwareRulesValidate(t *testing.T) {
	ok := Rules{Docker: &DockerRule{Containers: []string{"web-*"}}, Kubernetes: &KubernetesRule{RestartThreshold: 5}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Rules{Docker: &DockerRule{}}).Validate(); err != nil {
		t.Fatalf("empty docker rule should be valid (defaults): %v", err)
	}
	bad := []Rules{
		{Docker: &DockerRule{Containers: []string{"["}}},
		{Docker: &DockerRule{Ignore: []string{""}}},
		{Docker: &DockerRule{Severity: "page-me"}},
		{Kubernetes: &KubernetesRule{RestartThreshold: -1}},
		{Kubernetes: &KubernetesRule{Namespaces: []string{"[bad"}}},
	}
	for i, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("case %d validated", i)
		}
	}
}

func TestMergeSoftwareRules(t *testing.T) {
	tenant := ScopedPolicy{ID: uuid.New(), ScopeRank: 0, Rules: Rules{Docker: &DockerRule{}}}
	device := ScopedPolicy{ID: uuid.New(), ScopeRank: 4, Rules: Rules{Docker: &DockerRule{Ignore: []string{"x"}}}}
	eff := Merge([]ScopedPolicy{device, tenant})
	if eff.Docker == nil || eff.Docker.PolicyID != device.ID || eff.Kubernetes != nil {
		t.Fatalf("merge: %+v", eff)
	}
}

const dockerFixture = `{"daemon":{"version":"27.3.0"},"containers":[
 {"name":"web","state":"running","health":"healthy","restart_policy":"always"},
 {"name":"db","state":"running","health":"unhealthy","restart_policy":"always"},
 {"name":"worker","state":"restarting","exit_code":1,"restart_count":9,"restart_policy":"unless-stopped"},
 {"name":"crashed","state":"exited","exit_code":2,"restart_policy":"on-failure"},
 {"name":"stopped-by-hand","state":"exited","exit_code":143,"restart_policy":"unless-stopped"},
 {"name":"oom","state":"exited","exit_code":137,"oom_killed":true,"restart_policy":"always"},
 {"name":"oneshot","state":"exited","exit_code":1,"restart_policy":"no"},
 {"name":"noisy-sidecar","state":"restarting","restart_policy":"always"},
 {"name":"batch","state":"exited","exit_code":0,"restart_policy":"no"}]}`

func TestEvaluateDocker(t *testing.T) {
	dev := uuid.New()
	now := time.Now()
	data := mustJSON[DockerData](t, dockerFixture)
	st := DeviceState{DeviceID: dev, Hostname: "h1", Software: SoftwareState{
		Evaluated: map[string]bool{"docker": true}, Installed: map[string]bool{"docker": true},
		Docker: &MonitorState[DockerData]{Data: data},
	}}
	eff := Effective{Docker: &RuleWithSource[DockerRule]{Rule: DockerRule{
		Containers: []string{"batch", "api-*"},
		Ignore:     []string{"noisy-*"},
		Severity:   SeverityCritical,
	}}}

	findings, evaluated := Evaluate(now, eff, st)
	k := func(extra string) string { return DedupKey(dev, RuleDocker, extra) }
	want := []string{
		k("container:api-*"),   // required, missing
		k("container:batch"),   // required, exited cleanly but must run
		k("container:crashed"), // crashed, on-failure gave up
		k("container:db"),      // unhealthy
		k("container:oom"),     // OOM-killed
		k("container:worker"),  // restart loop
	}
	sort.Strings(want)
	if got := keysOf(findings); !slices.Equal(got, want) {
		t.Fatalf("findings:\n got  %v\n want %v", got, want)
	}
	for _, f := range findings {
		if f.Severity != SeverityCritical || f.RuleType != RuleDocker {
			t.Fatalf("finding %+v", f)
		}
	}
	if !slices.Equal(evaluated, []string{RuleDocker}) {
		t.Fatalf("evaluated: %v", evaluated)
	}

	// Daemon down: only the daemon condition is assessed, so open
	// container alerts are held (not resolved, not re-fired).
	st.Software.Docker = &MonitorState[DockerData]{Error: "docker daemon not reachable: connection refused"}
	findings, evaluated = Evaluate(now, eff, st)
	if got := keysOf(findings); !slices.Equal(got, []string{k("daemon")}) {
		t.Fatalf("daemon down findings: %v", got)
	}
	if !strings.Contains(findings[0].Message, "not running") {
		t.Fatalf("message: %s", findings[0].Message)
	}
	if Resolvable(evaluated, RuleDocker, k("container:db")) || !Resolvable(evaluated, RuleDocker, k("daemon")) {
		t.Fatalf("partial evaluation wrong: %v", evaluated)
	}

	// Stale/missing snapshot: nothing evaluated, nothing resolves.
	st.Software.Docker = nil
	if f, ev := Evaluate(now, eff, st); len(f) != 0 || len(ev) != 0 {
		t.Fatalf("stale: %v %v", f, ev)
	}

	// Uninstalled per discovery: everything docker may resolve.
	st.Software.Installed = map[string]bool{}
	if f, ev := Evaluate(now, eff, st); len(f) != 0 || !Resolvable(ev, RuleDocker, k("container:db")) {
		t.Fatalf("uninstalled: %v %v", f, ev)
	}

	// Never-discovered device (older agent): rule doesn't apply at all.
	st.Software = SoftwareState{}
	if f, ev := Evaluate(now, eff, st); len(f) != 0 || len(ev) != 0 {
		t.Fatalf("no discovery: %v %v", f, ev)
	}
}

const kubeFixture = `{"kubelet_healthy":true,"cluster_access":true,
 "nodes":[{"name":"cp1","ready":true},{"name":"w1","ready":false},{"name":"w2","ready":true,"pressure":["DiskPressure"]}],
 "problem_pods":[
  {"namespace":"shop","name":"api-7d9","phase":"Running","reason":"CrashLoopBackOff","restarts":14},
  {"namespace":"kube-system","name":"coredns-1","phase":"Running","reason":"ImagePullBackOff"},
  {"namespace":"shop","name":"cart-1","phase":"Running","restarts":7},
  {"namespace":"shop","name":"cart-2","phase":"Running","restarts":2},
  {"namespace":"ci","name":"job-x","phase":"Failed","reason":"Error"}]}`

func TestEvaluateKubernetes(t *testing.T) {
	dev := uuid.New()
	now := time.Now()
	k := func(extra string) string { return DedupKey(dev, RuleKubernetes, extra) }
	sw := SoftwareState{
		Evaluated:  map[string]bool{"kubernetes": true},
		Installed:  map[string]bool{"kubernetes": true},
		Kubernetes: &MonitorState[KubeData]{Data: mustJSON[KubeData](t, kubeFixture)},
	}
	st := DeviceState{DeviceID: dev, Hostname: "cp1", Software: sw}
	eff := Effective{Kubernetes: &RuleWithSource[KubernetesRule]{Rule: KubernetesRule{
		IgnoreNamespaces: []string{"ci"},
		RestartThreshold: 5,
	}}}

	findings, evaluated := Evaluate(now, eff, st)
	want := []string{k("node:w1"), k("node:w2"), k("pod:kube-system/coredns-1"), k("pod:shop/api-7d9"), k("pod:shop/cart-1")}
	sort.Strings(want)
	if got := keysOf(findings); !slices.Equal(got, want) {
		t.Fatalf("findings:\n got  %v\n want %v", got, want)
	}
	if !slices.Equal(evaluated, []string{RuleKubernetes}) {
		t.Fatalf("evaluated: %v", evaluated)
	}

	// Namespace allow-list.
	eff.Kubernetes.Rule = KubernetesRule{Namespaces: []string{"kube-*"}}
	findings, _ = Evaluate(now, eff, st)
	if got := keysOf(findings); !slices.Contains(got, k("pod:kube-system/coredns-1")) || slices.Contains(got, k("pod:shop/api-7d9")) {
		t.Fatalf("namespace filter: %v", got)
	}

	// Worker node with a failing kubelet: host-level only, cluster alerts held.
	f := false
	st.Software.Kubernetes = &MonitorState[KubeData]{Error: "kubelet not healthy: refused",
		Data: KubeData{KubeletHealthy: &f, KubeletError: "refused"}}
	findings, evaluated = Evaluate(now, eff, st)
	if got := keysOf(findings); !slices.Equal(got, []string{k("kubelet")}) {
		t.Fatalf("worker: %v", got)
	}
	if Resolvable(evaluated, RuleKubernetes, k("node:w1")) || !Resolvable(evaluated, RuleKubernetes, k("api")) {
		t.Fatalf("worker evaluated: %v", evaluated)
	}

	// Control plane whose API is down.
	tr := true
	st.Software.Kubernetes = &MonitorState[KubeData]{Data: KubeData{KubeletHealthy: &tr, ClusterError: "connection refused"}}
	findings, _ = Evaluate(now, eff, st)
	if got := keysOf(findings); !slices.Equal(got, []string{k("api")}) {
		t.Fatalf("api down: %v", got)
	}
}

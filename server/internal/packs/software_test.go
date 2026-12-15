package packs

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Ported from alerts/software_test.go: the same fixtures and expectations
// through the Docker and Kubernetes packs.

func mustJSON[T any](t *testing.T, raw string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// evalPack evaluates one pack assigned at tenant scope with the given
// params for its single rule.
func evalPack(t *testing.T, packID, ruleID, params string, st DeviceState) Result {
	t.Helper()
	ov := map[string]Override{}
	if params != "" {
		ov[ruleID] = Override{Params: json.RawMessage(params)}
	}
	eff := Merge(Builtin(), []ScopedAssignment{assign(packID, 0, ov)})
	if r := eff.Rule(packID, ruleID); r == nil || r.Err != "" {
		t.Fatalf("rule %s/%s not configured: %+v", packID, ruleID, r)
	}
	return Evaluate(testNow, eff, st)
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
	data := mustJSON[DockerData](t, dockerFixture)
	st := DeviceState{DeviceID: dev, Hostname: "h1", Software: SoftwareState{
		Evaluated: map[string]bool{"docker": true}, Installed: map[string]bool{"docker": true},
		Docker: &MonitorState[DockerData]{Data: data},
	}}
	params := `{"containers":["batch","api-*"],"ignore":["noisy-*"],"severity":"critical"}`
	k := func(extra string) string { return DedupKey(dev, CoreDocker, "health", extra) }

	res := evalPack(t, CoreDocker, "health", params, st)
	want := []string{
		k("container:api-*"),   // required, missing
		k("container:batch"),   // required, exited cleanly but must run
		k("container:crashed"), // crashed, on-failure gave up
		k("container:db"),      // unhealthy
		k("container:oom"),     // OOM-killed
		k("container:worker"),  // restart loop
	}
	sort.Strings(want)
	if got := findingKeys(res.Findings); !slices.Equal(got, want) {
		t.Fatalf("findings:\n got  %v\n want %v", got, want)
	}
	for _, f := range res.Findings {
		if f.Severity != SeverityCritical || f.PackID != CoreDocker || f.Instance == "" {
			t.Fatalf("finding %+v", f)
		}
	}
	if !slices.Equal(res.Evaluated, []string{RuleKey(CoreDocker, "health")}) {
		t.Fatalf("evaluated: %v", res.Evaluated)
	}

	// Daemon down: only the daemon condition is assessed, so open
	// container alerts are held (not resolved, not re-fired).
	st.Software.Docker = &MonitorState[DockerData]{Error: "docker daemon not reachable: connection refused"}
	res = evalPack(t, CoreDocker, "health", params, st)
	if got := findingKeys(res.Findings); !slices.Equal(got, []string{k("daemon")}) {
		t.Fatalf("daemon down findings: %v", got)
	}
	if !strings.Contains(res.Findings[0].Message, "not running") {
		t.Fatalf("message: %s", res.Findings[0].Message)
	}
	if Resolvable(res.Evaluated, CoreDocker, "health", k("container:db")) || !Resolvable(res.Evaluated, CoreDocker, "health", k("daemon")) {
		t.Fatalf("partial evaluation wrong: %v", res.Evaluated)
	}

	// Stale/missing snapshot while installed: nothing evaluated, nothing resolves.
	st.Software.Docker = nil
	if res := evalPack(t, CoreDocker, "health", params, st); len(res.Findings) != 0 || len(res.Evaluated) != 0 {
		t.Fatalf("stale: %v %v", res.Findings, res.Evaluated)
	}

	// Uninstalled per discovery: everything docker may resolve.
	st.Software.Installed = map[string]bool{}
	if res := evalPack(t, CoreDocker, "health", params, st); len(res.Findings) != 0 || !Resolvable(res.Evaluated, CoreDocker, "health", k("container:db")) {
		t.Fatalf("uninstalled: %v %v", res.Findings, res.Evaluated)
	}

	// Never-discovered device (older agent): the pack doesn't apply at all.
	st.Software = SoftwareState{}
	if res := evalPack(t, CoreDocker, "health", params, st); len(res.Findings) != 0 || len(res.Evaluated) != 0 {
		t.Fatalf("no discovery: %v %v", res.Findings, res.Evaluated)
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
	k := func(extra string) string { return DedupKey(dev, CoreKubernetes, "health", extra) }
	st := DeviceState{DeviceID: dev, Hostname: "cp1", Software: SoftwareState{
		Evaluated:  map[string]bool{"kubernetes": true},
		Installed:  map[string]bool{"kubernetes": true},
		Kubernetes: &MonitorState[KubeData]{Data: mustJSON[KubeData](t, kubeFixture)},
	}}
	params := `{"ignore_namespaces":["ci"],"restart_threshold":5}`

	res := evalPack(t, CoreKubernetes, "health", params, st)
	want := []string{k("node:w1"), k("node:w2"), k("pod:kube-system/coredns-1"), k("pod:shop/api-7d9"), k("pod:shop/cart-1")}
	sort.Strings(want)
	if got := findingKeys(res.Findings); !slices.Equal(got, want) {
		t.Fatalf("findings:\n got  %v\n want %v", got, want)
	}
	if !slices.Equal(res.Evaluated, []string{RuleKey(CoreKubernetes, "health")}) {
		t.Fatalf("evaluated: %v", res.Evaluated)
	}
	// Tree: cluster nodes are the instance level; pods stay on the pack node.
	kube := res.Tree.Children[0].Children[0]
	if kube.ID != CoreKubernetes || len(kube.Children) != 3 || kube.State != StateWarning {
		t.Fatalf("kubernetes node %+v", kube)
	}

	// Namespace allow-list.
	res = evalPack(t, CoreKubernetes, "health", `{"namespaces":["kube-*"]}`, st)
	if got := findingKeys(res.Findings); !slices.Contains(got, k("pod:kube-system/coredns-1")) || slices.Contains(got, k("pod:shop/api-7d9")) {
		t.Fatalf("namespace filter: %v", got)
	}

	// Worker node with a failing kubelet: host-level only, cluster alerts held.
	f := false
	st.Software.Kubernetes = &MonitorState[KubeData]{Error: "kubelet not healthy: refused",
		Data: KubeData{KubeletHealthy: &f, KubeletError: "refused"}}
	res = evalPack(t, CoreKubernetes, "health", params, st)
	if got := findingKeys(res.Findings); !slices.Equal(got, []string{k("kubelet")}) {
		t.Fatalf("worker: %v", got)
	}
	if Resolvable(res.Evaluated, CoreKubernetes, "health", k("node:w1")) || !Resolvable(res.Evaluated, CoreKubernetes, "health", k("api")) {
		t.Fatalf("worker evaluated: %v", res.Evaluated)
	}

	// Control plane whose API is down.
	tr := true
	st.Software.Kubernetes = &MonitorState[KubeData]{Data: KubeData{KubeletHealthy: &tr, ClusterError: "connection refused"}}
	res = evalPack(t, CoreKubernetes, "health", params, st)
	if got := findingKeys(res.Findings); !slices.Equal(got, []string{k("api")}) {
		t.Fatalf("api down: %v", got)
	}
}

func TestEvaluateServices(t *testing.T) {
	dev := uuid.New()
	st := healthyState(dev)
	st.Services = map[string]string{"nginx.service": "running", "cron.service": "failed"}
	res := evalPack(t, CoreOS, "service_down", `{"services":["nginx.service","cron.service","missing.service"],"severity":"critical"}`, st)
	k := func(s string) string { return DedupKey(dev, CoreOS, "service_down", s) }
	if got := findingKeys(res.Findings); !slices.Equal(got, []string{k("cron.service"), k("missing.service")}) {
		t.Fatalf("findings %v", got)
	}
	for _, f := range res.Findings {
		if f.Severity != SeverityCritical {
			t.Fatalf("severity %s", f.Severity)
		}
	}
	osNode := res.Tree.Children[0]
	if osNode.ID != CoreOS || len(osNode.Children) != 3 || osNode.State != StateCritical {
		t.Fatalf("os node %+v", osNode)
	}
}

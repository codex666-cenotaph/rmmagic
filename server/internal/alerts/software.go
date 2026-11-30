package alerts

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Rule types for software found by agent discovery. A policy carrying
// one of these rules applies only to devices where that software was
// discovered, so a tenant-wide "docker" rule automatically covers every
// Docker host — existing ones and ones discovered later.
const (
	RuleDocker     = "docker"
	RuleKubernetes = "kubernetes"
)

// DockerRule alerts on the Docker daemon and its containers.
//
// Always: the daemon being unreachable, and containers that are
// unhealthy, restarting, dead, or that crashed (non-clean exit or OOM)
// although their restart policy says they should be running.
// Containers: name globs that must exist and be running.
// Ignore: name globs never alerted on.
type DockerRule struct {
	Containers []string `json:"containers,omitempty"`
	Ignore     []string `json:"ignore,omitempty"`
	Severity   Severity `json:"severity,omitempty"`
}

// KubernetesRule alerts on the kubelet of the host and, on hosts with
// cluster-admin access (control-plane nodes), on cluster nodes and pods.
//
// Namespaces limits pod alerts to these namespaces (empty = all);
// IgnoreNamespaces excludes namespaces. RestartThreshold > 0 also
// alerts on pods whose containers restarted at least that many times.
type KubernetesRule struct {
	Namespaces       []string `json:"namespaces,omitempty"`
	IgnoreNamespaces []string `json:"ignore_namespaces,omitempty"`
	RestartThreshold int      `json:"restart_threshold,omitempty"`
	Severity         Severity `json:"severity,omitempty"`
}

func validateGlobs(field string, globs []string) error {
	if len(globs) > 100 {
		return fmt.Errorf("%s may list at most 100 entries", field)
	}
	for _, g := range globs {
		if g == "" || len(g) > 256 {
			return fmt.Errorf("%s entries must be non-empty names", field)
		}
		if _, err := path.Match(g, ""); err != nil {
			return fmt.Errorf("%s entry %q is not a valid pattern", field, g)
		}
	}
	return nil
}

func (r *DockerRule) validate() error {
	if err := validateGlobs("docker.containers", r.Containers); err != nil {
		return err
	}
	if err := validateGlobs("docker.ignore", r.Ignore); err != nil {
		return err
	}
	if !validSeverity(r.Severity) {
		return errors.New("docker.severity must be warning or critical")
	}
	return nil
}

func (r *KubernetesRule) validate() error {
	if err := validateGlobs("kubernetes.namespaces", r.Namespaces); err != nil {
		return err
	}
	if err := validateGlobs("kubernetes.ignore_namespaces", r.IgnoreNamespaces); err != nil {
		return err
	}
	if r.RestartThreshold < 0 || r.RestartThreshold > 100000 {
		return errors.New("kubernetes.restart_threshold must be between 0 and 100000")
	}
	if !validSeverity(r.Severity) {
		return errors.New("kubernetes.severity must be warning or critical")
	}
	return nil
}

// --- monitor snapshots (wire shape of the agent's monitors) ---

// MonitorState is a fresh monitor snapshot. Error non-empty means the
// agent's monitor reported the software as unhealthy.
type MonitorState[T any] struct {
	Error string
	Data  T
}

type DockerData struct {
	Daemon struct {
		Version string `json:"version"`
	} `json:"daemon"`
	Containers []DockerContainer `json:"containers"`
}

type DockerContainer struct {
	Name          string `json:"name"`
	Image         string `json:"image"`
	State         string `json:"state"`
	Health        string `json:"health"`
	ExitCode      int    `json:"exit_code"`
	OOMKilled     bool   `json:"oom_killed"`
	RestartCount  int    `json:"restart_count"`
	RestartPolicy string `json:"restart_policy"`
}

type KubeData struct {
	KubeletHealthy *bool  `json:"kubelet_healthy"`
	KubeletError   string `json:"kubelet_error"`
	ClusterAccess  bool   `json:"cluster_access"`
	ClusterError   string `json:"cluster_error"`
	Nodes          []struct {
		Name     string   `json:"name"`
		Ready    bool     `json:"ready"`
		Pressure []string `json:"pressure"`
	} `json:"nodes"`
	ProblemPods []struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Phase     string `json:"phase"`
		Reason    string `json:"reason"`
		Restarts  int    `json:"restarts"`
		Node      string `json:"node"`
	} `json:"problem_pods"`
}

// SoftwareState is the discovery part of DeviceState.
type SoftwareState struct {
	// Evaluated holds the discovery rules the agent ran last pass;
	// Installed the software it found. Both nil when discovery never ran.
	Evaluated map[string]bool
	Installed map[string]bool

	// Fresh monitor snapshots; nil when absent or stale.
	Docker     *MonitorState[DockerData]
	Kubernetes *MonitorState[KubeData]
}

// uninstalled reports that the last discovery pass checked for the
// software and did not find it — alerts about it can resolve.
func (s SoftwareState) uninstalled(name string) bool {
	return s.Evaluated[name] && !s.Installed[name]
}

func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

// cleanExit: codes a deliberate `docker stop` produces (0, SIGINT 130,
// SIGTERM 143, SIGKILL 137 after the stop timeout — unless OOM).
func cleanExit(c DockerContainer) bool {
	if c.OOMKilled {
		return false
	}
	switch c.ExitCode {
	case 0, 130, 137, 143:
		return true
	}
	return false
}

// dockerProblem classifies a container; "" means fine.
func dockerProblem(c DockerContainer) string {
	switch {
	case c.State == "running" && c.Health == "unhealthy":
		return "is unhealthy"
	case c.State == "restarting":
		return fmt.Sprintf("is restarting (exit code %d, %d restarts)", c.ExitCode, c.RestartCount)
	case c.State == "dead":
		return "is dead"
	case c.State == "exited" && c.RestartPolicy != "" && c.RestartPolicy != "no" && !cleanExit(c):
		if c.OOMKilled {
			return fmt.Sprintf("was OOM-killed and is not running (restart policy %s)", c.RestartPolicy)
		}
		return fmt.Sprintf("exited with code %d and is not running (restart policy %s)", c.ExitCode, c.RestartPolicy)
	}
	return ""
}

func evaluateDocker(eff *RuleWithSource[DockerRule], st DeviceState) (findings []Finding, evaluated []string) {
	sw := st.Software
	if sw.Docker == nil {
		if sw.uninstalled(RuleDocker) {
			// Docker was removed: every docker alert may resolve.
			return nil, []string{RuleDocker}
		}
		return nil, nil // no fresh data: leave alerts as they are
	}
	rule := eff.Rule
	sev := severityOr(rule.Severity)
	mk := func(extra, msg string, details map[string]any) Finding {
		return Finding{
			PolicyID: eff.PolicyID, ChannelIDs: eff.ChannelIDs, RuleType: RuleDocker,
			DedupKey: DedupKey(st.DeviceID, RuleDocker, extra),
			Severity: sev, Message: msg, Details: details,
		}
	}

	if sw.Docker.Error != "" {
		// Daemon down: container state is unknown, so only the daemon
		// condition is assessed; container alerts stay as they are.
		findings = append(findings, mk("daemon",
			fmt.Sprintf("Docker on %s is not running: %s", st.Hostname, sw.Docker.Error),
			map[string]any{"error": sw.Docker.Error}))
		return findings, []string{DedupKey(st.DeviceID, RuleDocker, "daemon")}
	}

	byName := map[string]DockerContainer{}
	for _, c := range sw.Docker.Data.Containers {
		byName[c.Name] = c
		if matchAny(rule.Ignore, c.Name) {
			continue
		}
		required := matchAny(rule.Containers, c.Name)
		problem := dockerProblem(c)
		if problem == "" && required && c.State != "running" {
			problem = fmt.Sprintf("is not running (%s)", c.State)
		}
		if problem == "" {
			continue
		}
		findings = append(findings, mk("container:"+c.Name,
			fmt.Sprintf("Container %s on %s %s", c.Name, st.Hostname, problem),
			map[string]any{
				"container": c.Name, "image": c.Image, "state": c.State, "health": c.Health,
				"exit_code": c.ExitCode, "restart_count": c.RestartCount, "restart_policy": c.RestartPolicy,
			}))
	}
	// Required containers that don't exist at all.
	for _, want := range rule.Containers {
		found := false
		for name := range byName {
			if ok, _ := path.Match(want, name); ok {
				found = true
				break
			}
		}
		if !found && !matchAny(rule.Ignore, want) {
			findings = append(findings, mk("container:"+want,
				fmt.Sprintf("Container %s on %s does not exist", want, st.Hostname),
				map[string]any{"container": want, "state": "missing"}))
		}
	}
	return findings, []string{RuleDocker}
}

func evaluateKubernetes(eff *RuleWithSource[KubernetesRule], st DeviceState) (findings []Finding, evaluated []string) {
	sw := st.Software
	if sw.Kubernetes == nil {
		if sw.uninstalled(RuleKubernetes) {
			return nil, []string{RuleKubernetes}
		}
		return nil, nil
	}
	rule := eff.Rule
	sev := severityOr(rule.Severity)
	data := sw.Kubernetes.Data
	mk := func(extra, msg string, details map[string]any) Finding {
		return Finding{
			PolicyID: eff.PolicyID, ChannelIDs: eff.ChannelIDs, RuleType: RuleKubernetes,
			DedupKey: DedupKey(st.DeviceID, RuleKubernetes, extra),
			Severity: sev, Message: msg, Details: details,
		}
	}
	kubeletKey := DedupKey(st.DeviceID, RuleKubernetes, "kubelet")
	apiKey := DedupKey(st.DeviceID, RuleKubernetes, "api")

	if data.KubeletHealthy != nil && !*data.KubeletHealthy {
		msg := data.KubeletError
		if msg == "" {
			msg = sw.Kubernetes.Error
		}
		findings = append(findings, mk("kubelet",
			fmt.Sprintf("Kubelet on %s is not healthy: %s", st.Hostname, msg),
			map[string]any{"error": msg}))
	}
	// API unreachable: either kubectl failed on a host that has a
	// kubeconfig, or there is neither kubelet nor API to check.
	if !data.ClusterAccess && (data.ClusterError != "" || (data.KubeletHealthy == nil && sw.Kubernetes.Error != "")) {
		msg := data.ClusterError
		if msg == "" {
			msg = sw.Kubernetes.Error
		}
		findings = append(findings, mk("api",
			fmt.Sprintf("Kubernetes API is not reachable from %s: %s", st.Hostname, msg),
			map[string]any{"error": msg}))
	}

	if !data.ClusterAccess {
		// Worker node (or API down): only host-level conditions were
		// assessed; cluster alerts raised earlier stay open.
		return findings, []string{kubeletKey, apiKey}
	}

	for _, n := range data.Nodes {
		if !n.Ready {
			findings = append(findings, mk("node:"+n.Name,
				fmt.Sprintf("Kubernetes node %s is NotReady (seen from %s)", n.Name, st.Hostname),
				map[string]any{"node": n.Name}))
		} else if len(n.Pressure) > 0 {
			findings = append(findings, mk("node:"+n.Name,
				fmt.Sprintf("Kubernetes node %s reports %s (seen from %s)", n.Name, strings.Join(n.Pressure, ", "), st.Hostname),
				map[string]any{"node": n.Name, "pressure": n.Pressure}))
		}
	}
	for _, p := range data.ProblemPods {
		if len(rule.Namespaces) > 0 && !matchAny(rule.Namespaces, p.Namespace) {
			continue
		}
		if matchAny(rule.IgnoreNamespaces, p.Namespace) {
			continue
		}
		var problem string
		switch {
		case p.Reason != "":
			problem = p.Reason
		case rule.RestartThreshold > 0 && p.Restarts >= rule.RestartThreshold:
			problem = fmt.Sprintf("restarted %d times", p.Restarts)
		default:
			continue
		}
		findings = append(findings, mk("pod:"+p.Namespace+"/"+p.Name,
			fmt.Sprintf("Pod %s/%s is failing: %s (seen from %s)", p.Namespace, p.Name, problem, st.Hostname),
			map[string]any{
				"namespace": p.Namespace, "pod": p.Name, "phase": p.Phase,
				"reason": p.Reason, "restarts": p.Restarts, "node": p.Node,
			}))
	}
	return findings, []string{RuleKubernetes}
}

// Resolvable reports whether an open alert may be auto-resolved given
// the evaluated set Evaluate returned: either its whole rule type or
// its exact condition was assessed this pass.
func Resolvable(evaluated []string, ruleType, dedupKey string) bool {
	return slices.Contains(evaluated, ruleType) || slices.Contains(evaluated, dedupKey)
}

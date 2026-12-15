package packs

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// The Docker and Kubernetes evaluators are the alerts package's
// evaluateDocker / evaluateKubernetes, unchanged in behaviour. What the
// alerts package decided inline — "no snapshot and discovery says it is
// uninstalled -> everything may resolve" — is pack detection now (a
// negative detection marks every rule of the pack evaluated), so these
// only see devices where the software is detected.

// DockerParams alerts on the Docker daemon and its containers.
//
// Always: the daemon being unreachable, and containers that are
// unhealthy, restarting, dead, or that crashed (non-clean exit or OOM)
// although their restart policy says they should be running.
// Containers: name globs that must exist and be running.
// Ignore: name globs never alerted on.
type DockerParams struct {
	Containers []string `json:"containers,omitempty"`
	Ignore     []string `json:"ignore,omitempty"`
	Severity   Severity `json:"severity,omitempty"`
}

// KubernetesParams alerts on the kubelet of the host and, on hosts with
// cluster-admin access (control-plane nodes), on cluster nodes and pods.
//
// Namespaces limits pod alerts to these namespaces (empty = all);
// IgnoreNamespaces excludes namespaces. RestartThreshold > 0 also
// alerts on pods whose containers restarted at least that many times.
type KubernetesParams struct {
	Namespaces       []string `json:"namespaces,omitempty"`
	IgnoreNamespaces []string `json:"ignore_namespaces,omitempty"`
	RestartThreshold int      `json:"restart_threshold,omitempty"`
	Severity         Severity `json:"severity,omitempty"`
}

func (r *DockerParams) validate() error {
	if err := validateGlobs("containers", r.Containers); err != nil {
		return err
	}
	if err := validateGlobs("ignore", r.Ignore); err != nil {
		return err
	}
	if !validSeverity(r.Severity) {
		return errors.New("severity must be warning or critical")
	}
	return nil
}

func (r *KubernetesParams) validate() error {
	if err := validateGlobs("namespaces", r.Namespaces); err != nil {
		return err
	}
	if err := validateGlobs("ignore_namespaces", r.IgnoreNamespaces); err != nil {
		return err
	}
	if r.RestartThreshold < 0 || r.RestartThreshold > 100000 {
		return errors.New("restart_threshold must be between 0 and 100000")
	}
	if !validSeverity(r.Severity) {
		return errors.New("severity must be warning or critical")
	}
	return nil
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

func evalDocker(_ time.Time, params any, st DeviceState) outcome {
	rule := params.(DockerParams)
	d := st.Software.Docker
	if d == nil {
		return outcome{} // no fresh data: leave alerts as they are
	}
	sev := severityOr(rule.Severity)

	if d.Error != "" {
		// Daemon down: container state is unknown, so only the daemon
		// condition is assessed; container alerts stay as they are.
		return outcome{keys: []string{"daemon"}, conds: []condition{{
			key: "daemon", severity: sev,
			message: fmt.Sprintf("Docker on %s is not running: %s", st.Hostname, d.Error),
			details: map[string]any{"error": d.Error},
		}}}
	}

	o := outcome{all: true}
	names := map[string]bool{}
	for _, c := range d.Data.Containers {
		names[c.Name] = true
		if matchAny(rule.Ignore, c.Name) {
			continue
		}
		o.instances = append(o.instances, c.Name)
		required := matchAny(rule.Containers, c.Name)
		problem := dockerProblem(c)
		if problem == "" && required && c.State != "running" {
			problem = fmt.Sprintf("is not running (%s)", c.State)
		}
		if problem == "" {
			continue
		}
		o.conds = append(o.conds, condition{
			key: "container:" + c.Name, instance: c.Name, severity: sev,
			message: fmt.Sprintf("Container %s on %s %s", c.Name, st.Hostname, problem),
			details: map[string]any{
				"container": c.Name, "image": c.Image, "state": c.State, "health": c.Health,
				"exit_code": c.ExitCode, "restart_count": c.RestartCount, "restart_policy": c.RestartPolicy,
			},
		})
	}
	// Required containers that don't exist at all.
	for _, want := range rule.Containers {
		found := false
		for name := range names {
			if ok, _ := path.Match(want, name); ok {
				found = true
				break
			}
		}
		if !found && !matchAny(rule.Ignore, want) {
			o.instances = append(o.instances, want)
			o.conds = append(o.conds, condition{
				key: "container:" + want, instance: want, severity: sev,
				message: fmt.Sprintf("Container %s on %s does not exist", want, st.Hostname),
				details: map[string]any{"container": want, "state": "missing"},
			})
		}
	}
	return o
}

func evalKubernetes(_ time.Time, params any, st DeviceState) outcome {
	rule := params.(KubernetesParams)
	k := st.Software.Kubernetes
	if k == nil {
		return outcome{}
	}
	sev := severityOr(rule.Severity)
	data := k.Data
	var o outcome

	if data.KubeletHealthy != nil && !*data.KubeletHealthy {
		msg := data.KubeletError
		if msg == "" {
			msg = k.Error
		}
		o.conds = append(o.conds, condition{key: "kubelet", severity: sev,
			message: fmt.Sprintf("Kubelet on %s is not healthy: %s", st.Hostname, msg),
			details: map[string]any{"error": msg}})
	}
	// API unreachable: either kubectl failed on a host that has a
	// kubeconfig, or there is neither kubelet nor API to check.
	if !data.ClusterAccess && (data.ClusterError != "" || (data.KubeletHealthy == nil && k.Error != "")) {
		msg := data.ClusterError
		if msg == "" {
			msg = k.Error
		}
		o.conds = append(o.conds, condition{key: "api", severity: sev,
			message: fmt.Sprintf("Kubernetes API is not reachable from %s: %s", st.Hostname, msg),
			details: map[string]any{"error": msg}})
	}

	if !data.ClusterAccess {
		// Worker node (or API down): only host-level conditions were
		// assessed; cluster alerts raised earlier stay open.
		o.keys = []string{"kubelet", "api"}
		return o
	}
	o.all = true

	for _, n := range data.Nodes {
		o.instances = append(o.instances, n.Name)
		if !n.Ready {
			o.conds = append(o.conds, condition{key: "node:" + n.Name, instance: n.Name, severity: sev,
				message: fmt.Sprintf("Kubernetes node %s is NotReady (seen from %s)", n.Name, st.Hostname),
				details: map[string]any{"node": n.Name}})
		} else if len(n.Pressure) > 0 {
			o.conds = append(o.conds, condition{key: "node:" + n.Name, instance: n.Name, severity: sev,
				message: fmt.Sprintf("Kubernetes node %s reports %s (seen from %s)", n.Name, strings.Join(n.Pressure, ", "), st.Hostname),
				details: map[string]any{"node": n.Name, "pressure": n.Pressure}})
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
		// Pods are not a tree level (one instance level per pack); they
		// show on the Kubernetes node of the tree.
		o.conds = append(o.conds, condition{key: "pod:" + p.Namespace + "/" + p.Name, severity: sev,
			message: fmt.Sprintf("Pod %s/%s is failing: %s (seen from %s)", p.Namespace, p.Name, problem, st.Hostname),
			details: map[string]any{
				"namespace": p.Namespace, "pod": p.Name, "phase": p.Phase,
				"reason": p.Reason, "restarts": p.Restarts, "node": p.Node,
			}})
	}
	return o
}

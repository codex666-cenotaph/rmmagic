package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"
)

func init() { RegisterMonitor(&KubernetesMonitor{}) }

const (
	kubeletHealthzURL   = "http://127.0.0.1:10248/healthz"
	kubeCommandTimeout  = 30 * time.Second
	kubeMaxProblemPods  = 200
	kubePendingTooLong  = 10 * time.Minute
	kubeMaxStderrInMsg  = 300
	kubeRequestTimeoutF = "--request-timeout=20s"
)

// Container waiting reasons that mean a pod is stuck, not starting up.
var kubeBadWaiting = []string{
	"CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "InvalidImageName",
	"CreateContainerConfigError", "CreateContainerError", "RunContainerError",
}

// KubernetesMonitor checks the local kubelet and, where this host holds
// an admin kubeconfig (control-plane nodes), the cluster's nodes and
// pods. Worker nodes only report kubelet health.
type KubernetesMonitor struct {
	// Overridable for tests.
	Healthz func(ctx context.Context) error
	Kubectl func(ctx context.Context, d Detection) ([]string, error)
	Exec    func(ctx context.Context, argv []string, out any) error
}

func (m *KubernetesMonitor) Name() string { return "kubernetes" }

type KubeSnapshot struct {
	Distribution string `json:"distribution,omitempty"`
	// KubeletHealthy is nil when this host is not expected to run a
	// kubelet (e.g. a controller-only k0s node).
	KubeletHealthy *bool  `json:"kubelet_healthy,omitempty"`
	KubeletError   string `json:"kubelet_error,omitempty"`

	ClusterAccess bool           `json:"cluster_access"`
	ClusterError  string         `json:"cluster_error,omitempty"`
	Nodes         []KubeNode     `json:"nodes,omitempty"`
	Pods          KubePodSummary `json:"pods"`
	ProblemPods   []KubePod      `json:"problem_pods,omitempty"`
	Truncated     bool           `json:"truncated,omitempty"`
}

type KubeNode struct {
	Name           string   `json:"name"`
	Ready          bool     `json:"ready"`
	Roles          []string `json:"roles,omitempty"`
	KubeletVersion string   `json:"kubelet_version,omitempty"`
	Pressure       []string `json:"pressure,omitempty"` // MemoryPressure, DiskPressure, PIDPressure, NetworkUnavailable
	Unschedulable  bool     `json:"unschedulable,omitempty"`
	Local          bool     `json:"local,omitempty"`
}

type KubePodSummary struct {
	Total     int `json:"total"`
	Running   int `json:"running"`
	Pending   int `json:"pending"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Unknown   int `json:"unknown"`
}

type KubePod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	// Reason is set when the pod is in a problem state (CrashLoopBackOff,
	// ImagePullBackOff, Failed, Unschedulable, ...). Pods listed only for
	// their restart count have an empty reason.
	Reason   string `json:"reason,omitempty"`
	Ready    string `json:"ready"`
	Restarts int    `json:"restarts"`
	Node     string `json:"node,omitempty"`
}

func (m *KubernetesMonitor) Collect(ctx context.Context, d Detection) (any, error) {
	healthz, kubectl, execJSON := m.Healthz, m.Kubectl, m.Exec
	if healthz == nil {
		healthz = kubeletHealthz
	}
	if kubectl == nil {
		kubectl = kubectlCommand
	}
	if execJSON == nil {
		execJSON = execKubectlJSON
	}

	snap := KubeSnapshot{Distribution: strings.Join(d.Variants, ",")}

	if kubeletExpected(d) {
		ok := true
		if err := healthz(ctx); err != nil {
			ok = false
			snap.KubeletError = err.Error()
		}
		snap.KubeletHealthy = &ok
	}

	if argv, err := kubectl(ctx, d); err == nil {
		if err := m.collectCluster(ctx, execJSON, argv, &snap); err != nil {
			snap.ClusterError = err.Error()
		} else {
			snap.ClusterAccess = true
		}
	}

	switch {
	case snap.KubeletHealthy != nil && !*snap.KubeletHealthy:
		return snap, fmt.Errorf("kubelet not healthy: %s", snap.KubeletError)
	case snap.KubeletHealthy == nil && !snap.ClusterAccess:
		msg := snap.ClusterError
		if msg == "" {
			msg = "no kubelet and no cluster access"
		}
		return snap, fmt.Errorf("kubernetes API not reachable: %s", msg)
	}
	return snap, nil
}

// kubeletExpected: k3s/rke2/microk8s run the kubelet in-process; for
// kubeadm and k0s a separate kubelet process must exist.
func kubeletExpected(d Detection) bool {
	for _, v := range d.Variants {
		if v == "k3s" || v == "rke2" || v == "microk8s" || v == "kubeadm" {
			return true
		}
	}
	for _, e := range d.Evidence {
		if e == "process kubelet" || strings.HasPrefix(e, "service kubelet") {
			return true
		}
	}
	return false
}

func kubeletHealthz(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, kubeletHealthzURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
		return fmt.Errorf("healthz %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// kubectlCommand picks the kubectl invocation for this distribution,
// using the cluster-admin kubeconfig the distribution leaves on its
// control-plane nodes. Returns an error on worker nodes (no kubeconfig).
func kubectlCommand(_ context.Context, d Detection) ([]string, error) {
	type cand struct {
		variant    string
		argv       []string
		kubeconfig string
	}
	cands := []cand{
		{"k3s", []string{"k3s", "kubectl"}, "/etc/rancher/k3s/k3s.yaml"},
		{"rke2", []string{"/var/lib/rancher/rke2/bin/kubectl"}, "/etc/rancher/rke2/rke2.yaml"},
		{"microk8s", []string{"microk8s", "kubectl"}, ""},
		{"k0s", []string{"k0s", "kubectl"}, "/var/lib/k0s/pki/admin.conf"},
		{"kubeadm", []string{"kubectl"}, "/etc/kubernetes/admin.conf"},
		{"", []string{"kubectl"}, "/root/.kube/config"},
	}
	for _, c := range cands {
		if c.variant != "" && !slices.Contains(d.Variants, c.variant) {
			continue
		}
		if c.kubeconfig != "" && !fileExists(c.kubeconfig) {
			continue
		}
		if _, err := LookPath(c.argv[0]); err != nil {
			continue
		}
		argv := append([]string{}, c.argv...)
		if c.kubeconfig != "" {
			argv = append(argv, "--kubeconfig", c.kubeconfig)
		}
		return argv, nil
	}
	return nil, errors.New("no cluster-admin kubeconfig on this host")
}

// execKubectlJSON runs kubectl and stream-decodes its JSON output, so
// large clusters don't need the whole document buffered.
func execKubectlJSON(ctx context.Context, argv []string, out any) error {
	bin, err := LookPath(argv[0])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, kubeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	decErr := json.NewDecoder(stdout).Decode(out)
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > kubeMaxStderrInMsg {
			msg = msg[:kubeMaxStderrInMsg]
		}
		if msg == "" {
			msg = waitErr.Error()
		}
		return errors.New(msg)
	}
	return decErr
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

type kubeNodeList struct {
	Items []struct {
		Metadata struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			Unschedulable bool `json:"unschedulable"`
		} `json:"spec"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			NodeInfo struct {
				KubeletVersion string `json:"kubeletVersion"`
			} `json:"nodeInfo"`
		} `json:"status"`
	} `json:"items"`
}

type kubeContainerStatus struct {
	Ready        bool `json:"ready"`
	RestartCount int  `json:"restartCount"`
	State        struct {
		Waiting *struct {
			Reason string `json:"reason"`
		} `json:"waiting"`
	} `json:"state"`
}

type kubePodList struct {
	Items []struct {
		Metadata struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			Phase      string    `json:"phase"`
			Reason     string    `json:"reason"`
			StartTime  time.Time `json:"startTime"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"conditions"`
			ContainerStatuses     []kubeContainerStatus `json:"containerStatuses"`
			InitContainerStatuses []kubeContainerStatus `json:"initContainerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

func (m *KubernetesMonitor) collectCluster(ctx context.Context,
	execJSON func(context.Context, []string, any) error, argv []string, snap *KubeSnapshot) error {
	hostname, _ := os.Hostname()
	hostname = strings.ToLower(hostname)

	var nodes kubeNodeList
	if err := execJSON(ctx, append(argv, "get", "nodes", "-o", "json", kubeRequestTimeoutF), &nodes); err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	for _, n := range nodes.Items {
		kn := KubeNode{
			Name:           n.Metadata.Name,
			KubeletVersion: n.Status.NodeInfo.KubeletVersion,
			Unschedulable:  n.Spec.Unschedulable,
			Local:          strings.EqualFold(n.Metadata.Name, hostname),
		}
		for label := range n.Metadata.Labels {
			if r, ok := strings.CutPrefix(label, "node-role.kubernetes.io/"); ok && r != "" {
				kn.Roles = append(kn.Roles, r)
			}
		}
		sort.Strings(kn.Roles)
		for _, c := range n.Status.Conditions {
			switch {
			case c.Type == "Ready":
				kn.Ready = c.Status == "True"
			case c.Status == "True":
				kn.Pressure = append(kn.Pressure, c.Type)
			}
		}
		snap.Nodes = append(snap.Nodes, kn)
	}
	sort.Slice(snap.Nodes, func(i, j int) bool { return snap.Nodes[i].Name < snap.Nodes[j].Name })

	var pods kubePodList
	if err := execJSON(ctx, append(argv, "get", "pods", "--all-namespaces", "-o", "json", kubeRequestTimeoutF), &pods); err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	now := time.Now()
	var problems []KubePod
	for _, p := range pods.Items {
		snap.Pods.Total++
		switch p.Status.Phase {
		case "Running":
			snap.Pods.Running++
		case "Pending":
			snap.Pods.Pending++
		case "Succeeded":
			snap.Pods.Succeeded++
		case "Failed":
			snap.Pods.Failed++
		default:
			snap.Pods.Unknown++
		}
		if p.Status.Phase == "Succeeded" {
			continue
		}
		kp := KubePod{
			Namespace: p.Metadata.Namespace,
			Name:      p.Metadata.Name,
			Phase:     p.Status.Phase,
			Node:      p.Spec.NodeName,
		}
		ready := 0
		for _, cs := range p.Status.ContainerStatuses {
			kp.Restarts += cs.RestartCount
			if cs.Ready {
				ready++
			}
			if w := cs.State.Waiting; w != nil && kp.Reason == "" && slices.Contains(kubeBadWaiting, w.Reason) {
				kp.Reason = w.Reason
			}
		}
		for _, cs := range p.Status.InitContainerStatuses {
			if w := cs.State.Waiting; w != nil && kp.Reason == "" && slices.Contains(kubeBadWaiting, w.Reason) {
				kp.Reason = "Init:" + w.Reason
			}
		}
		kp.Ready = fmt.Sprintf("%d/%d", ready, len(p.Status.ContainerStatuses))
		if kp.Reason == "" {
			switch p.Status.Phase {
			case "Failed":
				kp.Reason = p.Status.Reason
				if kp.Reason == "" {
					kp.Reason = "Failed"
				}
			case "Unknown":
				kp.Reason = "Unknown"
			case "Pending":
				if !p.Status.StartTime.IsZero() && now.Sub(p.Status.StartTime) < kubePendingTooLong {
					break
				}
				for _, c := range p.Status.Conditions {
					if c.Type == "PodScheduled" && c.Status == "False" {
						kp.Reason = c.Reason // usually "Unschedulable"
					}
				}
				if kp.Reason == "" && !p.Status.StartTime.IsZero() {
					kp.Reason = "PendingTooLong"
				}
			}
		}
		if kp.Reason != "" || kp.Restarts > 0 {
			problems = append(problems, kp)
		}
	}
	// Problem states first, then the most-restarted pods.
	sort.SliceStable(problems, func(i, j int) bool {
		pi, pj := problems[i].Reason != "", problems[j].Reason != ""
		if pi != pj {
			return pi
		}
		if problems[i].Restarts != problems[j].Restarts {
			return problems[i].Restarts > problems[j].Restarts
		}
		return problems[i].Namespace+"/"+problems[i].Name < problems[j].Namespace+"/"+problems[j].Name
	})
	if len(problems) > kubeMaxProblemPods {
		problems = problems[:kubeMaxProblemPods]
		snap.Truncated = true
	}
	snap.ProblemPods = problems
	return nil
}

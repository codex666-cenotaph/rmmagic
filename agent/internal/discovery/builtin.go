package discovery

// BuiltinRules returns the detection rules compiled into the agent. To
// support new software, append a Rule here (and, if it needs telemetry
// beyond installed/active, register a Monitor with the same name as the
// rule's Monitor field). Endpoint-local rules can also be added without
// a new agent build — see LoadRuleDir.
func BuiltinRules() []Rule {
	return []Rule{
		{
			Name:        "docker",
			DisplayName: "Docker Engine",
			Category:    "container_runtime",
			OS:          []string{"linux"},
			Installed: []Probe{
				{Type: ProbeBinary, Target: "dockerd"},
				{Type: ProbeBinary, Target: "docker"},
				{Type: ProbeService, Target: "docker"},
			},
			Active: []Probe{
				{Type: ProbeSocket, Target: "/var/run/docker.sock"},
				{Type: ProbeSocket, Target: "/run/docker.sock"},
				{Type: ProbeService, Target: "docker", State: "running"},
			},
			Version: []VersionProbe{
				{Command: []string{"docker", "version", "--format", "{{.Server.Version}}"}, Pattern: `^\s*([0-9][^\s]*)`},
				{Command: []string{"dockerd", "--version"}, Pattern: `version ([0-9][^\s,]*)`},
				{Command: []string{"docker", "--version"}, Pattern: `version ([0-9][^\s,]*)`},
			},
			Monitor: "docker",
		},
		{
			// Detection only on Windows: the monitor speaks to the Engine
			// API over a unix socket, which Windows hosts don't expose.
			Name:        "docker",
			DisplayName: "Docker Engine",
			Category:    "container_runtime",
			OS:          []string{"windows"},
			Installed: []Probe{
				{Type: ProbeService, Target: "docker"},
				{Type: ProbeService, Target: "com.docker.service", Variant: "docker-desktop"},
				{Type: ProbeBinary, Target: "docker.exe"},
			},
			Active: []Probe{
				{Type: ProbeService, Target: "docker", State: "running"},
				{Type: ProbeService, Target: "com.docker.service", State: "running", Variant: "docker-desktop"},
			},
			Version: []VersionProbe{
				{Command: []string{"docker.exe", "--version"}, Pattern: `version ([0-9][^\s,]*)`},
			},
		},
		{
			Name:        "kubernetes",
			DisplayName: "Kubernetes",
			Category:    "orchestrator",
			OS:          []string{"linux"},
			Installed: []Probe{
				{Type: ProbeBinary, Target: "kubelet", Variant: "kubeadm"},
				{Type: ProbeFile, Target: "/etc/kubernetes/kubelet.conf", Variant: "kubeadm"},
				{Type: ProbeBinary, Target: "k3s", Variant: "k3s"},
				{Type: ProbeFile, Target: "/etc/rancher/rke2/config.yaml", Variant: "rke2"},
				{Type: ProbeBinary, Target: "rke2", Variant: "rke2"},
				{Type: ProbeBinary, Target: "microk8s", Variant: "microk8s"},
				{Type: ProbeBinary, Target: "k0s", Variant: "k0s"},
			},
			Active: []Probe{
				{Type: ProbeService, Target: "kubelet", State: "running", Variant: "kubeadm"},
				{Type: ProbeService, Target: "k3s", State: "running", Variant: "k3s"},
				{Type: ProbeService, Target: "k3s-agent", State: "running", Variant: "k3s"},
				{Type: ProbeService, Target: "rke2-server", State: "running", Variant: "rke2"},
				{Type: ProbeService, Target: "rke2-agent", State: "running", Variant: "rke2"},
				{Type: ProbeService, Target: "snap.microk8s.daemon-kubelite", State: "running", Variant: "microk8s"},
				{Type: ProbeService, Target: "k0scontroller", State: "running", Variant: "k0s"},
				{Type: ProbeService, Target: "k0sworker", State: "running", Variant: "k0s"},
				// Catch-all for kubelets started some other way.
				{Type: ProbeProcess, Target: "kubelet"},
			},
			Version: []VersionProbe{
				{Command: []string{"kubelet", "--version"}, Pattern: `Kubernetes (v[0-9][^\s]*)`},
				{Command: []string{"k3s", "--version"}, Pattern: `k3s version (v[0-9][^\s]*)`},
				{Command: []string{"rke2", "--version"}, Pattern: `rke2 version (v[0-9][^\s]*)`},
				{Command: []string{"k0s", "version"}, Pattern: `(v[0-9][^\s]*)`},
				{Command: []string{"microk8s", "version"}, Pattern: `MicroK8s (v[0-9][^\s]*)`},
			},
			Monitor: "kubernetes",
		},
	}
}

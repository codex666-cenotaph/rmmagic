package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

func init() { RegisterMonitor(&DockerMonitor{}) }

const (
	// Caps keep one snapshot bounded on hosts running hundreds of
	// containers: everything is listed, but only the first N are
	// inspected / sampled for resource usage.
	dockerMaxContainers  = 250
	dockerMaxStats       = 100
	dockerStatsParallel  = 8
	dockerMaxResponse    = 16 << 20
	dockerRequestTimeout = 20 * time.Second
)

// DockerMonitor reads container state from the Docker Engine API over
// its unix socket.
type DockerMonitor struct {
	// Socket overrides the socket path (tests); empty = auto-detect.
	Socket string
}

func (m *DockerMonitor) Name() string { return "docker" }

// DockerSnapshot is what the monitor uploads.
type DockerSnapshot struct {
	Daemon     DockerDaemon      `json:"daemon"`
	Containers []DockerContainer `json:"containers"`
	// Truncated is set when the host has more containers than the caps.
	Truncated bool `json:"truncated,omitempty"`
}

type DockerDaemon struct {
	Version           string `json:"version"`
	APIVersion        string `json:"api_version"`
	StorageDriver     string `json:"storage_driver,omitempty"`
	ContainersTotal   int    `json:"containers_total"`
	ContainersRunning int    `json:"containers_running"`
	ContainersPaused  int    `json:"containers_paused"`
	ContainersStopped int    `json:"containers_stopped"`
	Images            int    `json:"images"`
	SwarmState        string `json:"swarm_state,omitempty"`
}

type DockerContainer struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Image          string  `json:"image"`
	State          string  `json:"state"`            // running, exited, restarting, paused, dead, created
	Status         string  `json:"status"`           // human text, e.g. "Up 2 hours (healthy)"
	Health         string  `json:"health,omitempty"` // healthy, unhealthy, starting
	ExitCode       int     `json:"exit_code"`
	OOMKilled      bool    `json:"oom_killed,omitempty"`
	RestartCount   int     `json:"restart_count"`
	RestartPolicy  string  `json:"restart_policy,omitempty"` // no, always, unless-stopped, on-failure
	ComposeProject string  `json:"compose_project,omitempty"`
	ComposeService string  `json:"compose_service,omitempty"`
	StartedAt      string  `json:"started_at,omitempty"`
	CPUPct         float64 `json:"cpu_pct,omitempty"`
	MemUsed        uint64  `json:"mem_used,omitempty"`
	MemLimit       uint64  `json:"mem_limit,omitempty"`
}

func (m *DockerMonitor) socket() (string, error) {
	if m.Socket != "" {
		return m.Socket, nil
	}
	if h := os.Getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
		return strings.TrimPrefix(h, "unix://"), nil
	}
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock"} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("docker daemon not reachable: no socket at /var/run/docker.sock")
}

type dockerClient struct{ http *http.Client }

func newDockerClient(sock string) *dockerClient {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		MaxIdleConnsPerHost: dockerStatsParallel,
	}
	return &dockerClient{http: &http.Client{Transport: tr, Timeout: dockerRequestTimeout}}
}

func (c *dockerClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, dockerMaxResponse)).Decode(out)
}

// Collect returns an error only when the daemon itself can't be
// reached — that is the "Docker is down" signal. Per-container failures
// just leave fields empty.
func (m *DockerMonitor) Collect(ctx context.Context, _ Detection) (any, error) {
	sock, err := m.socket()
	if err != nil {
		return nil, err
	}
	c := newDockerClient(sock)
	defer c.http.CloseIdleConnections()

	var ver struct {
		Version    string `json:"Version"`
		APIVersion string `json:"ApiVersion"`
	}
	if err := c.get(ctx, "/version", &ver); err != nil {
		return nil, fmt.Errorf("docker daemon not reachable: %w", err)
	}
	snap := DockerSnapshot{
		Daemon:     DockerDaemon{Version: ver.Version, APIVersion: ver.APIVersion},
		Containers: []DockerContainer{},
	}

	var info struct {
		Containers        int    `json:"Containers"`
		ContainersRunning int    `json:"ContainersRunning"`
		ContainersPaused  int    `json:"ContainersPaused"`
		ContainersStopped int    `json:"ContainersStopped"`
		Images            int    `json:"Images"`
		Driver            string `json:"Driver"`
		Swarm             struct {
			LocalNodeState string `json:"LocalNodeState"`
		} `json:"Swarm"`
	}
	if err := c.get(ctx, "/info", &info); err == nil {
		snap.Daemon.ContainersTotal = info.Containers
		snap.Daemon.ContainersRunning = info.ContainersRunning
		snap.Daemon.ContainersPaused = info.ContainersPaused
		snap.Daemon.ContainersStopped = info.ContainersStopped
		snap.Daemon.Images = info.Images
		snap.Daemon.StorageDriver = info.Driver
		if s := info.Swarm.LocalNodeState; s != "" && s != "inactive" {
			snap.Daemon.SwarmState = s
		}
	}

	var list []dockerListItem
	if err := c.get(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, fmt.Errorf("docker daemon not reachable: %w", err)
	}
	// Stable order: running first, then by name, so truncation drops
	// stopped containers before live ones.
	sort.SliceStable(list, func(i, j int) bool {
		ri, rj := list[i].State == "running", list[j].State == "running"
		if ri != rj {
			return ri
		}
		return containerName(list[i].Names) < containerName(list[j].Names)
	})
	if len(list) > dockerMaxContainers {
		list = list[:dockerMaxContainers]
		snap.Truncated = true
	}

	for _, it := range list {
		ct := DockerContainer{
			ID:             shortID(it.ID),
			Name:           containerName(it.Names),
			Image:          it.Image,
			State:          it.State,
			Status:         it.Status,
			Health:         healthFromStatus(it.Status),
			ComposeProject: it.Labels["com.docker.compose.project"],
			ComposeService: it.Labels["com.docker.compose.service"],
		}
		var insp struct {
			RestartCount int `json:"RestartCount"`
			State        struct {
				ExitCode  int    `json:"ExitCode"`
				OOMKilled bool   `json:"OOMKilled"`
				StartedAt string `json:"StartedAt"`
				Health    *struct {
					Status string `json:"Status"`
				} `json:"Health"`
			} `json:"State"`
			HostConfig struct {
				RestartPolicy struct {
					Name string `json:"Name"`
				} `json:"RestartPolicy"`
			} `json:"HostConfig"`
		}
		if err := c.get(ctx, "/containers/"+it.ID+"/json", &insp); err == nil {
			ct.RestartCount = insp.RestartCount
			ct.ExitCode = insp.State.ExitCode
			ct.OOMKilled = insp.State.OOMKilled
			if !strings.HasPrefix(insp.State.StartedAt, "0001-") {
				ct.StartedAt = insp.State.StartedAt
			}
			if insp.State.Health != nil && insp.State.Health.Status != "" {
				ct.Health = insp.State.Health.Status
			}
			ct.RestartPolicy = insp.HostConfig.RestartPolicy.Name
		}
		snap.Containers = append(snap.Containers, ct)
	}

	c.fillStats(ctx, list, snap.Containers)
	return snap, nil
}

// fillStats samples CPU and memory for running containers, in parallel.
// Each stats call blocks ~1s server-side (it needs two CPU readings).
func (c *dockerClient) fillStats(ctx context.Context, list []dockerListItem, out []DockerContainer) {
	sem := make(chan struct{}, dockerStatsParallel)
	var wg sync.WaitGroup
	sampled := 0
	for i := range list {
		if list[i].State != "running" || sampled >= dockerMaxStats {
			continue
		}
		sampled++
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			var st dockerStats
			if err := c.get(ctx, "/containers/"+list[i].ID+"/stats?stream=false", &st); err != nil {
				return
			}
			out[i].CPUPct, out[i].MemUsed, out[i].MemLimit = st.compute()
		}(i)
	}
	wg.Wait()
}

type dockerListItem struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type dockerCPU struct {
	CPUUsage struct {
		TotalUsage  uint64   `json:"total_usage"`
		PercpuUsage []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	SystemUsage uint64 `json:"system_cpu_usage"`
	OnlineCPUs  int    `json:"online_cpus"`
}

type dockerStats struct {
	CPU    dockerCPU `json:"cpu_stats"`
	PreCPU dockerCPU `json:"precpu_stats"`
	Memory struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

// compute mirrors `docker stats`: CPU% relative to one core (so a busy
// 4-core container can show 400%), memory excluding page cache.
func (s dockerStats) compute() (cpuPct float64, memUsed, memLimit uint64) {
	cpuDelta := float64(s.CPU.CPUUsage.TotalUsage) - float64(s.PreCPU.CPUUsage.TotalUsage)
	sysDelta := float64(s.CPU.SystemUsage) - float64(s.PreCPU.SystemUsage)
	cpus := s.CPU.OnlineCPUs
	if cpus == 0 {
		cpus = len(s.CPU.CPUUsage.PercpuUsage)
	}
	if cpus == 0 {
		cpus = 1
	}
	if cpuDelta > 0 && sysDelta > 0 {
		cpuPct = cpuDelta / sysDelta * float64(cpus) * 100
	}
	memUsed = s.Memory.Usage
	// cgroup v2 reports inactive_file, v1 reports cache.
	if v, ok := s.Memory.Stats["inactive_file"]; ok && v < memUsed {
		memUsed -= v
	} else if v, ok := s.Memory.Stats["total_inactive_file"]; ok && v < memUsed {
		memUsed -= v
	} else if v, ok := s.Memory.Stats["cache"]; ok && v < memUsed {
		memUsed -= v
	}
	return cpuPct, memUsed, s.Memory.Limit
}

func containerName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// healthFromStatus parses the "(healthy)" suffix docker puts in the
// list Status; the inspect call refines it when available.
func healthFromStatus(status string) string {
	switch {
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return ""
}

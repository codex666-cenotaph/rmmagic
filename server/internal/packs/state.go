package packs

import (
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// DeviceState is everything Evaluate needs about one device: what the
// policy evaluator used (the former alerts.DeviceState) plus what packs
// add (OS, agent-side detection results, script monitor results). The
// worker's evalState builds it.
//
// Freshness is decided by the worker, as before: stats fields only count
// when HasRecentStats is true, Services only when ServicesFresh is true,
// monitor snapshots are nil when stale. Stale data is never evaluated —
// neither to fire nor to resolve.
type DeviceState struct {
	DeviceID   uuid.UUID
	Hostname   string
	OS         string // linux, windows, darwin; "" unknown
	LastSeenAt *time.Time

	HasRecentStats bool
	AvgCPUPct      float64 // average over the evaluation window
	MemUsedPct     float64 // latest sample
	Disks          []DiskUsage

	ServicesFresh bool
	Services      map[string]string // unit name -> substate (running, exited, failed, ...)

	Software SoftwareState

	// Hardware is the BMC snapshot linked to the device; nil when the
	// device has no BMC target.
	Hardware *HardwareState

	// Detections holds agent-side probe results (file, registry,
	// process, script) keyed by ProbeKey(packID, index). Absent = not
	// reported (unknown). Filled by the worker from what the agent
	// reported (docs/PACKS.md "Agent phase").
	Detections map[string]bool

	// ScriptResults holds the latest script monitor results keyed by
	// MonitorKey(packID, monitorID), from what the agent reported.
	ScriptResults map[string]ScriptResult

	// Facts are what the server knows about the machine from inventory
	// and OS update scans, for the os_name, chassis and device_role
	// probes (tags.go).
	Facts DeviceFacts
}

// DeviceFacts are inventory facts about a device. Empty fields are
// unknown (no inventory yet, or an agent too old to report them).
type DeviceFacts struct {
	// OSName is the OS product name: the inventory platform
	// ("Microsoft Windows Server 2022 Datacenter", "ubuntu 22.04") or,
	// without inventory, the name an OS update scan reported.
	OSName string
	// ProductType is the Windows product type (registry
	// ProductOptions\ProductType): WinNT (client), ServerNT, LanmanNT
	// (domain controller). Reported by agents from 0.1.1 builds with
	// automatic tags; "" otherwise.
	ProductType string
	// ChassisType is the SMBIOS chassis type number as text ("10"),
	// Linux agents with automatic tags; "" otherwise.
	ChassisType string
	// Virtualization is the hypervisor role gopsutil reports: "guest",
	// "host" or "".
	Virtualization string
	// Graphical: Linux default systemd target is graphical.target
	// (someone works at the machine); nil unknown.
	Graphical *bool
	// DetectedClass is what the last OS update scan reported: "server",
	// "workstation" or "" (Windows InstallationType; Linux graphical
	// target, the same test as Graphical).
	DetectedClass string
	// SystemModel is the DMI product name ("ThinkPad T14 Gen 3").
	SystemModel string
}

// DiskUsage is the latest reported usage of one mount.
type DiskUsage struct {
	Mount string
	Used  int64
	Total int64
}

// ScriptResult is the last run of one script monitor on a device.
type ScriptResult struct {
	CollectedAt time.Time
	// Error non-empty: the script failed (non-zero exit, timeout,
	// unparseable output). Its rules are unknown until it succeeds.
	Error  string
	Output MonitorOutput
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

// MonitorState is a fresh monitor snapshot. Error non-empty means the
// agent's monitor reported the software as unhealthy.
type MonitorState[T any] struct {
	Error string
	Data  T
}

// DockerData is the wire shape of the agent's docker monitor.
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

// KubeData is the wire shape of the agent's kubernetes monitor.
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

// HardwareState is the latest BMC snapshot linked to the device.
type HardwareState struct {
	TargetName  string
	Error       string
	CollectedAt time.Time
	Data        hardware.Snapshot
}

// ProbeKey identifies an agent-side detection probe result.
func ProbeKey(packID string, index int) string {
	return packID + "#" + strconv.Itoa(index)
}

// MonitorKey identifies a script monitor result.
func MonitorKey(packID, monitorID string) string {
	return packID + "/" + monitorID
}

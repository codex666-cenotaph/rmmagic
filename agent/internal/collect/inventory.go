package collect

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/platform"
)

type HardwareDisk struct {
	Device string `json:"device"`
	Mount  string `json:"mount"`
	FSType string `json:"fstype"`
	Total  int64  `json:"total"`
}

type HardwareNIC struct {
	Name string   `json:"name"`
	MAC  string   `json:"mac"`
	IPs  []string `json:"ips"`
}

type Hardware struct {
	Hostname        string         `json:"hostname"`
	Platform        string         `json:"platform"`
	PlatformVersion string         `json:"platform_version"`
	KernelVersion   string         `json:"kernel_version"`
	Virtualization  string         `json:"virtualization,omitempty"`
	CPUModel        string         `json:"cpu_model"`
	CPUCores        int            `json:"cpu_cores"`
	MemTotal        int64          `json:"mem_total"`
	Disks           []HardwareDisk `json:"disks"`
	NICs            []HardwareNIC  `json:"nics"`
	// Machine identity. The server links the device to its BMC (out-of-
	// band hardware monitoring) by serial number / SMBIOS UUID, and uses
	// the machine id to keep hardware collectors off cloud servers.
	SystemVendor string `json:"system_vendor,omitempty"`
	SystemModel  string `json:"system_model,omitempty"`
	SystemSerial string `json:"system_serial,omitempty"`
	SystemUUID   string `json:"system_uuid,omitempty"`
	MachineID    string `json:"machine_id,omitempty"`
	// Role facts for the server's automatic server/workstation tags
	// (docs/PACKS.md "Server or workstation"). Older servers ignore them.
	// ProductType: Windows WinNT (client) / ServerNT / LanmanNT (domain
	// controller). ChassisType: the SMBIOS chassis type number (Linux
	// DMI). Graphical: Linux systemd default target is graphical.target;
	// absent when there is no systemd default target to read.
	ProductType string `json:"product_type,omitempty"`
	ChassisType string `json:"chassis_type,omitempty"`
	Graphical   *bool  `json:"graphical,omitempty"`
}

// Package and Service inventory comes from the OS-specific collectors in
// internal/platform; aliases keep the wire shapes defined in one place.
type (
	Package = platform.Package
	Service = platform.Service
)

// CollectHardware assembles the hardware snapshot (gopsutil: portable
// across linux/windows/darwin).
func CollectHardware(ctx context.Context) (Hardware, error) {
	var hw Hardware

	if info, err := host.InfoWithContext(ctx); err == nil {
		hw.Hostname = info.Hostname
		hw.Platform = info.Platform
		hw.PlatformVersion = info.PlatformVersion
		hw.KernelVersion = info.KernelVersion
		hw.Virtualization = info.VirtualizationRole
		hw.ProductType = productType(info.PlatformFamily)
	}

	if cpuInfos, err := cpu.InfoWithContext(ctx); err == nil && len(cpuInfos) > 0 {
		hw.CPUModel = cpuInfos[0].ModelName
		for _, c := range cpuInfos {
			hw.CPUCores += int(c.Cores)
		}
	}
	if hw.CPUCores == 0 {
		hw.CPUCores = runtime.NumCPU()
	}

	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		hw.MemTotal = int64(vm.Total)
	}

	if parts, err := disk.PartitionsWithContext(ctx, false); err == nil {
		seen := map[string]bool{}
		for _, p := range parts {
			if seen[p.Mountpoint] {
				continue
			}
			seen[p.Mountpoint] = true
			if u, err := disk.UsageWithContext(ctx, p.Mountpoint); err == nil && u.Total > 0 {
				hw.Disks = append(hw.Disks, HardwareDisk{
					Device: p.Device, Mount: p.Mountpoint,
					FSType: p.Fstype, Total: int64(u.Total),
				})
			}
		}
	}
	if hw.Disks == nil {
		hw.Disks = []HardwareDisk{}
	}

	if ifaces, err := gnet.InterfacesWithContext(ctx); err == nil {
		for _, iface := range ifaces {
			if iface.HardwareAddr == "" {
				continue
			}
			nic := HardwareNIC{Name: iface.Name, MAC: iface.HardwareAddr}
			for _, addr := range iface.Addrs {
				nic.IPs = append(nic.IPs, addr.Addr)
			}
			if nic.IPs == nil {
				nic.IPs = []string{}
			}
			hw.NICs = append(hw.NICs, nic)
		}
	}
	if hw.NICs == nil {
		hw.NICs = []HardwareNIC{}
	}

	readIdentity(&hw, "/")
	return hw, nil
}

// readIdentity fills the machine identity from DMI (sysfs; the serial
// and UUID files are root-only, which the agent is) and machine-id.
// Missing files (other OSes, containers) leave the fields empty. root
// is "/" outside tests.
func readIdentity(hw *Hardware, root string) {
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return ""
		}
		v := strings.TrimSpace(string(b))
		if len(v) > 128 || !utf8.ValidString(v) {
			return ""
		}
		return v
	}
	hw.SystemVendor = read("sys/class/dmi/id/sys_vendor")
	hw.SystemModel = read("sys/class/dmi/id/product_name")
	hw.SystemSerial = read("sys/class/dmi/id/product_serial")
	hw.SystemUUID = strings.ToLower(read("sys/class/dmi/id/product_uuid"))
	hw.MachineID = read("etc/machine-id")
	if t := read("sys/class/dmi/id/chassis_type"); t != "" && len(t) <= 3 {
		hw.ChassisType = t
	}
	hw.Graphical = graphicalTarget(root)
}

// productType maps gopsutil's Windows platform family (from
// RtlGetVersion's product type) to the registry ProductType names.
func productType(family string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	switch family {
	case "Standalone Workstation":
		return "WinNT"
	case "Server":
		return "ServerNT"
	case "Server (Domain Controller)":
		return "LanmanNT"
	}
	return ""
}

// graphicalTarget reports whether systemd's default target is
// graphical.target (the same test the OS update scan uses), from the
// default.target link: /etc overrides the distribution's default. nil
// when neither exists (not systemd, other OSes).
func graphicalTarget(root string) *bool {
	for _, rel := range []string{"etc/systemd/system/default.target", "lib/systemd/system/default.target",
		"usr/lib/systemd/system/default.target"} {
		dst, err := os.Readlink(filepath.Join(root, rel))
		if err != nil {
			continue // missing, or not a link to a named target
		}
		g := filepath.Base(dst) == "graphical.target"
		return &g
	}
	return nil
}

// CollectPackages reports installed software via the OS-specific collector
// (dpkg/rpm on Linux; registry on Windows when that phase lands).
func CollectPackages(ctx context.Context) ([]Package, error) {
	return platform.CollectPackages(ctx)
}

// CollectServices reports system services via the OS-specific collector
// (systemd on Linux; SCM on Windows when that phase lands).
func CollectServices(ctx context.Context) ([]Service, error) {
	return platform.CollectServices(ctx)
}

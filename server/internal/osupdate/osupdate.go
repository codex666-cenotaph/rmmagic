// Package osupdate scans for and installs operating system updates and
// upgrades on Windows, Linux and macOS devices.
//
// Like agent upgrades and CloudManager tasks, every host-side step is a
// server-built script job (kind 'os_update'): the script snapshot travels
// in the job, so every agent already deployed can run it, with no agent
// rebuild. The scripts use each platform's own update source:
//
//	windows  the Windows Update Agent (as Settings / WSUS do)
//	linux    apt, dnf, yum or zypper
//	darwin   softwareupdate(8)
//
// They report back as "OSU key=value" lines in the job output, which
// ApplyResult parses into the device's OS status (device_os_status).
package osupdate

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed os-update-linux.sh
var linuxScript string

//go:embed os-update-darwin.sh
var darwinScript string

//go:embed os-update-windows.cmd
var windowsScript string

// Actions an os_update job performs.
const (
	ActionScan    = "scan"
	ActionInstall = "install"
	// ActionReboot restarts the device (a minute after reporting back).
	ActionReboot = "reboot"
)

// Include values: which updates an install takes.
const (
	IncludeAll      = "all"
	IncludeSecurity = "security"
)

// Reboot values: whether an install restarts the device afterwards.
const (
	RebootNever      = "never"
	RebootIfRequired = "if_required"
	RebootAlways     = "always"
)

// Job timing. A scan only queries the update source; an install downloads
// and applies (a Windows cumulative or feature update, a macOS point
// release or an Ubuntu release upgrade can take well over an hour).
const (
	ScanTimeoutS    = 1800
	InstallTimeoutS = 4 * 3600
	// ScanExpiry is how long a scan waits for an offline device.
	ScanExpiry = 12 * time.Hour
	// ManualInstallExpiry is how long a manually started install waits for
	// an offline device.
	ManualInstallExpiry = 24 * time.Hour
	// RebootTimeoutS bounds a restart request; it only schedules the restart.
	RebootTimeoutS = 300
	// RebootExpiry is how long a restart waits for an offline device. Kept
	// short so a device that comes back hours later isn't restarted
	// unexpectedly.
	RebootExpiry = 10 * time.Minute
)

// Supported reports whether OS updates are managed on goos.
func Supported(goos string) bool {
	_, _, ok := Script(goos)
	return ok
}

// Script returns the job language and body for goos, or ok=false when the
// platform has no OS update support.
func Script(goos string) (language, body string, ok bool) {
	switch goos {
	case "linux":
		return "bash", linuxScript, true
	case "darwin":
		return "bash", darwinScript, true
	case "windows":
		// cmd.exe reads batch files most reliably with CRLF line endings.
		body := strings.ReplaceAll(strings.ReplaceAll(windowsScript, "\r\n", "\n"), "\n", "\r\n")
		return "batch", body, true
	}
	return "", "", false
}

// Params is what an os_update job does. It travels as the job's parameters
// (RMM_PARAM_* in the script's environment).
type Params struct {
	Action string // scan | install | reboot
	// Install only:
	Include      string // all | security
	AllowUpgrade bool   // also feature / major-version upgrades
	Reboot       string // never | if_required | always
}

// ValidInclude / ValidReboot check request values.
func ValidInclude(s string) bool { return s == IncludeAll || s == IncludeSecurity }
func ValidReboot(s string) bool {
	return s == RebootNever || s == RebootIfRequired || s == RebootAlways
}

// JSON encodes the job parameters.
func (p Params) JSON() json.RawMessage {
	m := map[string]string{"ACTION": p.Action}
	if p.Action == ActionInstall {
		m["INCLUDE"] = p.Include
		m["REBOOT"] = p.Reboot
		m["UPGRADE"] = "0"
		if p.AllowUpgrade {
			m["UPGRADE"] = "1"
		}
	}
	b, _ := json.Marshal(m)
	return b
}

// ParseParams decodes job parameters written by JSON.
func ParseParams(raw json.RawMessage) Params {
	var m map[string]string
	_ = json.Unmarshal(raw, &m)
	return Params{
		Action:       m["ACTION"],
		Include:      m["INCLUDE"],
		AllowUpgrade: m["UPGRADE"] == "1",
		Reboot:       m["REBOOT"],
	}
}

// Update is one pending update as reported by the device.
type Update struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Version  string `json:"version,omitempty"`
	Current  string `json:"current,omitempty"`
	Security bool   `json:"security"`
	// security | critical | definitions | rollup | update | upgrade
	Category string `json:"category"`
	Reboot   bool   `json:"reboot"`
}

// Result is the parsed output of an os_update job.
type Result struct {
	OSName    string
	OSVersion string
	OSBuild   string
	Class     string // server | workstation | ""
	Source    string
	// Scanned is true when the output holds a complete scan.
	Scanned          bool
	LatestVersion    string
	UpgradeAvailable bool
	Pending          int
	Security         int
	RebootRequired   bool
	Updates          []Update
	Error            string

	// Install runs only.
	InstallStatus string // ok | failed | ""
	Installed     int
	Rebooting     bool
}

// maxUpdates caps the stored update list (a long-neglected Linux host can
// have thousands of pending packages).
const maxUpdates = 2000

// Parse reads the "OSU key=value" lines of a job's output. Scalars take
// their last value; the update list restarts at every scan_begin, so an
// install run (scan, install, scan) keeps the list from after the install.
func Parse(output string) Result {
	var r Result
	pendingSeen := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		rest, ok := strings.CutPrefix(line, "OSU ")
		if !ok {
			continue
		}
		key, val, ok := strings.Cut(rest, "=")
		if !ok {
			continue
		}
		switch key {
		case "os_name":
			r.OSName = clip(val, 200)
		case "os_version":
			r.OSVersion = clip(val, 100)
		case "os_build":
			r.OSBuild = clip(val, 100)
		case "class":
			if val == "server" || val == "workstation" {
				r.Class = val
			}
		case "source":
			r.Source = clip(val, 40)
		case "scan_begin":
			r.Updates = nil
			r.LatestVersion = ""
			r.UpgradeAvailable = false
		case "update":
			if len(r.Updates) < maxUpdates {
				r.Updates = append(r.Updates, parseUpdate(val))
			}
		case "latest_version":
			r.LatestVersion = clip(val, 100)
		case "upgrade_available":
			r.UpgradeAvailable = val == "1"
		case "pending":
			r.Pending = atoi(val)
			pendingSeen = true
		case "security":
			r.Security = atoi(val)
		case "reboot_required":
			r.RebootRequired = val == "1"
		case "error":
			r.Error = clip(val, 1000)
		case "installed":
			r.Installed = atoi(val)
		case "install_status":
			r.InstallStatus = clip(val, 20)
		case "rebooting":
			r.Rebooting = val == "1"
		}
	}
	r.Scanned = pendingSeen
	return r
}

func parseUpdate(val string) Update {
	f := strings.Split(val, "\t")
	get := func(i int) string {
		if i < len(f) {
			return strings.TrimSpace(f[i])
		}
		return ""
	}
	u := Update{
		ID:       clip(get(0), 200),
		Title:    clip(get(1), 300),
		Version:  clip(get(2), 100),
		Current:  clip(get(3), 100),
		Security: get(4) == "1",
		Category: clip(get(5), 20),
		Reboot:   get(6) == "1",
	}
	if u.Title == "" {
		u.Title = u.ID
	}
	if u.Category == "" {
		u.Category = "update"
	}
	// Definition updates are never security (see os-update-windows.cmd).
	if u.Category == "definitions" {
		u.Security = false
	}
	return u
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	if n < 0 {
		return 0
	}
	return n
}

// clip trims s and cuts it to at most n bytes without splitting a
// character; invalid UTF-8 (which Postgres rejects) is replaced.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

//go:build linux

package platform

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultStateDir is where the device identity and command journal live.
func DefaultStateDir() string { return "/var/lib/rmmagent" }

// HardenStateDir is a no-op on Linux; directory permissions are set by the
// package installer (nfpm) via the 0700 mode on /var/lib/rmmagent.
func HardenStateDir(_ string) error { return nil }

// CollectPackages collects installed packages: dpkg or rpm (whichever the
// host uses), plus snaps and flatpak applications. Returns an empty slice
// (not an error) when no package manager is found.
func CollectPackages(ctx context.Context) ([]Package, error) {
	pkgs, err := collectDpkg(ctx)
	if err != nil {
		if pkgs, err = collectRPM(ctx); err != nil {
			pkgs = []Package{}
		}
	}
	pkgs = append(pkgs, collectSnaps(ctx)...)
	pkgs = append(pkgs, collectFlatpaks(ctx)...)
	return pkgs, nil
}

// dpkgInfoDir holds one <package>.list file per installed package; its
// modification time is when the package was last installed or upgraded.
var dpkgInfoDir = "/var/lib/dpkg/info"

func collectDpkg(ctx context.Context) ([]Package, error) {
	out, err := exec.CommandContext(ctx, "dpkg-query", "-W",
		"-f=${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\t${Maintainer}\t${Section}\n").Output()
	if err != nil {
		return nil, err
	}
	// Keep installed packages only ("ii", or "hi" when held); dpkg also
	// lists removed ones whose config files remain ("rc").
	var kept bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		status, rest, ok := strings.Cut(sc.Text(), "\t")
		if !ok || len(status) < 2 || status[1] != 'i' {
			continue
		}
		kept.WriteString(rest)
		kept.WriteByte('\n')
	}
	pkgs := parseTSV(kept.Bytes())
	for i := range pkgs {
		pkgs[i].Source = "dpkg"
		pkgs[i].InstalledAt = dpkgInstalled(pkgs[i].Name, pkgs[i].Arch)
	}
	return pkgs, nil
}

func dpkgInstalled(name, arch string) string {
	for _, f := range []string{name + ".list", name + ":" + arch + ".list"} {
		if fi, err := os.Stat(filepath.Join(dpkgInfoDir, f)); err == nil {
			return fi.ModTime().UTC().Format("2006-01-02")
		}
	}
	return ""
}

func collectRPM(ctx context.Context) ([]Package, error) {
	out, err := exec.CommandContext(ctx, "rpm", "-qa", "--qf",
		"%{NAME}\t%{VERSION}-%{RELEASE}\t%{ARCH}\t%{VENDOR}\t%{GROUP}\t%{INSTALLTIME}\n").Output()
	if err != nil {
		return nil, err
	}
	pkgs := parseTSV(out)
	for i := range pkgs {
		pkgs[i].Source = "rpm"
	}
	return pkgs, nil
}

// parseTSV reads "name, version[, arch[, vendor[, category[, installed]]]]"
// lines. installed is a Unix time or a date; "(none)" fields are empty.
func parseTSV(data []byte) []Package {
	var pkgs []Package
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) < 2 || parts[0] == "" {
			continue
		}
		field := func(i int) string {
			if i >= len(parts) || parts[i] == "(none)" {
				return ""
			}
			return strings.TrimSpace(parts[i])
		}
		p := Package{Name: parts[0], Version: parts[1], Arch: field(2), Vendor: cleanVendor(field(3)), Category: field(4)}
		if v := field(5); v != "" {
			if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
				p.InstalledAt = time.Unix(secs, 0).UTC().Format("2006-01-02")
			}
		}
		pkgs = append(pkgs, p)
	}
	if pkgs == nil {
		pkgs = []Package{}
	}
	return pkgs
}

// cleanVendor drops the e-mail address from a maintainer
// ("Ubuntu Developers <ubuntu-devel-discuss@lists.ubuntu.com>").
func cleanVendor(v string) string {
	if i := strings.Index(v, "<"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// collectSnaps lists installed snaps ("snap list": Name Version Rev
// Tracking Publisher Notes). Nothing when snapd isn't there.
func collectSnaps(ctx context.Context) []Package {
	if !have("snap") {
		return nil
	}
	out, err := exec.CommandContext(ctx, "snap", "list").Output()
	if err != nil {
		return nil
	}
	return parseSnapList(out)
}

func parseSnapList(out []byte) []Package {
	var pkgs []Package
	for i, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 5 {
			continue // header or short line
		}
		category := ""
		if len(f) >= 6 && (strings.Contains(f[5], "base") || strings.Contains(f[5], "snapd")) {
			category = "system"
		}
		// Verified publishers carry a check mark ("canonical✓").
		vendor := strings.TrimRight(f[4], "✓*")
		if vendor == "-" {
			vendor = ""
		}
		pkgs = append(pkgs, Package{Name: f[0], Version: f[1], Vendor: vendor, Source: "snap", Category: category})
	}
	return pkgs
}

// collectFlatpaks lists installed flatpak applications (runtimes left
// out). Nothing when flatpak isn't there.
func collectFlatpaks(ctx context.Context) []Package {
	if !have("flatpak") {
		return nil
	}
	out, err := exec.CommandContext(ctx, "flatpak", "list", "--app",
		"--columns=name,version,arch,application").Output()
	if err != nil {
		return nil
	}
	var pkgs []Package
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 4 || f[0] == "" {
			continue
		}
		pkgs = append(pkgs, Package{Name: f[0], Version: f[1], Arch: f[2], Source: "flatpak", Vendor: flatpakVendor(f[3])})
	}
	return pkgs
}

// flatpakVendor guesses the publisher from a reverse-DNS application id
// ("org.mozilla.firefox" -> "mozilla").
func flatpakVendor(appID string) string {
	parts := strings.Split(appID, ".")
	if len(parts) >= 3 {
		return parts[1]
	}
	return ""
}

// InstallPackages installs the named packages with the host package
// manager (apt on Debian/Ubuntu, dnf/yum on RHEL family), returning the
// combined command output. Package names are validated by the caller; the
// manager is invoked non-interactively so jobs never block on a prompt.
func InstallPackages(ctx context.Context, names []string) ([]byte, error) {
	return runPackageManager(ctx, "install", names)
}

// RemovePackages uninstalls the named packages with the host package
// manager, returning the combined command output.
func RemovePackages(ctx context.Context, names []string) ([]byte, error) {
	return runPackageManager(ctx, "remove", names)
}

// errNoPackageManager is returned when neither apt nor dnf/yum is present.
var errNoPackageManager = errors.New("no supported package manager (apt/dnf/yum) found")

// runPackageManager builds and runs the install/remove command for the
// first available manager. apt-get is preferred when present, then dnf,
// then yum, matching collectDpkg/collectRPM precedence.
func runPackageManager(ctx context.Context, op string, names []string) ([]byte, error) {
	if len(names) == 0 {
		return nil, errors.New("no packages specified")
	}
	var argv []string
	switch {
	case have("apt-get"):
		// remove keeps config; the job model treats remove as uninstall.
		argv = append([]string{"apt-get", "-y", op}, names...)
	case have("dnf"):
		argv = append([]string{"dnf", "-y", op}, names...)
	case have("yum"):
		argv = append([]string{"yum", "-y", op}, names...)
	default:
		return nil, errNoPackageManager
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// Non-interactive: apt must never prompt mid-job.
	cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	return cmd.CombinedOutput()
}

func have(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

// CollectServices lists systemd service states. Returns an empty slice
// when systemctl is not available (non-systemd hosts).
func CollectServices(ctx context.Context) ([]Service, error) {
	out, err := exec.CommandContext(ctx, "systemctl",
		"list-units", "--type=service", "--no-pager", "--no-legend", "--all").Output()
	if err != nil {
		return []Service{}, nil
	}
	var svcs []Service
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		// Format: UNIT LOAD ACTIVE SUB DESCRIPTION
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		name := strings.TrimSuffix(fields[0], ".service")
		if name == "" || strings.HasPrefix(name, "●") {
			continue
		}
		// sub-state (4th field): running/exited/failed/dead/...
		svcs = append(svcs, Service{Name: name, State: fields[3]})
	}
	if svcs == nil {
		svcs = []Service{}
	}
	return svcs, nil
}

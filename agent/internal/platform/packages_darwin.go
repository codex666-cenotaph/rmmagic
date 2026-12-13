//go:build darwin

package platform

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// CollectPackages returns the applications macOS knows about (system
// profiler: every .app bundle with its version and signer) and Homebrew
// formulae and casks. Returns an empty slice, never an error.
func CollectPackages(ctx context.Context) ([]Package, error) {
	pkgs := collectMacApps(ctx)
	for _, root := range []string{"/opt/homebrew", "/usr/local"} {
		pkgs = append(pkgs, readBrewDir(filepath.Join(root, "Cellar"), "")...)
		pkgs = append(pkgs, readBrewDir(filepath.Join(root, "Caskroom"), "cask")...)
	}
	if pkgs == nil {
		pkgs = []Package{}
	}
	return pkgs, nil
}

func collectMacApps(ctx context.Context) []Package {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "system_profiler", "-json", "-detailLevel", "mini", "SPApplicationsDataType").Output()
	if err != nil {
		return nil
	}
	return parseMacApps(out)
}

type macApp struct {
	Name         string   `json:"_name"`
	Version      string   `json:"version"`
	Path         string   `json:"path"`
	ObtainedFrom string   `json:"obtained_from"`
	LastModified string   `json:"lastModified"`
	SignedBy     []string `json:"signed_by"`
	Arch         string   `json:"arch_kind"`
}

// parseMacApps reads system_profiler's SPApplicationsDataType JSON.
// Apps under /System, and Apple's own, are marked as system software.
func parseMacApps(out []byte) []Package {
	var doc struct {
		Apps []macApp `json:"SPApplicationsDataType"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	pkgs := make([]Package, 0, len(doc.Apps))
	for _, a := range doc.Apps {
		if a.Name == "" {
			continue
		}
		p := Package{Name: a.Name, Version: a.Version, Source: "app", Vendor: macVendor(a), Arch: macArch(a.Arch)}
		if strings.HasPrefix(a.Path, "/System/") || strings.HasPrefix(a.Path, "/Library/Apple/") || a.ObtainedFrom == "apple" {
			p.Category = "system"
		}
		if t, err := time.Parse(time.RFC3339, a.LastModified); err == nil {
			p.InstalledAt = t.UTC().Format("2006-01-02")
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// macVendor takes the developer from the first signing certificate
// ("Developer ID Application: Google LLC (EQHXZ8M8AV)" -> "Google LLC").
func macVendor(a macApp) string {
	if a.ObtainedFrom == "apple" {
		return "Apple"
	}
	if len(a.SignedBy) == 0 {
		return ""
	}
	v := a.SignedBy[0]
	if _, rest, ok := strings.Cut(v, ": "); ok {
		v = rest
	}
	if i := strings.LastIndex(v, " ("); i > 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

func macArch(kind string) string {
	switch kind {
	case "arch_arm_i64":
		return "universal"
	case "arch_arm":
		return "arm64"
	case "arch_i64":
		return "x86_64"
	}
	return ""
}

// readBrewDir lists <dir>/<name>/<version> (Homebrew's Cellar or
// Caskroom) without running brew, which refuses to run as root.
func readBrewDir(dir, category string) []Package {
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var pkgs []Package
	for _, n := range names {
		if !n.IsDir() || strings.HasPrefix(n.Name(), ".") {
			continue
		}
		versions, err := os.ReadDir(filepath.Join(dir, n.Name()))
		if err != nil {
			continue
		}
		var newest os.DirEntry
		var newestAt time.Time
		for _, v := range versions {
			if !v.IsDir() || strings.HasPrefix(v.Name(), ".") {
				continue
			}
			if fi, err := v.Info(); err == nil && (newest == nil || fi.ModTime().After(newestAt)) {
				newest, newestAt = v, fi.ModTime()
			}
		}
		if newest == nil {
			continue
		}
		pkgs = append(pkgs, Package{
			Name: n.Name(), Version: newest.Name(), Source: "brew", Category: category,
			InstalledAt: newestAt.UTC().Format("2006-01-02"),
		})
	}
	return pkgs
}

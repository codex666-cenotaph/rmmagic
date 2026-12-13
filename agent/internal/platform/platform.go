// Package platform isolates OS-specific agent behaviour behind a small,
// uniform surface (PLAN: "App deployment: apt/dnf job type via
// internal/platform interface — interface cross-platform").
//
// Each OS provides its own implementation file selected by build tags:
//
//	platform_linux.go    dpkg/rpm packages, systemd services, /var/lib state
//	platform_windows.go  stubs today; registry/SCM collectors land next
//	platform_other.go    fallback for other OSes (darwin included)
//	packages_darwin.go   macOS applications and Homebrew packages
//
// Collectors degrade gracefully: on hosts where a source is unavailable
// they return empty slices, never errors, so inventory reporting works the
// same way everywhere.
package platform

// Package is one installed software package or application.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch,omitempty"`
	// Vendor: publisher (Windows), maintainer (dpkg), vendor (rpm), signer
	// (macOS apps), snap publisher.
	Vendor string `json:"vendor,omitempty"`
	// Source names where it was found: dpkg, rpm, snap, flatpak,
	// registry (machine-wide Windows install), registry-user (per-user
	// Windows install), msix (Store / packaged app), app (macOS
	// application), brew.
	Source string `json:"source,omitempty"`
	// Category is the package manager's section or group (dpkg section,
	// rpm group, "system" for macOS apps under /System), used to tell
	// libraries and system packages from applications.
	Category string `json:"category,omitempty"`
	// InstalledAt is the install (or last update) date, YYYY-MM-DD, when
	// the source records one.
	InstalledAt string `json:"installed_at,omitempty"`
}

// Service is one system service and its observed state.
type Service struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

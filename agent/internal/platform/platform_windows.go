//go:build windows

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// InstallPackages is not yet implemented on Windows (a winget/choco backend
// lands in a later phase); package jobs report this as a failure.
func InstallPackages(_ context.Context, _ []string) ([]byte, error) {
	return nil, errors.New("package management is not yet supported on Windows")
}

// RemovePackages is not yet implemented on Windows.
func RemovePackages(_ context.Context, _ []string) ([]byte, error) {
	return nil, errors.New("package management is not yet supported on Windows")
}

// DefaultStateDir is where the device identity and command journal live.
func DefaultStateDir() string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "rmmagent")
}

// HardenStateDir sets a DACL on dir granting SYSTEM and built-in Administrators
// full control and removing inherited permissive ACEs.
func HardenStateDir(dir string) error {
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("HardenStateDir system SID: %w", err)
	}
	adminsSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return fmt.Errorf("HardenStateDir admins SID: %w", err)
	}

	const (
		genericAll  = windows.ACCESS_MASK(0x10000000) // GENERIC_ALL
		inheritBoth = uint32(0x3)                     // OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE
	)

	ea := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: genericAll,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritBoth,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(systemSID),
			},
		},
		{
			AccessPermissions: genericAll,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritBoth,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(adminsSID),
			},
		},
	}

	acl, err := windows.ACLFromEntries(ea, nil)
	if err != nil {
		return fmt.Errorf("HardenStateDir build ACL: %w", err)
	}

	return windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil,
	)
}

const (
	uninstallKey64 = `Software\Microsoft\Windows\CurrentVersion\Uninstall`
	uninstallKey32 = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`
)

// registryKey is the minimal interface over registry.Key used by package collectors.
// The narrow interface allows unit tests to inject in-memory fakes.
type registryKey interface {
	Close() error
	ReadSubKeyNames(n int) ([]string, error)
	OpenSubKey(path string) (registryKey, error)
	GetStringValue(name string) (string, error)
	GetIntegerValue(name string) (uint64, error)
}

// realKey wraps registry.Key to implement registryKey.
type realKey struct{ k registry.Key }

func (r realKey) Close() error                            { return r.k.Close() }
func (r realKey) ReadSubKeyNames(n int) ([]string, error) { return r.k.ReadSubKeyNames(n) }
func (r realKey) OpenSubKey(path string) (registryKey, error) {
	k, err := registry.OpenKey(r.k, path, registry.QUERY_VALUE)
	if err != nil {
		return nil, err
	}
	return realKey{k}, nil
}
func (r realKey) GetStringValue(name string) (string, error) {
	v, _, err := r.k.GetStringValue(name)
	return v, err
}
func (r realKey) GetIntegerValue(name string) (uint64, error) {
	v, _, err := r.k.GetIntegerValue(name)
	return v, err
}

// openUninstallRoot is the default opener for uninstall registry hives.
// Tests replace this variable to inject fake registry data.
var openUninstallRoot = func(hivePath string) (registryKey, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, hivePath, registry.READ)
	if err != nil {
		return nil, err
	}
	return realKey{k}, nil
}

// CollectPackages returns installed software: machine-wide programs from
// the registry uninstall hives (64- and 32-bit views, deduplicated),
// programs installed for one user (each loaded user hive), and packaged
// (MSIX / Microsoft Store) apps.
func CollectPackages(ctx context.Context) ([]Package, error) {
	seen := make(map[string]struct{})
	var pkgs []Package
	add := func(list []Package) {
		for _, p := range list {
			key := p.Source + "\x00" + p.Name + "\x00" + p.Version
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				pkgs = append(pkgs, p)
			}
		}
	}
	for _, hivePath := range [2]string{uninstallKey64, uninstallKey32} {
		add(readRegistryPackages(openUninstallRoot, hivePath))
	}
	add(userPackages())
	add(storePackages(ctx))
	if pkgs == nil {
		pkgs = []Package{}
	}
	return pkgs, nil
}

func readRegistryPackages(opener func(string) (registryKey, error), hivePath string) []Package {
	return readRegistryPackagesAs(opener, hivePath, "registry")
}

func readRegistryPackagesAs(opener func(string) (registryKey, error), hivePath, source string) []Package {
	root, err := opener(hivePath)
	if err != nil {
		return nil
	}
	defer root.Close()

	names, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}

	var pkgs []Package
	for _, name := range names {
		sub, err := root.OpenSubKey(name)
		if err != nil {
			continue
		}
		p := readPackageEntry(sub)
		sub.Close()
		if p != nil {
			p.Source = source
			pkgs = append(pkgs, *p)
		}
	}
	return pkgs
}

func readPackageEntry(k registryKey) *Package {
	if v, err := k.GetIntegerValue("SystemComponent"); err == nil && v == 1 {
		return nil
	}
	// Patches and updates of another product aren't programs of their own.
	if parent, err := k.GetStringValue("ParentKeyName"); err == nil && parent != "" {
		return nil
	}
	if rt, err := k.GetStringValue("ReleaseType"); err == nil {
		switch strings.ToLower(rt) {
		case "update", "hotfix", "security update", "update rollup", "service pack":
			return nil
		}
	}
	name, err := k.GetStringValue("DisplayName")
	if err != nil || name == "" {
		return nil
	}
	version, _ := k.GetStringValue("DisplayVersion")
	publisher, _ := k.GetStringValue("Publisher")
	p := &Package{Name: strings.TrimSpace(name), Version: strings.TrimSpace(version), Vendor: strings.TrimSpace(publisher)}
	if d, err := k.GetStringValue("InstallDate"); err == nil {
		p.InstalledAt = registryDate(d)
	}
	return p
}

// registryDate turns the uninstall entry's InstallDate (YYYYMMDD) into
// YYYY-MM-DD; anything else is dropped.
func registryDate(d string) string {
	d = strings.TrimSpace(d)
	if len(d) != 8 {
		return ""
	}
	t, err := time.Parse("20060102", d)
	if err != nil {
		return ""
	}
	return t.Format("2006-01-02")
}

// userPackages reads the uninstall key of every user hive loaded under
// HKEY_USERS (signed-in users and services running as a user): software
// installed for one user only, such as many browsers, Teams and VS Code.
// Replaced in tests.
var userPackages = func() []Package {
	users, err := registry.OpenKey(registry.USERS, "", registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer users.Close()
	sids, err := users.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}
	var out []Package
	for _, sid := range sids {
		// Real accounts only (S-1-5-21-...), not their _Classes hives.
		if !strings.HasPrefix(sid, "S-1-5-21-") || strings.HasSuffix(sid, "_Classes") {
			continue
		}
		open := func(path string) (registryKey, error) {
			k, err := registry.OpenKey(registry.USERS, sid+`\`+path, registry.READ)
			if err != nil {
				return nil, err
			}
			return realKey{k}, nil
		}
		out = append(out, readRegistryPackagesAs(open, uninstallKey64, "registry-user")...)
	}
	return out
}

// storePackages lists packaged (MSIX / Microsoft Store) apps for all
// users, leaving out frameworks and resource packages. Replaced in tests.
var storePackages = func(ctx context.Context) []Package {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	script := `$ErrorActionPreference='SilentlyContinue'; ` +
		`Get-AppxPackage -AllUsers | Where-Object { -not $_.IsFramework -and -not $_.IsResourcePackage } | ` +
		`Select-Object Name,Version,Publisher,@{n='Arch';e={$_.Architecture.ToString()}},@{n='System';e={$_.SignatureKind.ToString() -eq 'System'}} | ` +
		`ConvertTo-Json -Compress`
	out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil
	}
	return parseAppxJSON(out)
}

type appxEntry struct {
	Name      string `json:"Name"`
	Version   string `json:"Version"`
	Publisher string `json:"Publisher"`
	Arch      string `json:"Arch"`
	System    bool   `json:"System"`
}

// parseAppxJSON reads ConvertTo-Json output: one object, or an array.
func parseAppxJSON(out []byte) []Package {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil
	}
	var list []appxEntry
	if out[0] == '{' {
		var one appxEntry
		if json.Unmarshal(out, &one) != nil {
			return nil
		}
		list = []appxEntry{one}
	} else if json.Unmarshal(out, &list) != nil {
		return nil
	}
	pkgs := make([]Package, 0, len(list))
	for _, e := range list {
		if e.Name == "" {
			continue
		}
		p := Package{Name: e.Name, Version: e.Version, Arch: strings.ToLower(e.Arch), Vendor: publisherCN(e.Publisher), Source: "msix"}
		if e.System {
			p.Category = "system"
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// publisherCN takes the organisation from a package publisher's
// distinguished name ("CN=Microsoft Corporation, O=Microsoft Corporation,
// L=Redmond, S=Washington, C=US" -> "Microsoft Corporation").
func publisherCN(dn string) string {
	var cn string
	for _, part := range strings.Split(dn, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(k) {
		case "O":
			return strings.Trim(v, `"`)
		case "CN":
			cn = strings.Trim(v, `"`)
		}
	}
	return cn
}

// CollectServices enumerates the Service Control Manager and returns all
// services with their current state.
func CollectServices(ctx context.Context) ([]Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return []Service{}, nil
	}
	defer m.Disconnect()

	names, err := m.ListServices()
	if err != nil {
		return []Service{}, nil
	}

	svcs := make([]Service, 0, len(names))
	for _, name := range names {
		s, err := m.OpenService(name)
		if err != nil {
			continue
		}
		status, err := s.Query()
		s.Close()
		if err != nil {
			continue
		}
		svcs = append(svcs, Service{Name: name, State: mapServiceState(status.State)})
	}
	return svcs, nil
}

func mapServiceState(state svc.State) string {
	switch state {
	case svc.Running:
		return "running"
	case svc.Stopped:
		return "stopped"
	case svc.Paused:
		return "paused"
	case svc.StartPending:
		return "start_pending"
	case svc.StopPending:
		return "stop_pending"
	case svc.PausePending:
		return "pause_pending"
	case svc.ContinuePending:
		return "continue_pending"
	default:
		return "unknown"
	}
}

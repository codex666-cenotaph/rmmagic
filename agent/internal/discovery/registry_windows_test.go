//go:build windows

package discovery

import (
	"context"
	"errors"
	"testing"
)

// The real registry: keys every Windows installation has.
func TestRegistryLookupWindows(t *testing.T) {
	if _, err := registryLookup(`HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`, ""); err != nil {
		t.Fatalf("key: %v", err)
	}
	name, err := registryLookup(`HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "ProductName")
	if err != nil || name == "" {
		t.Fatalf("string value: %q %v", name, err)
	}
	if _, err := registryLookup(`HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "CurrentMajorVersionNumber"); err != nil {
		t.Fatalf("dword value: %v", err)
	}
	if _, err := registryLookup(`HKLM\SOFTWARE\rmmagic-does-not-exist`, ""); !errors.Is(err, ErrRegistryNotFound) {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := registryLookup(`HKCU\Software`, ""); err == nil || errors.Is(err, ErrRegistryNotFound) {
		t.Fatalf("HKCU must be refused: %v", err)
	}
	p := Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`, Value: "ProductName", Match: "Windows"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := NewChecker(DefaultEnv()).Check(context.Background(), p); got.Outcome != Positive {
		t.Fatalf("probe: %+v", got)
	}
}

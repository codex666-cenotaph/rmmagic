package discovery

import (
	"context"
	"errors"
	"runtime"
	"testing"
)

// Three-valued probe checks, including the registry probe through a fake
// registry (the real one is Windows-only, see registry_windows_test.go).
func TestCheckerRegistryAndUnknown(t *testing.T) {
	env := DefaultEnv()
	env.Registry = func(key, value string) (string, error) {
		switch {
		case key == `HKLM\SOFTWARE\Acme` && value == "":
			return "", nil
		case key == `HKLM\SOFTWARE\Acme` && value == "Version":
			return "15.0.4123", nil
		case key == `HKLM\SOFTWARE\Locked`:
			return "", errors.New("access denied")
		}
		return "", ErrRegistryNotFound
	}
	env.Services = func(context.Context) (map[string]string, error) { return nil, errors.New("dbus down") }
	c := NewChecker(env)
	ctx := context.Background()
	for _, tc := range []struct {
		p    Probe
		want Outcome
	}{
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Acme`}, Positive},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Acme`, Value: "Version"}, Positive},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Acme`, Value: "Version", Match: `^15\.`}, Positive},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Acme`, Value: "Version", Match: `^16\.`}, Negative},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Acme`, Value: "Edition"}, Negative},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Other`}, Negative},
		{Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Locked`}, Unknown},
		{Probe{Type: ProbeService, Target: "sshd.service"}, Unknown},
		{Probe{Type: ProbeFile, Target: "/definitely/not/here/*"}, Negative},
		{Probe{Type: ProbeFile, Target: "[bad"}, Unknown},
	} {
		if err := tc.p.Validate(); err != nil {
			t.Fatalf("%+v: %v", tc.p, err)
		}
		if got := c.Check(ctx, tc.p); got.Outcome != tc.want || got.Detail == "" {
			t.Errorf("%+v: got %v (%q), want %v", tc.p, got.Outcome, got.Detail, tc.want)
		}
	}
	if (&Probe{Type: ProbeRegistry, Target: `HKLM\X`, Match: "x"}).Validate() == nil {
		t.Error("registry match without a value accepted")
	}
	if (&Probe{Type: ProbeFile, Target: "/x", Value: "v"}).Validate() == nil {
		t.Error("value on a file probe accepted")
	}
}

// Off Windows the real registry lookup never matches.
func TestRegistryOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has a registry")
	}
	got := NewChecker(DefaultEnv()).Check(context.Background(), Probe{Type: ProbeRegistry, Target: `HKLM\SOFTWARE\Microsoft`})
	if got.Outcome != Negative {
		t.Fatalf("got %v", got)
	}
}

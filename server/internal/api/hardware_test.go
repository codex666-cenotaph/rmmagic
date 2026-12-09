package api

import (
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

func TestNormalizeBMCAddress(t *testing.T) {
	good := map[string]string{
		"10.99.0.11":          "10.99.0.11",
		"10.99.0.11:443":      "10.99.0.11",
		"10.99.0.11:8443":     "10.99.0.11:8443",
		"ILO-DL380.mgmt.lan.": "ilo-dl380.mgmt.lan",
		"[fd00::11]":          "[fd00::11]",
		"fd00::11":            "[fd00::11]",
		"[fd00::11]:8443":     "[fd00::11]:8443",
	}
	for in, want := range good {
		got, err := NormalizeBMCAddress(in)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "https://10.0.0.1", "10.0.0.1/redfish", "user@host", "0.0.0.0",
		"host:0", "host:99999", "-bad-.lan", "a b", "224.0.0.1"} {
		if got, err := NormalizeBMCAddress(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestNormalizeFingerprint(t *testing.T) {
	hexfp := strings.Repeat("ab", 32)
	colons := strings.ToUpper(strings.Join(strings.SplitAfterN(strings.Repeat("ab:", 32), ":", -1), ""))
	colons = strings.TrimSuffix(colons, ":")
	for _, in := range []string{hexfp, strings.ToUpper(hexfp), colons, "sha256:" + hexfp} {
		if got, err := NormalizeFingerprint(in); err != nil || got != hexfp {
			t.Errorf("%q = %q, %v", in, got, err)
		}
	}
	if got, err := NormalizeFingerprint(""); err != nil || got != "" {
		t.Errorf("empty = %q, %v", got, err)
	}
	for _, in := range []string{"abc", strings.Repeat("zz", 32), hexfp + "00"} {
		if _, err := NormalizeFingerprint(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestNormalizeSerial(t *testing.T) {
	if store.NormalizeSerial("  CZJ1234ABC ") != "czj1234abc" {
		t.Error("serial not normalized")
	}
	for _, junk := range []string{"", "To Be Filled By O.E.M.", "0000000", "Not Specified", "Default string"} {
		if store.NormalizeSerial(junk) != "" {
			t.Errorf("%q should be ignored", junk)
		}
	}
	if store.NormalizeSystemUUID("30393137-3136-5A43-4A31-323334414243") != "30393137-3136-5a43-4a31-323334414243" {
		t.Error("uuid not normalized")
	}
	for _, junk := range []string{"00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", "abc"} {
		if store.NormalizeSystemUUID(junk) != "" {
			t.Errorf("%q should be ignored", junk)
		}
	}
}

func TestSanitizeSnapshot(t *testing.T) {
	s := hardware.Snapshot{
		CollectedAt: time.Now().Add(48 * time.Hour),
		Error:       strings.Repeat("e", 2000),
		Components:  []hardware.Component{{Kind: "fan", Name: strings.Repeat("ü", 300)}},
	}
	if msg := sanitizeSnapshot(&s); msg != "" {
		t.Fatal(msg)
	}
	if time.Until(s.CollectedAt) > time.Minute || len(s.Error) != 500 || len(s.Components[0].Name) > 200 ||
		!strings.HasPrefix(s.Components[0].Name, "ü") || strings.ContainsRune(s.Components[0].Name, '�') {
		t.Fatalf("not sanitized: at=%v err=%d name=%d", s.CollectedAt, len(s.Error), len(s.Components[0].Name))
	}
	big := hardware.Snapshot{Components: make([]hardware.Component, hardware.MaxComponents+1)}
	if sanitizeSnapshot(&big) == "" {
		t.Fatal("oversized snapshot accepted")
	}
	bad := hardware.Snapshot{ObservedFingerprint: "nothex"}
	if sanitizeSnapshot(&bad) == "" {
		t.Fatal("bad fingerprint accepted")
	}
}

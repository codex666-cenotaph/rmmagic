package store

import (
	"encoding/json"
	"testing"
)

func TestScriptLanguageFits(t *testing.T) {
	for _, c := range []struct {
		lang, os string
		want     bool
	}{
		{"powershell", "windows", true}, {"powershell", "linux", false},
		{"batch", "windows", true}, {"bash", "windows", false},
		{"bash", "linux", true}, {"bash", "darwin", true}, {"python", "windows", true},
	} {
		if got := ScriptLanguageFits(c.lang, c.os); got != c.want {
			t.Errorf("%s on %s: got %v", c.lang, c.os, got)
		}
	}
}

func TestResolveScriptParams(t *testing.T) {
	defs := json.RawMessage(`[{"name":"URL","required":true},{"name":"MODE","default":"silent"},{"name":"KEY","required":true,"default":"k"}]`)
	got, unknown, missing := ResolveScriptParams(defs, map[string]string{"URL": "https://x", "BOGUS": "1"})
	if got["URL"] != "https://x" || got["MODE"] != "silent" || got["KEY"] != "k" {
		t.Fatalf("resolved = %v", got)
	}
	if len(unknown) != 1 || unknown[0] != "BOGUS" || len(missing) != 0 {
		t.Fatalf("unknown=%v missing=%v", unknown, missing)
	}
	_, _, missing = ResolveScriptParams(defs, nil)
	if len(missing) != 1 || missing[0] != "URL" {
		t.Fatalf("missing = %v", missing)
	}
}

func TestParseAppInstallDefaultsToPackages(t *testing.T) {
	in, err := ParseAppInstall(json.RawMessage(`{"packages":["nginx"]}`))
	if err != nil || in.Method != InstallPackages || in.Packages[0] != "nginx" {
		t.Fatalf("legacy install spec: %+v %v", in, err)
	}
}

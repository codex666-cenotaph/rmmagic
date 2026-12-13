//go:build darwin

package platform

import "testing"

func TestParseMacApps(t *testing.T) {
	out := []byte(`{"SPApplicationsDataType":[` +
		`{"_name":"Google Chrome","version":"120.0","path":"/Applications/Google Chrome.app","obtained_from":"identified_developer","signed_by":["Developer ID Application: Google LLC (EQHXZ8M8AV)","Developer ID Certification Authority"],"lastModified":"2024-01-02T10:00:00Z","arch_kind":"arch_arm_i64"},` +
		`{"_name":"Safari","version":"17.2","path":"/Applications/Safari.app","obtained_from":"apple"}]}`)
	pkgs := parseMacApps(out)
	if len(pkgs) != 2 {
		t.Fatalf("got %d", len(pkgs))
	}
	if p := pkgs[0]; p.Vendor != "Google LLC" || p.InstalledAt != "2024-01-02" || p.Arch != "universal" || p.Category != "" {
		t.Errorf("chrome: %+v", p)
	}
	if p := pkgs[1]; p.Vendor != "Apple" || p.Category != "system" {
		t.Errorf("safari: %+v", p)
	}
}

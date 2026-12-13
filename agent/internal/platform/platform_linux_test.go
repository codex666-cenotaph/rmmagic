//go:build linux

package platform

import "testing"

func TestParseTSV(t *testing.T) {
	in := []byte("bash\t5.2-2\tamd64\nzlib1g\t1.3\t\nbroken-line\n\tno-name\t1\n")
	pkgs := parseTSV(in)
	if len(pkgs) != 2 {
		t.Fatalf("got %d packages, want 2: %+v", len(pkgs), pkgs)
	}
	if pkgs[0].Name != "bash" || pkgs[0].Version != "5.2-2" || pkgs[0].Arch != "amd64" {
		t.Errorf("unexpected first package: %+v", pkgs[0])
	}
	if pkgs[1].Name != "zlib1g" || pkgs[1].Arch != "" {
		t.Errorf("unexpected second package: %+v", pkgs[1])
	}
}

func TestParseTSVEmpty(t *testing.T) {
	if pkgs := parseTSV(nil); pkgs == nil || len(pkgs) != 0 {
		t.Fatalf("want empty non-nil slice, got %#v", pkgs)
	}
}

func TestParseTSVExtendedFields(t *testing.T) {
	in := []byte("nginx\t1.24\tx86_64\tRed Hat, Inc.\tSystem Environment/Daemons\t1700000000\n" +
		"bash\t5.2\tamd64\tUbuntu Developers <ubuntu-devel@lists.ubuntu.com>\tshells\n" +
		"x\t1\tnoarch\t(none)\t(none)\t(none)\n")
	pkgs := parseTSV(in)
	if len(pkgs) != 3 {
		t.Fatalf("got %d packages", len(pkgs))
	}
	if p := pkgs[0]; p.Vendor != "Red Hat, Inc." || p.Category != "System Environment/Daemons" || p.InstalledAt != "2023-11-14" {
		t.Errorf("rpm line: %+v", p)
	}
	if p := pkgs[1]; p.Vendor != "Ubuntu Developers" || p.Category != "shells" || p.InstalledAt != "" {
		t.Errorf("dpkg line: %+v", p)
	}
	if p := pkgs[2]; p.Vendor != "" || p.Category != "" {
		t.Errorf("(none) fields: %+v", p)
	}
}

func TestParseSnapList(t *testing.T) {
	out := []byte("Name    Version   Rev    Tracking       Publisher   Notes\n" +
		"core22  20240111  1122   latest/stable  canonical✓  base\n" +
		"lxd     5.21.1    28460  5.21/stable    canonical✓  -\n" +
		"tool    1.0       3      latest/stable  someone     -\n")
	pkgs := parseSnapList(out)
	if len(pkgs) != 3 {
		t.Fatalf("got %d snaps: %+v", len(pkgs), pkgs)
	}
	if pkgs[0].Category != "system" || pkgs[0].Vendor != "canonical" || pkgs[0].Source != "snap" {
		t.Errorf("core22: %+v", pkgs[0])
	}
	if pkgs[1].Name != "lxd" || pkgs[1].Version != "5.21.1" || pkgs[1].Category != "" {
		t.Errorf("lxd: %+v", pkgs[1])
	}
	if pkgs[2].Vendor != "someone" {
		t.Errorf("tool: %+v", pkgs[2])
	}
}

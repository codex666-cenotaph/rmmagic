package version

import "testing"

func TestAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"0.1.0-66-g7eb1a0e", "0.1.0-66-g7eb1a0e", true},
		{"0.1.0-70-gabc1234", "0.1.0-66-g7eb1a0e", true},  // newer build on same tag
		{"0.1.0-12-gabc1234", "0.1.0-66-g7eb1a0e", false}, // older build
		{"0.2.0", "0.1.0-66-g7eb1a0e", true},              // newer tag
		{"0.1.0", "0.1.0-66-g7eb1a0e", false},             // the tag itself predates the build
		{"v1.2", "1.1.9", true},
		{"0.1.0-66-g7eb1a0e-dirty", "0.1.0-66-g7eb1a0e", true},
		{"1.10.0", "1.9.3", true},                 // numeric, not lexical
		{"0.0.0-dev", "0.1.0-66-g7eb1a0e", false}, // unrecognised: equality only
		{"something", "something", true},
	}
	for _, c := range cases {
		if got := AtLeast(c.have, c.want); got != c.ok {
			t.Errorf("AtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

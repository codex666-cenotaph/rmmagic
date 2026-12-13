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
		{"0.0.0-dev", "0.1.0-66-g7eb1a0e", false}, // older dev build
		{"0.0.0-abc1234", "0.0.0-abc1234", true},  // unrecognised: equality only
		{"0.0.0-abc1234", "0.0.0-0000000", false},
		{"something", "something", true},

		// Release channels: dev < nightly < beta < release for one X.Y.Z.
		{"0.1.1-nightly.20261213", "0.1.0-66-g7eb1a0e", true},
		{"0.1.1-nightly.20261214", "0.1.1-nightly.20261213", true},
		{"0.1.1-nightly.20261213", "0.1.1-nightly.20261214", false},
		{"0.1.1-nightly.20261213.2", "0.1.1-nightly.20261213", true}, // second build that day
		{"0.1.1-nightly.20261213", "0.1.1-nightly.20261213.2", false},
		{"0.1.1-beta.1", "0.1.1-nightly.20261231", true},
		{"0.1.1-nightly.20261231", "0.1.1-beta.1", false},
		{"0.1.1-beta.10", "0.1.1-beta.9", true},
		{"0.1.1", "0.1.1-beta.3", true},
		{"0.1.1-beta.3", "0.1.1", false},
		{"0.1.2-nightly.20261201", "0.1.1", true},
		{"v0.1.1-beta.2", "0.1.1-beta.2", true},
		{"0.1.1-nightly.20261213-3-gabc1234", "0.1.1-nightly.20261213", true}, // dev build after a nightly
		{"0.1.1-nightly.20261213-3-gabc1234", "0.1.1-beta.1", false},
		{"0.1.1-dev-57-g2c4c811", "0.1.1-nightly.20261213", false},
		{"0.1.1-dev-57-g2c4c811", "0.1.0", true},
	}
	for _, c := range cases {
		if got := AtLeast(c.have, c.want); got != c.ok {
			t.Errorf("AtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

func TestChannel(t *testing.T) {
	for v, want := range map[string]string{
		"0.1.1":                             "release",
		"v0.1.1":                            "release",
		"0.1.1-beta.2":                      "beta",
		"0.1.1-nightly.20261213":            "nightly",
		"0.1.1-nightly.20261213.2":          "nightly",
		"0.1.1-nightly.20261213-3-gabc1234": "dev", // built after the nightly
		"0.1.0-66-g7eb1a0e":                 "dev",
		"0.1.1-dev-57-g2c4c811":             "dev",
		"0.1.1-dirty":                       "dev",
		"0.0.0-dev":                         "dev",
		"something":                         "dev",
	} {
		if got := Channel(v); got != want {
			t.Errorf("Channel(%q) = %q, want %q", v, got, want)
		}
	}
}

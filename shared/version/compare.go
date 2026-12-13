package version

import (
	"regexp"
	"strconv"
	"strings"
)

// describeRE matches the version strings our builds produce (see
// docs/RELEASING.md):
//
//	0.1.1                          release
//	0.1.1-beta.2                   beta
//	0.1.1-nightly.20261213[.2]     nightly build
//	0.1.1-dev-57-g2c4c811          untagged build (VERSION file + commit count)
//
// optionally followed by `git describe` distance and hash ("-66-g7eb1a0e")
// and a "-dirty" marker. A leading "v" and a missing patch ("v1.2") are
// accepted.
var describeRE = regexp.MustCompile(`^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-(dev|alpha|nightly|beta|rc)((?:\.\d+)*))?(?:-(\d+)-g[0-9a-f]+)?(?:-dirty)?$`)

// stageRank orders pre-release stages of the same X.Y.Z: dev builds and
// nightlies come before betas, betas before the release itself.
var stageRank = map[string]int{"dev": 0, "alpha": 1, "nightly": 2, "beta": 3, "rc": 4, "": 5}

type parsed struct {
	core  [3]int // major, minor, patch
	stage int    // stageRank
	pre   []int  // numeric pre-release identifiers ("nightly.20261213.2")
	dist  int    // commits since the tag (git describe)
}

func parse(v string) (parsed, bool) {
	m := describeRE.FindStringSubmatch(v)
	if m == nil {
		return parsed{}, false
	}
	var p parsed
	for i := 0; i < 3; i++ {
		if m[i+1] != "" {
			n, err := strconv.Atoi(m[i+1])
			if err != nil {
				return parsed{}, false
			}
			p.core[i] = n
		}
	}
	p.stage = stageRank[m[4]]
	for _, s := range strings.Split(strings.TrimPrefix(m[5], "."), ".") {
		if s == "" {
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return parsed{}, false
		}
		p.pre = append(p.pre, n)
	}
	if m[6] != "" {
		n, err := strconv.Atoi(m[6])
		if err != nil {
			return parsed{}, false
		}
		p.dist = n
	}
	return p, true
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Compare orders two build versions: -1 if a is older than b, 0 if they
// are the same build position, +1 if a is newer. For the same X.Y.Z,
// dev < nightly < beta < release; nightlies order by date, betas by
// number, and builds on the same tag by their commit distance
// ("0.1.0-66-g…" < "0.1.0-70-g…"). ok is false when either string isn't
// in a recognised format; callers should then only trust exact equality.
func Compare(a, b string) (cmp int, ok bool) {
	pa, okA := parse(a)
	pb, okB := parse(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range pa.core {
		if c := cmpInt(pa.core[i], pb.core[i]); c != 0 {
			return c, true
		}
	}
	if c := cmpInt(pa.stage, pb.stage); c != 0 {
		return c, true
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		if c := cmpInt(pa.pre[i], pb.pre[i]); c != 0 {
			return c, true
		}
	}
	if c := cmpInt(len(pa.pre), len(pb.pre)); c != 0 {
		return c, true // "nightly.20261213.2" is after "nightly.20261213"
	}
	return cmpInt(pa.dist, pb.dist), true
}

// AtLeast reports whether version have is the same as or newer than want.
// Unrecognised formats fall back to exact string equality.
func AtLeast(have, want string) bool {
	if have == want {
		return true
	}
	c, ok := Compare(have, want)
	return ok && c >= 0
}

// Channel names the release stage of a build version: "release", "beta",
// "nightly" or "dev" (untagged builds, git-describe builds after a tag, and
// anything unrecognised). See docs/RELEASING.md.
func Channel(v string) string {
	m := describeRE.FindStringSubmatch(v)
	if m == nil || m[6] != "" || strings.HasSuffix(v, "-dirty") {
		return "dev"
	}
	switch m[4] {
	case "":
		return "release"
	case "beta", "rc":
		return "beta"
	case "nightly":
		return "nightly"
	}
	return "dev"
}

package version

import (
	"regexp"
	"strconv"
)

// describeRE matches the version strings our builds produce: a release tag
// ("0.1.0", "v1.2") optionally followed by `git describe` distance and
// hash ("-66-g7eb1a0e") and a "-dirty" marker.
var describeRE = regexp.MustCompile(`^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-(\d+)-g[0-9a-f]+)?(?:-dirty)?$`)

// parse returns (major, minor, patch, commits-since-tag).
func parse(v string) ([4]int, bool) {
	m := describeRE.FindStringSubmatch(v)
	if m == nil {
		return [4]int{}, false
	}
	var out [4]int
	for i := 0; i < 4; i++ {
		if m[i+1] != "" {
			n, err := strconv.Atoi(m[i+1])
			if err != nil {
				return [4]int{}, false
			}
			out[i] = n
		}
	}
	return out, true
}

// Compare orders two build versions: -1 if a is older than b, 0 if they
// are the same build position, +1 if a is newer. Builds on the same tag
// are ordered by their commit distance ("0.1.0-66-g…" < "0.1.0-70-g…").
// ok is false when either string isn't in a recognised format; callers
// should then only trust exact equality.
func Compare(a, b string) (cmp int, ok bool) {
	pa, okA := parse(a)
	pb, okB := parse(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range pa {
		switch {
		case pa[i] < pb[i]:
			return -1, true
		case pa[i] > pb[i]:
			return 1, true
		}
	}
	return 0, true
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

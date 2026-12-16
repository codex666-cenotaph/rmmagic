package packs

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Automatic tags (docs/PACKS.md "Automatic tags"): a pack declares device
// tags it grants when a condition holds. The worker evaluates every
// usable pack's tags on every device, whether or not the pack is
// assigned there (packs are assigned BY tag, so tagging cannot depend on
// assignment), with hysteresis, and keeps the device's tag set as
//
//	manual tags ∪ (granted automatic tags − suppressed tags)
//
// with the role rule: a device never carries both "server" and
// "workstation".

// Device roles and the tags the OS pack grants for them.
const (
	RoleServer      = "server"
	RoleWorkstation = "workstation"
	TagServer       = RoleServer
	TagWorkstation  = RoleWorkstation
)

// ChassisClasses are the values of a chassis probe.
var ChassisClasses = []string{"portable", "desktop", "server", "virtual", "other"}

// TagPattern is the device tag syntax (the same rule the device tag API
// has always applied): 1-32 chars of a-z, 0-9, - and _, starting with a
// letter or digit. No spaces: "docker-host", not "docker host".
var TagPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidTag reports whether t is a valid (already normalized) tag.
func ValidTag(t string) bool { return TagPattern.MatchString(t) }

// TagGrant is one tag a pack grants.
type TagGrant struct {
	Tag string `json:"tag"`
	// Description says why the pack grants it (shown to reviewers and
	// on the device), optional.
	Description string `json:"description,omitempty"`
	// Condition decides the tag with its own probes (same language and
	// three-valued semantics as detection). nil: the tag applies when
	// the pack's detection is positive.
	Condition *Detection `json:"condition,omitempty"`
}

const (
	maxPackTags = 10
	// TagProbeBase and TagProbeStride number the agent-side probes of tag
	// conditions so their results do not collide with detection probes
	// (indexes 0-19): tag i, probe j reports as
	// TagProbeBase + i*TagProbeStride + j (100-299).
	TagProbeBase   = 100
	TagProbeStride = 20
)

// TagProbeIndex is the ProbeKey index of probe j of tag condition i.
func TagProbeIndex(tag, probe int) int { return TagProbeBase + tag*TagProbeStride + probe }

func (p *Pack) validateTags() error {
	if len(p.Tags) > maxPackTags {
		return fmt.Errorf("tags: at most %d", maxPackTags)
	}
	seen := map[string]bool{}
	for i, t := range p.Tags {
		if !ValidTag(t.Tag) {
			return fmt.Errorf("tags[%d]: tag %q is invalid: use 1-32 chars of a-z, 0-9, - or _ (no spaces, lower case)", i, t.Tag)
		}
		if seen[t.Tag] {
			return fmt.Errorf("tags[%d]: duplicate tag %q", i, t.Tag)
		}
		seen[t.Tag] = true
		if len(t.Description) > 300 {
			return fmt.Errorf("tags[%d]: description too long (max 300)", i)
		}
		if t.Condition != nil {
			if err := t.Condition.validate(); err != nil {
				return fmt.Errorf("tags[%d] (%s): condition: %w", i, t.Tag, err)
			}
		}
	}
	return nil
}

// Grants reports whether the pack grants tag.
func (p *Pack) Grants(tag string) bool {
	return slices.ContainsFunc(p.Tags, func(t TagGrant) bool { return t.Tag == tag })
}

// --- inventory facts ---------------------------------------------------------

// chassisByType maps SMBIOS chassis type numbers to classes. Hypervisors
// report all sorts of types (VMware "Other", Hyper-V "Desktop"), so a
// virtual machine is classed by its virtualization role first.
var chassisByType = map[int]string{
	1: "other", 3: "desktop", 4: "desktop", 5: "desktop", 6: "desktop", 7: "desktop",
	8: "portable", 9: "portable", 10: "portable", 11: "portable", 12: "other", 13: "desktop",
	14: "portable", 15: "desktop", 16: "desktop", 17: "server", 18: "other", 19: "other",
	20: "other", 21: "other", 22: "other", 23: "server", 24: "desktop", 25: "server",
	26: "other", 27: "other", 28: "server", 29: "server", 30: "portable", 31: "portable",
	32: "portable", 33: "other", 34: "desktop", 35: "desktop", 36: "desktop",
}

// ChassisClass classifies the device: virtual (a hypervisor guest), else
// the SMBIOS chassis type's class; "" when unknown, with the reason.
func ChassisClass(f DeviceFacts) (string, string) {
	if f.Virtualization == "guest" {
		return "virtual", "virtual machine"
	}
	if f.ChassisType == "" {
		return "", "chassis type not reported (agent too old or not Linux)"
	}
	n, err := strconv.Atoi(f.ChassisType)
	if c, ok := chassisByType[n]; err == nil && ok {
		return c, fmt.Sprintf("%s chassis (SMBIOS type %d)", c, n)
	}
	return "", fmt.Sprintf("chassis type %q says nothing", f.ChassisType)
}

func osNameProbe(pr Probe, f DeviceFacts) (detection, string) {
	if f.OSName == "" {
		return detectUnknown, "OS name not reported yet"
	}
	re, err := regexp.Compile("(?i)" + pr.Match)
	if err != nil {
		return detectUnknown, "invalid os_name pattern"
	}
	if re.MatchString(f.OSName) {
		return detectPositive, "OS is " + f.OSName
	}
	return detectNegative, "OS is " + f.OSName
}

var (
	windowsServerRe = regexp.MustCompile(`(?i)\bwindows\b.*\bserver\b|\bhyper-v server\b`)
	windowsClientRe = regexp.MustCompile(`(?i)\bwindows (xp|vista|7|8|8\.1|10|11)\b`)
)

// DeviceRole decides whether a device is a server or a workstation (an
// end-user computer) from what the server knows, with the reason; ""
// when the evidence does not decide. The rules (docs/PACKS.md "Server or
// workstation") are deliberately conservative: unknown is better than a
// wrong role, because the role tags drive alerting and targeting.
func DeviceRole(st DeviceState) (string, string) {
	f := st.Facts
	switch st.OS {
	case "windows":
		switch f.ProductType {
		case "WinNT":
			return RoleWorkstation, "Windows client edition (product type WinNT)"
		case "ServerNT":
			return RoleServer, "Windows Server (product type ServerNT)"
		case "LanmanNT":
			return RoleServer, "Windows Server domain controller (product type LanmanNT)"
		}
		switch f.DetectedClass {
		case RoleServer:
			return RoleServer, "Windows Server (OS update scan: installation type Server)"
		case RoleWorkstation:
			return RoleWorkstation, "Windows client edition (OS update scan: installation type Client)"
		}
		switch {
		case f.OSName == "":
			return "", "Windows edition not reported yet"
		case windowsServerRe.MatchString(f.OSName):
			return RoleServer, f.OSName
		case windowsClientRe.MatchString(f.OSName):
			return RoleWorkstation, f.OSName
		}
		return "", "Windows edition not recognised: " + f.OSName
	case "darwin":
		return RoleWorkstation, "macOS"
	case "linux":
		return linuxRole(st)
	case "":
		return "", "device OS not known yet"
	}
	return "", "no role rules for " + st.OS
}

// linuxRole: Linux has no server edition. In order: a server chassis or
// a linked BMC means server; a portable chassis means workstation;
// Kubernetes means server; no graphical default target means server
// (nobody works at it); a graphical target means workstation unless the
// machine is a virtual machine (a virtual desktop or a server with a
// desktop installed: unknown); Docker on a virtual machine means server;
// anything else is unknown.
func linuxRole(st DeviceState) (string, string) {
	f := st.Facts
	chassis, chassisWhy := ChassisClass(f)
	switch {
	case chassis == "server":
		return RoleServer, chassisWhy
	case st.Hardware != nil:
		return RoleServer, "a BMC is linked (out-of-band managed hardware)"
	case chassis == "portable":
		return RoleWorkstation, chassisWhy
	case st.Software.Installed["kubernetes"] || st.Software.Kubernetes != nil:
		return RoleServer, "Kubernetes node"
	}
	graphical := f.Graphical
	source := "default target"
	if graphical == nil {
		switch f.DetectedClass {
		case RoleServer:
			graphical, source = new(bool), "OS update scan"
		case RoleWorkstation:
			t := true
			graphical, source = &t, "OS update scan"
		}
	}
	switch {
	case graphical != nil && !*graphical:
		return RoleServer, "no graphical desktop (" + source + ")"
	case graphical != nil && chassis == "virtual":
		return "", "graphical desktop on a virtual machine: a virtual desktop or a server with a desktop"
	case graphical != nil:
		why := "graphical desktop (" + source + ")"
		if chassis != "" {
			why += ", " + chassisWhy
		}
		return RoleWorkstation, why
	case (st.Software.Installed["docker"] || st.Software.Docker != nil) && chassis == "virtual":
		return RoleServer, "Docker on a virtual machine"
	}
	return "", "not enough facts: no graphical-target or chassis report yet (update the agent)"
}

// --- evaluation --------------------------------------------------------------

// TagObservation is one pack's verdict on one of its tags for a device.
type TagObservation struct {
	PackID  string
	Tag     string
	Outcome string // DetectPositive, DetectNegative, DetectUnknown
	Reason  string
}

// EvaluateTags evaluates the tags of every pack in reg (the tenant's
// usable packs) on the device, independent of assignments.
func EvaluateTags(reg *Registry, st DeviceState) []TagObservation {
	var out []TagObservation
	for _, p := range reg.List() {
		if len(p.Tags) == 0 {
			continue
		}
		var det *detection
		var detWhy string
		for i, t := range p.Tags {
			var d detection
			var why string
			if t.Condition == nil {
				if det == nil {
					x, w := combine(p.ID, p.Detection, func(j int) int { return j }, st)
					det, detWhy = &x, w
				}
				d, why = *det, detWhy
			} else {
				d, why = combine(p.ID, *t.Condition, func(j int) int { return TagProbeIndex(i, j) }, st)
			}
			out = append(out, TagObservation{PackID: p.ID, Tag: t.Tag, Outcome: d.String(), Reason: clipText(why, 300)})
		}
	}
	return out
}

func (d detection) String() string {
	switch d {
	case detectPositive:
		return DetectPositive
	case detectNegative:
		return DetectNegative
	}
	return DetectUnknown
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s + "…"
}

// --- hysteresis --------------------------------------------------------------

// TagHysteresis says how long a condition must hold before a grant
// changes: on Passes consecutive evaluations spanning at least After.
// An unknown observation breaks the streak and never changes a grant.
type TagHysteresis struct {
	AddPasses    int
	AddAfter     time.Duration
	RemovePasses int
	RemoveAfter  time.Duration
}

// DefaultTagHysteresis: add after 3 passes over 5 minutes, remove after 3
// passes over 15 minutes (removing narrows targeting, and a device whose
// probe flaps should keep its tag rather than flip).
var DefaultTagHysteresis = TagHysteresis{AddPasses: 3, AddAfter: 5 * time.Minute, RemovePasses: 3, RemoveAfter: 15 * time.Minute}

// TagGrantState is the stored state of one (device, pack, tag).
type TagGrantState struct {
	Granted     bool
	Observed    string // last observation
	Streak      int    // consecutive observations against the grant state
	StreakSince time.Time
	Reason      string
	ChangedAt   time.Time // when Granted last changed
}

// Tag grant changes.
const (
	TagAdded   = "added"
	TagRemoved = "removed"
)

// StepTag applies one observation to a grant: a positive streak long
// enough grants, a negative streak long enough revokes, unknown breaks a
// streak and keeps the grant. Keep reports whether the state is worth
// storing (a grant, or a streak towards one).
func StepTag(prev TagGrantState, obs TagObservation, now time.Time, h TagHysteresis) (next TagGrantState, change string, keep bool) {
	next = prev
	next.Observed = obs.Outcome
	if obs.Reason != "" && obs.Outcome != DetectUnknown {
		next.Reason = obs.Reason
	}
	against := (obs.Outcome == DetectPositive && !prev.Granted) || (obs.Outcome == DetectNegative && prev.Granted)
	if !against {
		next.Streak, next.StreakSince = 0, time.Time{}
		return next, "", next.Granted
	}
	if prev.Streak > 0 && prev.Observed == obs.Outcome {
		next.Streak = prev.Streak + 1
	} else {
		next.Streak, next.StreakSince = 1, now
	}
	passes, after := h.AddPasses, h.AddAfter
	if prev.Granted {
		passes, after = h.RemovePasses, h.RemoveAfter
	}
	if next.Streak >= passes && now.Sub(next.StreakSince) >= after {
		next.Granted = !prev.Granted
		next.Streak, next.StreakSince, next.ChangedAt = 0, time.Time{}, now
		if next.Granted {
			return next, TagAdded, true
		}
		return next, TagRemoved, false
	}
	return next, "", true
}

// --- the device's tag set ----------------------------------------------------

// TagSet is a device's computed tag set.
type TagSet struct {
	// Tags is the effective set (what every targeting feature reads),
	// sorted.
	Tags []string
	// Auto maps every tag a pack grants on the device to the granting
	// packs (sorted), applied or not.
	Auto map[string][]string
	// Blocked maps granted tags that are not applied to why: "suppressed"
	// (a person removed it from this device) or "role_conflict" (the
	// other role tag is manual or granted too).
	Blocked map[string]string
}

// Why a granted tag is not applied.
const (
	BlockSuppressed   = "suppressed"
	BlockRoleConflict = "role_conflict"
)

// EffectiveTags computes a device's tag set from its manual tags, the
// automatic grants (tag -> packs) and the tags suppressed on it. A
// granted role tag is not applied when the other role tag is manual, or
// granted as well (the device never carries both; a conflict leaves
// both off until the evidence agrees). Manual tags are always kept.
func EffectiveTags(manual []string, granted map[string][]string, suppressed map[string]bool) TagSet {
	ts := TagSet{Auto: map[string][]string{}, Blocked: map[string]string{}}
	set := map[string]bool{}
	for _, t := range manual {
		set[t] = true
	}
	other := map[string]string{TagServer: TagWorkstation, TagWorkstation: TagServer}
	for tag, ps := range granted {
		if len(ps) == 0 {
			continue
		}
		ps = slices.Clone(ps)
		sort.Strings(ps)
		ts.Auto[tag] = ps
		if slices.Contains(manual, tag) {
			continue
		}
		if suppressed[tag] {
			ts.Blocked[tag] = BlockSuppressed
			continue
		}
		if o, ok := other[tag]; ok && (slices.Contains(manual, o) || (len(granted[o]) > 0 && !suppressed[o])) {
			ts.Blocked[tag] = BlockRoleConflict
			continue
		}
		set[tag] = true
	}
	for t := range set {
		ts.Tags = append(ts.Tags, t)
	}
	sort.Strings(ts.Tags)
	if ts.Tags == nil {
		ts.Tags = []string{}
	}
	return ts
}

// NormalizeTag lower-cases and trims a tag and checks it.
func NormalizeTag(raw string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(raw))
	if !ValidTag(t) {
		return "", errors.New("tag " + raw + " is invalid: use 1-32 chars of a-z, 0-9, - or _")
	}
	return t, nil
}

package store

import (
	"testing"

	"github.com/google/uuid"
)

func strptr(s string) *string { return &s }

func TestAssignmentAppliesTo(t *testing.T) {
	dev := DeviceScope{
		DeviceID:   uuid.New(),
		SiteID:     uuid.New(),
		CustomerID: uuid.New(),
		Tags:       []string{"server", "eu-west"},
	}
	other := uuid.New()

	cases := []struct {
		name string
		a    PackAssignment
		want bool
	}{
		{"matching tag", PackAssignment{ScopeType: "tag", ScopeTag: strptr("server")}, true},
		{"other matching tag", PackAssignment{ScopeType: "tag", ScopeTag: strptr("eu-west")}, true},
		{"non-matching tag", PackAssignment{ScopeType: "tag", ScopeTag: strptr("laptop")}, false},
		{"tag scope with nil tag", PackAssignment{ScopeType: "tag"}, false},
		{"tenant always applies", PackAssignment{ScopeType: "tenant"}, true},
		{"matching site", PackAssignment{ScopeType: "site", ScopeID: &dev.SiteID}, true},
		{"other site", PackAssignment{ScopeType: "site", ScopeID: &other}, false},
		{"matching customer", PackAssignment{ScopeType: "customer", ScopeID: &dev.CustomerID}, true},
		{"matching device", PackAssignment{ScopeType: "device", ScopeID: &dev.DeviceID}, true},
		{"device scope without id", PackAssignment{ScopeType: "device"}, false},
		{"unknown scope", PackAssignment{ScopeType: "planet"}, false},
	}
	for _, c := range cases {
		if got := c.a.AppliesTo(dev); got != c.want {
			t.Errorf("%s: AppliesTo = %v, want %v", c.name, got, c.want)
		}
	}

	// A device with no tags matches no tag-scoped assignment.
	untagged := DeviceScope{DeviceID: uuid.New(), SiteID: uuid.New(), CustomerID: uuid.New()}
	if (PackAssignment{ScopeType: "tag", ScopeTag: strptr("server")}).AppliesTo(untagged) {
		t.Errorf("untagged device must not match a tag assignment")
	}
}

func TestCombineHealth(t *testing.T) {
	reboot := HealthSummary{Status: HealthWarning, Reason: HealthReasonPendingReboot}
	cases := []struct {
		name   string
		checks HealthSummary
		tree   string
		want   HealthSummary
	}{
		{"neither", HealthSummary{}, "", HealthSummary{}},
		{"checks only", reboot, "", reboot},
		{"tree only", HealthSummary{}, HealthCritical, HealthSummary{Status: HealthCritical}},
		{"tree worse", reboot, HealthCritical, HealthSummary{Status: HealthCritical}},
		{"tree better keeps reason", reboot, HealthHealthy, reboot},
		{"tree unknown keeps reason", reboot, HealthUnknown, reboot},
		{"tree equal drops reason", reboot, HealthWarning, HealthSummary{Status: HealthWarning}},
		{"checks worse", HealthSummary{Status: HealthCritical}, HealthWarning, HealthSummary{Status: HealthCritical}},
		{"unknown vs healthy", HealthSummary{Status: HealthHealthy}, HealthUnknown, HealthSummary{Status: HealthUnknown}},
	}
	for _, c := range cases {
		if got := CombineHealth(c.checks, c.tree); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// Any content change of a pack with scripts needs a new approval; the
// same content keeps the decision; no scripts need none.
func TestNextApproval(t *testing.T) {
	approved := ImportedPack{Digest: "d1", HasScripts: true, Approval: PackApprovalApproved}
	rejected := ImportedPack{Digest: "d1", HasScripts: true, Approval: PackApprovalRejected}
	plain := ImportedPack{Digest: "d1", HasScripts: false, Approval: PackApprovalNotRequired}
	cases := []struct {
		name    string
		old     ImportedPack
		digest  string
		scripts bool
		want    string
	}{
		{"same content stays approved", approved, "d1", true, PackApprovalApproved},
		{"changed content resets", approved, "d2", true, PackApprovalPending},
		{"same content stays rejected", rejected, "d1", true, PackApprovalRejected},
		{"changed rejected pack is reviewed again", rejected, "d2", true, PackApprovalPending},
		{"scripts removed", approved, "d2", false, PackApprovalNotRequired},
		{"scripts added", plain, "d2", true, PackApprovalPending},
	}
	for _, c := range cases {
		if got := NextApproval(c.old, c.digest, c.scripts); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

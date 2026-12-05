package api

import "testing"

func TestCompareBuild(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"22631.4602", "22631.4751", -1},
		{"22631.10", "22631.9", 1},
		{"5.15.0-105-generic", "5.15.0-112-generic", -1},
		{"23F79", "23G93", -1},
		{"23G93", "23G93", 0},
		{"14.6.1", "14.6", 1},
	}
	for _, c := range cases {
		got := compareBuild(c.a, c.b)
		if (got < 0 && c.want >= 0) || (got > 0 && c.want <= 0) || (got == 0 && c.want != 0) {
			t.Errorf("compareBuild(%q, %q) = %d, want sign %d", c.a, c.b, got, c.want)
		}
	}
}

func TestApplyFleetBuilds(t *testing.T) {
	list := []deviceOSJSON{
		{OSName: "Windows 11 Pro", OSVersion: "23H2", OSBuild: "22631.4602"},
		{OSName: "Windows 11 Pro", OSVersion: "23H2", OSBuild: "22631.4751"},
		{OSName: "Ubuntu", OSVersion: "22.04.4 LTS", OSBuild: "5.15.0-105-generic"},
		{OSName: "", OSBuild: ""},
	}
	versions := applyFleetBuilds(list)
	if len(versions) != 2 {
		t.Fatalf("versions: %+v", versions)
	}
	if !list[0].BehindFleet || list[1].BehindFleet || list[0].FleetLatestBuild != "22631.4751" {
		t.Fatalf("fleet builds: %+v", list[:2])
	}
	if list[2].BehindFleet || list[3].FleetLatestBuild != "" {
		t.Fatalf("others: %+v", list[2:])
	}
}

func TestValidateOSPolicyReq(t *testing.T) {
	ok := osPolicyReq{Name: "Servers", ScopeType: "tenant", DeviceClass: "server",
		ScheduleKind: "maintenance_window", DaysOfWeek: []int{6, 6, 0}, StartTime: "22:00",
		DurationMinutes: 240, Timezone: "Europe/Berlin", OSFilter: []string{"linux", "windows"}}
	p, msg := validateOSPolicyReq(ok)
	if msg != "" {
		t.Fatal(msg)
	}
	if len(p.DaysOfWeek) != 2 || p.Include != "all" || p.Reboot != "if_required" {
		t.Fatalf("normalized: %+v", p)
	}
	bad := ok
	bad.OSFilter = []string{"beos"}
	if _, msg := validateOSPolicyReq(bad); msg == "" {
		t.Error("bad os accepted")
	}
	bad = ok
	bad.ScopeType = "site"
	if _, msg := validateOSPolicyReq(bad); msg == "" {
		t.Error("site scope without id accepted")
	}
	bad = ok
	bad.Reboot = "sometimes"
	if _, msg := validateOSPolicyReq(bad); msg == "" {
		t.Error("bad reboot accepted")
	}
}

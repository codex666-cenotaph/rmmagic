package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"1.10.0", "1.9.2", 1}, {"1.8.2", "1.8.2", 0}, {"1.8", "1.8.1", -1}, {"2.0.0-rc1", "1.99", 1},
		{"0.1.1", "0.1.1-beta.2", 1}, {"0.1.1-beta.1", "0.1.1-nightly.20261213", 1}, {"0.1.1-nightly.20261213.2", "0.1.1-nightly.20261214", -1}} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestSearchDevices(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	acme, globex := uuid.New(), uuid.New()
	var all []deviceJSON
	add := func(host string, cust uuid.UUID, online bool, seen *time.Time, health, ver, status string) {
		all = append(all, deviceJSON{
			ID: uuid.New(), Hostname: host, CustomerID: cust, CustomerName: map[uuid.UUID]string{acme: "Acme", globex: "Globex"}[cust],
			OS: "windows", Online: online, LastSeenAt: seen, Health: health, AgentVersion: ver, Status: status,
		})
	}
	add("acme-01", acme, true, ago(time.Second), "healthy", "1.8.2", "active")
	add("acme-02", acme, false, ago(2*time.Hour), "critical", "1.8.1", "active")
	add("acme-03", acme, false, ago(3*24*time.Hour), "warning", "1.8.2", "active")
	add("globex-01", globex, false, nil, "unknown", "unknown", "active")
	add("globex-02", globex, false, ago(40*24*time.Hour), "healthy", "1.7.0", "decommissioned")
	for i := 0; i < 120; i++ {
		add(fmt.Sprintf("bulk-%03d", i), globex, true, ago(time.Second), "healthy", "1.8.2", "active")
	}

	r := searchDevices(all, deviceSearchQuery{Limit: 50}, now)
	if r.Total != 124 || len(r.Devices) != 50 || r.NewestAgent != "1.8.2" {
		t.Fatalf("total=%d page=%d newest=%q", r.Total, len(r.Devices), r.NewestAgent)
	}
	if r.Devices[0].Hostname != "acme-01" {
		t.Errorf("default sort should be hostname, got %s first", r.Devices[0].Hostname)
	}
	if last := searchDevices(all, deviceSearchQuery{Limit: 50, Page: 2}, now); len(last.Devices) != 24 {
		t.Errorf("last page has %d rows, want 24", len(last.Devices))
	}
	if past := searchDevices(all, deviceSearchQuery{Limit: 50, Page: 9}, now); len(past.Devices) != 0 || past.Total != 124 {
		t.Errorf("past-the-end page: %d rows, total %d", len(past.Devices), past.Total)
	}

	c := r.Counts
	want := deviceSearchCounts{All: 124, Online: 121, Offline: 3, Stale: 1, Never: 1, Critical: 1, Warning: 1, Outdated: 1, Decommissioned: 1}
	if c != want {
		t.Errorf("counts = %+v\nwant     %+v", c, want)
	}

	// "All" (no state) leaves decommissioned devices out; their own
	// filter still finds them.
	everything := searchDevices(all, deviceSearchQuery{Limit: 500}, now)
	for _, d := range everything.Devices {
		if d.Status == "decommissioned" {
			t.Errorf("decommissioned device %s listed without the decommissioned filter", d.Hostname)
		}
	}
	gone := searchDevices(all, deviceSearchQuery{Limit: 50, State: "decommissioned"}, now)
	if gone.Total != 1 || gone.Devices[0].Hostname != "globex-02" {
		t.Errorf("state=decommissioned = %v", hosts(gone.Devices))
	}

	st := searchDevices(all, deviceSearchQuery{Limit: 50, State: "offline", Sort: "-last_seen"}, now)
	if st.Total != 3 || st.Devices[0].Hostname != "acme-02" || st.Devices[2].Hostname != "globex-01" {
		t.Errorf("offline by last_seen desc = %v", hosts(st.Devices))
	}
	if st.Counts.All != 124 {
		t.Errorf("counts must ignore the state filter, got all=%d", st.Counts.All)
	}

	q := searchDevices(all, deviceSearchQuery{Limit: 50, Q: "ACME", Sort: "health"}, now)
	if q.Total != 3 || q.Devices[0].Hostname != "acme-02" || q.Counts.All != 3 {
		t.Errorf("q=acme sorted by health = %v (all=%d)", hosts(q.Devices), q.Counts.All)
	}
	cu := searchDevices(all, deviceSearchQuery{Limit: 50, CustomerID: &globex, State: "outdated"}, now)
	if cu.Total != 0 {
		t.Errorf("decommissioned devices are never outdated: %v", hosts(cu.Devices))
	}
}

func hosts(ds []deviceJSON) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Hostname
	}
	return out
}

// Workstations that are switched off (away) have their own filter and
// are not counted as offline; the tag filter matches automatic tags too.
func TestSearchDevicesAwayAndTag(t *testing.T) {
	now := time.Now()
	ago := now.Add(-2 * time.Hour)
	all := []deviceJSON{
		{Hostname: "srv", Status: "active", LastSeenAt: &ago, Tags: []string{"server"}, Health: "critical"},
		{Hostname: "laptop", Status: "active", LastSeenAt: &ago, Tags: []string{"workstation"}, AutoTags: []string{"workstation"},
			Health: "warning", Away: &store.AwayInfo{Since: ago, AsOf: ago}},
		{Hostname: "desk", Status: "active", Online: true, LastSeenAt: &now, Tags: []string{"workstation"}, Health: "healthy"},
	}
	res := searchDevices(all, deviceSearchQuery{Limit: 50}, now)
	if res.Counts.Away != 1 || res.Counts.Offline != 1 || res.Counts.Online != 1 {
		t.Fatalf("counts: %+v", res.Counts)
	}
	if r := searchDevices(all, deviceSearchQuery{State: "away", Limit: 50}, now); r.Total != 1 || r.Devices[0].Hostname != "laptop" {
		t.Fatalf("away: %+v", r.Devices)
	}
	if r := searchDevices(all, deviceSearchQuery{Tag: "workstation", Limit: 50}, now); r.Total != 2 {
		t.Fatalf("tag: %+v", r.Devices)
	}
}

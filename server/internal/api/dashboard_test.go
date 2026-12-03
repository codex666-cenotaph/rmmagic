package api

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestSummarizeJobs(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	a, b, hidden := uuid.New(), uuid.New(), uuid.New()
	hosts := map[uuid.UUID]string{a: "alpha", b: "bravo"}
	at := func(ago time.Duration) time.Time { return now.Add(-ago) }

	// newest first, as ListJobsSince returns them
	jobs := []store.JobLite{
		{ID: uuid.New(), Kind: "script", ScriptName: "Clean temp", DeviceID: a, Status: "failed", CreatedAt: at(10 * time.Minute)},
		{ID: uuid.New(), Kind: "script", ScriptName: "Clean temp", DeviceID: b, Status: "succeeded", CreatedAt: at(20 * time.Minute)},
		{ID: uuid.New(), Kind: "script", ScriptName: "Clean temp", DeviceID: hidden, Status: "failed", CreatedAt: at(25 * time.Minute)},
		{ID: uuid.New(), Kind: "agent_upgrade", DeviceID: b, Status: "timed_out", CreatedAt: at(2 * time.Hour)},
		{ID: uuid.New(), Kind: "script", ScriptName: "Inventory", DeviceID: a, Status: "succeeded", CreatedAt: at(3 * time.Hour)},
		{ID: uuid.New(), Kind: "script", ScriptName: "Inventory", DeviceID: a, Status: "running", CreatedAt: at(30 * time.Hour)}, // outside window
	}
	rangeSince := at(time.Hour)
	got := summarizeJobs(jobs, hosts, now, rangeSince, time.Minute, 60)

	if got.Total != 4 {
		t.Fatalf("total = %d, want 4 (hidden device and >24h job excluded)", got.Total)
	}
	if got.ByStatus["failed"] != 1 || got.ByStatus["timed_out"] != 1 || got.ByStatus["succeeded"] != 2 {
		t.Errorf("by_status = %v", got.ByStatus)
	}
	if got.Hourly[23] != 2 || got.Hourly[21] != 1 || got.Hourly[20] != 1 {
		t.Errorf("hourly = %v", got.Hourly)
	}
	sum := 0
	for _, c := range got.RangeCounts {
		sum += c
	}
	if sum != 2 || got.RangeCounts[50] != 1 || got.RangeCounts[40] != 1 {
		t.Errorf("range counts sum=%d, [50]=%d [40]=%d", sum, got.RangeCounts[50], got.RangeCounts[40])
	}
	if len(got.Scripts) != 3 {
		t.Fatalf("scripts = %+v", got.Scripts)
	}
	// failures first, then by runs: Clean temp (1 failed, 2 runs), Upgrade agent (1 failed, 1 run), Inventory.
	if got.Scripts[0].Name != "Clean temp" || got.Scripts[0].Runs != 2 || got.Scripts[0].Devices != 2 || got.Scripts[0].FailedDevices != 1 {
		t.Errorf("scripts[0] = %+v", got.Scripts[0])
	}
	if got.Scripts[1].Name != "Upgrade agent" || got.Scripts[2].Name != "Inventory" {
		t.Errorf("script order = %s, %s", got.Scripts[1].Name, got.Scripts[2].Name)
	}
	if len(got.Failures) != 2 || got.Failures[0].Hostname != "alpha" || got.Failures[1].Status != "timed_out" {
		t.Errorf("failures = %+v", got.Failures)
	}
	if len(got.Devices) != 2 {
		t.Errorf("devices = %+v", got.Devices)
	}
	for _, d := range got.Devices {
		if d.DeviceID == a && (d.Runs != 2 || d.Failed != 1) {
			t.Errorf("device a = %+v", d)
		}
	}
}

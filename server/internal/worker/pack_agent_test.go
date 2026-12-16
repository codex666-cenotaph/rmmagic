package worker

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Only results of the current digest count; stale or unknown detections
// are left out (unknown); failed runs and unreadable output carry an
// error (rules unknown, never healthy).
func TestAgentState(t *testing.T) {
	now := time.Now()
	dev := uuid.New()
	digests := map[string]string{"acme.q": "d1"}
	dets := []store.PackDetection{
		{DeviceID: dev, PackID: "acme.q", Digest: "d1", ProbeIndex: 0, State: "positive", ReportedAt: now},
		{DeviceID: dev, PackID: "acme.q", Digest: "d1", ProbeIndex: 1, State: "negative", ReportedAt: now},
		{DeviceID: dev, PackID: "acme.q", Digest: "d1", ProbeIndex: 2, State: "unknown", ReportedAt: now},
		{DeviceID: dev, PackID: "acme.q", Digest: "d1", ProbeIndex: 3, State: "positive", ReportedAt: now.Add(-2 * time.Hour)},
		{DeviceID: dev, PackID: "acme.q", Digest: "old", ProbeIndex: 4, State: "positive", ReportedAt: now},
		{DeviceID: dev, PackID: "acme.gone", Digest: "d1", ProbeIndex: 0, State: "positive", ReportedAt: now},
	}
	out, _ := json.Marshal(packs.MonitorOutput{Values: map[string]packs.Scalar{"depth": packs.Num(5)}})
	results := []store.PackResult{
		{PackID: "acme.q", Digest: "d1", MonitorID: "ok", CollectedAt: now, Output: out},
		{PackID: "acme.q", Digest: "d1", MonitorID: "failed", CollectedAt: now, Error: "exit code 1"},
		{PackID: "acme.q", Digest: "d1", MonitorID: "garbled", CollectedAt: now, Output: json.RawMessage(`[1]`)},
		{PackID: "acme.q", Digest: "old", MonitorID: "revoked", CollectedAt: now, Output: out},
	}
	d, s := agentState(now, digests, dets, results)
	if len(d) != 2 || !d[packs.ProbeKey("acme.q", 0)] || d[packs.ProbeKey("acme.q", 1)] {
		t.Fatalf("detections: %v", d)
	}
	if len(s) != 3 || s[packs.MonitorKey("acme.q", "ok")].Error != "" ||
		s[packs.MonitorKey("acme.q", "ok")].Output.Values["depth"] != packs.Num(5) ||
		s[packs.MonitorKey("acme.q", "failed")].Error != "exit code 1" ||
		s[packs.MonitorKey("acme.q", "garbled")].Error == "" {
		t.Fatalf("results: %+v", s)
	}
	if _, ok := s[packs.MonitorKey("acme.q", "revoked")]; ok {
		t.Fatal("result of an old digest used")
	}
	if d, s := agentState(now, digests, nil, nil); d != nil || s != nil {
		t.Fatal("no data must stay nil")
	}
}

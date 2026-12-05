package rollout

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const (
	oldV = "0.1.0-154-ga3ce7e4"
	newV = "0.1.0-158-g4fb4f5e"
)

func dev(host, running string) store.RolloutDevice {
	rel := uuid.New()
	return store.RolloutDevice{ID: uuid.New(), Hostname: host, OS: "linux", Arch: "amd64",
		AgentVersion: running, ReleaseID: &rel, TargetVersion: newV}
}

func online(ids ...uuid.UUID) func(uuid.UUID) bool {
	m := map[uuid.UUID]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return func(id uuid.UUID) bool { return m[id] }
}

func running() store.AgentRollout { return store.AgentRollout{ID: uuid.New(), Status: "running"} }

func TestStepOneAtATime(t *testing.T) {
	now := time.Now()
	a, b, c := dev("a", oldV), dev("b", newV), dev("c", oldV)
	devs := []store.RolloutDevice{a, b, c}
	conn := online(a.ID, b.ID, c.ID)

	r, changed, offer := Step(running(), devs, conn, now)
	if !changed || offer == nil || offer.ID != a.ID || *r.CurrentDeviceID != a.ID || r.CurrentVersion != newV {
		t.Fatalf("first step should offer a: %+v %v", r, offer)
	}
	// a is still updating: nothing happens, c waits its turn.
	devs[0].Phase, devs[0].OfferedVersion = "downloading", newV
	pa := now.Add(10 * time.Second)
	devs[0].PhaseAt = &pa
	if r2, changed, offer := Step(r, devs, conn, now.Add(20*time.Second)); changed || offer != nil || *r2.CurrentDeviceID != a.ID {
		t.Fatalf("should wait for a: %v %v", changed, offer)
	}
	// a reconnects on the new version: c is next (b is up to date).
	devs[0].AgentVersion = newV
	r, changed, offer = Step(r, devs, conn, now.Add(time.Minute))
	if !changed || offer == nil || offer.ID != c.ID || r.UpdatedCount != 1 {
		t.Fatalf("should move on to c: %+v %v", r, offer)
	}
	devs[2].AgentVersion = newV
	r, _, offer = Step(r, devs, conn, now.Add(2*time.Minute))
	if offer != nil || r.Status != "completed" || r.UpdatedCount != 2 || r.FinishedAt == nil {
		t.Fatalf("should complete: %+v", r)
	}
}

func TestStepPausesOnFailure(t *testing.T) {
	now := time.Now()
	a, c := dev("a", oldV), dev("c", oldV)
	devs := []store.RolloutDevice{a, c}
	conn := online(a.ID, c.ID)
	r, _, _ := Step(running(), devs, conn, now)
	devs[0].Phase, devs[0].OfferedVersion, devs[0].UpdateError = "failed", newV, "download failed: 404"
	r, changed, offer := Step(r, devs, conn, now.Add(time.Minute))
	if !changed || offer != nil || r.Status != "paused" || *r.PausedDeviceID != a.ID ||
		!strings.Contains(r.PausedReason, "download failed: 404") || r.CurrentDeviceID != nil {
		t.Fatalf("should pause on a: %+v", r)
	}
	// Paused jobs don't move.
	if _, changed, _ := Step(r, devs, conn, now.Add(2*time.Minute)); changed {
		t.Fatal("a paused job must not step")
	}
	// Resumed while skipping a: c is next.
	r.Status, r.SkippedDeviceIDs = "running", []uuid.UUID{a.ID}
	if _, _, offer := Step(r, devs, conn, now.Add(3*time.Minute)); offer == nil || offer.ID != c.ID {
		t.Fatalf("resume should skip a and offer c: %v", offer)
	}
	// Resumed without skipping: a gets another try.
	r.SkippedDeviceIDs = nil
	if _, _, offer := Step(r, devs, conn, now.Add(3*time.Minute)); offer == nil || offer.ID != a.ID {
		t.Fatalf("resume should retry a: %v", offer)
	}
}

func TestStepRolledBack(t *testing.T) {
	now := time.Now()
	a := dev("a", oldV)
	devs := []store.RolloutDevice{a}
	r, _, _ := Step(running(), devs, online(a.ID), now)
	devs[0].Phase, devs[0].OfferedVersion = "rolled_back", newV
	r, _, _ = Step(r, devs, online(a.ID), now.Add(time.Minute))
	if r.Status != "paused" || !strings.Contains(r.PausedReason, "rolled back") {
		t.Fatalf("rollback should pause: %+v", r)
	}
}

func TestStepTimeout(t *testing.T) {
	now := time.Now()
	a := dev("a", oldV)
	devs := []store.RolloutDevice{a}
	conn := online(a.ID)
	r, _, _ := Step(running(), devs, conn, now)
	devs[0].Phase, devs[0].OfferedVersion = "applied", newV
	pa := now.Add(time.Minute)
	devs[0].PhaseAt = &pa
	// Progress resets the clock.
	if r2, _, _ := Step(r, devs, conn, now.Add(StepTimeout+30*time.Second)); r2.Status != "running" {
		t.Fatalf("progress should keep it running: %+v", r2)
	}
	r, _, _ = Step(r, devs, conn, pa.Add(StepTimeout+time.Second))
	if r.Status != "paused" || !strings.Contains(r.PausedReason, "no progress") {
		t.Fatalf("should time out: %+v", r)
	}
}

func TestStepOffline(t *testing.T) {
	now := time.Now()
	a, b := dev("a", oldV), dev("b", oldV)
	devs := []store.RolloutDevice{a, b}
	// Only b is online: a is passed over, b is offered.
	r, _, offer := Step(running(), devs, online(b.ID), now)
	if offer == nil || offer.ID != b.ID {
		t.Fatalf("should offer online b: %v", offer)
	}
	devs[1].AgentVersion = newV
	// b done, a still offline: the job keeps running and waits.
	r, changed, offer := Step(r, devs, online(b.ID), now.Add(time.Minute))
	if !changed || offer != nil || r.Status != "running" || r.CurrentDeviceID != nil || r.UpdatedCount != 1 {
		t.Fatalf("should wait for offline a: %+v", r)
	}
	if _, changed, _ := Step(r, devs, online(b.ID), now.Add(2*time.Minute)); changed {
		t.Fatal("waiting for offline devices changes nothing")
	}
	// a comes back: it gets the update.
	if _, _, offer := Step(r, devs, online(a.ID, b.ID), now.Add(3*time.Minute)); offer == nil || offer.ID != a.ID {
		t.Fatalf("a should be offered when back: %v", offer)
	}
}

func TestStepOfferedDeviceDrops(t *testing.T) {
	now := time.Now()
	a, b := dev("a", oldV), dev("b", oldV)
	devs := []store.RolloutDevice{a, b}
	r, _, _ := Step(running(), devs, online(a.ID, b.ID), now)
	devs[0].Phase, devs[0].OfferedVersion = "offered", newV
	devs[0].PhaseAt = &now
	// a dropped before starting: move on to b.
	r, _, offer := Step(r, devs, online(b.ID), now.Add(10*time.Second))
	if offer == nil || offer.ID != b.ID {
		t.Fatalf("should move on to b: %v", offer)
	}
	devs[1].AgentVersion = newV
	// a reconnects and its re-sent offer is in progress: adopt, don't re-offer.
	devs[0].Phase = "downloading"
	pa := now.Add(time.Minute)
	devs[0].PhaseAt = &pa
	r, changed, offer := Step(r, devs, online(a.ID, b.ID), now.Add(time.Minute))
	if !changed || offer != nil || r.CurrentDeviceID == nil || *r.CurrentDeviceID != a.ID {
		t.Fatalf("should adopt a without a new offer: %+v %v", r, offer)
	}
}

func TestOutdated(t *testing.T) {
	d := dev("a", oldV)
	if !Outdated(d) {
		t.Fatal("older agent is outdated")
	}
	d.AgentVersion = "0.1.0-160-gabcdef0"
	if Outdated(d) {
		t.Fatal("newer agent is not outdated")
	}
	d.ReleaseID = nil
	d.AgentVersion = oldV
	if Outdated(d) {
		t.Fatal("no release for the platform: not outdated")
	}
}

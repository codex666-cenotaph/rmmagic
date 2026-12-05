// Package rollout decides the next step of a rolling agent update: which
// device to offer the update to, when the current one is done, and when
// the job pauses or completes. It is pure, so the worker and tests drive
// it the same way.
package rollout

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// StepTimeout is how long one device may take (download, verify, swap,
// reconnect) before the job pauses. It counts from the offer or the
// agent's last progress report, whichever is later.
const StepTimeout = 15 * time.Minute

// Outdated reports whether d runs an older agent than the newest release
// for its channel and platform. Devices without a release are never
// outdated.
func Outdated(d store.RolloutDevice) bool {
	return d.ReleaseID != nil && !version.AtLeast(d.AgentVersion, d.TargetVersion)
}

func inProgress(phase string) bool {
	switch phase {
	case "offered", "downloading", "verified", "applied":
		return true
	}
	return false
}

// Step advances running job r one step. It returns the new state, whether
// it changed, and the device to send an update offer to once the state is
// saved (nil for none).
//
// One device is updated at a time. A device counts as updated once it
// reconnects running the target version. A failure or rollback the agent
// reports, or no progress for StepTimeout, pauses the job. Offline
// devices are passed over; they are picked up when they reconnect while
// the job runs, and the job completes once no device is outdated.
func Step(r store.AgentRollout, devs []store.RolloutDevice, connected func(uuid.UUID) bool, now time.Time) (store.AgentRollout, bool, *store.RolloutDevice) {
	if r.Status != "running" {
		return r, false, nil
	}
	changed := false
	if r.CurrentDeviceID != nil {
		var cur *store.RolloutDevice
		for i := range devs {
			if devs[i].ID == *r.CurrentDeviceID {
				cur = &devs[i]
				break
			}
		}
		switch {
		case cur == nil: // deleted or decommissioned
			clearCurrent(&r)
		case version.AtLeast(cur.AgentVersion, r.CurrentVersion):
			r.UpdatedCount++
			clearCurrent(&r)
		case (cur.Phase == "failed" || cur.Phase == "rolled_back") && cur.OfferedVersion == r.CurrentVersion:
			msg := cur.UpdateError
			if msg == "" {
				msg = "the agent reported " + phaseLabel(cur.Phase)
			}
			pause(&r, cur.ID, fmt.Sprintf("%s: update to %s %s: %s",
				cur.Hostname, r.CurrentVersion, phaseLabel(cur.Phase), msg))
			return r, true, nil
		case cur.Phase == "offered" && !connected(cur.ID):
			// Went offline before it started: it gets the offer again on
			// reconnect. Move on meanwhile.
			clearCurrent(&r)
		default:
			last := now
			if r.CurrentStartedAt != nil {
				last = *r.CurrentStartedAt
			}
			if cur.PhaseAt != nil && cur.PhaseAt.After(last) {
				last = *cur.PhaseAt
			}
			if now.Sub(last) > StepTimeout {
				phase := cur.Phase
				if phase == "" {
					phase = "offered"
				}
				pause(&r, cur.ID, fmt.Sprintf("%s: no progress on the update to %s for %d minutes (last phase: %s, running %s)",
					cur.Hostname, r.CurrentVersion, int(StepTimeout/time.Minute), phaseLabel(phase), cur.AgentVersion))
				return r, true, nil
			}
			return r, false, nil
		}
		changed = true
	}

	skipped := map[uuid.UUID]bool{}
	for _, id := range r.SkippedDeviceIDs {
		skipped[id] = true
	}
	var pick, adopt *store.RolloutDevice
	waiting := 0
	for i := range devs {
		d := &devs[i]
		if !Outdated(*d) || skipped[d.ID] {
			continue
		}
		if !connected(d.ID) {
			waiting++
			continue
		}
		// Already updating to the target (an offer re-sent on reconnect):
		// follow it rather than offering a second time.
		if adopt == nil && inProgress(d.Phase) && d.OfferedVersion == d.TargetVersion &&
			d.PhaseAt != nil && now.Sub(*d.PhaseAt) < StepTimeout {
			adopt = d
		}
		if pick == nil {
			pick = d
		}
	}
	var offer *store.RolloutDevice
	switch {
	case adopt != nil:
		setCurrent(&r, adopt, now)
	case pick != nil:
		setCurrent(&r, pick, now)
		offer = pick
	case waiting == 0:
		r.Status = "completed"
		t := now
		r.FinishedAt = &t
	default:
		return r, changed, nil // only offline devices left: wait for them
	}
	return r, true, offer
}

func setCurrent(r *store.AgentRollout, d *store.RolloutDevice, now time.Time) {
	id, t := d.ID, now
	r.CurrentDeviceID = &id
	r.CurrentVersion = d.TargetVersion
	r.CurrentStartedAt = &t
}

func clearCurrent(r *store.AgentRollout) {
	r.CurrentDeviceID = nil
	r.CurrentVersion = ""
	r.CurrentStartedAt = nil
}

func pause(r *store.AgentRollout, deviceID uuid.UUID, reason string) {
	clearCurrent(r)
	r.Status = "paused"
	r.PausedDeviceID = &deviceID
	r.PausedReason = reason
}

func phaseLabel(p string) string {
	if p == "rolled_back" {
		return "rolled back"
	}
	return p
}

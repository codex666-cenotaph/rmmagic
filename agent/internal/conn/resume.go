package conn

import (
	"context"
	"time"
)

// Back from being away (docs/PACKS.md "Offline devices"): a laptop that
// was closed, a machine that lost its network. When the agent connects
// again, or notices that the wall clock jumped (the machine slept), it
// sends fresh stats and services, discovery-monitor snapshots and pack
// detection at once, and runs each pack monitor that is due once — no
// catch-up of the runs it missed, and the usual jitter. The server's
// health tree is then current within about a minute instead of after the
// next stats tick and monitor interval.

const (
	// refreshEvery bounds how often RefreshNow acts (a flapping
	// connection must not turn into an upload storm).
	refreshEvery = 2 * time.Minute
	// resumeTick / resumeGap: the wall clock is checked every resumeTick;
	// a jump larger than resumeGap means the machine slept.
	resumeTick = 15 * time.Second
	resumeGap  = 90 * time.Second
)

// RefreshNow sends current telemetry right away and lets pack monitors
// that are due run once. At most every refreshEvery; never blocks.
func (a *Agent) RefreshNow(reason string) {
	a.refreshMu.Lock()
	now := time.Now()
	if !a.lastRefresh.IsZero() && now.Sub(a.lastRefresh) < refreshEvery {
		a.refreshMu.Unlock()
		return
	}
	a.lastRefresh = now
	a.refreshMu.Unlock()
	a.Log.Info("sending fresh telemetry", "reason", reason)
	poke(a.statsNow)
	poke(a.monitorsNow)
	if a.Packs != nil {
		a.Packs.Resume()
	}
}

func poke(c chan struct{}) {
	if c == nil {
		return
	}
	select {
	case c <- struct{}{}:
	default:
	}
}

// resumeWatch notices a resume from sleep: the monotonic clock (which
// timers use) stops during suspend on Linux, the wall clock does not.
func (a *Agent) resumeWatch(ctx context.Context) {
	t := time.NewTicker(resumeTick)
	defer t.Stop()
	last := time.Now().Round(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now().Round(0)
		if gap := now.Sub(last); gap > resumeGap {
			a.Log.Info("resumed after a pause", "gap", gap.Round(time.Second).String())
			a.TriggerPackSync()
			a.RefreshNow("resumed")
		}
		last = now
	}
}

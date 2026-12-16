package conn

import (
	"io"
	"log/slog"
	"testing"
)

// After a reconnect the agent sends stats and monitor snapshots at once,
// at most every refreshEvery (a flapping connection is no upload storm).
func TestRefreshNowPokesOnceAndRateLimits(t *testing.T) {
	a := &Agent{Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		statsNow: make(chan struct{}, 1), monitorsNow: make(chan struct{}, 1)}
	a.RefreshNow("connected")
	select {
	case <-a.statsNow:
	default:
		t.Fatal("stats not triggered")
	}
	select {
	case <-a.monitorsNow:
	default:
		t.Fatal("monitors not triggered")
	}
	a.RefreshNow("connected")
	select {
	case <-a.statsNow:
		t.Fatal("refresh not rate-limited")
	default:
	}
	// Never blocks, even when nobody reads.
	a.lastRefresh = a.lastRefresh.Add(-2 * refreshEvery)
	a.RefreshNow("resumed")
	a.lastRefresh = a.lastRefresh.Add(-2 * refreshEvery)
	a.RefreshNow("resumed")
}

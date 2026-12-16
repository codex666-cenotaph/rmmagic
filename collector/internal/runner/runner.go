// Package runner schedules BMC polls: it refreshes the target list from
// the server every minute, polls each target on its interval (a few at
// a time), and uploads the snapshots.
package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/codex666-cenotaph/rmmagic/collector/internal/api"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/redfish"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// Server is the part of the API client the runner needs.
type Server interface {
	Targets(ctx context.Context) ([]hardware.Target, error)
	PostSnapshots(ctx context.Context, snaps []hardware.Snapshot) error
}

// Runner polls the collector's targets.
type Runner struct {
	Server      Server
	ID          *identity.Identity
	Log         *slog.Logger
	Concurrency int
	// RefreshEvery is how often the target list is fetched.
	RefreshEvery time.Duration
	// Tick is the scheduling granularity.
	Tick time.Duration
	// PollTimeout bounds one poll of one BMC.
	PollTimeout time.Duration

	mu      sync.Mutex
	targets map[string]*target
}

type target struct {
	t      hardware.Target
	client *redfish.Client
	next   time.Time
	// key identifies the connection settings the client was built with.
	key string
}

func (r *Runner) defaults() {
	if r.Concurrency <= 0 {
		r.Concurrency = 4
	}
	if r.RefreshEvery <= 0 {
		r.RefreshEvery = time.Minute
	}
	if r.Tick <= 0 {
		r.Tick = 5 * time.Second
	}
	if r.PollTimeout <= 0 {
		r.PollTimeout = 90 * time.Second
	}
	if r.targets == nil {
		r.targets = map[string]*target{}
	}
}

// Run blocks until ctx ends, then logs out of every BMC session.
func (r *Runner) Run(ctx context.Context) error {
	r.defaults()
	defer r.closeAll()
	var lastRefresh time.Time
	tick := time.NewTicker(r.Tick)
	defer tick.Stop()
	for {
		if time.Since(lastRefresh) >= r.RefreshEvery {
			if err := r.Refresh(ctx); err != nil {
				r.Log.Warn("refresh targets failed", "error", err)
				if errors.Is(err, api.ErrUnauthorized) {
					r.dropAll()
				}
			}
			lastRefresh = time.Now()
		}
		r.PollDue(ctx, time.Now())
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// Refresh replaces the target list with the server's.
func (r *Runner) Refresh(ctx context.Context) error {
	r.defaults()
	list, err := r.Server.Targets(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	for _, t := range list {
		seen[t.ID] = true
		key := t.Address + "|" + t.TLSFingerprint + "|" + t.Username + "|" + t.PasswordBox
		cur, ok := r.targets[t.ID]
		if !ok {
			r.targets[t.ID] = &target{t: t, key: key}
			continue
		}
		if cur.key != key && cur.client != nil {
			go cur.client.Close(context.Background())
			cur.client = nil
		}
		cur.t, cur.key = t, key
	}
	for id, cur := range r.targets {
		if !seen[id] {
			if cur.client != nil {
				go cur.client.Close(context.Background())
			}
			delete(r.targets, id)
		}
	}
	return nil
}

// PollDue polls every target whose time has come and uploads the results.
func (r *Runner) PollDue(ctx context.Context, now time.Time) {
	r.defaults()
	r.mu.Lock()
	var due []*target
	for _, t := range r.targets {
		if !t.next.After(now) {
			due = append(due, t)
			interval := time.Duration(max(t.t.PollIntervalS, 30)) * time.Second
			t.next = now.Add(interval)
		}
	}
	r.mu.Unlock()
	if len(due) == 0 {
		return
	}
	snaps := make([]hardware.Snapshot, len(due))
	sem := make(chan struct{}, r.Concurrency)
	var wg sync.WaitGroup
	for i, t := range due {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, r.PollTimeout)
			defer cancel()
			snaps[i] = r.poll(pctx, t)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	if err := r.Server.PostSnapshots(ctx, snaps); err != nil {
		r.Log.Warn("upload snapshots failed", "count", len(snaps), "error", err)
	}
}

func (r *Runner) poll(ctx context.Context, t *target) hardware.Snapshot {
	snap := hardware.Snapshot{TargetID: t.t.ID}
	fail := func(err error, fp string) hardware.Snapshot {
		snap.CollectedAt = time.Now().UTC()
		snap.Error = err.Error()
		snap.ObservedFingerprint = fp
		r.Log.Info("poll failed", "target", t.t.Name, "address", t.t.Address, "error", err)
		return snap
	}
	if t.t.TLSFingerprint == "" || t.t.PasswordBox == "" {
		// Not pinned yet: only report the certificate, send nothing.
		fp, err := redfish.Fingerprint(ctx, t.t.Address)
		if err != nil {
			return fail(err, "")
		}
		return fail(redfish.ErrNotPinned, fp)
	}
	r.mu.Lock()
	client := t.client
	r.mu.Unlock()
	if client == nil {
		sealed, err := base64.StdEncoding.DecodeString(t.t.PasswordBox)
		if err != nil {
			return fail(errors.New("bad password box"), "")
		}
		pw, err := r.ID.OpenPassword(t.t.ID, sealed)
		if err != nil {
			return fail(err, "")
		}
		client = redfish.New(t.t.Address, t.t.TLSFingerprint, t.t.Username, pw)
		r.mu.Lock()
		t.client = client
		r.mu.Unlock()
	}
	s, err := client.Poll(ctx)
	if err != nil {
		return fail(err, client.Observed())
	}
	s.TargetID = t.t.ID
	s.ObservedFingerprint = client.Observed()
	return s
}

func (r *Runner) dropAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, t := range r.targets {
		if t.client != nil {
			go t.client.Close(context.Background())
		}
		delete(r.targets, id)
	}
}

func (r *Runner) closeAll() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.targets {
		if t.client != nil {
			t.client.Close(ctx)
		}
	}
}

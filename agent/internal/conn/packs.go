package conn

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/packrun"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// Monitoring packs, agent phase (docs/PACKS.md "Agent phase"): fetch the
// signed bundle every few minutes (POST /agent/v1/packs), run it
// (packrun), upload results (POST /agent/v1/pack-results).

const (
	packSyncInterval = 5 * time.Minute
	packSyncRetry    = 2 * time.Minute
	// packSyncUnsupported: the server has no pack endpoint (older
	// server); ask again rarely.
	packSyncUnsupported = time.Hour
	packFlushInterval   = 30 * time.Second
	packFlushDebounce   = 3 * time.Second
	// packMonitorsPerPost keeps an upload well below the server's 4 MiB
	// body limit even when every stdout is 64 KiB of escaped bytes.
	packMonitorsPerPost = 5
	maxBundleResponse   = packbundle.MaxPayloadBytes*2 + 64<<10
)

// newPackRunner builds the runner for this agent; the pinned command key
// is read at each verification.
func (a *Agent) newPackRunner() *packrun.Runner {
	up := &packUploader{notify: make(chan struct{}, 1),
		dets: map[string]pendingDet{}, mons: map[string]pendingMon{}}
	a.packUp = up
	r := &packrun.Runner{
		Log:       a.Log,
		StateDir:  a.StateDir,
		DeviceID:  a.ID.DeviceID,
		PinnedKey: a.commandKey,
		Env:       discovery.DefaultEnv(),
		Sink:      up,
	}
	if a.Discovery != nil {
		r.Software = a.Discovery.Installed
	}
	return r
}

// TriggerPackSync asks the sync loop to fetch the bundle now (after the
// command key was pinned). Never blocks.
func (a *Agent) TriggerPackSync() {
	if a.packSync == nil {
		return
	}
	select {
	case a.packSync <- struct{}{}:
	default:
	}
}

// startPacks restores the stored bundle and starts the runner, the sync
// loop and the uploader.
func (a *Agent) startPacks(ctx context.Context) {
	if a.Packs == nil {
		return
	}
	if err := a.Packs.Load(); err != nil {
		a.Log.Warn("monitoring packs: stored bundle not used", "error", err)
	}
	go a.Packs.Run(ctx)
	go a.packSyncLoop(ctx)
	go a.packUploadLoop(ctx)
}

func (a *Agent) packSyncLoop(ctx context.Context) {
	next := 5 * time.Second
	for {
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-a.packSync:
			t.Stop()
		}
		next = a.syncPacks(ctx)
	}
}

// syncPacks fetches and applies the bundle once and returns when to sync
// again. A bundle that does not verify is refused and the running one
// stays.
func (a *Agent) syncPacks(ctx context.Context) time.Duration {
	body, _ := json.Marshal(map[string]any{"agent_version": version.Version})
	status, raw, err := a.signedRequest(ctx, "/agent/v1/packs", body, maxBundleResponse)
	jittered := func(d time.Duration) time.Duration { return d + time.Duration(rand.Int64N(int64(d/10)+1)) }
	switch {
	case err != nil:
		a.Log.Warn("monitoring packs: fetch failed", "error", err)
		return jittered(packSyncRetry)
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return packSyncUnsupported
	case status != http.StatusOK:
		a.Log.Warn("monitoring packs: fetch rejected", "status", status)
		return jittered(packSyncInterval)
	}
	var env packbundle.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		a.Log.Error("monitoring packs: unreadable bundle refused", "error", err)
		return jittered(packSyncInterval)
	}
	if err := a.Packs.Accept(env); err != nil {
		if errors.Is(err, packbundle.ErrNoKey) {
			a.Log.Info("monitoring packs: no command key pinned yet; the bundle is refused until the gateway connection pins it")
			return jittered(packSyncRetry)
		}
		a.Log.Error("monitoring packs: bundle refused; keeping the last valid one", "error", err)
	}
	return jittered(packSyncInterval)
}

// signedRequest sends a device-signed JSON POST and returns the status
// and the response body (up to limit bytes).
func (a *Agent) signedRequest(ctx context.Context, path string, body []byte, limit int64) (int, []byte, error) {
	ts := time.Now().Unix()
	req, err := http.NewRequestWithContext(ctx, "POST", a.ID.ServerURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-Id", a.ID.DeviceID)
	req.Header.Set("X-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(devicesig.SignRequest(a.Key, ts, body)))
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return resp.StatusCode, raw, err
}

// --- result upload ---

// packUploader keeps the latest unsent result per probe and per monitor
// (so it is bounded by what the bundle contains) and uploads them in
// batches. A failed upload keeps them for the next try.
type packUploader struct {
	mu     sync.Mutex
	seq    uint64
	dets   map[string]pendingDet // pack#index
	mons   map[string]pendingMon // pack/monitor
	notify chan struct{}
}

type pendingDet struct {
	seq uint64
	rep packrun.DetectionReport
}

type pendingMon struct {
	seq uint64
	rep packrun.MonitorReport
}

func (u *packUploader) Detections(packID string, reps []packrun.DetectionReport) {
	u.mu.Lock()
	for k, d := range u.dets {
		if d.rep.PackID == packID {
			delete(u.dets, k)
		}
	}
	for _, r := range reps {
		u.seq++
		u.dets[r.PackID+"#"+strconv.Itoa(r.Index)] = pendingDet{u.seq, r}
	}
	u.mu.Unlock()
	u.poke()
}

func (u *packUploader) Monitor(r packrun.MonitorReport) {
	u.mu.Lock()
	u.seq++
	u.mons[r.PackID+"/"+r.MonitorID] = pendingMon{u.seq, r}
	u.mu.Unlock()
	u.poke()
}

func (u *packUploader) poke() {
	select {
	case u.notify <- struct{}{}:
	default:
	}
}

func (a *Agent) packUploadLoop(ctx context.Context) {
	u := a.packUp
	t := time.NewTicker(packFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-u.notify:
			// Let results of the same moment collect into one upload.
			select {
			case <-ctx.Done():
				return
			case <-time.After(packFlushDebounce):
			}
		}
		a.flushPackResults(ctx)
	}
}

// flushPackResults uploads everything pending. Entries replaced while an
// upload was in flight stay pending.
func (a *Agent) flushPackResults(ctx context.Context) {
	u := a.packUp
	u.mu.Lock()
	dets := make([]pendingDet, 0, len(u.dets))
	for _, d := range u.dets {
		dets = append(dets, d)
	}
	mons := make([]pendingMon, 0, len(u.mons))
	for _, m := range u.mons {
		mons = append(mons, m)
	}
	u.mu.Unlock()
	if len(dets) == 0 && len(mons) == 0 {
		return
	}
	sort.Slice(mons, func(i, j int) bool { return mons[i].seq < mons[j].seq })

	first := true
	for first || len(mons) > 0 {
		var batch []pendingMon
		n := min(packMonitorsPerPost, len(mons))
		batch, mons = mons[:n], mons[n:]
		req := map[string]any{"sent_at": time.Now().UTC(), "detections": []packrun.DetectionReport{},
			"monitors": []packrun.MonitorReport{}}
		var sendDets []pendingDet
		if first {
			sendDets = dets
			reps := make([]packrun.DetectionReport, len(dets))
			for i, d := range dets {
				reps[i] = d.rep
			}
			req["detections"] = reps
		}
		first = false
		reps := make([]packrun.MonitorReport, len(batch))
		for i, m := range batch {
			reps[i] = m.rep
		}
		req["monitors"] = reps
		body, err := json.Marshal(req)
		if err != nil {
			return
		}
		status, _, err := a.signedRequest(ctx, "/agent/v1/pack-results", body, 4096)
		switch {
		case err != nil:
			a.Log.Warn("monitoring packs: result upload failed; kept for the next try", "error", err)
			return
		case status == http.StatusNotFound:
			// An older server: nothing to keep results for.
			u.drop(sendDets, batch)
			return
		case status != http.StatusAccepted:
			a.Log.Warn("monitoring packs: result upload rejected", "status", status)
			if status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge {
				u.drop(sendDets, batch) // would be refused again
			}
			return
		}
		u.drop(sendDets, batch)
	}
}

// drop removes sent entries unless they were replaced meanwhile.
func (u *packUploader) drop(dets []pendingDet, mons []pendingMon) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, d := range dets {
		k := d.rep.PackID + "#" + strconv.Itoa(d.rep.Index)
		if cur, ok := u.dets[k]; ok && cur.seq == d.seq {
			delete(u.dets, k)
		}
	}
	for _, m := range mons {
		k := m.rep.PackID + "/" + m.rep.MonitorID
		if cur, ok := u.mons[k]; ok && cur.seq == m.seq {
			delete(u.mons, k)
		}
	}
}

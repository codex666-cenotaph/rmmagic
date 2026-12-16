package conn

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
)

const (
	// DefaultDiscoveryInterval is how often software detection re-runs
	// when neither the command line nor the server says otherwise.
	DefaultDiscoveryInterval = 6 * time.Hour
	// Bounds for a server-provided interval.
	minDiscoveryInterval = 15 * time.Minute
	maxDiscoveryInterval = 7 * 24 * time.Hour

	monitorInterval = statsInterval
	// discoveryRetry is the delay after a failed upload, so a server that
	// was unreachable at agent start gets the report soon after.
	discoveryRetry = 5 * time.Minute
)

// TriggerDiscovery asks the discovery loop to run a pass now. Never
// blocks; extra triggers while one is pending are dropped.
func (a *Agent) TriggerDiscovery() {
	if a.rediscover == nil {
		return
	}
	select {
	case a.rediscover <- struct{}{}:
	default:
	}
}

// discoveryLoop detects installed software at start and then every
// DiscoveryInterval, uploading each report. New software is therefore
// picked up on the next pass (or immediately on an inventory refresh),
// and existing hosts are covered as soon as they run this agent version.
func (a *Agent) discoveryLoop(ctx context.Context) {
	interval := a.DiscoveryInterval
	if interval <= 0 {
		interval = DefaultDiscoveryInterval
	}
	for {
		next := interval
		rep := a.Discovery.Discover(ctx)
		if ctx.Err() != nil {
			return
		}
		names := make([]string, 0, len(rep.Detections))
		for _, d := range rep.Detections {
			state := "installed"
			if d.Active {
				state = "active"
			}
			names = append(names, d.Name+"="+state)
		}
		a.Log.Info("software discovery finished", "detected", names)

		if srv, err := a.uploadDiscovery(ctx, rep); err != nil {
			a.Log.Warn("discovery upload failed", "error", err)
			next = min(discoveryRetry, interval)
		} else if srv > 0 {
			interval = srv
			next = srv
		}
		// Push a monitor snapshot right away so a freshly discovered host
		// shows data without waiting a full stats interval.
		a.uploadMonitors(ctx)

		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-a.rediscover:
			t.Stop()
		}
	}
}

// monitorLoop runs the monitors of discovered software on the stats
// cadence. Nothing is sent while nothing is monitored.
func (a *Agent) monitorLoop(ctx context.Context) {
	t := time.NewTicker(monitorInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.uploadMonitors(ctx)
		case <-a.monitorsNow:
			a.uploadMonitors(ctx)
		}
	}
}

func (a *Agent) uploadMonitors(ctx context.Context) {
	snaps := a.Discovery.CollectMonitors(ctx)
	if len(snaps) == 0 {
		return
	}
	body, err := json.Marshal(map[string]any{
		"collected_at": time.Now().UTC(),
		"monitors":     snaps,
	})
	if err != nil {
		return
	}
	if _, err := a.signedPost(ctx, "/agent/v1/monitors", body); err != nil {
		a.Log.Warn("monitor upload failed", "error", err)
	}
}

// uploadDiscovery sends a discovery report and returns the interval the
// server wants (0 = keep the current one).
func (a *Agent) uploadDiscovery(ctx context.Context, rep discovery.Report) (time.Duration, error) {
	body, err := json.Marshal(rep)
	if err != nil {
		return 0, err
	}
	raw, err := a.signedPost(ctx, "/agent/v1/discovery", body)
	if err != nil {
		return 0, err
	}
	var out struct {
		IntervalS int64 `json:"interval_s"`
	}
	if json.Unmarshal(raw, &out) != nil || out.IntervalS <= 0 {
		return 0, nil
	}
	iv := time.Duration(out.IntervalS) * time.Second
	return min(max(iv, minDiscoveryInterval), maxDiscoveryInterval), nil
}

// signedPost sends a device-signed JSON POST (same scheme as stats and
// inventory uploads) and returns the response body on 202.
func (a *Agent) signedPost(ctx context.Context, path string, body []byte) ([]byte, error) {
	ts := time.Now().Unix()
	req, err := http.NewRequestWithContext(ctx, "POST", a.ID.ServerURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-Id", a.ID.DeviceID)
	req.Header.Set("X-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Signature",
		base64.StdEncoding.EncodeToString(devicesig.SignRequest(a.Key, ts, body)))
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusAccepted {
		return nil, fmt.Errorf("%s rejected: %d", path, resp.StatusCode)
	}
	return raw, nil
}

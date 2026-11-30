package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

const (
	maxDiscoveryBytes = 256 << 10
	maxMonitorBytes   = 4 << 20
	maxDetections     = 200
	maxMonitorsPerReq = 50
	maxShortField     = 200
	maxListEntries    = 50

	// DefaultDiscoveryInterval is how often agents re-run software
	// discovery unless RMM_DISCOVERY_INTERVAL says otherwise.
	DefaultDiscoveryInterval = 6 * time.Hour
	minDiscoveryInterval     = 15 * time.Minute
	maxDiscoveryInterval     = 7 * 24 * time.Hour
)

var softwareNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ClampDiscoveryInterval bounds a configured interval to what agents
// accept.
func ClampDiscoveryInterval(d time.Duration) time.Duration {
	return min(max(d, minDiscoveryInterval), maxDiscoveryInterval)
}

func (s *Server) discoveryInterval() time.Duration {
	if s.DiscoveryInterval <= 0 {
		return DefaultDiscoveryInterval
	}
	return ClampDiscoveryInterval(s.DiscoveryInterval)
}

// agentUpdateJSON names a newer downloadable agent release for a device.
type agentUpdateJSON struct {
	ReleaseID uuid.UUID `json:"release_id"`
	Version   string    `json:"version"`
}

// availableAgentUpdate returns the newest downloadable release on the
// device's channel/platform when the device runs something older, so the
// Software tab can offer the update that enables discovery. nil when the
// device is current, the versions aren't comparable, or nothing exists.
func availableAgentUpdate(ctx context.Context, tx pgx.Tx, d store.Device) *agentUpdateJSON {
	channel := d.UpdateChannel
	if channel == "" {
		channel = "stable"
	}
	rel, err := store.LatestDownloadableRelease(ctx, tx, channel, d.OS, d.Arch)
	if err != nil {
		return nil
	}
	if c, ok := version.Compare(rel.Version, d.AgentVersion); !ok || c <= 0 {
		return nil
	}
	return &agentUpdateJSON{ReleaseID: rel.ID, Version: rel.Version}
}

func validShort(v string) bool { return len(v) <= maxShortField }

func validList(l []string) bool {
	if len(l) > maxListEntries {
		return false
	}
	for _, v := range l {
		if !validShort(v) {
			return false
		}
	}
	return true
}

// handleAgentDiscovery ingests a software discovery report (sent at
// agent start, every discovery interval, and after an inventory
// refresh). The response tells the agent how often to re-run discovery,
// so the interval is controlled server-side.
//
// Unknown fields are tolerated (unlike stats/inventory) so agents can
// grow the detection format without breaking older servers.
func (s *Server) handleAgentDiscovery(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDiscoveryBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}

	var req struct {
		RanAt      time.Time                `json:"ran_at"`
		Rules      []string                 `json:"rules"`
		Detections []store.DetectedSoftware `json:"detections"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Rules) > maxDetections || len(req.Detections) > maxDetections {
		writeError(w, http.StatusBadRequest, "too many rules")
		return
	}
	for _, name := range req.Rules {
		if !softwareNameRE.MatchString(name) {
			writeError(w, http.StatusBadRequest, "invalid rule name")
			return
		}
	}
	seen := map[string]bool{}
	found := make([]store.DetectedSoftware, 0, len(req.Detections))
	for _, d := range req.Detections {
		if !softwareNameRE.MatchString(d.Name) || seen[d.Name] {
			writeError(w, http.StatusBadRequest, "invalid or duplicate detection name")
			return
		}
		if !validShort(d.DisplayName) || !validShort(d.Category) || !validShort(d.Version) ||
			!validShort(d.Monitor) || !validList(d.Variants) || !validList(d.Evidence) {
			writeError(w, http.StatusBadRequest, "detection field too long")
			return
		}
		seen[d.Name] = true
		// The agent only reports installed software; tolerate (skip)
		// explicit not-installed entries.
		if !d.Installed && !d.Active {
			continue
		}
		found = append(found, d)
	}
	ranAt := req.RanAt
	now := time.Now()
	if ranAt.IsZero() || ranAt.After(now.Add(time.Minute)) || ranAt.Before(now.Add(-24*time.Hour)) {
		ranAt = now
	}

	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		return store.ApplyDiscovery(r.Context(), tx, tenantID, deviceID, ranAt, req.Rules, found)
	})
	if err != nil {
		s.Log.Error("discovery ingest failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"interval_s": int64(s.discoveryInterval() / time.Second),
	})
}

// handleAgentMonitors ingests monitor snapshots for discovered software
// (Docker containers, Kubernetes nodes/pods), sent every minute while
// the software is monitored.
func (s *Server) handleAgentMonitors(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMonitorBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}

	var req struct {
		CollectedAt time.Time `json:"collected_at"`
		Monitors    map[string]struct {
			Status string          `json:"status"`
			Error  string          `json:"error"`
			Data   json.RawMessage `json:"data"`
		} `json:"monitors"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Monitors) == 0 || len(req.Monitors) > maxMonitorsPerReq {
		writeError(w, http.StatusBadRequest, "monitors must contain 1-50 entries")
		return
	}
	snaps := make(map[string]store.MonitorSnapshot, len(req.Monitors))
	for name, m := range req.Monitors {
		if !softwareNameRE.MatchString(name) {
			writeError(w, http.StatusBadRequest, "invalid monitor name")
			return
		}
		if m.Status != "ok" && m.Status != "error" {
			writeError(w, http.StatusBadRequest, "status must be ok or error")
			return
		}
		if len(m.Error) > 2000 {
			m.Error = m.Error[:2000]
		}
		if m.Status == "error" && m.Error == "" {
			m.Error = "unknown error"
		}
		if len(m.Data) > 0 && !json.Valid(m.Data) {
			writeError(w, http.StatusBadRequest, "invalid monitor data")
			return
		}
		snaps[name] = store.MonitorSnapshot{Status: m.Status, Error: m.Error, Data: m.Data}
	}
	// Freshness is judged by server receipt time: an agent clock that
	// runs behind must not make live data look stale (or vice versa).
	collectedAt := time.Now()

	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		return store.UpsertMonitors(r.Context(), tx, tenantID, deviceID, collectedAt, snaps)
	})
	if err != nil {
		s.Log.Error("monitor ingest failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

// handleDeviceSoftware returns what discovery found on one device plus
// the latest monitor snapshots (containers, cluster state).
func (s *Server) handleDeviceSoftware(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var dd store.DeviceDiscovery
	var upd *agentUpdateJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id)
		if err != nil {
			return err
		}
		dd, err = store.GetDeviceDiscovery(ctx, tx, id)
		if err != nil {
			return err
		}
		upd = availableAgentUpdate(ctx, tx, d)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"discovered_at": dd.RanAt,
		"rules":         dd.Rules,
		"interval_s":    int64(s.discoveryInterval() / time.Second),
		"software":      dd.Software,
		"monitors":      dd.Monitors,
		// Newer agent release for this device, if any (null otherwise).
		"agent_update": upd,
	})
}

// handleListSoftware is the fleet view: every device with discovered
// software the caller may see, optionally filtered by ?name=docker.
func (s *Server) handleListSoftware(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	name := r.URL.Query().Get("name")
	if name != "" && !softwareNameRE.MatchString(name) {
		writeError(w, http.StatusBadRequest, "invalid software name")
		return
	}
	out := []store.FleetSoftware{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		rows, err := store.ListFleetSoftware(ctx, tx, name)
		if err != nil {
			return err
		}
		all := p.HasTenantWide(auth.PermDevicesRead)
		allowedCustomers := map[uuid.UUID]bool{}
		if !all {
			for _, id := range p.CustomerIDsWith(auth.PermDevicesRead) {
				allowedCustomers[id] = true
			}
		}
		siteOK := map[uuid.UUID]bool{}
		for _, row := range rows {
			if !all && !allowedCustomers[row.CustomerID] {
				ok, cached := siteOK[row.SiteID]
				if !cached {
					ok = requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeSite, ID: row.SiteID}) == nil
					siteOK[row.SiteID] = ok
				}
				if !ok {
					continue
				}
			}
			out = append(out, row)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"software": out})
}

// handleRefreshSoftware asks a connected agent to re-run software
// discovery now (the agent also refreshes its inventory). The response
// tells the dashboard what to expect, so it can show progress instead of
// silently waiting:
//   - requested: false when the agent isn't connected (it re-runs
//     discovery by itself when it next starts);
//   - discovered_at: the last report before this request — the dashboard
//     polls until it changes;
//   - ever_discovered: false when this device has never sent a discovery
//     report. Agents with discovery report within seconds of connecting,
//     so a connected agent that never has is a build that predates
//     discovery and ignores the request — the dashboard says so at once;
//   - agent_update: the newer release to roll out, if there is one.
func (s *Server) handleRefreshSoftware(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var d store.Device
	var dd store.DeviceDiscovery
	var upd *agentUpdateJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if d, err = getAuthorizedDevice(r, tx, auth.PermDevicesManage, id); err != nil {
			return err
		}
		if dd, err = store.GetDeviceDiscovery(ctx, tx, id); err != nil {
			return err
		}
		upd = availableAgentUpdate(ctx, tx, d)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	sent := false
	if s.Gateway != nil && d.Status == "active" {
		sent = s.Gateway.RequestInventoryRefresh(ctx, id)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"requested":       sent,
		"discovered_at":   dd.RanAt,
		"ever_discovered": dd.RanAt != nil,
		"agent_version":   d.AgentVersion,
		"agent_update":    upd,
	})
}

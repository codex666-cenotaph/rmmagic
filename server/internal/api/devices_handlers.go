package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// onlineWindow: a device is shown online if it has been seen within
// three heartbeat intervals.
const onlineWindow = 90 * time.Second

type deviceJSON struct {
	ID           uuid.UUID `json:"id"`
	SiteID       uuid.UUID `json:"site_id"`
	SiteName     string    `json:"site_name"`
	CustomerID   uuid.UUID `json:"customer_id"`
	CustomerName string    `json:"customer_name"`
	Hostname     string    `json:"hostname"`
	OS           string    `json:"os"`
	Arch         string    `json:"arch"`
	AgentVersion string    `json:"agent_version"`
	Status       string    `json:"status"`
	Tags         []string  `json:"tags"`
	// AutoTags are the tags in Tags that no person set (granted by
	// monitoring packs, docs/PACKS.md "Automatic tags").
	AutoTags      []string `json:"auto_tags"`
	UpdateChannel string   `json:"update_channel"`
	Online        bool     `json:"online"`
	// Health is the worst of the device's script health checks and its
	// monitoring pack tree: healthy / warning / critical, or "unknown"
	// when neither has reported.
	Health string `json:"health"`
	// HealthReason, when set, is the one cause behind the health state:
	// "pending_reboot" when the only warnings are pending reboots.
	HealthReason string `json:"health_reason,omitempty"`
	// ScreenConnect: installed / missing (per the services inventory) or
	// unknown when no services were reported.
	ScreenConnect string     `json:"screenconnect"`
	LastSeenAt    *time.Time `json:"last_seen_at"`
	CreatedAt     time.Time  `json:"created_at"`
	// Away is set while the device is offline and allowed to be (it does
	// not run the Agent pack's offline rule): Health is then its last
	// known state, as of Away.AsOf (docs/PACKS.md "Offline devices").
	Away *store.AwayInfo `json:"away"`
	// IdentityScheme is the scheme of the device's identity key
	// ("ed25519+ml-dsa-65"; "ed25519" for a key enrolled before the switch
	// to post-quantum signatures, which the server refuses: MustReenroll).
	IdentityScheme string `json:"identity_scheme"`
	MustReenroll   bool   `json:"must_reenroll"`
}

func toDeviceJSON(d store.Device, h store.HealthSummary) deviceJSON {
	health := h.Status
	online := d.Status == "active" && d.LastSeenAt != nil && time.Since(*d.LastSeenAt) < onlineWindow
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	if health == "" {
		health = store.HealthUnknown
	}
	return deviceJSON{
		ID: d.ID, SiteID: d.SiteID, SiteName: d.SiteName,
		CustomerID: d.CustomerID, CustomerName: d.CustomerName,
		Hostname: d.Hostname, OS: d.OS, Arch: d.Arch,
		AgentVersion: d.AgentVersion, Status: d.Status, Tags: tags, AutoTags: autoOnlyTags(d),
		UpdateChannel: d.UpdateChannel, Online: online, Health: health, HealthReason: h.Reason,
		ScreenConnect: store.ScreenConnectUnknown,
		LastSeenAt:    d.LastSeenAt, CreatedAt: d.CreatedAt,
		IdentityScheme: d.IdentityScheme,
		MustReenroll:   d.Status == "active" && d.IdentityScheme == store.KeySchemeClassical,
	}
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	out := []deviceJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		health, err := store.DeviceHealthMap(ctx, tx)
		if err != nil {
			return err
		}
		sc, err := store.ScreenConnectStates(ctx, tx)
		if err != nil {
			return err
		}
		away, err := store.AwayDevices(ctx, tx)
		if err != nil {
			return err
		}
		withSC := func(j deviceJSON) deviceJSON {
			if st, ok := sc[j.ID]; ok {
				j.ScreenConnect = st
			}
			if a, ok := away[j.ID]; ok && !j.Online {
				a := a
				j.Away = &a
			}
			return j
		}
		for _, d := range visibleDevices(ctx, tx, p, devices) {
			out = append(out, withSC(toDeviceJSON(d, health[d.ID])))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// visibleDevices narrows devices to those the principal may read: all of
// them for a tenant-wide grant, otherwise the devices of customers (or
// sites) it holds devices.read on. Every fleet-level listing or
// aggregate goes through this so scoped principals never see, or count,
// other customers' endpoints.
func visibleDevices(ctx context.Context, tx pgx.Tx, p *auth.Principal, devices []store.Device) []store.Device {
	if p.HasTenantWide(auth.PermDevicesRead) {
		return devices
	}
	allowedCustomers := map[uuid.UUID]bool{}
	for _, id := range p.CustomerIDsWith(auth.PermDevicesRead) {
		allowedCustomers[id] = true
	}
	out := make([]store.Device, 0, len(devices))
	for _, d := range devices {
		if allowedCustomers[d.CustomerID] ||
			requireInTx(ctx, tx, auth.PermDevicesRead, auth.Scope{Type: auth.ScopeSite, ID: d.SiteID}) == nil {
			out = append(out, d)
		}
	}
	return out
}

// getAuthorizedDevice resolves the device under RLS and checks perm at
// its site scope (foreign/unknown IDs 404).
func getAuthorizedDevice(ctx *http.Request, tx pgx.Tx, perm auth.Permission, id uuid.UUID) (store.Device, error) {
	d, err := store.GetDevice(ctx.Context(), tx, id)
	if err != nil {
		return d, err
	}
	if err := requireInTx(ctx.Context(), tx, perm, auth.Scope{Type: auth.ScopeSite, ID: d.SiteID}); err != nil {
		return d, err
	}
	return d, nil
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var d store.Device
	var checks []store.DeviceHealthCheck
	var tree *store.DevicePackHealth
	var sc string
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		d, err = getAuthorizedDevice(r, tx, auth.PermDevicesRead, id)
		if err != nil {
			return err
		}
		if checks, err = store.ListDeviceHealth(ctx, tx, id); err != nil {
			return err
		}
		if tree, err = devicePackHealth(ctx, tx, id); err != nil {
			return err
		}
		sc, err = store.ScreenConnectState(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out := toDeviceJSON(d, store.CombineHealth(store.SummarizeHealth(checks), treeState(tree)))
	out.ScreenConnect = sc
	out.Away = treeAway(tree, out.Online)
	writeJSON(w, http.StatusOK, out)
}

// devicePackHealth returns the device's stored pack health, nil before
// its first evaluation.
func devicePackHealth(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (*store.DevicePackHealth, error) {
	h, err := store.GetDevicePackHealth(ctx, tx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// treeAway is the away info of a stored tree (nil while online).
func treeAway(h *store.DevicePackHealth, online bool) *store.AwayInfo {
	if h == nil || h.AwaySince == nil || online {
		return nil
	}
	a := store.AwayInfo{Since: *h.AwaySince, AsOf: h.EvaluatedAt}
	if h.TreeAsOf != nil {
		a.AsOf = *h.TreeAsOf
	}
	return &a
}

// treeState is the state of a stored tree, "" when there is none or no
// pack applies.
func treeState(h *store.DevicePackHealth) string {
	if h == nil || h.State == nil {
		return ""
	}
	return *h.State
}

// handleDeviceHealth returns the latest result of every health check that
// has run on the device and its monitoring pack health tree; health is
// the worst of both (docs/PACKS.md).
func (s *Server) handleDeviceHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	checks := []store.DeviceHealthCheck{}
	var tree *store.DevicePackHealth
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id); err != nil {
			return err
		}
		c, err := store.ListDeviceHealth(ctx, tx, id)
		if err != nil {
			return err
		}
		if c != nil {
			checks = c
		}
		tree, err = devicePackHealth(ctx, tx, id)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	h := store.CombineHealth(store.SummarizeHealth(checks), treeState(tree))
	if h.Status == "" {
		h.Status = store.HealthUnknown
	}
	out := map[string]any{
		"health":        h.Status,
		"health_reason": h.Reason,
		"checks":        checks,
		"tree":          nil,
		"tree_state":    nil,
		"evaluated_at":  nil,
		// away: the tree is the last known one of a device that is
		// offline (or just back and not refreshed yet).
		"away": treeAway(tree, false),
	}
	if tree != nil {
		out["tree"] = tree.Tree
		out["tree_state"] = tree.State
		out["evaluated_at"] = tree.EvaluatedAt
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeviceStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	since := time.Now().Add(-time.Hour)
	until := time.Now()
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "since must be RFC3339")
			return
		}
		since = t
	}
	if v := r.URL.Query().Get("until"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "until must be RFC3339")
			return
		}
		until = t
	}

	var samples []store.StatsSample
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id); err != nil {
			return err
		}
		var err error
		samples, err = store.ListStats(ctx, tx, id, since, until, 2000)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if samples == nil {
		samples = []store.StatsSample{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"samples": samples})
}

// maxTags bounds a device's manual tags (automatic tags come on top).
const maxTags = 20

const tooManyTags = "at most 20 tags are allowed"

// tagPattern keeps tags to a predictable, URL/label-safe shape so they
// can be matched exactly by tag-scoped policies and shown in the UI
// (packs.TagPattern; pack manifests use the same rule).
var tagPattern = packs.TagPattern

// normalizeTagsNoLimit is normalizeTags without the count limit.
func normalizeTagsNoLimit(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		t, err := packs.NormalizeTag(raw)
		if err != nil {
			return nil, err
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out, nil
}

// normalizeTags lower-cases, trims, de-dupes and validates a tag list,
// returning the cleaned set (sorted, stable) or an error message.
func normalizeTags(in []string) ([]string, string) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" {
			continue
		}
		if !tagPattern.MatchString(t) {
			return nil, "tag " + raw + " is invalid: use 1-32 chars of a-z, 0-9, - or _"
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) > maxTags {
		return nil, tooManyTags
	}
	sort.Strings(out)
	return out, ""
}

func (s *Server) handleDecommissionDevice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesManage, id); err != nil {
			return err
		}
		if err := store.DecommissionDevice(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "device.decommission", "device", id, nil)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// Notify and disconnect a live agent after the revocation committed.
	if s.Gateway != nil {
		s.Gateway.Decommission(ctx, id)
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

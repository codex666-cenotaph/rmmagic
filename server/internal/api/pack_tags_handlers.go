package api

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Automatic tags at the pack and tenant level (docs/PACKS.md "Automatic
// tags", "Offline devices"):
//
//	GET  /settings/packs               {auto_tagging}
//	PUT  /settings/packs               switch automatic tagging on or off
//	GET  /packs/{pack_id}/tags         the pack's tags with fleet coverage and what targets them
//	GET  /packs/recommended-setup      what the role-based Agent setup would create and change
//	POST /packs/recommended-setup      create it

func (s *Server) handleGetPackSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var out store.PackSettings
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		out, err = store.GetPackSettings(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleUpdatePackSettings switches automatic tagging. Off removes every
// automatic grant at once (devices keep their manual tags), audited per
// device that changes; on starts over (grants need the hysteresis again).
func (s *Server) handleUpdatePackSettings(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		AutoTagging *bool `json:"auto_tagging"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.AutoTagging == nil {
		writeError(w, http.StatusBadRequest, "auto_tagging required")
		return
	}
	var out store.PackSettings
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prev, err := store.GetPackSettings(ctx, tx)
		if err != nil {
			return err
		}
		if err := store.SetPackSettings(ctx, tx, p.TenantID, store.PackSettings{AutoTagging: *req.AutoTagging}); err != nil {
			return err
		}
		changed := 0
		if prev.AutoTagging && !*req.AutoTagging {
			devices, err := store.ClearTagGrants(ctx, tx)
			if err != nil {
				return err
			}
			for _, id := range devices {
				ch, err := store.RecomputeDeviceTags(ctx, tx, id)
				if err != nil {
					return err
				}
				if !ch.Changed() {
					continue
				}
				changed++
				if err := recordAudit(ctx, tx, "device.tags.auto", "device", id, map[string]any{
					"added": ch.Added(), "removed": ch.Removed(), "tags": ch.After,
					"reason": "automatic tagging switched off"}); err != nil {
					return err
				}
			}
		}
		if err := recordAudit(ctx, tx, "pack_settings.update", "tenant", p.TenantID, map[string]any{
			"auto_tagging": *req.AutoTagging, "previous": prev.AutoTagging, "devices_changed": changed}); err != nil {
			return err
		}
		out, err = store.GetPackSettings(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type packTagJSON struct {
	packs.TagGrant
	Coverage store.TagCoverage `json:"coverage"`
	Targets  []store.TagTarget `json:"targeted_by"`
}

// handlePackTags is the fleet view of a pack's automatic tags: per tag,
// on how many devices it is granted / applied / suppressed / pending,
// and what selects devices by that tag (the blast radius of the tag).
func (s *Server) handlePackTags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id := r.PathValue("pack_id")
	var out map[string]any
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		pk, row, err := lookupPack(set, id)
		if err != nil {
			return err
		}
		settings, err := store.GetPackSettings(ctx, tx)
		if err != nil {
			return err
		}
		names := make([]string, len(pk.Tags))
		for i, t := range pk.Tags {
			names[i] = t.Tag
		}
		var visible func(uuid.UUID) bool
		if !p.HasTenantWide(auth.PermDevicesRead) {
			devices, err := store.ListDevices(ctx, tx)
			if err != nil {
				return err
			}
			ok := map[uuid.UUID]bool{}
			for _, d := range visibleDevices(ctx, tx, p, devices) {
				ok[d.ID] = true
			}
			visible = func(id uuid.UUID) bool { return ok[id] }
		}
		cov, err := store.PackTagCoverage(ctx, tx, pk.ID, names, visible)
		if err != nil {
			return err
		}
		tags := []packTagJSON{}
		for i, t := range pk.Tags {
			targets, err := store.TagTargets(ctx, tx, t.Tag)
			if err != nil {
				return err
			}
			tags = append(tags, packTagJSON{TagGrant: t, Coverage: cov[i], Targets: targets})
		}
		active := pk.Builtin() || (row != nil && row.Usable())
		out = map[string]any{"pack_id": pk.ID, "auto_tagging": settings.AutoTagging, "active": active, "tags": tags}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// --- recommended setup ---

// recommendedStep is one assignment of the role-based Agent setup.
type recommendedStep struct {
	Key         string                    `json:"key"`
	Name        string                    `json:"name"`
	PackID      string                    `json:"pack_id"`
	ScopeType   string                    `json:"scope_type"`
	ScopeTag    string                    `json:"scope_tag"`
	Overrides   map[string]packs.Override `json:"overrides"`
	Description string                    `json:"description"`
	// Existing: an Agent pack assignment for this tag exists already
	// (the step is skipped).
	Existing *uuid.UUID `json:"existing_assignment_id"`
}

func boolp(b bool) *bool { return &b }

// recommendedSteps: servers get the offline rule (5 / 30 min), and the
// long-horizon rule stays off; workstations get "not seen" (14 / 30 days)
// and the offline rule off — a tag assignment is nearer than a tenant,
// customer or site assignment, so this also turns off an existing
// tenant-wide offline rule for workstations only.
func recommendedSteps() []recommendedStep {
	return []recommendedStep{
		{Key: "servers", Name: "Servers: offline alerts", PackID: packs.CoreAgent, ScopeType: "tag", ScopeTag: packs.TagServer,
			Overrides:   map[string]packs.Override{packs.RuleOffline: {Enabled: boolp(true)}, packs.RuleNotSeen: {Enabled: boolp(false)}},
			Description: "Devices tagged server alert when the agent has been offline for 5 minutes (warning) or 30 minutes (critical)."},
		{Key: "workstations", Name: "Workstations: not seen for weeks", PackID: packs.CoreAgent, ScopeType: "tag", ScopeTag: packs.TagWorkstation,
			Overrides:   map[string]packs.Override{packs.RuleOffline: {Enabled: boolp(false)}, packs.RuleNotSeen: {Enabled: boolp(true)}},
			Description: "Devices tagged workstation do not alert when they are switched off; they alert when they have not been seen for 14 days (warning) or 30 days (critical): lost, retired or broken machines. While offline they keep their last known health."},
	}
}

type recommendedEffect struct {
	Key     string `json:"key"`
	Devices int    `json:"devices"`
	Text    string `json:"text"`
}

// recommendedPlan computes the setup's steps and what they would change
// on today's devices (merging the tenant's assignments with and without
// the new ones).
func recommendedPlan(r *http.Request, tx pgx.Tx, p *auth.Principal) (map[string]any, []recommendedStep, error) {
	ctx := r.Context()
	set, err := loadPackSet(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	all, err := store.ListPackAssignments(ctx, tx, packs.CoreAgent)
	if err != nil {
		return nil, nil, err
	}
	settings, err := store.GetPackSettings(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	steps := recommendedSteps()
	var add []store.PackAssignment
	for i := range steps {
		for _, a := range all {
			if a.ScopeType == "tag" && a.ScopeTag != nil && *a.ScopeTag == steps[i].ScopeTag {
				id := a.ID
				steps[i].Existing = &id
				break
			}
		}
		if steps[i].Existing == nil {
			ov, _ := json.Marshal(steps[i].Overrides)
			tag := steps[i].ScopeTag
			add = append(add, store.PackAssignment{ID: uuid.New(), PackID: packs.CoreAgent, ScopeType: "tag",
				ScopeTag: &tag, Enabled: true, Overrides: ov})
		}
	}
	devices, err := store.ListDevices(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int{}
	tagged := map[string]int{}
	for _, d := range visibleDevices(ctx, tx, p, devices) {
		if d.Status != "active" {
			continue
		}
		hasServer, hasWS := slices.Contains(d.Tags, packs.TagServer), slices.Contains(d.Tags, packs.TagWorkstation)
		switch {
		case hasServer:
			tagged["server"]++
		case hasWS:
			tagged["workstation"]++
		default:
			tagged["untagged"]++
		}
		before := packs.Merge(set.Usable, devicePackScope(all, d))
		after := packs.Merge(set.Usable, devicePackScope(append(slices.Clone(all), add...), d))
		offB, offA := before.Configured(packs.CoreAgent, packs.RuleOffline), after.Configured(packs.CoreAgent, packs.RuleOffline)
		nsB, nsA := before.Configured(packs.CoreAgent, packs.RuleNotSeen), after.Configured(packs.CoreAgent, packs.RuleNotSeen)
		switch {
		case !offB && offA:
			counts["offline_on"]++
		case offB && !offA:
			counts["offline_off"]++
		}
		if !nsB && nsA {
			counts["not_seen_on"]++
		}
	}
	effects := []recommendedEffect{
		{Key: "offline_on", Devices: counts["offline_on"], Text: "devices start alerting when offline (servers that had no offline rule)"},
		{Key: "offline_off", Devices: counts["offline_off"], Text: "devices stop alerting when offline (workstations that had the offline rule from a broader assignment); they keep their last known health while offline"},
		{Key: "not_seen_on", Devices: counts["not_seen_on"], Text: "devices get the 'not seen for 14 / 30 days' rule (workstations)"},
	}
	applied := true
	for _, st := range steps {
		applied = applied && st.Existing != nil
	}
	return map[string]any{
		"applied": applied, "auto_tagging": settings.AutoTagging, "steps": steps, "effects": effects,
		"devices": map[string]int{"server": tagged["server"], "workstation": tagged["workstation"], "untagged": tagged["untagged"]},
	}, steps, nil
}

func (s *Server) handleGetRecommendedSetup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var out map[string]any
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		out, _, err = recommendedPlan(r, tx, p)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleApplyRecommendedSetup creates the missing assignments of the
// role-based Agent setup (never touching existing ones), optionally with
// notification channels.
func (s *Server) handleApplyRecommendedSetup(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		ChannelIDs []uuid.UUID `json:"channel_ids"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	if req.ChannelIDs == nil {
		req.ChannelIDs = []uuid.UUID{}
	}
	var out map[string]any
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		_, steps, err := recommendedPlan(r, tx, p)
		if err != nil {
			return err
		}
		created := []uuid.UUID{}
		for _, st := range steps {
			if st.Existing != nil {
				continue
			}
			ov, _ := json.Marshal(st.Overrides)
			tag := st.ScopeTag
			id, err := store.CreatePackAssignment(ctx, tx, p.TenantID, store.PackAssignment{Name: st.Name, PackID: st.PackID,
				ScopeType: st.ScopeType, ScopeTag: &tag, Enabled: true, Overrides: ov, ChannelIDs: req.ChannelIDs}, userIDOrNil(p))
			if err != nil {
				return err
			}
			created = append(created, id)
			if err := recordAudit(ctx, tx, "pack_assignment.create", "pack_assignment", id, map[string]any{
				"pack_id": st.PackID, "name": st.Name, "scope_type": st.ScopeType, "scope_tag": tag,
				"source": "recommended_setup"}); err != nil {
				return err
			}
		}
		out, _, err = recommendedPlan(r, tx, p)
		if out != nil {
			out["created"] = created
		}
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

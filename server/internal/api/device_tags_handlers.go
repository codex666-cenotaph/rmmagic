package api

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Device tags, manual and automatic (docs/PACKS.md "Automatic tags").
//
//	GET    /devices/{id}/tags                  the tag set with where each tag comes from
//	PUT    /devices/{id}/tags                  {tags}: the tags the device should show
//	POST   /devices/{id}/tags/{tag}/suppress   keep an automatic tag off this device
//	DELETE /devices/{id}/tags/{tag}/suppress   lift that
//	POST   /devices/{id}/tags/{tag}/manual     keep the tag as a manual tag (regardless of packs)
//	DELETE /devices/{id}/tags/{tag}/manual     drop the manual tag (an automatic grant stays)

type tagGrantJSON struct {
	PackID    string    `json:"pack_id"`
	PackName  string    `json:"pack_name"`
	Reason    string    `json:"reason"`
	Since     time.Time `json:"since"`
	Granted   bool      `json:"granted"`
	Observed  string    `json:"observed"`
	Streak    int       `json:"streak"`
	PendingOp string    `json:"pending,omitempty"` // add | remove: a streak towards a change
}

type tagDetailJSON struct {
	Tag string `json:"tag"`
	// Applied: in the device's effective tags (what targeting reads).
	Applied bool `json:"applied"`
	Manual  bool `json:"manual"`
	// Automatic: at least one pack grants it now.
	Automatic  bool           `json:"automatic"`
	Suppressed bool           `json:"suppressed"`
	Blocked    string         `json:"blocked,omitempty"` // suppressed | role_conflict
	Grants     []tagGrantJSON `json:"grants"`
}

type deviceTagsJSON struct {
	Tags        []string        `json:"tags"`
	ManualTags  []string        `json:"manual_tags"`
	AutoTagging bool            `json:"auto_tagging"`
	Details     []tagDetailJSON `json:"details"`
}

// deviceTags assembles the device's tag view.
func deviceTags(ctx context.Context, tx pgx.Tx, d store.Device) (deviceTagsJSON, error) {
	out := deviceTagsJSON{Tags: nonNilTags(d.Tags), ManualTags: nonNilTags(d.ManualTags), Details: []tagDetailJSON{}}
	settings, err := store.GetPackSettings(ctx, tx)
	if err != nil {
		return out, err
	}
	out.AutoTagging = settings.AutoTagging
	grants, err := store.ListDeviceTagGrants(ctx, tx, d.ID)
	if err != nil {
		return out, err
	}
	sups, err := store.ListDeviceTagSuppressions(ctx, tx, d.ID)
	if err != nil {
		return out, err
	}
	set, err := loadPackSet(ctx, tx)
	if err != nil {
		return out, err
	}
	suppressed := map[string]bool{}
	for _, s := range sups {
		suppressed[s.Tag] = true
	}
	eff := packs.EffectiveTags(d.ManualTags, store.GrantedTags(grants), suppressed)
	byTag := map[string]*tagDetailJSON{}
	get := func(t string) *tagDetailJSON {
		if x, ok := byTag[t]; ok {
			return x
		}
		x := &tagDetailJSON{Tag: t, Grants: []tagGrantJSON{}}
		byTag[t] = x
		return x
	}
	for _, t := range d.Tags {
		get(t).Applied = true
	}
	for _, t := range d.ManualTags {
		get(t).Manual = true
	}
	for t := range suppressed {
		get(t).Suppressed = true
	}
	for _, g := range grants {
		x := get(g.Tag)
		name := g.PackID
		if p, ok := set.All.Get(g.PackID); ok {
			name = p.Name
		}
		gj := tagGrantJSON{PackID: g.PackID, PackName: name, Reason: g.Reason, Since: g.ChangedAt,
			Granted: g.Granted, Observed: g.Observed, Streak: g.Streak}
		switch {
		case g.Streak > 0 && g.Granted:
			gj.PendingOp = "remove"
		case g.Streak > 0:
			gj.PendingOp = "add"
		}
		if g.Granted {
			x.Automatic = true
		}
		x.Grants = append(x.Grants, gj)
	}
	for t, why := range eff.Blocked {
		get(t).Blocked = why
	}
	for _, x := range byTag {
		out.Details = append(out.Details, *x)
	}
	sort.Slice(out.Details, func(i, j int) bool { return out.Details[i].Tag < out.Details[j].Tag })
	return out, nil
}

func nonNilTags(t []string) []string {
	if t == nil {
		return []string{}
	}
	return t
}

func (s *Server) handleGetDeviceTags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out deviceTagsJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id)
		if err != nil {
			return err
		}
		out, err = deviceTags(ctx, tx, d)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSetDeviceTags sets the tags the device should show (PUT
// /devices/{id}/tags {tags}), which is what older clients send ("the
// current tags plus server"). Against the stored state:
//   - a tag that is manual stays manual; a tag that is only automatic
//     stays automatic (it is not turned into a manual tag);
//   - a new tag becomes manual — except an automatic tag that was
//     suppressed on the device, which is restored (back to automatic);
//   - a manual tag that is left out is removed; an automatic tag that is
//     left out is suppressed on the device, so it does not come back
//     ("Unmark as server" sticks).
func (s *Server) handleSetDeviceTags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Tags []string `json:"tags"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	desired, msg := normalizeTags(req.Tags)
	if msg != "" && msg != tooManyTags {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if desired == nil {
		// More than maxTags in total is fine as long as the manual ones
		// stay within it (checked below).
		var err error
		if desired, err = normalizeTagsNoLimit(req.Tags); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	var out deviceTagsJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermDevicesManage, id)
		if err != nil {
			return err
		}
		grants, err := store.ListDeviceTagGrants(ctx, tx, id)
		if err != nil {
			return err
		}
		granted := store.GrantedTags(grants)
		sups, err := store.ListDeviceTagSuppressions(ctx, tx, id)
		if err != nil {
			return err
		}
		suppressed := map[string]bool{}
		for _, s := range sups {
			suppressed[s.Tag] = true
		}
		manual := []string{}
		var suppress, restore []string
		for _, t := range desired {
			switch {
			case slices.Contains(d.ManualTags, t):
				manual = append(manual, t)
			case len(granted[t]) > 0 && slices.Contains(d.Tags, t):
				// automatic and shown: stays automatic
			case len(granted[t]) > 0 && suppressed[t]:
				restore = append(restore, t)
			default:
				manual = append(manual, t)
			}
		}
		for _, t := range d.Tags {
			if !slices.Contains(desired, t) && len(granted[t]) > 0 {
				suppress = append(suppress, t)
			}
		}
		if len(manual) > maxTags {
			return errBadRequest{msg: tooManyTags}
		}
		sort.Strings(manual)
		for _, t := range suppress {
			if err := store.SuppressDeviceTag(ctx, tx, p.TenantID, id, t, userIDOrNil(p)); err != nil {
				return err
			}
		}
		for _, t := range restore {
			if _, err := store.RestoreDeviceTag(ctx, tx, id, t); err != nil {
				return err
			}
		}
		if err := store.SetDeviceTags(ctx, tx, id, manual); err != nil {
			return err
		}
		if d, err = store.GetDevice(ctx, tx, id); err != nil {
			return err
		}
		if out, err = deviceTags(ctx, tx, d); err != nil {
			return err
		}
		details := map[string]any{"tags": out.Tags, "manual_tags": manual}
		if len(suppress) > 0 {
			details["suppressed"] = suppress
		}
		if len(restore) > 0 {
			details["restored"] = restore
		}
		return recordAudit(ctx, tx, "device.tags", "device", id, details)
	})
	if err != nil {
		writePackTxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDeviceTagOverride implements the per-tag actions: suppress /
// restore an automatic tag, add / remove a manual tag.
func (s *Server) handleDeviceTagOverride(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		p, _ := auth.PrincipalFrom(ctx)
		id, ok := pathUUID(w, r, "id")
		if !ok {
			return
		}
		tag, err := packs.NormalizeTag(r.PathValue("tag"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		var out deviceTagsJSON
		err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
			d, err := getAuthorizedDevice(r, tx, auth.PermDevicesManage, id)
			if err != nil {
				return err
			}
			changed := true
			switch action {
			case "suppress":
				err = store.SuppressDeviceTag(ctx, tx, p.TenantID, id, tag, userIDOrNil(p))
				if err == nil {
					_, err = store.RecomputeDeviceTags(ctx, tx, id)
				}
			case "restore":
				changed, err = store.RestoreDeviceTag(ctx, tx, id, tag)
				if err == nil {
					_, err = store.RecomputeDeviceTags(ctx, tx, id)
				}
			case "manual_add":
				if slices.Contains(d.ManualTags, tag) {
					changed = false
					break
				}
				if len(d.ManualTags) >= maxTags {
					return errBadRequest{msg: tooManyTags}
				}
				m := append(slices.Clone(d.ManualTags), tag)
				sort.Strings(m)
				err = store.SetDeviceTags(ctx, tx, id, m)
			case "manual_remove":
				i := slices.Index(d.ManualTags, tag)
				if i < 0 {
					changed = false
					break
				}
				err = store.SetDeviceTags(ctx, tx, id, slices.Delete(slices.Clone(d.ManualTags), i, i+1))
			}
			if err != nil {
				return err
			}
			if d, err = store.GetDevice(ctx, tx, id); err != nil {
				return err
			}
			if out, err = deviceTags(ctx, tx, d); err != nil {
				return err
			}
			if !changed {
				return nil
			}
			return recordAudit(ctx, tx, "device.tag."+action, "device", id, map[string]any{"tag": tag, "tags": out.Tags})
		})
		if err != nil {
			writePackTxError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// autoOnlyTags lists, per device, its applied tags that no person set
// (for the device list).
func autoOnlyTags(d store.Device) []string {
	out := []string{}
	for _, t := range d.Tags {
		if !slices.Contains(d.ManualTags, t) {
			out = append(out, t)
		}
	}
	return out
}


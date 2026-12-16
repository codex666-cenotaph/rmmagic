package worker

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Automatic tags (docs/PACKS.md "Automatic tags"): every pass evaluates
// the tags of every usable pack on every active device, independent of
// assignments, steps each (device, pack, tag) grant through the
// hysteresis, and keeps devices.tags = manual ∪ (granted − suppressed).
// It runs before the device's assignments are merged, so a tag that is
// applied in this pass already pulls the device into tag-scoped
// assignments in the same pass.

// tagGrantChange is one grant change, as audited.
type tagGrantChange struct {
	PackID string `json:"pack_id"`
	Tag    string `json:"tag"`
	Change string `json:"change"` // added, removed
	Reason string `json:"reason"`
}

func (w *Worker) tagHysteresis() packs.TagHysteresis {
	if w.TagHysteresis != nil {
		return *w.TagHysteresis
	}
	return packs.DefaultTagHysteresis
}

// autoTag updates one device's grants and effective tags and returns the
// effective tags. Every change of a grant or of the effective set is
// audited on the device (actor "system", action device.tags.auto).
func (w *Worker) autoTag(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, now time.Time, usable *packs.Registry,
	dev store.EvalDevice, st packs.DeviceState, grants []store.TagGrant, suppressed map[string]bool) ([]string, error) {
	type key struct{ pack, tag string }
	existing := map[key]store.TagGrant{}
	for _, g := range grants {
		existing[key{g.PackID, g.Tag}] = g
	}
	final := map[key]store.TagGrant{}
	var upsert, del []store.TagGrant
	var changes []tagGrantChange
	seen := map[key]bool{}
	for _, o := range packs.EvaluateTags(usable, st) {
		k := key{o.PackID, o.Tag}
		seen[k] = true
		prev, exists := existing[k]
		next, change, keep := packs.StepTag(prev.TagGrantState, o, now, w.tagHysteresis())
		row := store.TagGrant{DeviceID: dev.DeviceID, PackID: o.PackID, Tag: o.Tag, TagGrantState: next}
		switch {
		case keep:
			final[k] = row
			if !exists || !sameGrant(prev.TagGrantState, next) {
				upsert = append(upsert, row)
			}
		case exists:
			del = append(del, prev)
		}
		if change != "" {
			changes = append(changes, tagGrantChange{PackID: o.PackID, Tag: o.Tag, Change: change, Reason: next.Reason})
		}
	}
	// Grants of packs that are no longer usable (deleted, approval
	// revoked, changed and awaiting approval) or no longer declare the
	// tag end at once: a person changed the pack, not the device.
	for k, g := range existing {
		if seen[k] {
			continue
		}
		del = append(del, g)
		if g.Granted {
			changes = append(changes, tagGrantChange{PackID: g.PackID, Tag: g.Tag, Change: packs.TagRemoved,
				Reason: "the pack no longer grants this tag (deleted, changed, or its approval was revoked)"})
		}
	}
	if err := store.WriteTagGrants(ctx, tx, tenantID, dev.DeviceID, upsert, del); err != nil {
		return dev.Tags, err
	}
	var rows []store.TagGrant
	for _, g := range final {
		rows = append(rows, g)
	}
	set := packs.EffectiveTags(dev.ManualTags, store.GrantedTags(rows), suppressed)
	ch, err := store.ApplyDeviceTags(ctx, tx, dev.DeviceID, dev.Tags, set)
	if err != nil {
		return dev.Tags, err
	}
	if len(changes) == 0 && !ch.Changed() {
		return ch.After, nil
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Tag != changes[j].Tag {
			return changes[i].Tag < changes[j].Tag
		}
		return changes[i].PackID < changes[j].PackID
	})
	details, _ := json.Marshal(map[string]any{
		"added": ch.Added(), "removed": ch.Removed(), "tags": ch.After, "grants": changes,
		"hostname": dev.Hostname,
	})
	target := "device"
	id := dev.DeviceID
	if err := store.InsertAudit(ctx, tx, tenantID, store.AuditEntry{ActorType: "system", Action: "device.tags.auto",
		TargetType: &target, TargetID: &id, Details: details}); err != nil {
		return ch.After, err
	}
	if ch.Changed() {
		w.Log.Info("automatic tags changed", "tenant_id", tenantID, "device_id", dev.DeviceID,
			"hostname", dev.Hostname, "added", ch.Added(), "removed", ch.Removed())
	}
	return ch.After, nil
}

func sameGrant(a, b packs.TagGrantState) bool {
	return a.Granted == b.Granted && a.Observed == b.Observed && a.Streak == b.Streak &&
		a.StreakSince.Equal(b.StreakSince) && a.Reason == b.Reason && a.ChangedAt.Equal(b.ChangedAt)
}

// deviceFacts converts the stored facts for the evaluator.
func deviceFacts(f store.EvalFacts) packs.DeviceFacts {
	name := f.Platform
	if name != "" && f.PlatformVersion != "" && !windowsLike(f.Platform) {
		name += " " + f.PlatformVersion
	}
	if name == "" {
		name = f.OSStatusName
	}
	return packs.DeviceFacts{OSName: name, ProductType: f.ProductType, ChassisType: f.ChassisType,
		Virtualization: f.Virtualization, Graphical: f.Graphical, DetectedClass: f.DetectedClass,
		SystemModel: f.SystemModel}
}

// windowsLike: the Windows platform name is complete ("Microsoft Windows
// 11 Pro"); its version is a build string that adds nothing to match on.
func windowsLike(platform string) bool {
	return strings.HasPrefix(platform, "Microsoft") || strings.HasPrefix(platform, "Windows")
}

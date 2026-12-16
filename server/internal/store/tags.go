package store

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
)

// Automatic device tags (docs/PACKS.md "Automatic tags"): grants by
// packs, suppressions by people, and the tenant switch. devices.tags is
// kept equal to packs.EffectiveTags(manual_tags, granted, suppressed).

// TagGrant is one row of device_tag_grants.
type TagGrant struct {
	DeviceID uuid.UUID
	PackID   string
	Tag      string
	packs.TagGrantState
	UpdatedAt time.Time
}

func scanGrant(row pgx.Row) (TagGrant, error) {
	var g TagGrant
	var since *time.Time
	err := row.Scan(&g.DeviceID, &g.PackID, &g.Tag, &g.Granted, &g.Observed, &g.Streak, &since, &g.Reason,
		&g.ChangedAt, &g.UpdatedAt)
	if since != nil {
		g.StreakSince = *since
	}
	return g, err
}

const grantSelect = `
	SELECT device_id, pack_id, tag, granted, observed, streak, streak_since, reason, changed_at, updated_at
	FROM device_tag_grants`

func listGrants(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]TagGrant, error) {
	rows, err := tx.Query(ctx, grantSelect+" "+where+" ORDER BY device_id, tag, pack_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TagGrant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ListTagGrants returns the tenant's grant rows by device.
func ListTagGrants(ctx context.Context, tx pgx.Tx) (map[uuid.UUID][]TagGrant, error) {
	all, err := listGrants(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]TagGrant{}
	for _, g := range all {
		out[g.DeviceID] = append(out[g.DeviceID], g)
	}
	return out, nil
}

// ListDeviceTagGrants returns one device's grant rows.
func ListDeviceTagGrants(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]TagGrant, error) {
	return listGrants(ctx, tx, "WHERE device_id = $1", deviceID)
}

// WriteTagGrants upserts and deletes grant rows of one device in one
// batch.
func WriteTagGrants(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, upsert []TagGrant, del []TagGrant) error {
	if len(upsert) == 0 && len(del) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, g := range upsert {
		var since *time.Time
		if !g.StreakSince.IsZero() {
			s := g.StreakSince
			since = &s
		}
		changed := g.ChangedAt
		if changed.IsZero() {
			changed = time.Now()
		}
		b.Queue(`
			INSERT INTO device_tag_grants (tenant_id, device_id, pack_id, tag, granted, observed, streak, streak_since,
			                               reason, changed_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
			ON CONFLICT (device_id, pack_id, tag) DO UPDATE
			SET granted = EXCLUDED.granted, observed = EXCLUDED.observed, streak = EXCLUDED.streak,
			    streak_since = EXCLUDED.streak_since, reason = EXCLUDED.reason, changed_at = EXCLUDED.changed_at,
			    updated_at = now()`,
			tenantID, deviceID, g.PackID, g.Tag, g.Granted, g.Observed, g.Streak, since, g.Reason, changed)
	}
	for _, g := range del {
		b.Queue(`DELETE FROM device_tag_grants WHERE device_id = $1 AND pack_id = $2 AND tag = $3`,
			deviceID, g.PackID, g.Tag)
	}
	return tx.SendBatch(ctx, b).Close()
}

// ClearTagGrants deletes every grant of the tenant (automatic tagging
// switched off) and returns the devices that had one.
func ClearTagGrants(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `DELETE FROM device_tag_grants RETURNING device_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// --- suppressions ---

// TagSuppression is a tag a person removed from a device.
type TagSuppression struct {
	Tag       string
	CreatedBy *uuid.UUID
	CreatedAt time.Time
}

// ListTagSuppressions returns the tenant's suppressed tags by device.
func ListTagSuppressions(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT device_id, tag FROM device_tag_suppressions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[string]bool{}
	for rows.Next() {
		var id uuid.UUID
		var tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]bool{}
		}
		out[id][tag] = true
	}
	return out, rows.Err()
}

// ListDeviceTagSuppressions returns one device's suppressions.
func ListDeviceTagSuppressions(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]TagSuppression, error) {
	rows, err := tx.Query(ctx, `
		SELECT tag, created_by, created_at FROM device_tag_suppressions WHERE device_id = $1 ORDER BY tag`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TagSuppression
	for rows.Next() {
		var s TagSuppression
		if err := rows.Scan(&s.Tag, &s.CreatedBy, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SuppressDeviceTag keeps an automatic tag off a device. Idempotent.
func SuppressDeviceTag(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, tag string, by *uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_tag_suppressions (tenant_id, device_id, tag, created_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id, tag) DO NOTHING`, tenantID, deviceID, tag, by)
	return err
}

// RestoreDeviceTag lifts a suppression. It reports whether there was one.
func RestoreDeviceTag(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, tag string) (bool, error) {
	t, err := tx.Exec(ctx, `DELETE FROM device_tag_suppressions WHERE device_id = $1 AND tag = $2`, deviceID, tag)
	return t.RowsAffected() > 0, err
}

// --- effective tags ---

// GrantedTags folds grant rows into tag -> granting packs (granted rows
// only).
func GrantedTags(rows []TagGrant) map[string][]string {
	out := map[string][]string{}
	for _, g := range rows {
		if g.Granted {
			out[g.Tag] = append(out[g.Tag], g.PackID)
		}
	}
	return out
}

// TagChange is how a device's effective tags changed.
type TagChange struct {
	Before, After []string
	Set           packs.TagSet
}

// Added and Removed list the differences.
func (c TagChange) Added() []string   { return diffTags(c.After, c.Before) }
func (c TagChange) Removed() []string { return diffTags(c.Before, c.After) }

// Changed reports whether the effective set changed.
func (c TagChange) Changed() bool { return !slices.Equal(c.Before, c.After) }

func diffTags(a, b []string) []string {
	out := []string{}
	for _, t := range a {
		if !slices.Contains(b, t) {
			out = append(out, t)
		}
	}
	return out
}

// RecomputeDeviceTags makes devices.tags equal to the effective set of
// the device's manual tags, granted automatic tags and suppressions
// (packs.EffectiveTags), and returns what changed.
func RecomputeDeviceTags(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (TagChange, error) {
	var manual, current []string
	err := tx.QueryRow(ctx, `SELECT manual_tags, tags FROM devices WHERE id = $1`, deviceID).Scan(&manual, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return TagChange{}, ErrNotFound
	}
	if err != nil {
		return TagChange{}, err
	}
	grants, err := ListDeviceTagGrants(ctx, tx, deviceID)
	if err != nil {
		return TagChange{}, err
	}
	sup, err := ListDeviceTagSuppressions(ctx, tx, deviceID)
	if err != nil {
		return TagChange{}, err
	}
	suppressed := map[string]bool{}
	for _, s := range sup {
		suppressed[s.Tag] = true
	}
	set := packs.EffectiveTags(manual, GrantedTags(grants), suppressed)
	return ApplyDeviceTags(ctx, tx, deviceID, current, set)
}

// ApplyDeviceTags writes set.Tags to devices.tags when they differ from
// current.
func ApplyDeviceTags(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, current []string, set packs.TagSet) (TagChange, error) {
	before := slices.Clone(current)
	sort.Strings(before)
	if before == nil {
		before = []string{}
	}
	ch := TagChange{Before: before, After: set.Tags, Set: set}
	if !ch.Changed() {
		return ch, nil
	}
	_, err := tx.Exec(ctx, `UPDATE devices SET tags = $2, updated_at = now() WHERE id = $1`, deviceID, set.Tags)
	return ch, err
}

// --- settings ---

// PackSettings are the tenant's monitoring pack switches.
type PackSettings struct {
	AutoTagging bool       `json:"auto_tagging"`
	UpdatedAt   *time.Time `json:"updated_at"`
}

// GetPackSettings returns the tenant's settings (defaults without a row).
func GetPackSettings(ctx context.Context, tx pgx.Tx) (PackSettings, error) {
	s := PackSettings{AutoTagging: true}
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT auto_tagging, updated_at FROM pack_settings`).Scan(&s.AutoTagging, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if err == nil {
		s.UpdatedAt = &at
	}
	return s, err
}

// SetPackSettings stores the tenant's settings.
func SetPackSettings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, s PackSettings) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO pack_settings (tenant_id, auto_tagging, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (tenant_id) DO UPDATE SET auto_tagging = EXCLUDED.auto_tagging, updated_at = now()`,
		tenantID, s.AutoTagging)
	return err
}

// --- fleet view ---

// TagCoverage counts, per tag a pack grants, the active devices it is
// granted on, applied on (in devices.tags), suppressed on, pending (a
// streak towards a grant) and manual on.
type TagCoverage struct {
	Tag        string `json:"tag"`
	Granted    int    `json:"granted"`
	Applied    int    `json:"applied"`
	Suppressed int    `json:"suppressed"`
	Conflict   int    `json:"role_conflict"`
	Pending    int    `json:"pending"`
	Manual     int    `json:"manual"`
}

// PackTagCoverage returns the coverage of one pack's tags over the
// tenant's active devices (a pack that is no longer usable has grants
// only until the next worker pass).
func PackTagCoverage(ctx context.Context, tx pgx.Tx, packID string, tags []string, visible func(uuid.UUID) bool) ([]TagCoverage, error) {
	out := make([]TagCoverage, len(tags))
	idx := map[string]int{}
	for i, t := range tags {
		out[i].Tag, idx[t] = t, i
	}
	if len(tags) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT g.device_id, g.tag, g.granted, g.streak > 0 AND NOT g.granted,
		       g.tag = ANY(d.tags), g.tag = ANY(d.manual_tags),
		       EXISTS (SELECT 1 FROM device_tag_suppressions s WHERE s.device_id = g.device_id AND s.tag = g.tag)
		FROM device_tag_grants g JOIN devices d ON d.id = g.device_id
		WHERE g.pack_id = $1 AND d.status = 'active' AND g.tag = ANY($2)`, packID, tags)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var dev uuid.UUID
		var tag string
		var granted, pending, applied, manual, suppressed bool
		if err := rows.Scan(&dev, &tag, &granted, &pending, &applied, &manual, &suppressed); err != nil {
			return nil, err
		}
		if visible != nil && !visible(dev) {
			continue
		}
		c := &out[idx[tag]]
		switch {
		case pending:
			c.Pending++
		case granted:
			c.Granted++
			switch {
			case manual:
				c.Manual++
				c.Applied++
			case applied:
				c.Applied++
			case suppressed:
				c.Suppressed++
			default:
				c.Conflict++
			}
		}
	}
	return out, rows.Err()
}

// TagTarget is one thing that selects devices by a tag.
type TagTarget struct {
	Kind    string    `json:"kind"` // pack_assignment, schedule, deployment_rule, os_update_policy
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Enabled bool      `json:"enabled"`
	Detail  string    `json:"detail,omitempty"` // e.g. the assignment's pack id
}

// TagTargets lists what targets devices carrying tag: tag-scoped pack
// assignments, schedules with a tag target, deployment rules filtering
// on the tag and, for "server" / "workstation", OS update policies of
// that device class (osupdate.EffectiveClass reads those tags).
func TagTargets(ctx context.Context, tx pgx.Tx, tag string) ([]TagTarget, error) {
	rows, err := tx.Query(ctx, `
		SELECT 'pack_assignment', id, name, enabled, pack_id FROM pack_assignments
		WHERE scope_type = 'tag' AND scope_tag = $1
		UNION ALL
		SELECT 'schedule', id, name, enabled, '' FROM schedules WHERE target->>'tag' = $1
		UNION ALL
		SELECT 'deployment_rule', id, name, enabled, '' FROM app_deployment_rules
		WHERE jsonb_typeof(filters->'tags') = 'array' AND filters->'tags' ? $1
		UNION ALL
		SELECT 'os_update_policy', id, name, enabled, device_class FROM os_update_policies
		WHERE device_class = $1 AND $1 IN ('server', 'workstation')
		ORDER BY 1, 3`, tag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TagTarget{}
	for rows.Next() {
		var t TagTarget
		if err := rows.Scan(&t.Kind, &t.ID, &t.Name, &t.Enabled, &t.Detail); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

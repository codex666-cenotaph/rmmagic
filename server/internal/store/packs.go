package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Monitoring packs (docs/PACKS.md): imported pack rows, assignments (the
// successor of policies), and the per-device health tree and rule states
// the worker writes. Built-in packs are not stored; the packs package
// holds them.

// --- assignments ---

// PackAssignment enables one pack for a scope with per-rule overrides
// ({rule_id: packs.Override}) and notification channels.
type PackAssignment struct {
	ID         uuid.UUID       `json:"id"`
	Name       string          `json:"name"`
	PackID     string          `json:"pack_id"`
	ScopeType  string          `json:"scope_type"` // tenant|customer|site|device|tag
	ScopeID    *uuid.UUID      `json:"scope_id"`
	ScopeTag   *string         `json:"scope_tag"`
	Enabled    bool            `json:"enabled"`
	Overrides  json.RawMessage `json:"overrides"`
	ChannelIDs []uuid.UUID     `json:"channel_ids"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

const assignmentSelect = `
	SELECT id, name, pack_id, scope_type, scope_id, scope_tag, enabled, overrides, channel_ids, created_at, updated_at
	FROM pack_assignments`

func scanAssignment(row pgx.Row) (PackAssignment, error) {
	var a PackAssignment
	err := row.Scan(&a.ID, &a.Name, &a.PackID, &a.ScopeType, &a.ScopeID, &a.ScopeTag, &a.Enabled,
		&a.Overrides, &a.ChannelIDs, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// ListPackAssignments returns the tenant's assignments (of one pack when
// packID is not empty), oldest first: packs.Merge lets the later
// assignment win a tie at equal scope, so the newest one wins, as it did
// for policies.
func ListPackAssignments(ctx context.Context, tx pgx.Tx, packID string) ([]PackAssignment, error) {
	q, args := assignmentSelect, []any{}
	if packID != "" {
		q += ` WHERE pack_id = $1`
		args = append(args, packID)
	}
	rows, err := tx.Query(ctx, q+` ORDER BY created_at ASC, id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PackAssignment{}
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func GetPackAssignment(ctx context.Context, tx pgx.Tx, id uuid.UUID) (PackAssignment, error) {
	return scanAssignment(tx.QueryRow(ctx, assignmentSelect+` WHERE id = $1`, id))
}

func CreatePackAssignment(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, a PackAssignment, createdBy *uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO pack_assignments (tenant_id, name, pack_id, scope_type, scope_id, scope_tag, enabled,
		                              overrides, channel_ids, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		tenantID, a.Name, a.PackID, a.ScopeType, a.ScopeID, a.ScopeTag, a.Enabled,
		a.Overrides, a.ChannelIDs, createdBy).Scan(&id)
	return id, err
}

// UpdatePackAssignment replaces everything but the pack.
func UpdatePackAssignment(ctx context.Context, tx pgx.Tx, a PackAssignment) error {
	tag, err := tx.Exec(ctx, `
		UPDATE pack_assignments
		SET name=$2, scope_type=$3, scope_id=$4, scope_tag=$5, enabled=$6, overrides=$7, channel_ids=$8, updated_at=now()
		WHERE id=$1`,
		a.ID, a.Name, a.ScopeType, a.ScopeID, a.ScopeTag, a.Enabled, a.Overrides, a.ChannelIDs)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func DeletePackAssignment(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM pack_assignments WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CountPackAssignments returns the number of assignments per pack id.
func CountPackAssignments(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `SELECT pack_id, count(*) FROM pack_assignments GROUP BY pack_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// DeviceScope is the org placement of one device plus its tags, used to
// decide which assignments apply to it.
type DeviceScope struct {
	DeviceID   uuid.UUID
	SiteID     uuid.UUID
	CustomerID uuid.UUID
	Tags       []string
}

// AppliesTo reports whether the assignment's scope covers the device
// (enabled or not; callers check Enabled).
func (a PackAssignment) AppliesTo(d DeviceScope) bool {
	switch a.ScopeType {
	case "tenant":
		return true
	case "customer":
		return a.ScopeID != nil && *a.ScopeID == d.CustomerID
	case "site":
		return a.ScopeID != nil && *a.ScopeID == d.SiteID
	case "device":
		return a.ScopeID != nil && *a.ScopeID == d.DeviceID
	case "tag":
		if a.ScopeTag == nil {
			return false
		}
		for _, t := range d.Tags {
			if t == *a.ScopeTag {
				return true
			}
		}
		return false
	}
	return false
}

// --- imported packs ---

// Approval states of an imported pack.
const (
	PackApprovalNotRequired = "not_required"
	PackApprovalPending     = "pending"
	PackApprovalApproved    = "approved"
	PackApprovalRejected    = "rejected"
)

// ImportedPack is a row of monitoring_packs.
type ImportedPack struct {
	ID             uuid.UUID
	PackID         string
	Name           string
	Version        string
	Kind           string
	Manifest       json.RawMessage
	Digest         string
	HasScripts     bool
	GrantsTags     bool
	Approval       string
	ApprovedDigest *string
	ApprovedBy     *uuid.UUID
	ApprovedAt     *time.Time
	ImportedBy     *uuid.UUID
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Usable reports whether the pack may be evaluated: it has no scripts, or
// a person approved exactly its current digest.
func (p ImportedPack) Usable() bool {
	switch p.Approval {
	case PackApprovalNotRequired:
		return true
	case PackApprovalApproved:
		return p.ApprovedDigest != nil && *p.ApprovedDigest == p.Digest
	}
	return false
}

// ListImportedPacks returns the tenant's imported packs (any approval
// state), by pack id.
func ListImportedPacks(ctx context.Context, tx pgx.Tx) ([]ImportedPack, error) {
	rows, err := tx.Query(ctx, importedPackSelect+` ORDER BY pack_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ImportedPack
	for rows.Next() {
		p, err := scanImportedPack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// importedPackSelect lists the columns scanImportedPack reads.
const importedPackSelect = `
	SELECT id, pack_id, name, version, kind, manifest, digest, has_scripts, grants_tags, approval,
	       approved_digest, approved_by, approved_at, imported_by, created_at, updated_at
	FROM monitoring_packs`

func scanImportedPack(row pgx.Row) (ImportedPack, error) {
	var p ImportedPack
	err := row.Scan(&p.ID, &p.PackID, &p.Name, &p.Version, &p.Kind, &p.Manifest, &p.Digest,
		&p.HasScripts, &p.GrantsTags, &p.Approval, &p.ApprovedDigest, &p.ApprovedBy, &p.ApprovedAt, &p.ImportedBy,
		&p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// GetImportedPack returns the tenant's imported pack with the given pack
// id (ErrNotFound when there is none).
func GetImportedPack(ctx context.Context, tx pgx.Tx, packID string) (ImportedPack, error) {
	return scanImportedPack(tx.QueryRow(ctx, importedPackSelect+` WHERE pack_id = $1`, packID))
}

// ImportedPackInput is what an import or update stores: the manifest as
// sent plus the facts packs.Parse derived from it.
type ImportedPackInput struct {
	PackID, Name, Version, Kind string
	Manifest                    json.RawMessage
	Digest                      string
	HasScripts                  bool
	// GrantsTags: the pack declares automatic tags; like scripts this
	// needs a person's approval (it changes targeting).
	GrantsTags bool
}

// NeedsApproval reports whether the input needs a person's approval.
func (in ImportedPackInput) NeedsApproval() bool { return in.HasScripts || in.GrantsTags }

// InsertImportedPack stores a new imported pack. A pack with scripts or
// tags starts pending approval; one with neither needs none.
// ErrConflict when the tenant already has a pack with that id.
func InsertImportedPack(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in ImportedPackInput, importedBy *uuid.UUID) (ImportedPack, error) {
	approval := PackApprovalNotRequired
	if in.NeedsApproval() {
		approval = PackApprovalPending
	}
	p, err := scanImportedPack(tx.QueryRow(ctx, `
		INSERT INTO monitoring_packs (tenant_id, pack_id, name, version, kind, manifest, digest, has_scripts,
		                              approval, imported_by, grants_tags)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id, pack_id, name, version, kind, manifest, digest, has_scripts, grants_tags, approval,
		          approved_digest, approved_by, approved_at, imported_by, created_at, updated_at`,
		tenantID, in.PackID, in.Name, in.Version, in.Kind, in.Manifest, in.Digest, in.HasScripts, approval, importedBy,
		in.GrantsTags))
	if isUniqueViolation(err) {
		return p, ErrConflict
	}
	return p, err
}

// NextApproval is the approval state of an imported pack after its
// manifest changed from old to the new digest: a pack that needs no
// approval (no scripts, no tags) gets none; the same digest keeps the
// decision (approved stays approved, rejected stays rejected); any
// content change of a pack that needs approval needs a new approval.
func NextApproval(old ImportedPack, digest string, needsApproval bool) string {
	switch {
	case !needsApproval:
		return PackApprovalNotRequired
	case digest == old.Digest && (old.HasScripts || old.GrantsTags):
		return old.Approval
	default:
		return PackApprovalPending
	}
}

// UpdateImportedPack replaces the manifest of an imported pack (same pack
// id). Approval follows NextApproval; when it is no longer "approved" the
// approval record is cleared, so an approval never outlives the content
// it was given for.
func UpdateImportedPack(ctx context.Context, tx pgx.Tx, old ImportedPack, in ImportedPackInput) (ImportedPack, error) {
	approval := NextApproval(old, in.Digest, in.NeedsApproval())
	return scanImportedPack(tx.QueryRow(ctx, `
		UPDATE monitoring_packs
		SET name = $2, version = $3, kind = $4, manifest = $5, digest = $6, has_scripts = $7, approval = $8,
		    grants_tags = $9,
		    approved_digest = CASE WHEN $8 = 'approved' THEN approved_digest END,
		    approved_by     = CASE WHEN $8 = 'approved' THEN approved_by END,
		    approved_at     = CASE WHEN $8 = 'approved' THEN approved_at END,
		    updated_at = now()
		WHERE pack_id = $1
		RETURNING id, pack_id, name, version, kind, manifest, digest, has_scripts, grants_tags, approval,
		          approved_digest, approved_by, approved_at, imported_by, created_at, updated_at`,
		old.PackID, in.Name, in.Version, in.Kind, in.Manifest, in.Digest, in.HasScripts, approval, in.GrantsTags))
}

// ApproveImportedPack records a person's approval of exactly digest. It
// fails with ErrConflict when the pack's current digest is another one
// (it changed after the reviewer loaded it) or the pack needs no
// approval (no scripts, no tags).
func ApproveImportedPack(ctx context.Context, tx pgx.Tx, packID, digest string, by uuid.UUID) (ImportedPack, error) {
	p, err := scanImportedPack(tx.QueryRow(ctx, `
		UPDATE monitoring_packs
		SET approval = 'approved', approved_digest = digest, approved_by = $3, approved_at = now(), updated_at = now()
		WHERE pack_id = $1 AND digest = $2 AND (has_scripts OR grants_tags)
		RETURNING id, pack_id, name, version, kind, manifest, digest, has_scripts, grants_tags, approval,
		          approved_digest, approved_by, approved_at, imported_by, created_at, updated_at`,
		packID, digest, by))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := GetImportedPack(ctx, tx, packID); gerr != nil {
			return p, gerr
		}
		return p, ErrConflict
	}
	return p, err
}

// RejectImportedPack marks a pack with scripts rejected (also revoking an
// approval). ErrConflict for a pack without scripts.
func RejectImportedPack(ctx context.Context, tx pgx.Tx, packID string, by uuid.UUID) (ImportedPack, error) {
	p, err := scanImportedPack(tx.QueryRow(ctx, `
		UPDATE monitoring_packs
		SET approval = 'rejected', approved_digest = NULL, approved_by = $2, approved_at = now(), updated_at = now()
		WHERE pack_id = $1 AND (has_scripts OR grants_tags)
		RETURNING id, pack_id, name, version, kind, manifest, digest, has_scripts, grants_tags, approval,
		          approved_digest, approved_by, approved_at, imported_by, created_at, updated_at`,
		packID, by))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := GetImportedPack(ctx, tx, packID); gerr != nil {
			return p, gerr
		}
		return p, ErrConflict
	}
	return p, err
}

// DeleteImportedPack deletes an imported pack together with its
// assignments (the caller decides whether deleting assignments is
// allowed). It returns the number of assignments deleted.
func DeleteImportedPack(ctx context.Context, tx pgx.Tx, packID string) (int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM pack_assignments WHERE pack_id = $1`, packID)
	if err != nil {
		return 0, err
	}
	del, err := tx.Exec(ctx, `DELETE FROM monitoring_packs WHERE pack_id = $1`, packID)
	if err != nil {
		return 0, err
	}
	if del.RowsAffected() == 0 {
		return 0, ErrNotFound
	}
	return int(tag.RowsAffected()), nil
}

// --- health tree ---

// DevicePackHealth is a device's latest pack evaluation. State is nil
// when no pack applies to the device.
type DevicePackHealth struct {
	State       *string
	Tree        json.RawMessage
	Detections  json.RawMessage // {pack_id: positive|negative|unknown}
	EvaluatedAt time.Time
	// AwaySince: the device is offline and keeps this (last known) tree,
	// computed at TreeAsOf (docs/PACKS.md "Offline devices").
	AwaySince *time.Time
	TreeAsOf  *time.Time
}

// GetDevicePackHealth returns ErrNotFound before the first evaluation.
func GetDevicePackHealth(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (DevicePackHealth, error) {
	var h DevicePackHealth
	err := tx.QueryRow(ctx, `
		SELECT state, tree, detections, evaluated_at, away_since, tree_as_of FROM device_pack_health WHERE device_id = $1`, deviceID).
		Scan(&h.State, &h.Tree, &h.Detections, &h.EvaluatedAt, &h.AwaySince, &h.TreeAsOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

// UpsertDevicePackHealth stores the device's tree; state "" is stored as
// NULL (no packs apply).
func UpsertDevicePackHealth(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, state string,
	tree, detections json.RawMessage, at time.Time) error {
	if detections == nil {
		detections = json.RawMessage(`{}`)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO device_pack_health (device_id, tenant_id, state, tree, detections, evaluated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (device_id) DO UPDATE
		SET state = EXCLUDED.state, tree = EXCLUDED.tree, detections = EXCLUDED.detections,
		    evaluated_at = EXCLUDED.evaluated_at`,
		deviceID, tenantID, nullStr(state), tree, detections, at)
	return err
}

// DeletePackStateForInactive drops the health tree and rule states of
// devices that are no longer active: nothing evaluates them any more, and
// a stale "critical" must not linger in fleet views.
func DeletePackStateForInactive(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM device_pack_health
		WHERE device_id IN (SELECT id FROM devices WHERE status <> 'active')`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM device_rule_states
		WHERE device_id IN (SELECT id FROM devices WHERE status <> 'active')`)
	return err
}

// --- rule states ---

// RuleStateKey identifies one rule result on a device.
type RuleStateKey struct {
	PackID, RuleID, Instance string
}

// RuleState is one stored packs.RuleResult.
type RuleState struct {
	PackID       string
	RuleID       string
	Instance     string
	State        string
	Message      string
	Value        json.RawMessage // nil when none
	Evaluated    bool
	AssignmentID *uuid.UUID
}

func (r RuleState) key() RuleStateKey { return RuleStateKey{r.PackID, r.RuleID, r.Instance} }

func (r RuleState) same(o RuleState) bool {
	sameAssign := (r.AssignmentID == nil) == (o.AssignmentID == nil) &&
		(r.AssignmentID == nil || *r.AssignmentID == *o.AssignmentID)
	return r.State == o.State && r.Message == o.Message && r.Evaluated == o.Evaluated && sameAssign &&
		jsonEqual(r.Value, o.Value)
}

func jsonEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}

// ListRuleStates returns the tenant's stored rule states by device, for
// one evaluation pass to diff against.
func ListRuleStates(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]map[RuleStateKey]RuleState, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, pack_id, rule_id, instance, state, message, value, evaluated, assignment_id
		FROM device_rule_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[RuleStateKey]RuleState{}
	for rows.Next() {
		var dev uuid.UUID
		var r RuleState
		if err := rows.Scan(&dev, &r.PackID, &r.RuleID, &r.Instance, &r.State, &r.Message, &r.Value,
			&r.Evaluated, &r.AssignmentID); err != nil {
			return nil, err
		}
		if out[dev] == nil {
			out[dev] = map[RuleStateKey]RuleState{}
		}
		out[dev][r.key()] = r
	}
	return out, rows.Err()
}

// SyncDeviceRuleStates makes the device's stored rule states equal to
// rows: changed and new rows are upserted (state_since moves only when
// the state changed), rows no longer in the result are deleted (pack
// unassigned or not detected), unchanged rows are not written. existing
// is what ListRuleStates returned for the device. Rows with a duplicate
// key keep the first.
func SyncDeviceRuleStates(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	existing map[RuleStateKey]RuleState, rows []RuleState) error {
	batch := &pgx.Batch{}
	seen := map[RuleStateKey]bool{}
	for _, r := range rows {
		k := r.key()
		if seen[k] {
			continue
		}
		seen[k] = true
		if old, ok := existing[k]; ok && old.same(r) {
			continue
		}
		if len(r.Message) > 1000 {
			r.Message = r.Message[:1000]
		}
		batch.Queue(`
			INSERT INTO device_rule_states (tenant_id, device_id, pack_id, rule_id, instance, state, message,
			                                value, evaluated, assignment_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (device_id, pack_id, rule_id, instance) DO UPDATE
			SET state = EXCLUDED.state, message = EXCLUDED.message, value = EXCLUDED.value,
			    evaluated = EXCLUDED.evaluated, assignment_id = EXCLUDED.assignment_id, updated_at = now(),
			    state_since = CASE WHEN device_rule_states.state = EXCLUDED.state
			                       THEN device_rule_states.state_since ELSE now() END`,
			tenantID, deviceID, r.PackID, r.RuleID, r.Instance, r.State, r.Message, nullJSON(r.Value),
			r.Evaluated, r.AssignmentID)
	}
	var gonePacks, goneRules, goneInstances []string
	for k := range existing {
		if !seen[k] {
			gonePacks, goneRules, goneInstances = append(gonePacks, k.PackID), append(goneRules, k.RuleID), append(goneInstances, k.Instance)
		}
	}
	if len(gonePacks) > 0 {
		batch.Queue(`
			DELETE FROM device_rule_states
			WHERE device_id = $1 AND (pack_id, rule_id, instance) IN
			      (SELECT * FROM unnest($2::text[], $3::text[], $4::text[]))`,
			deviceID, gonePacks, goneRules, goneInstances)
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}

func nullJSON(v json.RawMessage) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// FleetRuleState is one device's rule state for the fleet view.
type FleetRuleState struct {
	DeviceID   uuid.UUID       `json:"device_id"`
	Hostname   string          `json:"hostname"`
	PackID     string          `json:"pack_id"`
	RuleID     string          `json:"rule_id"`
	Instance   string          `json:"instance"`
	State      string          `json:"state"`
	Message    string          `json:"message"`
	Value      json.RawMessage `json:"value"`
	StateSince time.Time       `json:"state_since"`
}

// RuleStateFilter narrows ListFleetRuleStates. Scope works as for
// ListAlerts (nil = tenant-wide).
type RuleStateFilter struct {
	PackID, RuleID, State string
	Scope                 *AlertScope
	Limit                 int
}

// ListFleetRuleStates returns stored rule states of active devices, worst
// first (critical, warning, unknown, healthy), then longest in that state.
func ListFleetRuleStates(ctx context.Context, tx pgx.Tx, f RuleStateFilter) ([]FleetRuleState, error) {
	q := `
		SELECT r.device_id, d.hostname, r.pack_id, r.rule_id, r.instance, r.state, r.message, r.value, r.state_since
		FROM device_rule_states r
		JOIN devices d ON d.id = r.device_id
		JOIN sites s ON s.id = d.site_id
		WHERE d.status = 'active'`
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	if f.PackID != "" {
		add("r.pack_id = $%d", f.PackID)
	}
	if f.RuleID != "" {
		add("r.rule_id = $%d", f.RuleID)
	}
	if f.State != "" {
		add("r.state = $%d", f.State)
	}
	if f.Scope != nil {
		customers, sites := f.Scope.CustomerIDs, f.Scope.SiteIDs
		if customers == nil {
			customers = []uuid.UUID{}
		}
		if sites == nil {
			sites = []uuid.UUID{}
		}
		args = append(args, customers, sites)
		q += fmt.Sprintf(" AND (s.customer_id = ANY($%d) OR d.site_id = ANY($%d))", len(args)-1, len(args))
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	args = append(args, limit)
	q += fmt.Sprintf(` ORDER BY CASE r.state WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 WHEN 'unknown' THEN 2 ELSE 3 END,
		r.state_since, d.hostname, r.pack_id, r.rule_id, r.instance LIMIT $%d`, len(args))
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FleetRuleState{}
	for rows.Next() {
		var r FleetRuleState
		if err := rows.Scan(&r.DeviceID, &r.Hostname, &r.PackID, &r.RuleID, &r.Instance, &r.State,
			&r.Message, &r.Value, &r.StateSince); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

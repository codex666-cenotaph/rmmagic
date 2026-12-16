package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Monitoring packs and their assignments (docs/PACKS.md, "REST API").
// This file holds the read side and assignments; importing, updating,
// approving and deleting imported packs is pack_import_handlers.go.

// --- pack JSON ---

type packValueJSON struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Unit     string `json:"unit,omitempty"`
	Decimals *int   `json:"decimals,omitempty"`
	Format   string `json:"format,omitempty"`
}

// Fields that do not apply to a monitor or rule are null (docs/PACKS.md).
type packMonitorJSON struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Source         string          `json:"source"`
	Builtin        *string         `json:"builtin"`
	InstancesLabel *string         `json:"instances_label"`
	IntervalS      *int            `json:"interval_s"`
	Values         []packValueJSON `json:"values"`
}

type packRuleJSON struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	Monitor      string          `json:"monitor"`
	Enabled      bool            `json:"enabled"`
	Value        *string         `json:"value"`
	Operator     *string         `json:"operator"`
	Warning      *packs.Scalar   `json:"warning"`
	Critical     *packs.Scalar   `json:"critical"`
	Min          *float64        `json:"min"`
	Max          *float64        `json:"max"`
	Evaluator    *string         `json:"evaluator"`
	Params       json.RawMessage `json:"params"`
	HasKnowledge bool            `json:"has_knowledge"`
}

type packJSON struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	Kind            string            `json:"kind"`
	Parent          string            `json:"parent"`
	Description     string            `json:"description"`
	Vendor          string            `json:"vendor"`
	Source          string            `json:"source"` // builtin | imported
	Digest          string            `json:"digest"`
	HasScripts      bool              `json:"has_scripts"`
	Approval        string            `json:"approval"`
	ApprovedBy      *uuid.UUID        `json:"approved_by"`
	ApprovedAt      *time.Time        `json:"approved_at"`
	ImportedAt      *time.Time        `json:"imported_at"`
	AssignmentCount int               `json:"assignment_count"`
	Detection       packs.Detection   `json:"detection"`
	Monitors        []packMonitorJSON `json:"monitors"`
	Rules           []packRuleJSON    `json:"rules"`
	Reports         []packs.Report    `json:"reports"`
	InvalidReports  []string          `json:"invalid_reports"`
	// Tags the pack grants automatically (docs/PACKS.md "Automatic
	// tags"); grants_tags = len(tags) > 0. needs_approval: an imported
	// pack with scripts or tags is used only at an approved digest.
	Tags          []packs.TagGrant `json:"tags"`
	GrantsTags    bool             `json:"grants_tags"`
	NeedsApproval bool             `json:"needs_approval"`
}

func toPackJSON(p *packs.Pack, row *store.ImportedPack, count int) packJSON {
	out := packJSON{
		ID: p.ID, Name: p.Name, Version: p.Version, Kind: p.Kind, Parent: p.Parent,
		Description: p.Description, Vendor: p.Vendor, Source: "builtin", Digest: p.Digest(),
		HasScripts: p.HasScripts(), Approval: store.PackApprovalNotRequired, AssignmentCount: count,
		Detection: p.Detection, Monitors: []packMonitorJSON{}, Rules: []packRuleJSON{}, Reports: reportDefs(p),
		InvalidReports: append([]string{}, p.InvalidReports()...),
		Tags:           append([]packs.TagGrant{}, p.Tags...), GrantsTags: len(p.Tags) > 0,
		NeedsApproval: !p.Builtin() && p.NeedsApproval(),
	}
	if row != nil {
		created := row.CreatedAt
		out.Source, out.Digest, out.Approval = "imported", row.Digest, row.Approval
		out.ApprovedBy, out.ApprovedAt, out.ImportedAt = row.ApprovedBy, row.ApprovedAt, &created
	}
	for i := range p.Monitors {
		m := &p.Monitors[i]
		mj := packMonitorJSON{ID: m.ID, Name: m.Name, Source: m.Source, Builtin: optStr(m.Builtin),
			InstancesLabel: optStr(m.InstanceLabel()), Values: []packValueJSON{}}
		if m.IntervalS > 0 {
			iv := m.IntervalS
			mj.IntervalS = &iv
		}
		for _, v := range m.ValueSpecs() {
			mj.Values = append(mj.Values, packValueJSON{Name: v.Name, Type: v.Type, Unit: v.Unit, Decimals: v.Decimals, Format: v.Format})
		}
		out.Monitors = append(out.Monitors, mj)
	}
	for i := range p.Rules {
		r := &p.Rules[i]
		var params json.RawMessage
		if len(bytes.TrimSpace(r.Params)) > 0 {
			params = r.Params
		}
		out.Rules = append(out.Rules, packRuleJSON{
			ID: r.ID, Name: r.Name, Kind: r.Kind, Monitor: r.Monitor, Enabled: r.DefaultEnabled(),
			Value: optStr(r.Value), Operator: optStr(r.Operator), Warning: r.Warning, Critical: r.Critical,
			Min: r.Min, Max: r.Max, Evaluator: optStr(r.Evaluator), Params: params, HasKnowledge: r.Knowledge != "",
		})
	}
	return out
}

// loadPackSet reads the tenant's packs in the request's transaction.
func loadPackSet(ctx context.Context, tx pgx.Tx) (store.PackSet, error) {
	return store.LoadPackSet(ctx, tx)
}

// lookupPack resolves {pack_id} among the tenant's packs (any approval
// state); unknown ids are store.ErrNotFound.
func lookupPack(set store.PackSet, id string) (*packs.Pack, *store.ImportedPack, error) {
	p, ok := set.All.Get(id)
	if !ok {
		return nil, nil, store.ErrNotFound
	}
	if row, ok := set.Imported[id]; ok && !p.Builtin() {
		return p, &row, nil
	}
	return p, nil, nil
}

func (s *Server) handleListPacks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []packJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		counts, err := store.CountPackAssignments(ctx, tx)
		if err != nil {
			return err
		}
		for _, pk := range set.All.List() {
			_, row, _ := lookupPack(set, pk.ID)
			out = append(out, toPackJSON(pk, row, counts[pk.ID]))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packs": out})
}

// packManifest is the pack's manifest JSON in its canonical form
// (json.Marshal of the parsed pack, fields in format order), for built-in
// and imported packs alike. Parse refuses unknown fields, so nothing of
// an imported manifest is lost, and the stored jsonb's key order does not
// leak into exports. It re-imports with the same digest.
func packManifest(p *packs.Pack, _ *store.ImportedPack) json.RawMessage {
	b, _ := json.Marshal(p)
	return b
}

// withPack runs fn with the pack named by the {pack_id} path value.
func (s *Server) withPack(w http.ResponseWriter, r *http.Request,
	fn func(tx pgx.Tx, set store.PackSet, p *packs.Pack, row *store.ImportedPack) error) bool {
	ctx := r.Context()
	pr, _ := auth.PrincipalFrom(ctx)
	id := r.PathValue("pack_id")
	err := s.Store.WithTenant(ctx, pr.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		p, row, err := lookupPack(set, id)
		if err != nil {
			return err
		}
		return fn(tx, set, p, row)
	})
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	return true
}

func (s *Server) handleGetPack(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out map[string]any
	if !s.withPack(w, r, func(tx pgx.Tx, _ store.PackSet, p *packs.Pack, row *store.ImportedPack) error {
		counts, err := store.CountPackAssignments(ctx, tx)
		if err != nil {
			return err
		}
		out = map[string]any{"pack": toPackJSON(p, row, counts[p.ID]), "manifest": packManifest(p, row)}
		return nil
	}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleExportPack(w http.ResponseWriter, r *http.Request) {
	var body []byte
	var name string
	if !s.withPack(w, r, func(_ pgx.Tx, _ store.PackSet, p *packs.Pack, row *store.ImportedPack) error {
		var buf bytes.Buffer
		if err := json.Indent(&buf, packManifest(p, row), "", "  "); err != nil {
			return err
		}
		buf.WriteByte('\n')
		body, name = buf.Bytes(), p.ID+"-"+p.Version+".json"
		return nil
	}) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

type ruleKnowledgeJSON struct {
	RuleID    string `json:"rule_id"`
	Name      string `json:"name"`
	Knowledge string `json:"knowledge"`
}

func (s *Server) handlePackKnowledge(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if !s.withPack(w, r, func(_ pgx.Tx, _ store.PackSet, p *packs.Pack, _ *store.ImportedPack) error {
		rules := []ruleKnowledgeJSON{}
		for _, ru := range p.Rules {
			rules = append(rules, ruleKnowledgeJSON{RuleID: ru.ID, Name: ru.Name, Knowledge: ru.Knowledge})
		}
		out = map[string]any{"pack_id": p.ID, "pack_name": p.Name, "version": p.Version, "rules": rules}
		return nil
	}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// --- assignments ---

type packAssignmentJSON struct {
	store.PackAssignment
	PackName string `json:"pack_name"`
}

func toPackAssignmentJSON(set store.PackSet, a store.PackAssignment) packAssignmentJSON {
	out := packAssignmentJSON{PackAssignment: a}
	if len(out.Overrides) == 0 {
		out.Overrides = json.RawMessage(`{}`)
	}
	if out.ChannelIDs == nil {
		out.ChannelIDs = []uuid.UUID{}
	}
	if p, ok := set.All.Get(a.PackID); ok {
		out.PackName = p.Name
	}
	return out
}

// packAssignmentRequest is the create/update body of a pack assignment.
type packAssignmentRequest struct {
	Name       string          `json:"name"`
	PackID     string          `json:"pack_id"`
	ScopeType  string          `json:"scope_type"`
	ScopeID    *uuid.UUID      `json:"scope_id"`
	ScopeTag   string          `json:"scope_tag"`
	Enabled    *bool           `json:"enabled"` // default true
	Overrides  json.RawMessage `json:"overrides"`
	ChannelIDs []uuid.UUID     `json:"channel_ids"`
}

// validateScope checks and normalizes an assignment scope; it returns the
// cleaned scope_tag (nil unless the scope is "tag") and an error message,
// empty on success. Same rules as the former policy scopes.
func validateScope(scopeType string, scopeID *uuid.UUID, scopeTag string) (*string, string) {
	switch scopeType {
	case "tenant", "customer", "site", "device", "tag":
	default:
		return nil, "scope_type must be tenant, customer, site, device, or tag"
	}
	switch scopeType {
	case "tag":
		if scopeID != nil {
			return nil, "scope_id must be omitted for a tag scope"
		}
		tags, msg := normalizeTags([]string{scopeTag})
		if msg != "" {
			return nil, msg
		}
		if len(tags) == 0 {
			return nil, "scope_tag required for a tag scope"
		}
		return &tags[0], ""
	case "tenant":
		if scopeID != nil {
			return nil, "scope_id must be omitted for a tenant scope"
		}
	default: // customer, site, device
		if scopeID == nil {
			return nil, "scope_id required for non-tenant scope"
		}
	}
	return nil, ""
}

// decodeOverrides strictly decodes an assignment's overrides (unknown
// keys refused, so a typo does not silently do nothing).
func decodeOverrides(raw json.RawMessage) (map[string]packs.Override, error) {
	ov := map[string]packs.Override{}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return ov, nil
	}
	if err := jsonUnmarshalStrict(raw, &ov); err != nil {
		return nil, err
	}
	if ov == nil {
		ov = map[string]packs.Override{}
	}
	return ov, nil
}

// buildAssignment validates a request against the tenant's packs and
// returns the row to store (pack_id from packID).
func buildPackAssignment(set store.PackSet, req packAssignmentRequest, packID string) (store.PackAssignment, error) {
	if len(req.Name) > 120 {
		return store.PackAssignment{}, errBadRequest{"name too long (max 120 chars)"}
	}
	scopeTag, msg := validateScope(req.ScopeType, req.ScopeID, req.ScopeTag)
	if msg != "" {
		return store.PackAssignment{}, errBadRequest{msg}
	}
	pack, ok := set.All.Get(packID)
	if !ok {
		return store.PackAssignment{}, errBadRequest{"unknown pack_id " + packID}
	}
	ov, err := decodeOverrides(req.Overrides)
	if err != nil {
		return store.PackAssignment{}, errBadRequest{"invalid overrides: " + err.Error()}
	}
	if err := packs.ValidateOverrides(pack, ov); err != nil {
		return store.PackAssignment{}, errBadRequest{err.Error()}
	}
	overrides, _ := json.Marshal(ov)
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	channels := req.ChannelIDs
	if channels == nil {
		channels = []uuid.UUID{}
	}
	return store.PackAssignment{
		Name: req.Name, PackID: packID, ScopeType: req.ScopeType, ScopeID: req.ScopeID, ScopeTag: scopeTag,
		Enabled: enabled, Overrides: overrides, ChannelIDs: channels,
	}, nil
}

// writePackTxError answers a failed transaction: 400 for request errors,
// otherwise as writeStoreError.
func writePackTxError(w http.ResponseWriter, err error) {
	var br errBadRequest
	if errors.As(err, &br) {
		writeError(w, http.StatusBadRequest, br.msg)
		return
	}
	writeStoreError(w, err)
}

func (s *Server) handleListPackAssignments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []packAssignmentJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		list, err := store.ListPackAssignments(ctx, tx, r.URL.Query().Get("pack_id"))
		if err != nil {
			return err
		}
		for _, a := range list {
			out = append(out, toPackAssignmentJSON(set, a))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": out})
}

func (s *Server) handleGetPackAssignment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out packAssignmentJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		a, err := store.GetPackAssignment(ctx, tx, id)
		if err != nil {
			return err
		}
		out = toPackAssignmentJSON(set, a)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreatePackAssignment(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req packAssignmentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PackID == "" {
		writeError(w, http.StatusBadRequest, "pack_id required")
		return
	}
	var id uuid.UUID
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		a, err := buildPackAssignment(set, req, req.PackID)
		if err != nil {
			return err
		}
		if id, err = store.CreatePackAssignment(ctx, tx, p.TenantID, a, &p.UserID); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "pack_assignment.create", "pack_assignment", id,
			map[string]any{"name": a.Name, "pack_id": a.PackID, "scope_type": a.ScopeType})
	})
	if err != nil {
		writePackTxError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleUpdatePackAssignment(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req packAssignmentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		old, err := store.GetPackAssignment(ctx, tx, id)
		if err != nil {
			return err
		}
		if req.PackID != "" && req.PackID != old.PackID {
			return errBadRequest{"pack_id cannot change; create a new assignment"}
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		a, err := buildPackAssignment(set, req, old.PackID)
		if err != nil {
			return err
		}
		a.ID = id
		if err := store.UpdatePackAssignment(ctx, tx, a); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "pack_assignment.update", "pack_assignment", id,
			map[string]any{"name": a.Name, "pack_id": a.PackID, "enabled": a.Enabled})
	})
	if err != nil {
		writePackTxError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeletePackAssignment(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		old, err := store.GetPackAssignment(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := store.DeletePackAssignment(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "pack_assignment.delete", "pack_assignment", id,
			map[string]any{"name": old.Name, "pack_id": old.PackID})
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- per-device and fleet views ---

// effectiveRuleJSON: thresholds is null for builtin rules; params null
// when the rule has none; assignment_name and scope_type are null when no
// assignment overrides the rule (it runs on the pack's defaults, and
// assignment_id is the pack's nearest assignment); error is null unless
// the merged configuration is invalid.
type effectiveRuleJSON struct {
	RuleID         string            `json:"rule_id"`
	Name           string            `json:"name"`
	Kind           string            `json:"kind"`
	Thresholds     *packs.Thresholds `json:"thresholds"`
	Params         json.RawMessage   `json:"params"`
	AssignmentID   uuid.UUID         `json:"assignment_id"`
	AssignmentName *string           `json:"assignment_name"`
	ScopeType      *string           `json:"scope_type"`
	Error          *string           `json:"error"`
}

type effectivePackJSON struct {
	PackID       string    `json:"pack_id"`
	PackName     string    `json:"pack_name"`
	AssignmentID uuid.UUID `json:"assignment_id"`
	Detection    *string   `json:"detection"`
	// AgentStatus / AgentReason: for packs with agent-side probes or
	// script monitors, whether the device's agent runs them
	// (packAgentStatus); null for packs that need nothing from it.
	AgentStatus *string             `json:"agent_status"`
	AgentReason *string             `json:"agent_reason"`
	Rules       []effectiveRuleJSON `json:"rules"`
}

// handleEffectivePacks shows what the worker runs on a device: the packs
// whose assignments apply, merged per rule (packs.Merge), with where each
// rule's configuration came from and the pack's last detection outcome.
func (s *Server) handleEffectivePacks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	out := []effectivePackJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		d, err := getAuthorizedDevice(r, tx, auth.PermPoliciesRead, id)
		if err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		all, err := store.ListPackAssignments(ctx, tx, "")
		if err != nil {
			return err
		}
		health, err := devicePackHealth(ctx, tx, id)
		if err != nil {
			return err
		}
		detections := map[string]string{}
		if health != nil {
			_ = json.Unmarshal(health.Detections, &detections)
		}
		var bundle *store.PackBundle
		if b, err := store.GetPackBundle(ctx, tx, id); err == nil {
			bundle = &b
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		scope := store.DeviceScope{DeviceID: d.ID, SiteID: d.SiteID, CustomerID: d.CustomerID, Tags: d.Tags}
		byID := map[uuid.UUID]store.PackAssignment{}
		overridden := map[uuid.UUID]map[string]packs.Override{}
		var scoped []packs.ScopedAssignment
		for _, a := range all {
			if !a.Enabled || !a.AppliesTo(scope) {
				continue
			}
			var ov map[string]packs.Override
			if len(a.Overrides) > 0 && json.Unmarshal(a.Overrides, &ov) != nil {
				continue
			}
			byID[a.ID] = a
			overridden[a.ID] = ov
			scoped = append(scoped, packs.ScopedAssignment{ID: a.ID, PackID: a.PackID,
				ScopeRank: packs.ScopeRank(a.ScopeType), Overrides: ov, ChannelIDs: a.ChannelIDs})
		}
		for _, ep := range packs.Merge(set.Usable, scoped).Packs {
			pj := effectivePackJSON{PackID: ep.Pack.ID, PackName: ep.Pack.Name, AssignmentID: ep.AssignmentID,
				Rules: []effectiveRuleJSON{}}
			if det, ok := detections[ep.Pack.ID]; ok {
				pj.Detection = &det
			}
			pj.AgentStatus, pj.AgentReason = packAgentStatus(ep.Pack, bundle, d.OS)
			for _, er := range ep.Rules {
				rj := effectiveRuleJSON{RuleID: er.Rule.ID, Name: er.Rule.Name, Kind: er.Rule.Kind,
					AssignmentID: er.AssignmentID, Error: optStr(er.Err)}
				if len(bytes.TrimSpace(er.Params)) > 0 {
					rj.Params = er.Params
				}
				if er.Rule.Kind == packs.RuleThreshold {
					th := er.Thresholds
					rj.Thresholds = &th
				}
				if _, ok := overridden[er.AssignmentID][er.Rule.ID]; ok {
					a := byID[er.AssignmentID]
					name, scope := a.Name, a.ScopeType
					rj.AssignmentName, rj.ScopeType = &name, &scope
				}
				pj.Rules = append(pj.Rules, rj)
			}
			out = append(out, pj)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packs": out})
}

// handleFleetRuleStates lists stored rule states across the devices the
// caller may read ("every device whose Docker is critical").
func (s *Server) handleFleetRuleStates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	q := r.URL.Query()
	f := store.RuleStateFilter{PackID: q.Get("pack_id"), RuleID: q.Get("rule_id"), State: q.Get("state"), Limit: 1000}
	switch f.State {
	case "", "healthy", "warning", "critical", "unknown":
	default:
		writeError(w, http.StatusBadRequest, "state must be healthy, warning, critical or unknown")
		return
	}
	if !p.HasTenantWide(auth.PermDevicesRead) {
		f.Scope = &store.AlertScope{
			CustomerIDs: p.CustomerIDsWith(auth.PermDevicesRead),
			SiteIDs:     p.SiteIDsWith(auth.PermDevicesRead),
		}
	}
	var out []store.FleetRuleState
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		out, err = store.ListFleetRuleStates(ctx, tx, f)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": out})
}

// --- alert knowledge ---

// cloudVIPKnowledge is the built-in text for the floating IP monitor's
// alerts, which no pack describes.
const cloudVIPKnowledge = "## Cluster floating IP\n\n" +
	"No proxy of the CloudManager cluster holds the floating IP (or more than one does). " +
	"The worker restarts keepalived on the proxies automatically.\n\n" +
	"**Check**\n1. Cloud > Clusters: which proxies report holding the VIP.\n" +
	"2. On each proxy: `systemctl status keepalived` and `ip addr` for the VIP.\n" +
	"3. VRRP traffic between the proxies (firewall, multicast/unicast peers).\n"

// alertKnowledge returns the pack, rule and knowledge of an alert.
func alertKnowledge(set store.PackSet, a store.Alert) map[string]any {
	out := map[string]any{"alert_id": a.ID, "pack_id": a.PackID, "pack_name": nil, "pack_version": nil,
		"rule_id": a.RuleID, "rule_name": nil, "knowledge": ""}
	if a.RuleType == store.RuleTypeCloudVIP {
		out["knowledge"] = cloudVIPKnowledge
		return out
	}
	if a.PackID == nil {
		return out
	}
	p, ok := set.All.Get(*a.PackID)
	if !ok {
		return out
	}
	out["pack_name"], out["pack_version"] = p.Name, p.Version
	if a.RuleID != nil {
		if ru := p.Rule(*a.RuleID); ru != nil {
			out["rule_name"], out["knowledge"] = ru.Name, ru.Knowledge
		}
	}
	return out
}

func (s *Server) handleAlertKnowledge(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out map[string]any
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		al, err := getAuthorizedAlert(ctx, tx, auth.PermAlertsRead, id)
		if err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		out = alertKnowledge(set, al)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

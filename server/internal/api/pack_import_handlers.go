package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// The write side of imported monitoring packs (docs/PACKS.md, "REST API"):
// import, update, approve / reject, delete. Built-in packs (core.*) live
// in the server binary and are never written here.
//
// Approval is the gate for code on devices: an imported pack with
// scripts is not evaluated (and, in the agent phase, not delivered) until
// a person signed in to the dashboard approves exactly its current
// digest. Any content change resets that approval. Approve and reject are
// HumanOnly routes and also refuse API tokens, so neither the assistant
// nor the MCP server can approve code they or anyone else wrote.

// errPackConflict is a 409 answer; assignments is set when the conflict
// is "the pack is still assigned".
type errPackConflict struct {
	msg         string
	assignments *int
}

func (e errPackConflict) Error() string { return e.msg }

// writePackWriteError answers a failed pack write: 400 for request
// errors, 409 for conflicts, otherwise as writeStoreError.
func writePackWriteError(w http.ResponseWriter, err error) {
	var pc errPackConflict
	if errors.As(err, &pc) {
		body := map[string]any{"error": pc.msg}
		if pc.assignments != nil {
			body["assignment_count"] = *pc.assignments
		}
		writeJSON(w, http.StatusConflict, body)
		return
	}
	writePackTxError(w, err)
}

// readManifest reads and parses a manifest request body. The content type
// must be JSON (CSRF, as decodeJSON); the size limit is the manifest
// limit (1 MiB), not the 64 KiB of ordinary requests.
func readManifest(w http.ResponseWriter, r *http.Request) (*packs.Pack, json.RawMessage, bool) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return nil, nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, packs.MaxManifestBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read the manifest")
		return nil, nil, false
	}
	pk, err := packs.Parse(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return nil, nil, false
	}
	// Postgres jsonb cannot hold NUL characters; refuse them clearly
	// instead of failing the insert.
	if bytes.Contains(body, []byte(`\u0000`)) {
		writeError(w, http.StatusBadRequest, "invalid manifest: NUL characters (\\u0000) are not allowed")
		return nil, nil, false
	}
	return pk, json.RawMessage(body), true
}

func manifestInput(pk *packs.Pack, manifest json.RawMessage) store.ImportedPackInput {
	return store.ImportedPackInput{
		PackID: pk.ID, Name: pk.Name, Version: pk.Version, Kind: pk.Kind,
		Manifest: manifest, Digest: pk.Digest(), HasScripts: pk.HasScripts(), GrantsTags: len(pk.Tags) > 0,
	}
}

// tagNames lists the tags a pack grants (for audit details).
func tagNames(p *packs.Pack) []string {
	out := []string{}
	for _, t := range p.Tags {
		out = append(out, t.Tag)
	}
	return out
}

func isDryRun(r *http.Request) bool { return r.URL.Query().Get("dry_run") == "true" }

// handleImportPack imports a new pack (POST /packs). With ?dry_run=true
// it validates and answers what would be stored, without storing.
func (s *Server) handleImportPack(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	pk, manifest, ok := readManifest(w, r)
	if !ok {
		return
	}
	dry := isDryRun(r)
	var out packJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := store.GetImportedPack(ctx, tx, pk.ID); err == nil {
			return errPackConflict{msg: "pack " + pk.ID + " is already imported; update it instead"}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		in := manifestInput(pk, manifest)
		if dry {
			row := store.ImportedPack{PackID: pk.ID, Digest: in.Digest, HasScripts: in.HasScripts,
				GrantsTags: in.GrantsTags, Approval: store.PackApprovalNotRequired}
			if in.NeedsApproval() {
				row.Approval = store.PackApprovalPending
			}
			out = toPackJSON(pk, &row, 0)
			out.ImportedAt = nil
			return nil
		}
		row, err := store.InsertImportedPack(ctx, tx, p.TenantID, in, userIDOrNil(p))
		if errors.Is(err, store.ErrConflict) {
			return errPackConflict{msg: "pack " + pk.ID + " is already imported; update it instead"}
		}
		if err != nil {
			return err
		}
		out = toPackJSON(pk, &row, 0)
		return recordAudit(ctx, tx, "pack.import", "monitoring_pack", row.ID, map[string]any{
			"pack_id": pk.ID, "version": pk.Version, "digest": row.Digest,
			"has_scripts": row.HasScripts, "tags": tagNames(pk), "approval": row.Approval})
	})
	if err != nil {
		writePackWriteError(w, err)
		return
	}
	if dry {
		writeJSON(w, http.StatusOK, map[string]any{"pack": out, "warnings": []string{}})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"pack": out})
}

// userIDOrNil is the acting user for *_by columns; nil for API tokens.
func userIDOrNil(p *auth.Principal) *uuid.UUID {
	if p == nil || p.APITokenID != nil || p.UserID == uuid.Nil {
		return nil
	}
	id := p.UserID
	return &id
}

// refuseBuiltinWrite answers 400 for a core.* pack id.
func refuseBuiltinWrite(w http.ResponseWriter, id string) bool {
	if strings.HasPrefix(id, packs.BuiltinPrefix) {
		writeError(w, http.StatusBadRequest, "built-in packs cannot be changed; export one, give it your own id and import it")
		return true
	}
	return false
}

// upgradeWarnings lists what replacing old with next changes for
// existing configuration: assignments whose overrides no longer validate
// (they are kept and the rule is held, unknown), rules that disappear
// (their open alerts close on the next pass), and an approval that the
// change resets.
func upgradeWarnings(old *packs.Pack, row store.ImportedPack, next *packs.Pack, approval string,
	assignments []store.PackAssignment) []string {
	warnings := []string{}
	if row.Approval == store.PackApprovalApproved && approval != store.PackApprovalApproved {
		warnings = append(warnings, "The pack changed: it stops running (and granting tags) until a person approves the new version.")
	}
	if old != nil {
		for _, t := range old.Tags {
			if !next.Grants(t.Tag) {
				warnings = append(warnings, fmt.Sprintf("Tag %s is no longer granted: it is removed from the devices this pack gave it to (unless set by hand or granted by another pack).", t.Tag))
			}
		}
		for _, t := range next.Tags {
			if !old.Grants(t.Tag) {
				warnings = append(warnings, fmt.Sprintf("New automatic tag %s: once approved, the pack adds it to every device where its condition holds; whatever targets this tag then covers them.", t.Tag))
			}
		}
		var removed []string
		for _, ru := range old.Rules {
			if next.Rule(ru.ID) == nil {
				removed = append(removed, ru.ID)
			}
		}
		for _, id := range removed {
			warnings = append(warnings, fmt.Sprintf("Rule %s is no longer in the pack: its open alerts close on the next evaluation.", id))
		}
	}
	for _, a := range assignments {
		var ov map[string]packs.Override
		if err := jsonUnmarshalStrict(a.Overrides, &ov); err != nil {
			continue // not written by this API; Merge ignores it as well
		}
		// One message per rule, in a stable order.
		ids := make([]string, 0, len(ov))
		for id := range ov {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if err := packs.ValidateOverrides(next, map[string]packs.Override{id: ov[id]}); err != nil {
				name := a.Name
				if name == "" {
					name = a.ID.String()
				}
				warnings = append(warnings, fmt.Sprintf("Assignment %q (%s scope): %s. The rule is held (unknown) until the assignment is fixed.",
					name, a.ScopeType, err.Error()))
			}
		}
	}
	return warnings
}

// handleUpdatePack replaces an imported pack's manifest (PUT
// /packs/{pack_id}), e.g. a new version. ?dry_run=true answers the
// result and warnings without storing, so they can be shown first.
func (s *Server) handleUpdatePack(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	id := r.PathValue("pack_id")
	if refuseBuiltinWrite(w, id) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	pk, manifest, ok := readManifest(w, r)
	if !ok {
		return
	}
	if pk.ID != id {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("the manifest's id %s does not match the pack %s; import it as a new pack instead", pk.ID, id))
		return
	}
	dry := isDryRun(r)
	var (
		out      packJSON
		warnings []string
	)
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		old, err := store.GetImportedPack(ctx, tx, id)
		if err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		oldPack, _ := set.All.Get(id) // nil when the stored manifest no longer parses
		assignments, err := store.ListPackAssignments(ctx, tx, id)
		if err != nil {
			return err
		}
		in := manifestInput(pk, manifest)
		approval := store.NextApproval(old, in.Digest, in.NeedsApproval())
		warnings = upgradeWarnings(oldPack, old, pk, approval, assignments)
		row := old
		if dry {
			row.Digest, row.HasScripts, row.GrantsTags, row.Approval = in.Digest, in.HasScripts, in.GrantsTags, approval
			if approval != store.PackApprovalApproved {
				row.ApprovedBy, row.ApprovedAt = nil, nil
			}
		} else {
			if row, err = store.UpdateImportedPack(ctx, tx, old, in); err != nil {
				return err
			}
			if err := recordAudit(ctx, tx, "pack.update", "monitoring_pack", row.ID, map[string]any{
				"pack_id": id, "from_version": old.Version, "version": pk.Version,
				"from_digest": old.Digest, "digest": row.Digest, "approval": row.Approval,
				"tags": tagNames(pk), "warnings": len(warnings)}); err != nil {
				return err
			}
		}
		out = toPackJSON(pk, &row, len(assignments))
		return nil
	})
	if err != nil {
		writePackWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pack": out, "warnings": warnings})
}

// refuseNonHumanPack answers 403 unless a person signed in to the
// dashboard makes the call: not the assistant, not an API token (MCP).
func refuseNonHumanPack(w http.ResponseWriter, r *http.Request) bool {
	p, _ := auth.PrincipalFrom(r.Context())
	if via, _ := r.Context().Value(ctxVia).(string); via != "" || p == nil || p.APITokenID != nil || p.UserID == uuid.Nil {
		writeError(w, http.StatusForbidden, "only a person signed in to the dashboard can approve or reject a pack")
		return true
	}
	return false
}

// packDecisionPreamble checks everything approve and reject share:
// human caller, tenant-wide policies.manage and scripts.manage (approval
// lets code run on devices), not a built-in pack.
func packDecisionPreamble(w http.ResponseWriter, r *http.Request) (string, bool) {
	if refuseNonHumanPack(w, r) {
		return "", false
	}
	if !requireTenantWide(w, r, auth.PermPoliciesManage) || !requireTenantWide(w, r, auth.PermScriptsManage) {
		return "", false
	}
	id := r.PathValue("pack_id")
	if strings.HasPrefix(id, packs.BuiltinPrefix) {
		writeError(w, http.StatusBadRequest, "built-in packs need no approval")
		return "", false
	}
	return id, true
}

// packAfterDecision renders the pack after approve/reject.
func packAfterDecision(ctx context.Context, tx pgx.Tx, id string) (packJSON, error) {
	set, err := loadPackSet(ctx, tx)
	if err != nil {
		return packJSON{}, err
	}
	pk, row, err := lookupPack(set, id)
	if err != nil {
		return packJSON{}, err
	}
	counts, err := store.CountPackAssignments(ctx, tx)
	if err != nil {
		return packJSON{}, err
	}
	return toPackJSON(pk, row, counts[id]), nil
}

// handleApprovePack approves the pack's scripts at the digest the
// reviewer saw (POST /packs/{pack_id}/approve {digest}).
func (s *Server) handleApprovePack(w http.ResponseWriter, r *http.Request) {
	id, ok := packDecisionPreamble(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		Digest string `json:"digest"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Digest == "" {
		writeError(w, http.StatusBadRequest, "digest required: the digest of the version you reviewed")
		return
	}
	var out packJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		row, err := store.GetImportedPack(ctx, tx, id)
		if err != nil {
			return err
		}
		if !row.HasScripts && !row.GrantsTags {
			return errPackConflict{msg: "the pack has no scripts and grants no tags; it needs no approval"}
		}
		if row.Digest != req.Digest {
			return errPackConflict{msg: "the pack changed since it was reviewed; review the current version and approve again"}
		}
		if row, err = store.ApproveImportedPack(ctx, tx, id, req.Digest, p.UserID); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return errPackConflict{msg: "the pack changed since it was reviewed; review the current version and approve again"}
			}
			return err
		}
		var tags []string
		if pk, err := packs.ParseStored(row.Manifest); err == nil {
			tags = tagNames(pk)
		}
		if err := recordAudit(ctx, tx, "pack.approve", "monitoring_pack", row.ID,
			map[string]any{"pack_id": id, "version": row.Version, "digest": row.Digest, "tags": tags}); err != nil {
			return err
		}
		out, err = packAfterDecision(ctx, tx, id)
		return err
	})
	if err != nil {
		writePackWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pack": out})
}

// handleRejectPack rejects (or revokes the approval of) a pack's scripts.
func (s *Server) handleRejectPack(w http.ResponseWriter, r *http.Request) {
	id, ok := packDecisionPreamble(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if r.ContentLength != 0 {
		var req struct{}
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	var out packJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		row, err := store.GetImportedPack(ctx, tx, id)
		if err != nil {
			return err
		}
		if !row.HasScripts && !row.GrantsTags {
			return errPackConflict{msg: "the pack has no scripts and grants no tags; there is nothing to reject"}
		}
		prev := row.Approval
		if row, err = store.RejectImportedPack(ctx, tx, id, p.UserID); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return errPackConflict{msg: "the pack has no scripts and grants no tags; there is nothing to reject"}
			}
			return err
		}
		if err := recordAudit(ctx, tx, "pack.reject", "monitoring_pack", row.ID,
			map[string]any{"pack_id": id, "version": row.Version, "digest": row.Digest, "previous": prev}); err != nil {
			return err
		}
		out, err = packAfterDecision(ctx, tx, id)
		return err
	})
	if err != nil {
		writePackWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pack": out})
}

// handleDeletePack deletes an imported pack. While assignments exist it
// answers 409 with their count unless ?force=true, which deletes them in
// the same transaction. Open alerts of the pack close as "rule removed"
// on the next worker pass.
func (s *Server) handleDeletePack(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermPoliciesManage) {
		return
	}
	id := r.PathValue("pack_id")
	if refuseBuiltinWrite(w, id) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	force := r.URL.Query().Get("force") == "true"
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		row, err := store.GetImportedPack(ctx, tx, id)
		if err != nil {
			return err
		}
		counts, err := store.CountPackAssignments(ctx, tx)
		if err != nil {
			return err
		}
		if n := counts[id]; n > 0 && !force {
			return errPackConflict{
				msg:         fmt.Sprintf("the pack has %d assignment(s); delete them first or delete with force=true", n),
				assignments: &n,
			}
		}
		deleted, err := store.DeleteImportedPack(ctx, tx, id)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "pack.delete", "monitoring_pack", row.ID, map[string]any{
			"pack_id": id, "version": row.Version, "digest": row.Digest, "assignments_deleted": deleted})
	})
	if err != nil {
		writePackWriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

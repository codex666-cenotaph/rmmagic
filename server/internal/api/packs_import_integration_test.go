package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// TestAPIIntegrationPackImport drives the write side of imported packs:
// import (validation, size, reserved ids, dry run), approval bound to the
// digest and refused to API tokens and the assistant, update with
// warnings and approval reset, reject, export round trips (including a
// built-in pack exported as an example), delete with and without force,
// audit, and tenant isolation.
func TestAPIIntegrationPackImport(t *testing.T) {
	dsn := os.Getenv("RMM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("RMM_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	priv, err := store.Open(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()
	applyMigrations(t, ctx, priv)
	tenantA, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Alpha", Slug: "alpha", Email: "owner@alpha.test", Password: "alpha-owner-pass-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Beta", Slug: "beta", Email: "owner@beta.test", Password: "beta-owner-pass-12"}); err != nil {
		t.Fatal(err)
	}
	appStore, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(appStore, box, quiet, false)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)
	custID := alpha.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)["id"].(string)
	siteID := alpha.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
	var dev uuid.UUID
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, last_seen_at)
			VALUES ($1, $2, 'sql-1', 'windows', 'amd64', now()) RETURNING id`, tenantA, siteID).Scan(&dev)
	}); err != nil {
		t.Fatal(err)
	}
	raw := func(c *client, method, path, contentType string, body []byte) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, c.base+path, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if c.authHeader != "" {
			req.Header.Set("Authorization", c.authHeader)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	effective := func() map[string]bool {
		out := map[string]bool{}
		for _, p := range alpha.get(t, "/api/v1/devices/"+dev.String()+"/effective-packs", 200)["packs"].([]any) {
			out[p.(obj)["pack_id"].(string)] = true
		}
		return out
	}

	// --- import validation ---
	const ntp = `{"format_version":1,"id":"acme.ntp","name":"NTP","version":"1.0.0","kind":"app","parent":"os",
		"detection":{"probes":[{"type":"service","name":"chronyd.service"}]},
		"monitors":[{"id":"services","source":"builtin","builtin":"services"}],
		"rules":[{"id":"chrony","name":"chrony running","kind":"builtin","evaluator":"service_state","monitor":"services",
		          "params":{"severity":"critical","services":["chronyd.service"]},"knowledge":"Restart chronyd."}]}`
	imp := alpha.post(t, "/api/v1/packs", json.RawMessage(ntp), 201)["pack"].(obj)
	if imp["source"] != "imported" || imp["approval"] != "not_required" || imp["has_scripts"] != false || imp["imported_at"] == nil {
		t.Fatalf("import: %v", imp)
	}
	alpha.post(t, "/api/v1/packs", json.RawMessage(ntp), 409)
	if e := alpha.post(t, "/api/v1/packs", json.RawMessage(strings.Replace(ntp, `"acme.ntp"`, `"core.ntp"`, 1)), 400); !strings.Contains(e["error"].(string), "reserved") {
		t.Fatalf("core prefix: %v", e)
	}
	alpha.post(t, "/api/v1/packs", json.RawMessage(strings.Replace(ntp, `"kind":"app"`, `"kind":"app","colour":"red"`, 1)), 400)
	alpha.post(t, "/api/v1/packs", json.RawMessage(strings.Replace(ntp, `"version":"1.0.0"`, `"version":"one"`, 1)), 400)
	if resp, _ := raw(alpha, "POST", "/api/v1/packs", "text/plain", []byte(ntp)); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain import: %d", resp.StatusCode)
	}
	huge := strings.Replace(ntp, `"Restart chronyd."`, `"`+strings.Repeat("x", packs.MaxManifestBytes)+`"`, 1)
	if resp, b := raw(alpha, "POST", "/api/v1/packs", "application/json", []byte(huge)); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(b), "larger than") {
		t.Fatalf("oversized import: %d %s", resp.StatusCode, b)
	}
	if resp, b := raw(alpha, "POST", "/api/v1/packs", "application/json",
		[]byte(strings.Replace(ntp, `"acme.ntp"`, `"acme.nul"`, 1)[:len(ntp)-1]+`,"description":"a\u0000b"}`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("NUL import: %d %s", resp.StatusCode, b)
	}

	// --- a pack with scripts: dry run, import, pending ---
	sqlRaw, err := os.ReadFile("../packs/testdata/example.sqlserver.json")
	if err != nil {
		t.Fatal(err)
	}
	// Key order inside params as jsonb would not keep it: the digest must
	// survive storage, or no approval would ever match.
	sqlManifest := strings.Replace(string(sqlRaw),
		`"params": {"services": ["MSSQLSERVER", "SQLSERVERAGENT"], "severity": "critical"}`,
		`"params": {"severity": "critical", "services": ["MSSQLSERVER", "SQLSERVERAGENT"]}`, 1)
	if sqlManifest == string(sqlRaw) {
		t.Fatal("example changed: params not found")
	}
	dry := alpha.post(t, "/api/v1/packs?dry_run=true", json.RawMessage(sqlManifest), 200)
	if dry["pack"].(obj)["approval"] != "pending" || len(dry["warnings"].([]any)) != 0 {
		t.Fatalf("dry run: %v", dry)
	}
	alpha.get(t, "/api/v1/packs/example.sqlserver", 404)
	sql := alpha.post(t, "/api/v1/packs", json.RawMessage(sqlManifest), 201)["pack"].(obj)
	digest := sql["digest"].(string)
	if sql["approval"] != "pending" || sql["has_scripts"] != true || digest == "" {
		t.Fatalf("sql import: %v", sql)
	}
	assign := alpha.post(t, "/api/v1/pack-assignments", obj{"name": "SQL", "pack_id": "example.sqlserver", "scope_type": "tenant",
		"overrides": obj{"log_usage": obj{"thresholds": obj{"warning": 70, "critical": 99}}}}, 201)["id"].(string)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "acme.ntp", "scope_type": "tenant"}, 201)
	if eff := effective(); eff["example.sqlserver"] || !eff["acme.ntp"] {
		t.Fatalf("pending pack must not be effective: %v", eff)
	}
	got := alpha.get(t, "/api/v1/packs/example.sqlserver", 200)
	if !strings.Contains(string(mustJSON(got["manifest"])), "Invoke-Sqlcmd") {
		t.Fatal("manifest for review must include the script bodies")
	}

	// --- approval: humans only, bound to the digest ---
	tok := alpha.post(t, "/api/v1/api-tokens", obj{"name": "mcp",
		"permissions": []string{"policies.read", "policies.manage", "scripts.manage"}}, 201)
	bearer := newClient(t, ts.URL)
	bearer.authHeader = "Bearer " + tok["token"].(string)
	bearer.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": digest}, 403)
	bearer.post(t, "/api/v1/packs/example.sqlserver/reject", obj{}, 403)
	bearer.get(t, "/api/v1/packs/example.sqlserver", 200) // reading is fine
	me := alpha.get(t, "/api/v1/auth/me", 200)
	userID := uuid.MustParse(me["user"].(obj)["id"].(string))
	principal, err := srv.principalForUser(ctx, tenantA, userID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := srv.executeInternal(ctx, principal, "POST", "/api/v1/packs/example.sqlserver/approve",
		[]byte(`{"digest":"`+digest+`"}`)); status == http.StatusOK {
		t.Fatal("the assistant must not be able to approve a pack")
	}
	alpha.post(t, "/api/v1/packs/example.sqlserver/approve", obj{}, 400)
	alpha.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": strings.Repeat("0", 64)}, 409)
	alpha.post(t, "/api/v1/packs/acme.ntp/approve", obj{"digest": imp["digest"]}, 409) // no scripts
	alpha.post(t, "/api/v1/packs/core.cpu/approve", obj{"digest": "x"}, 400)
	alpha.post(t, "/api/v1/packs/acme.nope/approve", obj{"digest": "x"}, 404)
	ap := alpha.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": digest}, 200)["pack"].(obj)
	if ap["approval"] != "approved" || ap["approved_by"] != userID.String() || ap["approved_at"] == nil || ap["digest"] != digest {
		t.Fatalf("approve: %v", ap)
	}
	if eff := effective(); !eff["example.sqlserver"] {
		t.Fatalf("approved pack must be effective: %v", eff)
	}

	// --- export round trip; re-import of the same version keeps approval ---
	resp, exported := raw(alpha, "GET", "/api/v1/packs/example.sqlserver/export", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Disposition") != `attachment; filename="example.sqlserver-1.2.0.json"` {
		t.Fatalf("export: %d %v", resp.StatusCode, resp.Header)
	}
	if p, err := packs.Parse(exported); err != nil || p.Digest() != digest {
		t.Fatalf("export does not re-import to the same digest: %v", err)
	}
	alpha.post(t, "/api/v1/packs", json.RawMessage(exported), 409)
	same := alpha.req(t, "PUT", "/api/v1/packs/example.sqlserver", json.RawMessage(exported), 200)
	if same["pack"].(obj)["approval"] != "approved" || len(same["warnings"].([]any)) != 0 {
		t.Fatalf("same-digest update: %v", same)
	}

	// --- update: dry run shows warnings, then a changed script resets approval ---
	v2 := strings.Replace(strings.Replace(string(exported), `"version": "1.2.0"`, `"version": "1.3.0"`, 1),
		`"max": 100`, `"max": 98`, 1)
	v2 = strings.Replace(v2, "Invoke-Sqlcmd", "Invoke-SqlCmd2", 1)
	if v2 == string(exported) || !strings.Contains(v2, `"max": 98`) {
		t.Fatal("v2 edits did not apply")
	}
	alpha.req(t, "PUT", "/api/v1/packs/example.sqlserver", json.RawMessage(strings.Replace(v2, `"example.sqlserver"`, `"example.other"`, 1)), 400)
	alpha.req(t, "PUT", "/api/v1/packs/core.cpu", json.RawMessage(v2), 400)
	alpha.req(t, "PUT", "/api/v1/packs/example.nope", json.RawMessage(strings.Replace(v2, `"example.sqlserver"`, `"example.nope"`, 1)), 404)
	dryUp := alpha.req(t, "PUT", "/api/v1/packs/example.sqlserver?dry_run=true", json.RawMessage(v2), 200)
	ws := dryUp["warnings"].([]any)
	if dryUp["pack"].(obj)["approval"] != "pending" || len(ws) != 2 ||
		!strings.Contains(ws[0].(string), "approves the new version") || !strings.Contains(ws[1].(string), `Assignment "SQL"`) {
		t.Fatalf("dry-run update: %v", dryUp)
	}
	if cur := alpha.get(t, "/api/v1/packs/example.sqlserver", 200)["pack"].(obj); cur["version"] != "1.2.0" || cur["approval"] != "approved" {
		t.Fatalf("dry run changed the pack: %v", cur)
	}
	up := alpha.req(t, "PUT", "/api/v1/packs/example.sqlserver", json.RawMessage(v2), 200)
	upPack := up["pack"].(obj)
	if upPack["approval"] != "pending" || upPack["version"] != "1.3.0" || upPack["approved_by"] != nil ||
		upPack["digest"] == digest || len(up["warnings"].([]any)) != 2 {
		t.Fatalf("update: %v", up)
	}
	if eff := effective(); eff["example.sqlserver"] {
		t.Fatal("a changed pack must not run before it is approved again")
	}
	// The old digest no longer approves anything.
	alpha.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": digest}, 409)
	// The held assignment shows up in the effective view once approved.
	alpha.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": upPack["digest"]}, 200)
	for _, p := range alpha.get(t, "/api/v1/devices/"+dev.String()+"/effective-packs", 200)["packs"].([]any) {
		if p.(obj)["pack_id"] != "example.sqlserver" {
			continue
		}
		for _, r := range p.(obj)["rules"].([]any) {
			if r.(obj)["rule_id"] == "log_usage" && r.(obj)["error"] == nil {
				t.Fatalf("invalid override after upgrade must be held: %v", r)
			}
		}
	}

	// --- reject (revokes the approval) ---
	rj := alpha.post(t, "/api/v1/packs/example.sqlserver/reject", obj{}, 200)["pack"].(obj)
	if rj["approval"] != "rejected" {
		t.Fatalf("reject: %v", rj)
	}
	if eff := effective(); eff["example.sqlserver"] {
		t.Fatal("rejected pack must not be effective")
	}
	alpha.post(t, "/api/v1/packs/acme.ntp/reject", obj{}, 409)

	// --- a built-in pack exported as an example ---
	resp, coreDisk := raw(alpha, "GET", "/api/v1/packs/core.disk/export", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("built-in export: %d", resp.StatusCode)
	}
	if e := alpha.post(t, "/api/v1/packs", json.RawMessage(coreDisk), 400); !strings.Contains(e["error"].(string), "reserved") {
		t.Fatalf("built-in re-import: %v", e)
	}
	mine := alpha.post(t, "/api/v1/packs", json.RawMessage(strings.Replace(string(coreDisk), `"id": "core.disk"`, `"id": "acme.disk"`, 1)), 201)["pack"].(obj)
	if mine["approval"] != "not_required" || len(mine["rules"].([]any)) != 1 {
		t.Fatalf("re-identified built-in: %v", mine)
	}
	alpha.req(t, "DELETE", "/api/v1/packs/core.disk", nil, 400)

	// --- tenant isolation ---
	beta.get(t, "/api/v1/packs/example.sqlserver", 404)
	beta.get(t, "/api/v1/packs/example.sqlserver/export", 404)
	beta.req(t, "PUT", "/api/v1/packs/example.sqlserver", json.RawMessage(v2), 404)
	beta.post(t, "/api/v1/packs/example.sqlserver/approve", obj{"digest": upPack["digest"]}, 404)
	beta.post(t, "/api/v1/packs/example.sqlserver/reject", obj{}, 404)
	beta.req(t, "DELETE", "/api/v1/packs/example.sqlserver", nil, 404)
	beta.post(t, "/api/v1/packs", json.RawMessage(ntp), 201) // ids are per tenant
	if n := len(beta.get(t, "/api/v1/packs", 200)["packs"].([]any)); n != 9 {
		t.Fatalf("beta sees %d packs, want 8 built-in + its own", n)
	}

	// --- delete ---
	conflict := alpha.req(t, "DELETE", "/api/v1/packs/example.sqlserver", nil, 409)
	if conflict["assignment_count"] != float64(1) {
		t.Fatalf("delete with assignments: %v", conflict)
	}
	alpha.req(t, "DELETE", "/api/v1/packs/example.sqlserver?force=true", nil, 204)
	alpha.get(t, "/api/v1/packs/example.sqlserver", 404)
	alpha.get(t, "/api/v1/pack-assignments/"+assign, 404)
	alpha.req(t, "DELETE", "/api/v1/packs/acme.disk", nil, 204)
	alpha.req(t, "DELETE", "/api/v1/packs/acme.disk", nil, 404)
	if n := len(beta.get(t, "/api/v1/packs", 200)["packs"].([]any)); n != 9 {
		t.Fatalf("alpha's delete touched beta: %d", n)
	}

	// --- audit ---
	seen := map[string]obj{}
	for _, e := range alpha.get(t, "/api/v1/audit?limit=200", 200)["entries"].([]any) {
		m := e.(obj)
		if a, _ := m["action"].(string); strings.HasPrefix(a, "pack.") {
			if _, ok := seen[a]; !ok {
				seen[a] = m
			}
		}
	}
	for _, a := range []string{"pack.import", "pack.update", "pack.approve", "pack.reject", "pack.delete"} {
		if seen[a] == nil {
			t.Errorf("no %s audit entry", a)
		}
	}
	if d, _ := seen["pack.approve"]["details"].(obj); d["digest"] != upPack["digest"] {
		t.Errorf("approve audit must carry the digest: %v", seen["pack.approve"])
	}
}

package api

import (
	"context"
	"io"
	"log/slog"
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
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// TestAPIIntegrationPackWorker drives the monitoring-pack worker through
// fire, escalation, de-escalation, stale data, resolution, rule removal
// and negative / unknown detection, checks the health tree and fleet
// views it stores, and probes tenant isolation of the new tables and
// endpoints.
func TestAPIIntegrationPackWorker(t *testing.T) {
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
	tenantB, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Beta", Slug: "beta", Email: "owner@beta.test", Password: "beta-owner-pass-12"})
	if err != nil {
		t.Fatal(err)
	}
	appStore, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ts := httptest.NewServer(NewServer(appStore, box, quiet, false).Handler())
	defer ts.Close()
	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)
	custID := alpha.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)["id"].(string)
	siteID := alpha.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
	channel := alpha.post(t, "/api/v1/channels", obj{"name": "ops", "type": "webhook",
		"config": obj{"url": "https://example.com/hook"}, "secret": "packs-webhook-secret"}, 201)["id"].(string) // gitleaks:allow

	sys := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := priv.System(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var dev, quietDev uuid.UUID
	sys(func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, last_seen_at)
			VALUES ($1, $2, 'web-1', 'linux', 'amd64', now()) RETURNING id`, tenantA, siteID).Scan(&dev); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, last_seen_at)
			VALUES ($1, $2, 'web-2', 'linux', 'amd64', now()) RETURNING id`, tenantA, siteID).Scan(&quietDev)
	})
	setCPU := func(pct float64) {
		t.Helper()
		sys(func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM device_stats WHERE device_id = $1`, dev); err != nil {
				return err
			}
			if pct < 0 {
				return nil // no recent stats: stale
			}
			_, err := tx.Exec(ctx, `INSERT INTO device_stats (tenant_id, device_id, ts, cpu_pct, mem_used, mem_total, disks)
				VALUES ($1, $2, now(), $3, 1, 10, '[{"mount":"/","used":10,"total":100}]')`, tenantA, dev, pct)
			return err
		})
	}
	wk := worker.New(appStore, quiet, nil)
	type alertRow struct {
		ID       string
		Severity string
		Status   string
		Message  string
	}
	cpuAlerts := func() []alertRow {
		t.Helper()
		var out []alertRow
		sys(func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id::text, severity, status, message FROM alerts
				WHERE device_id = $1 AND pack_id = 'core.cpu' ORDER BY fired_at`, dev)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var a alertRow
				if err := rows.Scan(&a.ID, &a.Severity, &a.Status, &a.Message); err != nil {
					return err
				}
				out = append(out, a)
			}
			return rows.Err()
		})
		return out
	}
	deliveries := func(alertID, event string) int {
		t.Helper()
		var n int
		sys(func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM notification_deliveries WHERE alert_id = $1 AND event = $2`,
				alertID, event).Scan(&n)
		})
		return n
	}

	// --- assignment validation ---
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.nope", "scope_type": "tenant"}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.cpu", "scope_type": "tenant",
		"overrides": obj{"usage": obj{"thresholds": obj{"critical": 101}}}}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.cpu", "scope_type": "tenant",
		"overrides": obj{"nope": obj{}}}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.cpu", "scope_type": "tenant",
		"overrides": obj{"usage": obj{"threshold": 90}}}, 400) // typo: unknown key
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.cpu", "scope_type": "site"}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.docker", "scope_type": "tenant",
		"overrides": obj{"health": obj{"thresholds": obj{"warning": 1}}}}, 400) // builtin rule
	tagged := alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "core.memory", "scope_type": "tag",
		"scope_tag": "  Server "}, 201)["id"].(string)
	if got := alpha.get(t, "/api/v1/pack-assignments/"+tagged, 200); got["scope_tag"] != "server" || got["enabled"] != true {
		t.Fatalf("tag normalized / enabled default: %v", got)
	}
	alpha.req(t, "PUT", "/api/v1/pack-assignments/"+tagged, obj{"pack_id": "core.cpu", "scope_type": "tenant"}, 400)
	alpha.req(t, "DELETE", "/api/v1/pack-assignments/"+tagged, nil, 204)
	alpha.get(t, "/api/v1/pack-assignments/"+tagged, 404)

	cpu := alpha.post(t, "/api/v1/pack-assignments", obj{"name": "CPU", "pack_id": "core.cpu", "scope_type": "tenant",
		"overrides": obj{"usage": obj{"thresholds": obj{"warning": 80, "critical": 95}}}, "channel_ids": []string{channel}}, 201)["id"].(string)

	// --- fire (warning) ---
	setCPU(85)
	wk.Tick(ctx)
	as := cpuAlerts()
	if len(as) != 1 || as[0].Severity != "warning" || as[0].Status != "firing" {
		t.Fatalf("fire: %+v", as)
	}
	first := as[0].ID
	if deliveries(first, "fired") != 1 {
		t.Fatal("fired notification not enqueued")
	}
	a := alpha.get(t, "/api/v1/alerts/"+first, 200)
	if a["rule_type"] != "pack" || a["pack_id"] != "core.cpu" || a["rule_id"] != "usage" || a["assignment_id"] != cpu ||
		a["pack_name"] != "CPU" || a["rule_name"] != "CPU usage" || a["knowledge"] == "" {
		t.Fatalf("alert: %v", a)
	}
	h := alpha.get(t, "/api/v1/devices/"+dev.String()+"/health", 200)
	if h["health"] != "warning" || h["tree_state"] != "warning" || h["evaluated_at"] == nil {
		t.Fatalf("health: %v", h)
	}
	tree := h["tree"].(obj)
	cpuNode := tree["children"].([]any)[0].(obj)
	rule := cpuNode["rules"].([]any)[0].(obj)
	if tree["id"] != "device" || cpuNode["id"] != "core.cpu" || rule["state"] != "warning" || rule["rule_name"] != "CPU usage" ||
		rule["value"] != float64(85) {
		t.Fatalf("tree: %v", tree)
	}
	if d := alpha.get(t, "/api/v1/devices/"+dev.String(), 200); d["health"] != "warning" {
		t.Fatalf("device health: %v", d["health"])
	}
	listHealth := func(id uuid.UUID) any {
		for _, d := range alpha.get(t, "/api/v1/devices", 200)["devices"].([]any) {
			if d.(obj)["id"] == id.String() {
				return d.(obj)["health"]
			}
		}
		return nil
	}
	if listHealth(dev) != "warning" || listHealth(quietDev) != "unknown" {
		t.Fatalf("device list health: %v %v", listHealth(dev), listHealth(quietDev))
	}
	rs := alpha.get(t, "/api/v1/health/rules?pack_id=core.cpu&state=warning", 200)["rules"].([]any)
	if len(rs) != 1 || rs[0].(obj)["hostname"] != "web-1" || rs[0].(obj)["value"] != float64(85) {
		t.Fatalf("fleet rule states: %v", rs)
	}
	alpha.get(t, "/api/v1/health/rules?state=bad", 400)

	// --- escalate and de-escalate in place ---
	setCPU(97)
	wk.Tick(ctx)
	if as := cpuAlerts(); len(as) != 1 || as[0].ID != first || as[0].Severity != "critical" ||
		!strings.Contains(as[0].Message, "97") || deliveries(first, "severity_changed") != 1 {
		t.Fatalf("escalate: %+v", as)
	}
	setCPU(85)
	wk.Tick(ctx)
	if as := cpuAlerts(); len(as) != 1 || as[0].Severity != "warning" || deliveries(first, "severity_changed") != 2 {
		t.Fatalf("de-escalate: %+v", as)
	}

	// --- stale data holds the alert; the tree says unknown ---
	setCPU(-1)
	wk.Tick(ctx)
	if as := cpuAlerts(); as[0].Status != "firing" {
		t.Fatalf("stale must hold: %+v", as)
	}
	if h := alpha.get(t, "/api/v1/devices/"+dev.String()+"/health", 200); h["tree_state"] != "unknown" || h["health"] != "unknown" {
		t.Fatalf("stale health: %v", h)
	}

	// --- resolve ---
	setCPU(10)
	wk.Tick(ctx)
	if as := cpuAlerts(); as[0].Status != "resolved" || deliveries(first, "resolved") != 1 {
		t.Fatalf("resolve: %+v", as)
	}

	// --- rule removed: closes without a resolved notification ---
	setCPU(97)
	wk.Tick(ctx)
	as = cpuAlerts()
	second := as[len(as)-1]
	if second.ID == first || second.Status != "firing" || second.Severity != "critical" {
		t.Fatalf("re-fire: %+v", as)
	}
	alpha.req(t, "PUT", "/api/v1/pack-assignments/"+cpu, obj{"name": "CPU", "scope_type": "tenant",
		"overrides": obj{"usage": obj{"enabled": false}}, "channel_ids": []string{channel}}, 204)
	wk.Tick(ctx)
	if as := cpuAlerts(); as[len(as)-1].Status != "resolved" || deliveries(second.ID, "resolved") != 0 {
		t.Fatalf("rule removed: %+v", as)
	}
	if n := len(alpha.get(t, "/api/v1/health/rules?pack_id=core.cpu", 200)["rules"].([]any)); n != 0 {
		t.Fatalf("rule states of a removed rule linger: %d", n)
	}

	// --- detection: negative resolves, unknown holds ---
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Docker", "pack_id": "core.docker", "scope_type": "tenant"}, 201)
	var negAlert, unkAlert string
	sys(func(tx pgx.Tx) error {
		// web-1: discovery checked for docker and did not find it.
		if _, err := tx.Exec(ctx, `INSERT INTO device_discovery (device_id, tenant_id, ran_at, rules)
			VALUES ($1, $2, now(), '{docker}')`, dev, tenantA); err != nil {
			return err
		}
		ins := func(d uuid.UUID) (string, error) {
			var id string
			err := tx.QueryRow(ctx, `INSERT INTO alerts (tenant_id, device_id, rule_type, pack_id, rule_id, instance, dedup_key, message)
				VALUES ($1, $2, 'pack', 'core.docker', 'health', 'web', $3, 'Container web is unhealthy') RETURNING id::text`,
				tenantA, d, packs.DedupKey(d, packs.CoreDocker, "health", "container:web")).Scan(&id)
			return id, err
		}
		var err error
		if negAlert, err = ins(dev); err != nil {
			return err
		}
		unkAlert, err = ins(quietDev) // web-2: discovery never ran
		return err
	})
	wk.Tick(ctx)
	if got := alpha.get(t, "/api/v1/alerts/"+negAlert, 200)["status"]; got != "resolved" {
		t.Fatalf("negative detection must resolve: %v", got)
	}
	if got := alpha.get(t, "/api/v1/alerts/"+unkAlert, 200)["status"]; got != "firing" {
		t.Fatalf("unknown detection must hold: %v", got)
	}
	detection := func(id uuid.UUID) any {
		for _, p := range alpha.get(t, "/api/v1/devices/"+id.String()+"/effective-packs", 200)["packs"].([]any) {
			if p.(obj)["pack_id"] == "core.docker" {
				return p.(obj)["detection"]
			}
		}
		return "absent"
	}
	if detection(dev) != "negative" || detection(quietDev) != "unknown" {
		t.Fatalf("detections: %v %v", detection(dev), detection(quietDev))
	}

	// --- imported packs (read side; import endpoints come later) ---
	const ntp = `{"format_version":1,"id":"acme.ntp","name":"NTP","version":"1.0.0","kind":"app","parent":"os",
		"detection":{"probes":[{"type":"service","name":"chronyd.service"}]},
		"monitors":[{"id":"services","source":"builtin","builtin":"services"}],
		"rules":[{"id":"chrony","name":"chrony running","kind":"builtin","evaluator":"service_state","monitor":"services",
		          "params":{"services":["chronyd.service"]},"knowledge":"Restart chronyd."}]}`
	ntpPack, err := packs.Parse([]byte(ntp))
	if err != nil {
		t.Fatal(err)
	}
	sqlRaw, err := os.ReadFile("../packs/testdata/example.sqlserver.json")
	if err != nil {
		t.Fatal(err)
	}
	sqlPack, err := packs.Parse(sqlRaw)
	if err != nil {
		t.Fatal(err)
	}
	sys(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO monitoring_packs (tenant_id, pack_id, name, version, kind, manifest, digest,
			has_scripts, approval) VALUES ($1, 'acme.ntp', 'NTP', '1.0.0', 'app', $2, $3, false, 'not_required')`,
			tenantA, ntp, ntpPack.Digest()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO monitoring_packs (tenant_id, pack_id, name, version, kind, manifest, digest,
			has_scripts, approval) VALUES ($1, 'example.sqlserver', $2, $3, 'app', $4, $5, true, 'pending')`,
			tenantA, sqlPack.Name, sqlPack.Version, sqlRaw, sqlPack.Digest())
		return err
	})
	byID := func(c *client) map[string]obj {
		out := map[string]obj{}
		for _, p := range c.get(t, "/api/v1/packs", 200)["packs"].([]any) {
			out[p.(obj)["id"].(string)] = p.(obj)
		}
		return out
	}
	ap := byID(alpha)
	if len(ap) != 10 || ap["acme.ntp"]["source"] != "imported" || ap["example.sqlserver"]["approval"] != "pending" ||
		ap["example.sqlserver"]["has_scripts"] != true || ap["acme.ntp"]["imported_at"] == nil {
		t.Fatalf("alpha packs: %v", ap["example.sqlserver"])
	}
	if bp := byID(beta); len(bp) != 8 {
		t.Fatalf("beta sees %d packs", len(bp))
	}
	beta.get(t, "/api/v1/packs/acme.ntp", 404)
	if k := alpha.get(t, "/api/v1/packs/acme.ntp/knowledge", 200); k["version"] != "1.0.0" {
		t.Fatalf("imported knowledge: %v", k)
	}
	// A pending pack can be assigned, but is not evaluated until approved.
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "example.sqlserver", "scope_type": "tenant"}, 201)
	alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": "acme.ntp", "scope_type": "tenant"}, 201)
	wk.Tick(ctx)
	eff := map[string]bool{}
	for _, p := range alpha.get(t, "/api/v1/devices/"+dev.String()+"/effective-packs", 200)["packs"].([]any) {
		eff[p.(obj)["pack_id"].(string)] = true
	}
	if !eff["acme.ntp"] || eff["example.sqlserver"] {
		t.Fatalf("effective packs: %v", eff)
	}

	// --- tenant isolation ---
	beta.get(t, "/api/v1/pack-assignments/"+cpu, 404)
	beta.req(t, "PUT", "/api/v1/pack-assignments/"+cpu, obj{"name": "x", "scope_type": "tenant"}, 404)
	beta.req(t, "DELETE", "/api/v1/pack-assignments/"+cpu, nil, 404)
	if n := len(beta.get(t, "/api/v1/pack-assignments", 200)["assignments"].([]any)); n != 0 {
		t.Fatalf("beta sees %d assignments", n)
	}
	beta.get(t, "/api/v1/devices/"+dev.String()+"/health", 404)
	beta.get(t, "/api/v1/devices/"+dev.String()+"/effective-packs", 404)
	beta.get(t, "/api/v1/alerts/"+first+"/knowledge", 404)
	if n := len(beta.get(t, "/api/v1/health/rules", 200)["rules"].([]any)); n != 0 {
		t.Fatalf("beta sees %d rule states", n)
	}
	alpha.get(t, "/api/v1/pack-assignments/"+cpu, 200)
	// RLS itself: beta's connection sees none of alpha's rows and cannot
	// write rows for alpha.
	if err := appStore.WithTenant(ctx, tenantB, func(tx pgx.Tx) error {
		for _, tbl := range []string{"monitoring_packs", "pack_assignments", "device_pack_health", "device_rule_states"} {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("beta sees %d rows of %s", n, tbl)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := appStore.WithTenant(ctx, tenantB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO pack_assignments (tenant_id, pack_id, scope_type) VALUES ($1, 'core.cpu', 'tenant')`, tenantA)
		return err
	}); err == nil {
		t.Fatal("beta wrote an assignment for alpha")
	}
	if err := appStore.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_pack_health`).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			t.Errorf("alpha sees %d health trees of its own, want 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

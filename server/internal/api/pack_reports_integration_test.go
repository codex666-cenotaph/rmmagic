package api

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// TestAPIIntegrationPackReports: the worker records rule state changes
// and value samples for assigned, detected packs; reports and the device
// rule history read them per scope and period; history and endpoints are
// tenant-isolated; retention prunes; limits answer 400.
func TestAPIIntegrationPackReports(t *testing.T) {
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
		TenantName: "Reports Alpha", Slug: "ralpha", Email: "owner@ralpha.test", Password: "ralpha-owner-pass-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "Reports Beta", Slug: "rbeta", Email: "owner@rbeta.test", Password: "rbeta-owner-pass-12"}); err != nil {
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
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@ralpha.test", "password": "ralpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@rbeta.test", "password": "rbeta-owner-pass-12"}, 200)
	custID := alpha.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)["id"].(string)
	siteID := alpha.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
	sys := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := priv.System(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var dev uuid.UUID
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, last_seen_at, created_at)
			VALUES ($1, $2, 'web-1', 'linux', 'amd64', now(), now() - interval '40 days') RETURNING id`, tenantA, siteID).Scan(&dev)
	})
	setCPU := func(pct float64) {
		t.Helper()
		sys(func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM device_stats WHERE device_id = $1`, dev); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO device_stats (tenant_id, device_id, ts, cpu_pct, mem_used, mem_total, disks)
				VALUES ($1, $2, now(), $3, 1, 10, '[{"mount":"/","used":10,"total":100}]')`, tenantA, dev, pct)
			return err
		})
	}
	count := func(q string) int {
		t.Helper()
		var n int
		sys(func(tx pgx.Tx) error { return tx.QueryRow(ctx, q, dev).Scan(&n) })
		return n
	}
	wk := worker.New(appStore, quiet, nil)

	// Nothing assigned: nothing recorded.
	setCPU(50)
	wk.Tick(ctx)
	if n := count(`SELECT count(*) FROM pack_rule_transitions WHERE device_id = $1`); n != 0 {
		t.Fatalf("history without assignments: %d", n)
	}
	for _, p := range []string{"core.cpu", "core.disk", "core.agent"} {
		alpha.post(t, "/api/v1/pack-assignments", obj{"pack_id": p, "scope_type": "tenant"}, 201)
	}
	wk.Tick(ctx)
	if n := count(`SELECT count(*) FROM pack_rule_transitions WHERE device_id = $1 AND pack_id = 'core.cpu' AND from_state = 'none' AND to_state = 'healthy'`); n != 1 {
		t.Fatalf("first cpu transition: %d", n)
	}
	if n := count(`SELECT count(*) FROM pack_value_hourly WHERE device_id = $1 AND pack_id = 'core.cpu' AND value_name = 'usage_pct'`); n != 1 {
		t.Fatalf("cpu value rollup rows: %d", n)
	}
	// An unchanged pass records nothing new; a change is recorded once.
	wk.Tick(ctx)
	before := count(`SELECT count(*) FROM pack_rule_transitions WHERE device_id = $1`)
	setCPU(99)
	wk.Tick(ctx)
	if n := count(`SELECT count(*) FROM pack_rule_transitions WHERE device_id = $1`); n != before+1 {
		t.Fatalf("transitions after cpu critical: %d, want %d", n, before+1)
	}
	if n := count(`SELECT n FROM pack_value_hourly WHERE device_id = $1 AND pack_id = 'core.cpu'`); n != 1 {
		t.Fatalf("value sampled more often than every 5 minutes: n=%d", n)
	}

	// Backfilled history over the last days: cpu critical for 6 of 48 h.
	sys(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO pack_rule_transitions (tenant_id, device_id, pack_id, rule_id, instance, at, from_state, to_state)
			VALUES ($1, $2, 'core.agent', 'offline', '', now() - interval '3 days', 'none', 'healthy'),
			       ($1, $2, 'core.agent', 'offline', '', now() - interval '30 hours', 'healthy', 'critical'),
			       ($1, $2, 'core.agent', 'offline', '', now() - interval '24 hours', 'critical', 'healthy')
			ON CONFLICT DO NOTHING`, tenantA, dev)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO pack_value_hourly (tenant_id, device_id, pack_id, monitor_id, value_name, instance, hour, n, sum, min, max, last, last_at)
			SELECT $1, $2, 'core.disk', 'volumes', 'usage_pct', '/', h, 12, 12 * 70, 69, 71, 70, h + interval '55 minutes'
			FROM generate_series(date_trunc('hour', now()) - interval '47 hours', date_trunc('hour', now()) - interval '1 hour', interval '1 hour') h
			ON CONFLICT DO NOTHING`, tenantA, dev)
		return err
	})
	from := url.QueryEscape(time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339))
	rep := alpha.get(t, "/api/v1/packs/core.agent/reports/availability?scope=customer&scope_id="+custID+"&from="+from, 200)
	sec := rep["sections"].([]any)[0].(obj)
	av := sec["availability"].(obj)
	if pct := av["pct"].(float64); pct < 87 || pct > 88 { // 42 of 48 hours
		t.Fatalf("availability %v", pct)
	}
	if rep["devices"].(float64) != 1 || rep["scope"].(obj)["name"] != "Acme" {
		t.Fatalf("scope: %v", rep["scope"])
	}
	disk := alpha.get(t, "/api/v1/packs/core.disk/reports/capacity?scope=device&scope_id="+dev.String()+"&from="+from, 200)
	ts0 := disk["sections"].([]any)[0].(obj)["series"].(obj)
	if len(ts0["series"].([]any)) != 1 || ts0["thresholds"].(obj)["warning"].(float64) != 85 {
		t.Fatalf("disk series: %v", ts0)
	}
	hist := alpha.get(t, "/api/v1/devices/"+dev.String()+"/rule-history?pack_id=core.agent&rule_id=offline&from="+from, 200)
	if len(hist["intervals"].([]any)) < 3 || hist["seconds"].(obj)["critical"].(float64) < 21000 {
		t.Fatalf("rule history: %v", hist)
	}
	cpuHist := alpha.get(t, "/api/v1/devices/"+dev.String()+"/rule-history?pack_id=core.cpu&rule_id=usage", 200)
	if cpuHist["series"] == nil || cpuHist["series"].(obj)["critical"].(float64) != 98 {
		t.Fatalf("cpu series: %v", cpuHist["series"])
	}
	svc := alpha.get(t, "/api/v1/reports/service?customer="+custID+"&from="+from, 200)
	if len(svc["pack_health"].([]any)) == 0 {
		t.Fatal("service report without pack health")
	}
	list := alpha.get(t, "/api/v1/pack-reports", 200)["packs"].([]any)
	if len(list) < 8 {
		t.Fatalf("pack-reports: %d", len(list))
	}

	// Validation and limits.
	alpha.get(t, "/api/v1/packs/core.agent/reports/nope", 404)
	alpha.get(t, "/api/v1/packs/core.agent/reports/availability?scope=galaxy", 400)
	alpha.get(t, "/api/v1/packs/core.agent/reports/availability?scope=site", 400)
	alpha.get(t, "/api/v1/packs/core.agent/reports/availability?from=2020-01-01&to=2022-01-01", 400)
	alpha.get(t, "/api/v1/devices/"+dev.String()+"/rule-history?pack_id=core.agent", 400)

	// Tenant isolation: beta sees none of alpha's scopes or history.
	beta.get(t, "/api/v1/packs/core.agent/reports/availability?scope=customer&scope_id="+custID, 404)
	beta.get(t, "/api/v1/packs/core.agent/reports/availability?scope=device&scope_id="+dev.String(), 404)
	beta.get(t, "/api/v1/devices/"+dev.String()+"/rule-history?pack_id=core.agent&rule_id=offline", 404)
	b := beta.get(t, "/api/v1/packs/core.agent/reports/availability?from="+from, 200)
	if b["devices"].(float64) != 0 || b["sections"].([]any)[0].(obj)["availability"].(obj)["monitored_s"].(float64) != 0 {
		t.Fatalf("beta sees alpha's history: %v", b)
	}
	var betaID uuid.UUID
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM tenants WHERE slug = 'rbeta'`).Scan(&betaID)
	})
	err = appStore.WithTenant(ctx, betaID, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM pack_rule_transitions) + (SELECT count(*) FROM pack_value_hourly)`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("RLS: beta reads %d history rows", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := appStore.WithTenant(ctx, betaID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO pack_value_hourly (tenant_id, device_id, pack_id, monitor_id, value_name, hour, n, sum, min, max, last, last_at)
			VALUES ($1, $2, 'core.cpu', 'cpu', 'usage_pct', now(), 1, 1, 1, 1, 1, now())`, tenantA, dev)
		return err
	}); err == nil {
		t.Error("RLS: beta wrote alpha's history")
	}

	// Retention: the minimum is 7 days; old rows are pruned.
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"pack_history_days": 3}, 400)
	if d := alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"pack_history_days": 7}, 200)["pack_history_days"]; d != float64(7) {
		t.Fatalf("pack_history_days %v", d)
	}
	sys(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO pack_rule_transitions (tenant_id, device_id, pack_id, rule_id, instance, at, from_state, to_state)
			VALUES ($1, $2, 'core.cpu', 'usage', '', now() - interval '20 days', 'none', 'healthy')`, tenantA, dev)
		return err
	})
	err = appStore.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		n, err := store.PrunePackHistory(ctx, tx, time.Now().AddDate(0, 0, -7), 1000)
		if err == nil && n != 1 {
			t.Errorf("pruned %d rows, want 1", n)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

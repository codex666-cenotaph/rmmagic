package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// The data migration of 0049_monitoring_packs is the SQL form of
// packs.ConvertLegacyRules / ConvertLegacyAlert / LegacyAssignmentID
// (docs/PACKS.md, "Data migration"). This test seeds policies and alerts
// on the schema before 0049, runs it, and compares every converted row
// with the Go functions (JSON-semantic). It then checks that a firing
// alert survives the upgrade and the first worker pass untouched (no
// close and re-fire, no notification), and that the down migration
// restores policies and alert keys.

const packsMigration = "0049_monitoring_packs"

func migrationFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	sort.Strings(files)
	return files
}

func execFile(ctx context.Context, tx pgx.Tx, path string) error {
	sql, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// randLegacyRules returns a random policy rules document in the shapes
// the policy API accepted (plus nulls and missing fields).
func randLegacyRules(r *rand.Rand) map[string]any {
	pick := func(xs ...any) any { return xs[r.Intn(len(xs))] }
	sev := func(m map[string]any) map[string]any {
		switch r.Intn(4) {
		case 0:
			m["severity"] = "critical"
		case 1:
			m["severity"] = "warning"
		case 2:
			m["severity"] = ""
		}
		return m
	}
	strs := func(xs ...string) any {
		switch r.Intn(4) {
		case 0:
			return nil
		case 1:
			return []string{}
		}
		return xs[:1+r.Intn(len(xs))]
	}
	out := map[string]any{}
	if r.Intn(2) == 0 {
		out["cpu_pct"] = sev(map[string]any{"threshold": pick(90, 95.5, 50, nil)})
	}
	if r.Intn(2) == 0 {
		out["mem_pct"] = sev(map[string]any{"threshold": pick(90, 97, 10)})
	}
	if r.Intn(2) == 0 {
		m := sev(map[string]any{"threshold": pick(80, 90)})
		if v := strs("/", "/var", `C:\`); v != nil {
			m["mounts"] = v
		}
		out["disk_pct"] = m
	}
	if r.Intn(2) == 0 {
		out["offline"] = sev(map[string]any{"after_s": pick(300, 900, 3600)})
	}
	if r.Intn(2) == 0 {
		out["service_down"] = sev(map[string]any{"services": strs("nginx.service", "sshd.service")})
	}
	if r.Intn(2) == 0 {
		m := sev(map[string]any{})
		if v := strs("web*", "db"); v != nil {
			m["containers"] = v
		}
		if v := strs("tmp-*"); v != nil {
			m["ignore"] = v
		}
		out["docker"] = m
	}
	if r.Intn(2) == 0 {
		m := sev(map[string]any{})
		if v := strs("prod-*", "kube-system"); v != nil {
			m["namespaces"] = v
		}
		if r.Intn(2) == 0 {
			m["restart_threshold"] = pick(0, 5, 20)
		}
		out["kubernetes"] = m
	}
	if r.Intn(2) == 0 {
		m := map[string]any{}
		if r.Intn(2) == 0 {
			m["min_health"] = pick("", "warning", "critical")
		}
		if v := strs("fan", "power_supply", "temperature"); v != nil {
			m["kinds"] = v
		}
		if r.Intn(2) == 0 {
			m["iml"] = pick(true, false, nil)
		}
		if r.Intn(2) == 0 {
			m["stale_after_s"] = pick(0, 600, nil)
		}
		if r.Intn(2) == 0 {
			m["severity"] = pick("", "warning", "critical")
		}
		out["hardware"] = m
	}
	if r.Intn(5) == 0 {
		out["cpu_pct"] = nil // null rule: converts to nothing
	}
	if r.Intn(5) == 0 {
		out["future_rule"] = map[string]any{"x": 1}
	}
	return out
}

func jsonSemEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("unmarshal %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func TestAPIIntegrationPackMigration(t *testing.T) {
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

	files := migrationFiles(t)
	var before []string
	var up string
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), packsMigration) {
			up = f
			break
		}
		before = append(before, f)
	}
	if up == "" {
		t.Fatal("0049 migration not found")
	}
	down := strings.TrimSuffix(up, ".up.sql") + ".down.sql"

	type seededPolicy struct {
		id    uuid.UUID
		rules []byte
	}
	type seededAlert struct {
		id                    uuid.UUID
		ruleType, key, status string
		policyID              *uuid.UUID
		deviceID              uuid.UUID
	}
	var policies []seededPolicy
	var alerts []seededAlert
	tenant, tickTenant := uuid.New(), uuid.New()
	var busyDevice uuid.UUID
	var survivor uuid.UUID // the alert that must stay open across the upgrade

	err = priv.System(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public; GRANT USAGE ON SCHEMA public TO PUBLIC"); err != nil {
			return err
		}
		for _, f := range before {
			if err := execFile(ctx, tx, f); err != nil {
				return err
			}
		}
		// Org fixtures in two tenants: one for the comparison, one with
		// a single controlled policy for the worker pass.
		var site, tickSite uuid.UUID
		for _, tt := range []struct {
			id   uuid.UUID
			slug string
			site *uuid.UUID
		}{{tenant, "mig", &site}, {tickTenant, "tick", &tickSite}} {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tt.id, tt.slug); err != nil {
				return err
			}
			var cust uuid.UUID
			if err := tx.QueryRow(ctx, `INSERT INTO customers (tenant_id, name) VALUES ($1, 'C') RETURNING id`, tt.id).Scan(&cust); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `INSERT INTO sites (tenant_id, customer_id, name) VALUES ($1, $2, 'S') RETURNING id`,
				tt.id, cust).Scan(tt.site); err != nil {
				return err
			}
		}
		var devices []uuid.UUID
		for i := 0; i < 3; i++ {
			var d uuid.UUID
			if err := tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch)
				VALUES ($1, $2, $3, 'linux', 'amd64') RETURNING id`, tenant, site, fmt.Sprintf("mig-%d", i)).Scan(&d); err != nil {
				return err
			}
			devices = append(devices, d)
		}

		r := rand.New(rand.NewSource(49))
		scopes := []string{"tenant", "customer", "site", "device", "tag"}
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 300; i++ {
			var raw []byte
			switch i {
			case 0:
				raw = []byte(`[]`) // not an object: converts to nothing
			case 1:
				raw = []byte(`{}`)
			default:
				raw, _ = json.Marshal(randLegacyRules(r))
			}
			scope := scopes[r.Intn(len(scopes))]
			var scopeID *uuid.UUID
			var scopeTag *string
			switch scope {
			case "customer", "site", "device":
				id := uuid.New()
				scopeID = &id
			case "tag":
				tag := "server"
				scopeTag = &tag
			}
			id := uuid.New()
			channels := []uuid.UUID{}
			if r.Intn(2) == 0 {
				channels = append(channels, uuid.New())
			}
			if _, err := tx.Exec(ctx, `INSERT INTO policies (id, tenant_id, name, scope_type, scope_id, scope_tag,
				enabled, rules, channel_ids, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
				id, tenant, fmt.Sprintf("policy %d", i), scope, scopeID, scopeTag, r.Intn(4) != 0, raw, channels,
				base.Add(time.Duration(i)*time.Minute)); err != nil {
				return err
			}
			policies = append(policies, seededPolicy{id: id, rules: raw})
		}

		// Alerts of every legacy rule type with every condition form,
		// firing and resolved, with and without a policy.
		conds := map[string][]string{
			"offline": {""}, "cpu_pct": {""}, "mem_pct": {""},
			"disk_pct":     {"/", `C:\`, "/var/lib"},
			"service_down": {"nginx.service"},
			"docker":       {"daemon", "container:web", "container:db"},
			"kubernetes":   {"kubelet", "api", "node:w1", "pod:shop/api"},
			"hardware":     {"stale", "bmc", "component:fan:Fan 3", "iml:12"},
		}
		insertAlert := func(dev uuid.UUID, ruleType, key, status string, pol *uuid.UUID) error {
			var id uuid.UUID
			if err := tx.QueryRow(ctx, `INSERT INTO alerts (tenant_id, device_id, policy_id, rule_type, dedup_key, message, status,
				resolved_at) VALUES ($1, $2, $3, $4, $5, 'm', $6, CASE WHEN $6 = 'resolved' THEN now() END) RETURNING id`,
				tenant, dev, pol, ruleType, key, status).Scan(&id); err != nil {
				return fmt.Errorf("alert %s: %w", key, err)
			}
			alerts = append(alerts, seededAlert{id: id, ruleType: ruleType, key: key, status: status, policyID: pol, deviceID: dev})
			return nil
		}
		types := make([]string, 0, len(conds))
		for rt := range conds {
			types = append(types, rt)
		}
		sort.Strings(types)
		for di, dev := range devices {
			for _, rt := range types {
				for _, c := range conds[rt] {
					key := dev.String() + ":" + rt
					if c != "" {
						key += ":" + c
					}
					pol := &policies[r.Intn(len(policies))].id
					if di == 2 {
						pol = nil // policy deleted
					}
					status := "firing"
					if di == 1 {
						status = "resolved"
					}
					if err := insertAlert(dev, rt, key, status, pol); err != nil {
						return err
					}
				}
			}
		}
		// Keys not of the legacy form, and a system alert.
		if err := insertAlert(devices[0], "cpu_pct", "garbage", "firing", nil); err != nil {
			return err
		}
		if err := insertAlert(devices[0], "disk_pct", devices[0].String()+":disk_pct:", "firing", nil); err != nil {
			return err
		}
		if err := insertAlert(devices[0], "cloud_vip", "cluster:"+uuid.NewString()+":cloud_vip:lost", "firing", nil); err != nil {
			return err
		}

		// The tick tenant: one CPU policy (critical at 90), a busy device
		// and the alert it already has open.
		pol := uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO policies (id, tenant_id, name, scope_type, enabled, rules)
			VALUES ($1, $2, 'cpu', 'tenant', true, '{"cpu_pct": {"threshold": 90, "severity": "critical"}}')`, pol, tickTenant); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, last_seen_at)
			VALUES ($1, $2, 'busy', 'linux', 'amd64', now()) RETURNING id`, tickTenant, tickSite).Scan(&busyDevice); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO device_stats (tenant_id, device_id, ts, cpu_pct, mem_used, mem_total)
			VALUES ($1, $2, now(), 97, 1, 10)`, tickTenant, busyDevice); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO alerts (tenant_id, device_id, policy_id, rule_type, dedup_key, severity, message)
			VALUES ($1, $2, $3, 'cpu_pct', $4, 'critical', 'CPU usage on busy is 97% (threshold 90%)')
			RETURNING id`, tickTenant, busyDevice, pol, busyDevice.String()+":cpu_pct").Scan(&survivor)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run 0049 and the migrations after it.
	runFrom := func(from string) {
		t.Helper()
		started := false
		if err := priv.System(ctx, func(tx pgx.Tx) error {
			for _, f := range files {
				if f == from {
					started = true
				}
				if started {
					if err := execFile(ctx, tx, f); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	runFrom(up)

	// --- policies -> assignments ---
	type assignmentRow struct {
		tenantID, name, packID, scopeType string
		scopeID                           *uuid.UUID
		scopeTag                          *string
		enabled                           bool
		overrides                         []byte
		channels                          []uuid.UUID
	}
	got := map[uuid.UUID]assignmentRow{}
	policyRows := map[uuid.UUID]assignmentRow{}
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id::text, name, pack_id, scope_type, scope_id, scope_tag, enabled,
			overrides, channel_ids FROM pack_assignments`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			var a assignmentRow
			if err := rows.Scan(&id, &a.tenantID, &a.name, &a.packID, &a.scopeType, &a.scopeID, &a.scopeTag, &a.enabled,
				&a.overrides, &a.channels); err != nil {
				return err
			}
			got[id] = a
		}
		rows.Close()
		prow, err := tx.Query(ctx, `SELECT id, name, scope_type, scope_id, scope_tag, enabled, channel_ids FROM policies_legacy`)
		if err != nil {
			return err
		}
		defer prow.Close()
		for prow.Next() {
			var id uuid.UUID
			var a assignmentRow
			if err := prow.Scan(&id, &a.name, &a.scopeType, &a.scopeID, &a.scopeTag, &a.enabled, &a.channels); err != nil {
				return err
			}
			policyRows[id] = a
		}
		return prow.Err()
	}); err != nil {
		t.Fatal(err)
	}

	want := 0
	converted := map[uuid.UUID]bool{} // assignment ids the Go conversion makes
	for _, p := range policies {
		conv, err := packs.ConvertLegacyRules(p.rules)
		if err != nil {
			// Not an object (or undecodable): the worker skipped it, and
			// the SQL converts nothing for a non-object.
			if !strings.HasPrefix(string(p.rules), "[") {
				t.Fatalf("seeded rules %s do not decode: %v", p.rules, err)
			}
			continue
		}
		pol := policyRows[p.id]
		for _, c := range conv {
			want++
			id := packs.LegacyAssignmentID(p.id, c.PackID)
			converted[id] = true
			a, ok := got[id]
			if !ok {
				t.Errorf("policy %s rules %s: no assignment for %s", p.id, p.rules, c.PackID)
				continue
			}
			if a.packID != c.PackID || a.name != pol.name || a.scopeType != pol.scopeType || a.enabled != pol.enabled ||
				!reflect.DeepEqual(a.scopeID, pol.scopeID) || !reflect.DeepEqual(a.scopeTag, pol.scopeTag) ||
				!reflect.DeepEqual(a.channels, pol.channels) || a.tenantID != tenant.String() && a.tenantID != tickTenant.String() {
				t.Errorf("assignment %s does not carry the policy over: %+v vs %+v", c.PackID, a, pol)
			}
			wantOv, _ := json.Marshal(c.Overrides)
			if !jsonSemEqual(t, a.overrides, wantOv) {
				t.Errorf("policy rules %s, pack %s: SQL overrides %s, Go %s", p.rules, c.PackID, a.overrides, wantOv)
			}
			// What the SQL wrote must be valid for the pack, as the Go form is.
			pk, _ := packs.Builtin().Get(c.PackID)
			var ov map[string]packs.Override
			if err := json.Unmarshal(a.overrides, &ov); err != nil {
				t.Errorf("overrides %s: %v", a.overrides, err)
			} else if err := packs.ValidateOverrides(pk, ov); err != nil {
				t.Errorf("converted overrides %s invalid: %v", a.overrides, err)
			}
		}
	}
	// + the tick tenant's CPU policy.
	if len(got) != want+1 {
		t.Errorf("assignments: SQL made %d, Go %d (+1 tick)", len(got), want)
	}
	if want < 500 {
		t.Fatalf("weak coverage: %d assignments", want)
	}

	// --- alerts re-keyed in place ---
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		for _, a := range alerts {
			var ruleType, key, status, instance string
			var packID, ruleID *string
			var assignment *uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT rule_type, pack_id, rule_id, instance, dedup_key, status, assignment_id
				FROM alerts WHERE id = $1`, a.id).Scan(&ruleType, &packID, &ruleID, &instance, &key, &status, &assignment); err != nil {
				return err
			}
			la, ok := packs.ConvertLegacyAlert(a.ruleType, a.key)
			switch {
			case a.ruleType == "cloud_vip":
				if ruleType != "cloud_vip" || key != a.key || status != a.status || packID != nil {
					t.Errorf("cloud_vip alert changed: %s %s %s", ruleType, key, status)
				}
			case ok:
				if ruleType != "pack" || packID == nil || *packID != la.PackID || *ruleID != la.RuleID ||
					instance != la.Instance || key != la.DedupKey || status != a.status {
					t.Errorf("alert %s %s: got %s %v/%v %q %s %s, want %+v %s", a.ruleType, a.key, ruleType,
						packID, ruleID, instance, key, status, la, a.status)
				}
				var wantAssign *uuid.UUID
				if a.policyID != nil {
					if id := packs.LegacyAssignmentID(*a.policyID, la.PackID); converted[id] {
						wantAssign = &id
					}
				}
				if !reflect.DeepEqual(assignment, wantAssign) {
					t.Errorf("alert %s: assignment %v, want %v", a.key, assignment, wantAssign)
				}
			default:
				lr := packs.LegacyRules[a.ruleType]
				if ruleType != "pack" || *packID != lr.PackID || key != a.key || status != "resolved" {
					t.Errorf("malformed legacy alert %q: got %s %v %s %s", a.key, ruleType, packID, key, status)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// --- the first worker pass keeps the open alert as it is ---
	appStore, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), nil).Tick(ctx)
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		var status, severity string
		var deliveries, open int
		if err := tx.QueryRow(ctx, `SELECT status, severity FROM alerts WHERE id = $1`, survivor).Scan(&status, &severity); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM alerts WHERE device_id = $1 AND status = 'firing'`, busyDevice).Scan(&open); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM notification_deliveries WHERE tenant_id = $1`, tickTenant).Scan(&deliveries); err != nil {
			return err
		}
		if status != "firing" || severity != "critical" || open != 1 || deliveries != 0 {
			t.Errorf("after upgrade + tick: survivor %s/%s, %d open, %d deliveries; want firing/critical, 1, 0",
				status, severity, open, deliveries)
		}
		var state *string
		if err := tx.QueryRow(ctx, `SELECT state FROM device_pack_health WHERE device_id = $1`, busyDevice).Scan(&state); err != nil {
			return err
		}
		if state == nil || *state != "critical" {
			t.Errorf("busy device tree state %v, want critical", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// --- down restores policies and the legacy keys; up again works ---
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		if err := execFile(ctx, tx, down); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM policies`).Scan(&n); err != nil {
			return err
		}
		if n != len(policies)+1 {
			t.Errorf("policies after down: %d", n)
		}
		for _, a := range alerts {
			if _, ok := packs.ConvertLegacyAlert(a.ruleType, a.key); !ok && a.ruleType != "cloud_vip" {
				continue // closed on upgrade, kept its key
			}
			var ruleType, key, status string
			var pol *uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT rule_type, dedup_key, status, policy_id FROM alerts WHERE id = $1`, a.id).
				Scan(&ruleType, &key, &status, &pol); err != nil {
				return err
			}
			// (status may differ: the worker pass above closed alerts
			// whose rules the random policies do not configure)
			if ruleType != a.ruleType || key != a.key {
				t.Errorf("down: alert %s came back as %s %s %s", a.key, ruleType, key, status)
			}
			if a.ruleType != "cloud_vip" && pol != nil && (a.policyID == nil || *pol != *a.policyID) {
				t.Errorf("down: alert %s policy %v, want %v", a.key, pol, a.policyID)
			}
		}
		return execFile(ctx, tx, up)
	}); err != nil {
		t.Fatal(err)
	}
}

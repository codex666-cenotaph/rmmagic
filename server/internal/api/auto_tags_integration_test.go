package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// tagOnlyPack grants a tag from an agent-side file probe; it has no
// scripts but still needs approval (it changes targeting).
const tagOnlyPack = `{"format_version":1,"id":"acme.backup","name":"Acme backup agent","version":"1.0.0","kind":"app","parent":"os",
 "detection":{"probes":[{"type":"service","name":"acme-backup.service"}]},
 "monitors":[{"id":"services","source":"builtin","builtin":"services"}],
 "rules":[{"id":"svc","name":"Backup service","kind":"builtin","evaluator":"service_state","monitor":"services","params":{"services":["acme-backup.service"]}}],
 "tags":[{"tag":"backup-client","description":"Has the Acme backup agent configured","condition":{"probes":[{"type":"file","path":"/etc/acme-backup.conf"}]}}]}`

// TestAutoTagsIntegration drives automatic tags and offline devices on
// the real database: the OS pack tags devices server / workstation from
// inventory without being assigned anywhere, a new automatic tag pulls a
// device into a tag-scoped assignment and a later negative takes it out,
// a suppression sticks, every change is audited, tenants are isolated,
// an imported pack that grants tags needs approval (and its tag probes
// reach unassigned devices as probes only), the tenant switch removes
// automatic tags, and an offline workstation keeps its last known tree.
func TestAutoTagsIntegration(t *testing.T) {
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
	for _, in := range []bootstrap.Input{
		{TenantName: "MSP Alpha", Slug: "alpha", Email: "owner@alpha.test", Password: "alpha-owner-pass-1"},
		{TenantName: "MSP Beta", Slug: "beta", Email: "owner@beta.test", Password: "beta-owner-pass-12"},
	} {
		if _, err := bootstrap.Run(ctx, priv, in); err != nil {
			t.Fatal(err)
		}
	}
	appStore, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	serverKey := gateway.CommandSigningKey(box).Public().(ed25519.PublicKey)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(appStore, box, quiet, false)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wk := worker.New(appStore, quiet, nil)
	// Two consecutive observations, no minimum time: the tests drive
	// passes back to back.
	wk.TagHysteresis = &packs.TagHysteresis{AddPasses: 2, RemovePasses: 2}

	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)

	type device struct {
		id   string
		key  ed25519.PrivateKey
		host string
	}
	sites := map[*client]string{}
	enroll := func(c *client, host, osName string) device {
		if sites[c] == "" {
			custID := c.post(t, "/api/v1/customers", obj{"name": "Cust"}, 201)["id"].(string)
			sites[c] = c.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
		}
		tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": sites[c]}, 201)["token"].(string)
		pub, key, _ := ed25519.GenerateKey(nil)
		id := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok, "hostname": host, "os": osName, "arch": "amd64",
			"agent_version": "0.1.1", "pubkey": base64.StdEncoding.EncodeToString(pub),
		}, 201)["device_id"].(string)
		return device{id, key, host}
	}
	signed := func(d device, path string, body any) (int, []byte) {
		t.Helper()
		raw, _ := json.Marshal(body)
		now := time.Now().Unix()
		req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(raw))
		req.Header.Set("X-Device-Id", d.id)
		req.Header.Set("X-Timestamp", strconv.FormatInt(now, 10))
		req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(devicesig.SignRequest(d.key, now, raw)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, got
	}
	inventory := func(d device, hw obj) {
		t.Helper()
		hw["hostname"] = d.host
		for k, v := range map[string]any{"kernel_version": "", "cpu_model": "x", "cpu_cores": 4, "mem_total": 1 << 33,
			"disks": []obj{}, "nics": []obj{}, "platform_version": ""} {
			if _, ok := hw[k]; !ok {
				hw[k] = v
			}
		}
		if code, raw := signed(d, "/agent/v1/inventory", obj{"collected_at": time.Now().UTC(), "hw": hw, "packages": []obj{}}); code != 202 {
			t.Fatalf("inventory: %d %s", code, raw)
		}
	}
	sys := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := priv.System(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	seen := func(d device, ago time.Duration) {
		sys(func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE devices SET last_seen_at = now() - $2::interval WHERE id = $1`,
				d.id, strconv.Itoa(int(ago.Seconds()))+" seconds")
			return err
		})
	}
	stats := func(d device, diskPct float64) {
		t.Helper()
		body := obj{"samples": []obj{{"ts": time.Now().UTC(), "cpu_pct": 5, "mem_used": 1 << 30, "mem_total": 1 << 33,
			"disks": []obj{{"mount": "C:\\", "used": int64(diskPct * 1e9), "total": int64(100 * 1e9)}}, "net": obj{}}},
			"services": []obj{{"name": "Spooler", "state": "running"}}}
		if code, raw := signed(d, "/agent/v1/stats", body); code != 202 {
			t.Fatalf("stats: %d %s", code, raw)
		}
	}
	tags := func(c *client, d device) []string {
		t.Helper()
		var out []string
		for _, x := range c.get(t, "/api/v1/devices/"+d.id, 200)["tags"].([]any) {
			out = append(out, x.(string))
		}
		return out
	}
	tick := func() {
		t.Helper()
		wk.Tick(ctx)
		// Never both role tags, in any tenant, after any pass.
		sys(func(tx pgx.Tx) error {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM devices WHERE 'server' = ANY(tags) AND 'workstation' = ANY(tags)
				AND NOT ('server' = ANY(manual_tags) AND 'workstation' = ANY(manual_tags))`).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Fatalf("%d devices carry both role tags", n)
			}
			return nil
		})
	}
	hasCoreAgent := func(d device) bool {
		for _, e := range alpha.get(t, "/api/v1/devices/"+d.id+"/effective-packs", 200)["packs"].([]any) {
			if e.(obj)["pack_id"] == packs.CoreAgent {
				return true
			}
		}
		return false
	}

	winsrv := enroll(alpha, "dc-01", "windows")
	laptop := enroll(alpha, "laptop-7", "windows")
	oldLinux := enroll(alpha, "old-linux", "linux")
	dockerVM := enroll(alpha, "docker-vm", "linux")
	betaSrv := enroll(beta, "beta-srv", "windows")

	inventory(winsrv, obj{"platform": "Microsoft Windows Server 2022 Datacenter", "product_type": "ServerNT"})
	inventory(laptop, obj{"platform": "Microsoft Windows 11 Pro", "product_type": "WinNT", "system_model": "Latitude 7440"})
	inventory(oldLinux, obj{"platform": "ubuntu", "platform_version": "22.04"}) // an old agent: no role facts
	inventory(dockerVM, obj{"platform": "debian", "platform_version": "12", "virtualization": "guest", "graphical": false})
	inventory(betaSrv, obj{"platform": "Microsoft Windows Server 2019 Standard", "product_type": "ServerNT"})
	if code, raw := signed(dockerVM, "/agent/v1/discovery", obj{"ran_at": time.Now().UTC(), "rules": []string{"docker", "kubernetes"},
		"detections": []obj{{"name": "docker", "display_name": "Docker Engine", "category": "container_runtime", "installed": true, "active": true}}}); code != 202 {
		t.Fatalf("discovery: %d %s", code, raw)
	}
	alpha.req(t, "PUT", "/api/v1/devices/"+laptop.id+"/tags", obj{"tags": []string{"pos"}}, 200)
	for _, d := range []device{winsrv, laptop, oldLinux, dockerVM} {
		seen(d, 0)
	}
	seen(betaSrv, 0)

	// The Agent pack only for the server tag (the old way of keeping
	// workstations quiet); core.os itself is assigned nowhere.
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Servers", "pack_id": "core.agent", "scope_type": "tag", "scope_tag": "server"}, 201)

	// --- one pass: the streak starts, nothing changes yet ---
	tick()
	if got := tags(alpha, winsrv); len(got) != 0 || hasCoreAgent(winsrv) {
		t.Fatalf("tag applied before the hysteresis: %v", got)
	}
	// --- second pass: applied, and the tag pulls the device into the
	// tag-scoped assignment in the same pass ---
	tick()
	if got := tags(alpha, winsrv); !slices.Equal(got, []string{"server"}) || !hasCoreAgent(winsrv) {
		t.Fatalf("dc-01: %v core.agent=%v", got, hasCoreAgent(winsrv))
	}
	if got := tags(alpha, laptop); !slices.Equal(got, []string{"pos", "workstation"}) || hasCoreAgent(laptop) {
		t.Fatalf("laptop: %v", got)
	}
	if got := tags(alpha, oldLinux); len(got) != 0 {
		t.Fatalf("unknown evidence must give no role tag: %v", got)
	}
	if got := tags(alpha, dockerVM); !slices.Equal(got, []string{"docker-host", "server"}) {
		t.Fatalf("docker vm: %v", got)
	}
	// The device list marks automatic tags.
	for _, d := range alpha.get(t, "/api/v1/devices", 200)["devices"].([]any) {
		dj := d.(obj)
		if dj["hostname"] == "laptop-7" && (len(dj["auto_tags"].([]any)) != 1 || dj["auto_tags"].([]any)[0] != "workstation") {
			t.Fatalf("auto_tags: %v", dj)
		}
	}
	// Where each tag comes from.
	det := alpha.get(t, "/api/v1/devices/"+winsrv.id+"/tags", 200)
	d0 := det["details"].([]any)[0].(obj)
	g0 := d0["grants"].([]any)[0].(obj)
	if d0["tag"] != "server" || d0["automatic"] != true || d0["manual"] != false || g0["pack_id"] != "core.os" ||
		!strings.Contains(g0["reason"].(string), "ServerNT") {
		t.Fatalf("tag details: %v", det)
	}
	// Audited per device.
	var audits int
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'device.tags.auto' AND target_id = $1
			AND actor_type = 'system' AND details->'added' ? 'server'`, winsrv.id).Scan(&audits)
	})
	if audits != 1 {
		t.Fatalf("audit rows for dc-01: %d", audits)
	}
	// Fleet coverage on the pack.
	cov := alpha.get(t, "/api/v1/packs/core.os/tags", 200)["tags"].([]any)
	srvCov := cov[0].(obj)
	if srvCov["tag"] != "server" || srvCov["coverage"].(obj)["applied"] != float64(2) ||
		len(srvCov["targeted_by"].([]any)) != 1 {
		t.Fatalf("coverage: %v", srvCov)
	}

	// --- tenant isolation: beta's device is tagged in beta only ---
	if got := tags(beta, betaSrv); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("beta: %v", got)
	}
	beta.get(t, "/api/v1/devices/"+winsrv.id+"/tags", 404)
	beta.post(t, "/api/v1/devices/"+winsrv.id+"/tags/server/suppress", nil, 404)
	if c := beta.get(t, "/api/v1/packs/core.os/tags", 200)["tags"].([]any)[0].(obj)["coverage"].(obj); c["applied"] != float64(1) {
		t.Fatalf("beta coverage counts alpha: %v", c)
	}

	// --- suppression: "Unmark as server" sticks, and can be undone ---
	alpha.req(t, "PUT", "/api/v1/devices/"+winsrv.id+"/tags", obj{"tags": []string{}}, 200)
	tick()
	tick()
	if got := tags(alpha, winsrv); len(got) != 0 || hasCoreAgent(winsrv) {
		t.Fatalf("suppressed tag came back: %v", got)
	}
	if d := alpha.get(t, "/api/v1/devices/"+winsrv.id+"/tags", 200)["details"].([]any)[0].(obj); d["suppressed"] != true || d["blocked"] != "suppressed" {
		t.Fatalf("suppressed details: %v", d)
	}
	alpha.req(t, "DELETE", "/api/v1/devices/"+winsrv.id+"/tags/server/suppress", nil, 200)
	if got := tags(alpha, winsrv); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("restore: %v", got)
	}
	// A manual tag stays regardless of packs.
	alpha.req(t, "PUT", "/api/v1/devices/"+oldLinux.id+"/tags", obj{"tags": []string{"server"}}, 200)
	tick()
	if got := tags(alpha, oldLinux); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("manual: %v", got)
	}

	// --- a later negative removes the tag (after the hysteresis), and
	// the device leaves the tag-scoped assignment ---
	inventory(winsrv, obj{"platform": "Microsoft Windows 11 Enterprise", "product_type": "WinNT"})
	tick()
	if got := tags(alpha, winsrv); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("removed after one negative pass: %v", got)
	}
	tick()
	tick()
	if got := tags(alpha, winsrv); !slices.Equal(got, []string{"workstation"}) || hasCoreAgent(winsrv) {
		t.Fatalf("after the negative: %v core.agent=%v", got, hasCoreAgent(winsrv))
	}

	// --- an imported pack that grants tags needs approval, even without
	// scripts; its tag probe reaches an unassigned device as a probe ---
	pk := alpha.post(t, "/api/v1/packs", json.RawMessage(tagOnlyPack), 201)["pack"].(obj)
	if pk["approval"] != "pending" || pk["has_scripts"] != false || pk["grants_tags"] != true || len(pk["tags"].([]any)) != 1 {
		t.Fatalf("import: %v", pk)
	}
	var lastIssued int64
	fetch := func(d device) packbundle.Payload {
		t.Helper()
		code, raw := signed(d, "/agent/v1/packs", obj{"agent_version": "0.1.1"})
		if code != 200 {
			t.Fatalf("fetch: %d %s", code, raw)
		}
		var env packbundle.Envelope
		_ = json.Unmarshal(raw, &env)
		p, err := packbundle.Open(env, serverKey, d.id, lastIssued, time.Now())
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		lastIssued = p.IssuedAtMs
		return p
	}
	if p := fetch(dockerVM); len(p.Packs) != 0 {
		t.Fatalf("unapproved tag pack delivered: %+v", p)
	}
	alpha.post(t, "/api/v1/packs/acme.backup/approve", obj{"digest": pk["digest"]}, 200)
	p := fetch(dockerVM)
	if len(p.Packs) != 1 || len(p.Packs[0].Monitors) != 0 || len(p.Packs[0].TagProbes) != 1 || p.Packs[0].TagProbes[0].Index != 100 {
		t.Fatalf("tag probe bundle: %+v", p)
	}
	code, raw := signed(dockerVM, "/agent/v1/pack-results", obj{"sent_at": time.Now().UTC(), "detections": []obj{
		{"pack_id": "acme.backup", "digest": pk["digest"], "index": 100, "state": "positive", "reason": "file /etc/acme-backup.conf"}}})
	if code != 202 || !strings.Contains(string(raw), `"accepted":1`) {
		t.Fatalf("tag probe result: %d %s", code, raw)
	}
	// A device can only report for itself: the laptop's report for the
	// same probe is not in its bundle record yet and is ignored.
	code, raw = signed(laptop, "/agent/v1/pack-results", obj{"detections": []obj{
		{"pack_id": "acme.backup", "digest": pk["digest"], "index": 100, "state": "positive"}}})
	if code != 202 || !strings.Contains(string(raw), `"accepted":0`) {
		t.Fatalf("laptop report: %d %s", code, raw)
	}
	tick()
	tick()
	if got := tags(alpha, dockerVM); !slices.Contains(got, "backup-client") {
		t.Fatalf("imported tag: %v", got)
	}
	if got := tags(alpha, laptop); slices.Contains(got, "backup-client") {
		t.Fatalf("laptop got the tag: %v", got)
	}
	// Revoking the approval removes the tag at once (a person changed
	// the pack).
	alpha.post(t, "/api/v1/packs/acme.backup/reject", nil, 200)
	tick()
	if got := tags(alpha, dockerVM); slices.Contains(got, "backup-client") {
		t.Fatalf("rejected pack still tags: %v", got)
	}

	// --- offline workstation: recommended setup, last known tree ---
	plan := alpha.get(t, "/api/v1/packs/recommended-setup", 200)
	if plan["applied"] != false || len(plan["steps"].([]any)) != 2 {
		t.Fatalf("plan: %v", plan)
	}
	if steps := plan["steps"].([]any); steps[0].(obj)["existing_assignment_id"] == nil || steps[1].(obj)["existing_assignment_id"] != nil {
		t.Fatalf("existing server assignment not recognised: %v", steps)
	}
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Disks", "pack_id": "core.disk", "scope_type": "tenant"}, 201)
	applied := alpha.post(t, "/api/v1/packs/recommended-setup", nil, 200)
	if applied["applied"] != true || len(applied["created"].([]any)) != 1 {
		t.Fatalf("apply: %v", applied)
	}
	stats(laptop, 91) // disk warning (85 %)
	seen(laptop, 0)
	tick()
	health := alpha.get(t, "/api/v1/devices/"+laptop.id+"/health", 200)
	if health["tree_state"] != "warning" || health["away"] != nil {
		t.Fatalf("online laptop: %v", health)
	}
	seen(laptop, 2*time.Hour)
	sys(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE device_stats SET ts = ts - interval '2 hours' WHERE device_id = $1`, laptop.id)
		return err
	})
	tick()
	health = alpha.get(t, "/api/v1/devices/"+laptop.id+"/health", 200)
	if health["tree_state"] != "warning" || health["away"] == nil || health["health"] != "warning" {
		t.Fatalf("offline laptop keeps its last known state: %v", health)
	}
	var dj obj
	for _, d := range alpha.get(t, "/api/v1/devices", 200)["devices"].([]any) {
		if d.(obj)["id"] == laptop.id {
			dj = d.(obj)
		}
	}
	if dj["away"] == nil || dj["health"] != "warning" || dj["online"] != false {
		t.Fatalf("device list: %v", dj)
	}
	var open int
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM device_away_periods WHERE device_id = $1 AND ended_at IS NULL`, laptop.id).Scan(&open)
	})
	if open != 1 {
		t.Fatalf("away periods: %d", open)
	}
	// No transition into unknown was recorded while away.
	var unknowns int
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM pack_rule_transitions WHERE device_id = $1 AND to_state = 'unknown'
			AND pack_id <> 'core.agent'`, laptop.id).Scan(&unknowns)
	})
	if unknowns != 0 {
		t.Fatalf("%d unknown transitions recorded while away", unknowns)
	}
	// A server never goes away: dc-01 is now a workstation too, so use
	// the docker VM (server, offline rule).
	seen(dockerVM, 2*time.Hour)
	tick()
	if h := alpha.get(t, "/api/v1/devices/"+dockerVM.id+"/health", 200); h["away"] != nil {
		t.Fatalf("a server went away: %v", h)
	}
	// Back: fresh stats end the away state and close the period.
	seen(laptop, 0)
	stats(laptop, 50)
	tick()
	health = alpha.get(t, "/api/v1/devices/"+laptop.id+"/health", 200)
	if health["away"] != nil || health["tree_state"] != "healthy" {
		t.Fatalf("back online: %v", health)
	}
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM device_away_periods WHERE device_id = $1 AND ended_at IS NOT NULL`, laptop.id).Scan(&open)
	})
	if open != 1 {
		t.Fatalf("closed away periods: %d", open)
	}

	// --- the tenant switch: off removes automatic tags, manual stay ---
	alpha.req(t, "PUT", "/api/v1/settings/packs", obj{"auto_tagging": false}, 200)
	if got := tags(alpha, laptop); !slices.Equal(got, []string{"pos"}) {
		t.Fatalf("switch off: %v", got)
	}
	if got := tags(alpha, oldLinux); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("switch off touched a manual tag: %v", got)
	}
	tick()
	tick()
	if got := tags(alpha, dockerVM); len(got) != 0 {
		t.Fatalf("tags while switched off: %v", got)
	}
	if got := tags(beta, betaSrv); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("alpha's switch changed beta: %v", got)
	}
}

// TestAutoTagsMigrationDown runs 0052 down and up again: devices keep
// exactly their manual tags.
func TestAutoTagsMigrationDown(t *testing.T) {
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
	read := func(name string) string {
		b, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	err = priv.System(ctx, func(tx pgx.Tx) error {
		var tenant, site, dev string
		if err := tx.QueryRow(ctx, `INSERT INTO tenants (name, slug) VALUES ('M', 'm') RETURNING id`).Scan(&tenant); err != nil {
			return err
		}
		var cust string
		if err := tx.QueryRow(ctx, `INSERT INTO customers (tenant_id, name) VALUES ($1, 'C') RETURNING id`, tenant).Scan(&cust); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO sites (tenant_id, customer_id, name) VALUES ($1, $2, 'S') RETURNING id`, tenant, cust).Scan(&site); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch, manual_tags, tags)
			VALUES ($1, $2, 'h', 'linux', 'amd64', '{pos}', '{pos,server}') RETURNING id`, tenant, site).Scan(&dev); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO device_tag_grants (tenant_id, device_id, pack_id, tag, granted, observed)
			VALUES ($1, $2, 'core.os', 'server', true, 'positive')`, tenant, dev); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO monitoring_packs (tenant_id, pack_id, name, version, kind, manifest, digest,
			has_scripts, grants_tags, approval) VALUES ($1, 'acme.t', 'T', '1.0.0', 'app', '{}', 'd', false, true, 'pending')`, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, read("0052_auto_tags.down.sql")); err != nil {
			return err
		}
		var tags []string
		var approval string
		if err := tx.QueryRow(ctx, `SELECT tags FROM devices WHERE id = $1`, dev).Scan(&tags); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT approval FROM monitoring_packs WHERE pack_id = 'acme.t'`).Scan(&approval); err != nil {
			return err
		}
		if !slices.Equal(tags, []string{"pos"}) || approval != "not_required" {
			t.Errorf("after down: tags %v approval %s", tags, approval)
		}
		if _, err := tx.Exec(ctx, read("0052_auto_tags.up.sql")); err != nil {
			return err
		}
		var manual []string
		if err := tx.QueryRow(ctx, `SELECT manual_tags FROM devices WHERE id = $1`, dev).Scan(&manual); err != nil {
			return err
		}
		if !slices.Equal(manual, []string{"pos"}) {
			t.Errorf("after up again: manual %v", manual)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

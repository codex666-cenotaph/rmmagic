package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// queuePack is an imported pack with a file detection probe and a script
// monitor, as an agent-phase example.
const queuePack = `{"format_version":1,"id":"acme.queue","name":"Acme queue","version":"1.0.0","kind":"app","parent":"os",
 "detection":{"match":"all","probes":[{"type":"os","os":["linux"]},{"type":"file","path":"/etc/acme-queue.conf"}]},
 "monitors":[{"id":"depth","name":"Queue depth","source":"script","interval_s":60,"timeout_s":20,
   "values":[{"name":"depth","type":"number","unit":"msgs"}],
   "scripts":[{"os":"linux","language":"bash","body":"echo \"{\\\"values\\\":{\\\"depth\\\":$(cat /var/lib/acme/depth)}}\""}]}],
 "rules":[{"id":"depth","name":"Queue depth","kind":"threshold","monitor":"depth","value":"depth","operator":">=",
   "warning":100,"critical":1000,"knowledge":"Drain the queue."}]}`

// TestPackAgentIntegration drives the agent phase end to end on the
// server: an imported pack with a script monitor is assigned and
// approved, delivered to the device in a signed bundle, the device posts
// detection and script results as the agent does (signed requests), the
// worker evaluates them into the tree and alerts (warning, critical, a
// failed run -> unknown and held), results the bundle does not cover are
// ignored, tenants are isolated, and revoking the approval stops
// delivery and evaluation.
func TestPackAgentIntegration(t *testing.T) {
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

	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)

	type device struct {
		id  string
		key ed25519.PrivateKey
	}
	enroll := func(c *client, host, os string) device {
		custID := c.post(t, "/api/v1/customers", obj{"name": "Cust " + host}, 201)["id"].(string)
		siteID := c.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
		tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)["token"].(string)
		pub, key, _ := ed25519.GenerateKey(nil)
		id := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok, "hostname": host, "os": os, "arch": "amd64",
			"agent_version": "0.1.1", "pubkey": base64.StdEncoding.EncodeToString(pub),
		}, 201)["device_id"].(string)
		return device{id, key}
	}
	dev := enroll(alpha, "queue-1", "linux")
	oldAgent := enroll(alpha, "queue-old", "linux") // never fetches packs
	betaDev := enroll(beta, "beta-1", "linux")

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
	var lastIssued int64
	fetch := func(d device) (packbundle.Envelope, packbundle.Payload) {
		t.Helper()
		code, raw := signed(d, "/agent/v1/packs", obj{"agent_version": "0.1.1"})
		if code != 200 {
			t.Fatalf("fetch: %d %s", code, raw)
		}
		var env packbundle.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		// Verified exactly as the agent does.
		p, err := packbundle.Open(env, serverKey, d.id, lastIssued, time.Now())
		if err != nil {
			t.Fatalf("bundle does not verify: %v", err)
		}
		lastIssued = p.IssuedAtMs
		return env, p
	}
	postResults := func(d device, body obj) obj {
		t.Helper()
		code, raw := signed(d, "/agent/v1/pack-results", body)
		if code != 202 {
			t.Fatalf("results: %d %s", code, raw)
		}
		out := obj{}
		_ = json.Unmarshal(raw, &out)
		return out
	}
	sys := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := priv.System(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	type alertRow struct{ ID, Severity, Status, Message string }
	alerts := func() []alertRow {
		t.Helper()
		var out []alertRow
		sys(func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id::text, severity, status, message FROM alerts
				WHERE device_id = $1 AND pack_id = 'acme.queue' ORDER BY fired_at`, dev.id)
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
	queueNode := func() obj {
		t.Helper()
		h := alpha.get(t, "/api/v1/devices/"+dev.id+"/health", 200)
		var find func(n obj) obj
		find = func(n obj) obj {
			if n["id"] == "acme.queue" {
				return n
			}
			ch, _ := n["children"].([]any)
			for _, c := range ch {
				if f := find(c.(obj)); f != nil {
					return f
				}
			}
			return nil
		}
		if h["tree"] == nil {
			return nil
		}
		return find(h["tree"].(obj))
	}

	// --- import (pending), assign: nothing is delivered before approval ---
	pk := alpha.post(t, "/api/v1/packs", json.RawMessage(queuePack), 201)["pack"].(obj)
	digest := pk["digest"].(string)
	if pk["approval"] != "pending" {
		t.Fatalf("import: %v", pk)
	}
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Queues", "pack_id": "acme.queue", "scope_type": "tenant"}, 201)
	if _, p := fetch(dev); len(p.Packs) != 0 || p.DeviceID != dev.id || p.ExpiresAtMs-p.IssuedAtMs != packbundle.Validity.Milliseconds() {
		t.Fatalf("unapproved pack delivered: %+v", p)
	}
	// Results for an undelivered pack are ignored.
	if out := postResults(dev, obj{"detections": []obj{{"pack_id": "acme.queue", "digest": digest, "index": 1, "state": "positive"}}}); out["ignored"] != float64(1) {
		t.Fatalf("undelivered: %v", out)
	}

	// --- approve: delivered, signed for this device, newer each time ---
	alpha.post(t, "/api/v1/packs/acme.queue/approve", obj{"digest": digest}, 200)
	oldEnv, _ := fetch(dev)
	_, p := fetch(dev)
	if len(p.Packs) != 1 || p.Packs[0].Digest != digest || len(p.Packs[0].Monitors) != 1 ||
		p.Packs[0].Monitors[0].Script.Language != "bash" || len(p.Packs[0].Probes) != 2 || p.Packs[0].Match != "all" {
		t.Fatalf("bundle: %+v", p)
	}
	if _, err := packbundle.Open(oldEnv, serverKey, dev.id, lastIssued, time.Now()); !errors.Is(err, packbundle.ErrReplay) {
		t.Fatalf("older bundle not refused: %v", err)
	}
	if _, err := packbundle.Open(oldEnv, serverKey, oldAgent.id, 0, time.Now()); !errors.Is(err, packbundle.ErrSignature) {
		t.Fatalf("bundle verified for another device: %v", err)
	}
	if strings.Contains(string(oldEnv.Payload), "Drain the queue") || strings.Contains(string(oldEnv.Payload), "warning") {
		t.Fatal("bundle carries rules or knowledge")
	}
	// The other tenant's device gets nothing of alpha's.
	if _, bp := fetch(betaDev); len(bp.Packs) != 0 {
		t.Fatalf("beta got alpha's pack: %+v", bp)
	}
	lastIssued = p.IssuedAtMs

	// effective-packs says whether the agent runs it.
	agentStatus := func(d device) (any, any) {
		for _, e := range alpha.get(t, "/api/v1/devices/"+d.id+"/effective-packs", 200)["packs"].([]any) {
			if e.(obj)["pack_id"] == "acme.queue" {
				return e.(obj)["agent_status"], e.(obj)["agent_reason"]
			}
		}
		return nil, nil
	}
	if s, _ := agentStatus(dev); s != "delivered" {
		t.Fatalf("agent status: %v", s)
	}
	if s, why := agentStatus(oldAgent); s != "not_fetched" || !strings.Contains(why.(string), "older than") {
		t.Fatalf("old agent status: %v %v", s, why)
	}

	// --- detection and a healthy result ---
	zero := 0
	run := func(stdout string, exit *int) obj {
		now := time.Now().UTC()
		return obj{"pack_id": "acme.queue", "digest": digest, "monitor_id": "depth",
			"started_at": now.Add(-time.Second), "finished_at": now, "exit_code": exit, "stdout": stdout, "stderr": "warn: x"}
	}
	det := obj{"pack_id": "acme.queue", "digest": digest, "index": 1, "state": "positive", "reason": "file /etc/acme-queue.conf"}
	out := postResults(dev, obj{"sent_at": time.Now().UTC(), "detections": []obj{det,
		{"pack_id": "acme.queue", "digest": digest, "index": 0, "state": "positive"}, // server-side probe: not accepted
		{"pack_id": "acme.queue", "digest": strings.Repeat("0", 64), "index": 1, "state": "positive"}},
		"monitors": []obj{run(`{"values":{"depth":12}}`, &zero),
			{"pack_id": "acme.queue", "digest": digest, "monitor_id": "nope", "started_at": time.Now(), "finished_at": time.Now(), "exit_code": 0},
			{"pack_id": "acme.other", "digest": digest, "monitor_id": "depth", "started_at": time.Now(), "finished_at": time.Now(), "exit_code": 0}}})
	if out["accepted"] != float64(2) || out["ignored"] != float64(4) {
		t.Fatalf("validation: %v", out)
	}
	wk.Tick(ctx)
	n := queueNode()
	if n == nil || n["state"] != "healthy" {
		t.Fatalf("healthy node: %v", n)
	}
	res := alpha.get(t, "/api/v1/devices/"+dev.id+"/pack-results", 200)
	mons := res["monitors"].([]any)
	if len(mons) != 1 || mons[0].(obj)["exit_code"] != float64(0) || mons[0].(obj)["current"] != true ||
		mons[0].(obj)["monitor_name"] != "Queue depth" || mons[0].(obj)["output"].(obj)["values"].(obj)["depth"] != float64(12) {
		t.Fatalf("pack results: %v", res)
	}
	dets := res["detections"].([]any)
	if len(dets) != 1 || dets[0].(obj)["reason"] != "file /etc/acme-queue.conf" || dets[0].(obj)["probe_type"] != "file" {
		t.Fatalf("detections: %v", dets)
	}
	outp := alpha.get(t, "/api/v1/devices/"+dev.id+"/pack-results/acme.queue/depth/output", 200)
	if outp["stdout"] != `{"values":{"depth":12}}` || outp["stderr"] != "warn: x" {
		t.Fatalf("output: %v", outp)
	}
	beta.get(t, "/api/v1/devices/"+dev.id+"/pack-results", 404)
	beta.get(t, "/api/v1/devices/"+dev.id+"/pack-results/acme.queue/depth/output", 404)
	// A device of another tenant cannot report for alpha's pack.
	if out := postResults(betaDev, obj{"monitors": []obj{run(`{"values":{"depth":5000}}`, &zero)}}); out["accepted"] != float64(0) {
		t.Fatalf("beta device accepted: %v", out)
	}

	// --- warning, then critical (escalated in place) ---
	postResults(dev, obj{"sent_at": time.Now().UTC(), "monitors": []obj{run(`{"values":{"depth":150}}`, &zero)}})
	wk.Tick(ctx)
	as := alerts()
	if len(as) != 1 || as[0].Severity != "warning" || as[0].Status != "firing" || !strings.Contains(as[0].Message, "150 msgs") {
		t.Fatalf("warning: %+v", as)
	}
	postResults(dev, obj{"sent_at": time.Now().UTC(), "monitors": []obj{run(`{"values":{"depth":5000}}`, &zero)}})
	wk.Tick(ctx)
	if as := alerts(); len(as) != 1 || as[0].Severity != "critical" || queueNode()["state"] != "critical" {
		t.Fatalf("critical: %+v %v", as, queueNode())
	}

	// --- a failed run: unknown with the reason, the alert held ---
	two := 2
	postResults(dev, obj{"sent_at": time.Now().UTC(), "monitors": []obj{run("", &two)}})
	wk.Tick(ctx)
	n = queueNode()
	rule := n["rules"].([]any)[0].(obj)
	if n["state"] != "unknown" || rule["message"] != "script failed: exit code 2" || rule["evaluated"] != false {
		t.Fatalf("failed run: %v", n)
	}
	if as := alerts(); as[0].Status != "firing" {
		t.Fatalf("failed run must hold the alert: %+v", as)
	}
	postResults(dev, obj{"sent_at": time.Now().UTC(), "monitors": []obj{run("not json", &zero)}})
	wk.Tick(ctx)
	if rule := queueNode()["rules"].([]any)[0].(obj); rule["state"] != "unknown" || !strings.Contains(rule["message"].(string), "not the monitor JSON") {
		t.Fatalf("unparsable output: %v", rule)
	}
	// An older run arriving late does not replace the newer one.
	late := run(`{"values":{"depth":1}}`, &zero)
	late["finished_at"] = time.Now().Add(-time.Hour).UTC()
	late["started_at"] = time.Now().Add(-time.Hour - time.Second).UTC()
	postResults(dev, obj{"sent_at": time.Now().UTC(), "monitors": []obj{late}})
	wk.Tick(ctx)
	if rule := queueNode()["rules"].([]any)[0].(obj); rule["state"] != "unknown" {
		t.Fatalf("late result replaced a newer one: %v", rule)
	}

	// --- detection negative: the pack leaves the tree, its alert resolves ---
	postResults(dev, obj{"sent_at": time.Now().UTC(), "detections": []obj{{"pack_id": "acme.queue", "digest": digest, "index": 1,
		"state": "negative", "reason": "no file matches /etc/acme-queue.conf"}}})
	wk.Tick(ctx)
	if queueNode() != nil || alerts()[0].Status != "resolved" {
		t.Fatalf("negative detection: %v %+v", queueNode(), alerts())
	}
	postResults(dev, obj{"sent_at": time.Now().UTC(), "detections": []obj{det},
		"monitors": []obj{run(`{"values":{"depth":5000}}`, &zero)}})
	wk.Tick(ctx)
	if as := alerts(); len(as) != 2 || as[1].Status != "firing" || as[1].Severity != "critical" {
		t.Fatalf("re-fire: %+v", as)
	}

	// --- RLS on the new tables ---
	var tenantB, tenantA string
	sys(func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT tenant_id::text FROM devices WHERE id = $1`, betaDev.id).Scan(&tenantB); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT tenant_id::text FROM devices WHERE id = $1`, dev.id).Scan(&tenantA)
	})
	if err := appStore.WithTenant(ctx, mustUUID(t, tenantB), func(tx pgx.Tx) error {
		for _, tbl := range []string{"device_pack_bundles", "device_pack_detections", "device_pack_results"} {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+tbl+" WHERE tenant_id = $1", tenantA).Scan(&n); err != nil {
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
	if err := appStore.WithTenant(ctx, mustUUID(t, tenantB), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO device_pack_results (tenant_id, device_id, pack_id, digest, monitor_id,
			started_at, finished_at, collected_at) VALUES ($1, $2, 'acme.queue', 'x', 'm', now(), now(), now())`, tenantA, dev.id)
		return err
	}); err == nil {
		t.Fatal("beta wrote a result for alpha")
	}

	// --- revoke the approval: not delivered, old results never evaluated ---
	alpha.post(t, "/api/v1/packs/acme.queue/reject", obj{}, 200)
	wk.Tick(ctx)
	if queueNode() != nil {
		t.Fatal("rejected pack still in the tree")
	}
	if as := alerts(); as[len(as)-1].Status != "resolved" {
		t.Fatalf("alert of a rejected pack stays open: %+v", as)
	}
	if _, p := fetch(dev); len(p.Packs) != 0 {
		t.Fatalf("rejected pack delivered: %+v", p)
	}
	var left int
	sys(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM device_pack_results WHERE device_id = $1) +
			(SELECT count(*) FROM device_pack_detections WHERE device_id = $1)`, dev.id).Scan(&left)
	})
	if left != 0 {
		t.Fatalf("%d results of the undelivered pack kept", left)
	}
	if out := postResults(dev, obj{"monitors": []obj{run(`{"values":{"depth":5000}}`, &zero)}}); out["accepted"] != float64(0) {
		t.Fatalf("results after revocation accepted: %v", out)
	}
	// Re-approving the same digest brings it back on the next fetch, with
	// fresh results needed (nothing old is reused).
	alpha.post(t, "/api/v1/packs/acme.queue/approve", obj{"digest": digest}, 200)
	if _, p := fetch(dev); len(p.Packs) != 1 {
		t.Fatalf("re-approved pack not delivered: %+v", p)
	}
	wk.Tick(ctx)
	if queueNode() != nil {
		t.Fatal("pack in the tree without fresh detection")
	}

	// --- limits ---
	if code, _ := signed(dev, "/agent/v1/pack-results", obj{"monitors": make([]obj, maxResultMonitors+1)}); code != 400 {
		t.Fatalf("too many monitors: %d", code)
	}
	bad := device{dev.id, betaDev.key}
	if code, _ := signed(bad, "/agent/v1/packs", obj{}); code != 401 {
		t.Fatalf("wrong device key: %d", code)
	}
}

func mustUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

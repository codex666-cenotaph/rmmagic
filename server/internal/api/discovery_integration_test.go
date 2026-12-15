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
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
)

// TestDiscoveryIntegration drives software discovery end to end against
// real Postgres (RLS live): agent discovery + monitor ingest, the device
// and fleet views, tenant isolation, and docker alerts firing, being
// held while the daemon is down, and resolving on uninstall.
func TestDiscoveryIntegration(t *testing.T) {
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
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(appStore, box, quiet, false)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)
	custID := alpha.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)["id"].(string)
	siteID := alpha.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
	tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)["token"].(string)
	pub, key, _ := ed25519.GenerateKey(nil)
	deviceID := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
		"token": tok, "hostname": "docker-host", "os": "linux", "arch": "amd64",
		"agent_version": "0.0.0-test", "pubkey": base64.StdEncoding.EncodeToString(pub),
	}, 201)["device_id"].(string)

	signed := func(path string, body any, signKey ed25519.PrivateKey, want int) obj {
		t.Helper()
		raw, _ := json.Marshal(body)
		now := time.Now().Unix()
		req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(raw))
		req.Header.Set("X-Device-Id", deviceID)
		req.Header.Set("X-Timestamp", strconv.FormatInt(now, 10))
		req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(devicesig.SignRequest(signKey, now, raw)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("POST %s: got %d want %d (%s)", path, resp.StatusCode, want, got)
		}
		out := obj{}
		_ = json.Unmarshal(got, &out)
		return out
	}

	// Before any report the device simply has nothing discovered.
	sw := alpha.get(t, "/api/v1/devices/"+deviceID+"/software", 200)
	if sw["discovered_at"] != nil || len(sw["software"].([]any)) != 0 {
		t.Fatalf("fresh device: %v", sw)
	}

	dockerDetection := obj{"name": "docker", "display_name": "Docker Engine", "category": "container_runtime",
		"installed": true, "active": true, "version": "27.3.0", "evidence": []string{"socket /var/run/docker.sock"},
		"monitor": "docker", "some_future_field": 1}
	report := func(detections ...obj) obj {
		if detections == nil {
			detections = []obj{}
		}
		return obj{"ran_at": time.Now().UTC(), "rules": []string{"docker", "kubernetes"}, "detections": detections}
	}

	// --- discovery ingest; interval is server-controlled ---
	resp := signed("/agent/v1/discovery", report(dockerDetection), key, 202)
	if resp["interval_s"] != float64(6*3600) {
		t.Fatalf("default interval: %v", resp)
	}
	srv.DiscoveryInterval = 2 * time.Hour
	if resp := signed("/agent/v1/discovery", report(dockerDetection), key, 202); resp["interval_s"] != float64(7200) {
		t.Fatalf("configured interval: %v", resp)
	}
	_, wrongKey, _ := ed25519.GenerateKey(nil)
	signed("/agent/v1/discovery", report(dockerDetection), wrongKey, 401)
	signed("/agent/v1/discovery", report(obj{"name": "Not Valid!"}), key, 400)
	signed("/agent/v1/discovery", report(dockerDetection, dockerDetection), key, 400)

	// --- monitor ingest ---
	healthy := obj{"daemon": obj{"version": "27.3.0"}, "containers": []obj{
		{"name": "web", "state": "running", "health": "healthy", "restart_policy": "always"},
	}}
	unhealthy := obj{"daemon": obj{"version": "27.3.0"}, "containers": []obj{
		{"name": "web", "state": "running", "health": "healthy", "restart_policy": "always"},
		{"name": "db", "state": "running", "health": "unhealthy", "restart_policy": "always"},
	}}
	monitors := func(status, errMsg string, data any) obj {
		m := obj{"status": status}
		if errMsg != "" {
			m["error"] = errMsg
		}
		if data != nil {
			m["data"] = data
		}
		return obj{"collected_at": time.Now().UTC(), "monitors": obj{"docker": m}}
	}
	signed("/agent/v1/monitors", monitors("ok", "", unhealthy), key, 202)
	signed("/agent/v1/monitors", monitors("weird", "", nil), key, 400)
	signed("/agent/v1/monitors", obj{"monitors": obj{}}, key, 400)

	sw = alpha.get(t, "/api/v1/devices/"+deviceID+"/software", 200)
	list := sw["software"].([]any)
	if len(list) != 1 || list[0].(obj)["name"] != "docker" || list[0].(obj)["version"] != "27.3.0" ||
		list[0].(obj)["active"] != true || sw["interval_s"] != float64(7200) {
		t.Fatalf("device software: %v", sw)
	}
	mon := sw["monitors"].(obj)["docker"].(obj)
	if mon["status"] != "ok" || len(mon["data"].(obj)["containers"].([]any)) != 2 {
		t.Fatalf("docker monitor: %v", mon)
	}

	fleet := alpha.get(t, "/api/v1/software?name=docker", 200)["software"].([]any)
	if len(fleet) != 1 || fleet[0].(obj)["hostname"] != "docker-host" || fleet[0].(obj)["monitor_status"] != "ok" {
		t.Fatalf("fleet: %v", fleet)
	}
	if n := len(alpha.get(t, "/api/v1/software?name=kubernetes", 200)["software"].([]any)); n != 0 {
		t.Fatalf("no kubernetes expected, got %d", n)
	}
	alpha.get(t, "/api/v1/software?name=BAD!", 400)

	// --- tenant isolation ---
	beta.get(t, "/api/v1/devices/"+deviceID+"/software", 404)
	if n := len(beta.get(t, "/api/v1/software", 200)["software"].([]any)); n != 0 {
		t.Fatalf("beta sees %d software rows", n)
	}

	// --- alerts: a tenant-wide Docker pack assignment applies to discovered hosts ---
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "bad", "pack_id": "core.docker", "scope_type": "tenant",
		"overrides": obj{"health": obj{"params": obj{"containers": []string{"["}}}}}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Containers", "pack_id": "core.docker", "scope_type": "tenant",
		"overrides": obj{"health": obj{"params": obj{"severity": "critical"}}}, "channel_ids": []string{}}, 201)

	wk := worker.New(appStore, quiet, nil)
	firing := func() []string {
		t.Helper()
		wk.Tick(ctx)
		var keys []string
		alertList, _ := alpha.get(t, "/api/v1/alerts?status=firing&device_id="+deviceID, 200)["alerts"].([]any)
		for _, a := range alertList {
			am := a.(obj)
			if am["rule_type"] != "pack" || am["pack_id"] != "core.docker" || am["rule_id"] != "health" ||
				am["pack_name"] != "Docker" || am["severity"] != "critical" {
				t.Fatalf("unexpected alert %v", am)
			}
			msg := am["message"].(string)
			switch {
			case strings.Contains(msg, "Container db"):
				keys = append(keys, "db")
			case strings.Contains(msg, "Docker on"):
				keys = append(keys, "daemon")
			default:
				keys = append(keys, msg)
			}
		}
		sort.Strings(keys)
		return keys
	}
	if got := firing(); strings.Join(got, ",") != "db" {
		t.Fatalf("after unhealthy container: %v", got)
	}

	// Daemon goes down: daemon alert fires, container alert is held.
	signed("/agent/v1/monitors", monitors("error", "docker daemon not reachable: connection refused", nil), key, 202)
	if got := firing(); strings.Join(got, ",") != "daemon,db" {
		t.Fatalf("daemon down: %v", got)
	}

	// Daemon back, container healthy: both resolve.
	signed("/agent/v1/monitors", monitors("ok", "", healthy), key, 202)
	if got := firing(); len(got) != 0 {
		t.Fatalf("after recovery: %v", got)
	}

	// Unhealthy again, then docker is uninstalled: discovery drops the
	// software and its monitor snapshot, and the alert resolves.
	signed("/agent/v1/monitors", monitors("ok", "", unhealthy), key, 202)
	if got := firing(); strings.Join(got, ",") != "db" {
		t.Fatalf("re-fire: %v", got)
	}
	signed("/agent/v1/discovery", report(), key, 202)
	sw = alpha.get(t, "/api/v1/devices/"+deviceID+"/software", 200)
	if len(sw["software"].([]any)) != 0 || len(sw["monitors"].(obj)) != 0 || sw["discovered_at"] == nil {
		t.Fatalf("after uninstall: %v", sw)
	}
	if got := firing(); len(got) != 0 {
		t.Fatalf("after uninstall: %v", got)
	}

	// Software from a rule this agent didn't evaluate is left alone.
	signed("/agent/v1/discovery", report(dockerDetection), key, 202)
	signed("/agent/v1/discovery", obj{"ran_at": time.Now().UTC(), "rules": []string{"kubernetes"}, "detections": []obj{}}, key, 202)
	if n := len(alpha.get(t, "/api/v1/devices/"+deviceID+"/software", 200)["software"].([]any)); n != 1 {
		t.Fatalf("docker row should survive a report without the docker rule, got %d rows", n)
	}

	// Rediscover: tells the dashboard what to expect. No gateway is wired
	// in this test, so the agent counts as not connected.
	rr := alpha.post(t, "/api/v1/devices/"+deviceID+"/software/refresh", nil, 202)
	// No releases registered, so no update is offered.
	if rr["requested"] != false || rr["ever_discovered"] != true || rr["discovered_at"] == nil ||
		rr["agent_version"] != "0.0.0-test" || rr["agent_update"] != nil {
		t.Fatalf("software refresh: %v", rr)
	}
	beta.post(t, "/api/v1/devices/"+deviceID+"/software/refresh", nil, 404)

	// The effective view shows the Docker pack with its merged params and
	// the last detection outcome (docker is installed again).
	wk.Tick(ctx)
	var dockerPack obj
	for _, p := range alpha.get(t, "/api/v1/devices/"+deviceID+"/effective-packs", 200)["packs"].([]any) {
		if p.(obj)["pack_id"] == "core.docker" {
			dockerPack = p.(obj)
		}
	}
	if dockerPack == nil || dockerPack["detection"] != "positive" {
		t.Fatalf("effective packs: %v", dockerPack)
	}
	rule := dockerPack["rules"].([]any)[0].(obj)
	if rule["rule_id"] != "health" || rule["params"].(obj)["severity"] != "critical" || rule["assignment_name"] != "Containers" {
		t.Fatalf("effective docker rule: %v", rule)
	}
	beta.get(t, "/api/v1/devices/"+deviceID+"/effective-packs", 404)
}

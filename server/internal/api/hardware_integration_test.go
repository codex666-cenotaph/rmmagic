package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// TestHardwareIntegration drives out-of-band hardware monitoring end to
// end against real Postgres: separate collector enrollment tokens, the
// cloud-server/collector separation, certificate pinning before any
// credential leaves the server, the password sealed to the collector,
// snapshot ingest scoped to the collector's own targets, serial-number
// matching to the agent device, and hardware alerts firing/resolving.
func TestHardwareIntegration(t *testing.T) {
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
	sbox, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(appStore, sbox, quiet, false)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)
	custID := alpha.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)["id"].(string)
	siteID := alpha.post(t, "/api/v1/customers/"+custID+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)

	do := func(method, path string, raw []byte, hdr map[string]string, want int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(raw))
		if len(raw) > 0 {
			req.Header.Set("Content-Type", "application/json") // as rmmcollector sends
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d (%s)", method, path, resp.StatusCode, want, got)
		}
		return got
	}

	// --- an agent device with machine identity in its inventory ---
	enrollDevice := func(hostname, serial, machineID string) string {
		tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)["token"].(string)
		key := newTestKey(t)
		pub := key.Public()
		id := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok, "hostname": hostname, "os": "linux", "arch": "amd64",
			"agent_version": "0.0.0-test", "pubkey": hybridsig.EncodePublicKeyText(pub),
		}, 201)["device_id"].(string)
		body, _ := json.Marshal(obj{"hw": obj{"hostname": hostname, "system_vendor": "HPE",
			"system_model": "ProLiant DL380 Gen10", "system_serial": serial, "machine_id": machineID},
			"packages": []any{}})
		do("POST", "/agent/v1/inventory", body, signedHeaders(t, devicesig.RoleDevice, id, key, "POST", "/agent/v1/inventory", body), 202)
		return id
	}
	dl380 := enrollDevice("dl380-01", "CZJ1234ABC", "11111111111111111111111111111111")
	cloudDev := enrollDevice("cloud-01", "CZJ9999XYZ", "22222222222222222222222222222222")
	collectorHost := enrollDevice("mgmt-01", "VMW-0001", "33333333333333333333333333333333")
	alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": cloudDev, "name": "cloud-01", "public_host": "cloud.example.test"}, 201)

	// --- token kinds don't cross ---
	alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID, "kind": "robot"}, 400)
	agentTok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)["token"].(string)
	collTok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID, "kind": "collector"}, 201)["token"].(string)
	toks := alpha.get(t, "/api/v1/enrollment-tokens", 200)["tokens"].([]any)
	kinds := map[string]int{}
	for _, tk := range toks {
		kinds[tk.(obj)["kind"].(string)]++
	}
	if kinds["collector"] != 1 || kinds["agent"] < 1 {
		t.Fatalf("token kinds: %v", kinds)
	}
	devPub := newTestKey(t).Public()
	newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
		"token": collTok, "hostname": "sneaky", "os": "linux", "arch": "amd64",
		"agent_version": "0.0.0-test", "pubkey": hybridsig.EncodePublicKeyText(devPub),
	}, 401)

	type collector struct {
		id       string
		key      *hybridsig.PrivateKey
		boxPub   []byte
		boxPriv  []byte
		enrolled obj
	}
	enrollCollector := func(token, machineID string, want int) collector {
		t.Helper()
		key := newTestKey(t)
		pub := key.Public()
		bk, bp, _ := credbox.GenerateKey()
		raw, _ := json.Marshal(hardware.EnrollRequest{Token: token, Hostname: "mgmt-01", MachineID: machineID,
			OS: "linux", Arch: "amd64", Version: "0.0.0-test",
			Pubkey: hybridsig.EncodePublicKeyText(pub), BoxPubkey: base64.StdEncoding.EncodeToString(bp)})
		got := do("POST", "/collector/v1/enroll", raw, nil, want)
		c := collector{key: key, boxPub: bp, boxPriv: bk}
		_ = json.Unmarshal(got, &c.enrolled)
		if id, ok := c.enrolled["collector_id"].(string); ok {
			c.id = id
		}
		return c
	}
	enrollCollector(agentTok, "33333333333333333333333333333333", 401)
	// The cloud server's machine is refused, and the token stays usable.
	enrollCollector(collTok, "22222222222222222222222222222222", 409)
	coll := enrollCollector(collTok, "33333333333333333333333333333333", 201)
	enrollCollector(collTok, "33333333333333333333333333333333", 401) // single use

	// The collector's host can no longer become a cloud server.
	alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": collectorHost, "name": "mgmt-01", "public_host": "mgmt.example.test"}, 409)

	signedGet := func(c collector, path string, want int) []byte {
		t.Helper()
		return do("GET", path, nil, signedHeaders(t, devicesig.RoleCollector, c.id, c.key, "GET", path, nil), want)
	}
	signedPost := func(c collector, path string, body any, want int) obj {
		t.Helper()
		raw, _ := json.Marshal(body)
		got := do("POST", path, raw, signedHeaders(t, devicesig.RoleCollector, c.id, c.key, "POST", path, raw), want)
		out := obj{}
		_ = json.Unmarshal(got, &out)
		return out
	}
	targets := func(c collector) []hardware.Target {
		t.Helper()
		var tr hardware.TargetsResponse
		if err := json.Unmarshal(signedGet(c, "/collector/v1/targets", 200), &tr); err != nil {
			t.Fatal(err)
		}
		return tr.Targets
	}
	if n := len(targets(coll)); n != 0 {
		t.Fatalf("fresh collector has %d targets", n)
	}
	// A signature by another key is refused.
	otherKey := newTestKey(t)
	signedGet(collector{id: coll.id, key: otherKey}, "/collector/v1/targets", 401)

	cl := alpha.get(t, "/api/v1/collectors", 200)["collectors"].([]any)
	if len(cl) != 1 || cl[0].(obj)["online"] != true || cl[0].(obj)["machine_id"] != "33333333333333333333333333333333" {
		t.Fatalf("collectors: %v", cl)
	}
	if n := len(beta.get(t, "/api/v1/collectors", 200)["collectors"].([]any)); n != 0 {
		t.Fatalf("beta sees %d collectors", n)
	}

	// --- a BMC target; the password never comes back ---
	alpha.post(t, "/api/v1/bmc-targets", obj{"name": "ilo", "address": "https://10.99.0.11/", "username": "u", "password": "p"}, 400)
	alpha.post(t, "/api/v1/bmc-targets", obj{"name": "ilo", "address": "10.99.0.11", "username": "u"}, 400)
	alpha.post(t, "/api/v1/bmc-targets", obj{"name": "ilo", "address": "10.99.0.11", "username": "u", "password": "p", "tls_fingerprint": "abc"}, 400)
	targetID := alpha.post(t, "/api/v1/bmc-targets", obj{
		"name": "ilo-dl380-01", "address": "10.99.0.11:443", "username": "rmm-monitor",
		"password": "s3cret-iLO-pass", "collector_id": coll.id, "poll_interval_s": 60,
	}, 201)["id"].(string)
	tgt := alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)
	if tgt["address"] != "10.99.0.11" || tgt["certificate_status"] != "unpinned" {
		t.Fatalf("target: %v", tgt)
	}
	raw, _ := json.Marshal(alpha.get(t, "/api/v1/bmc-targets", 200))
	if strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "password_sealed") {
		t.Fatal("target list leaks the password")
	}
	beta.get(t, "/api/v1/bmc-targets/"+targetID, 404)

	// Unpinned: the collector gets the target but no credentials.
	tl := targets(coll)
	if len(tl) != 1 || tl[0].ID != targetID || tl[0].PasswordBox != "" || tl[0].Username != "" {
		t.Fatalf("unpinned target: %+v", tl)
	}

	// The collector reports the certificate it saw; the admin pins it.
	fp := strings.Repeat("ab", 32)
	signedPost(coll, "/collector/v1/snapshots", hardware.SnapshotsRequest{Snapshots: []hardware.Snapshot{{
		TargetID: targetID, CollectedAt: time.Now(), Error: "certificate not pinned", ObservedFingerprint: strings.ToUpper(fp),
	}}}, 200)
	tgt = alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)
	if tgt["observed_fingerprint"] != fp {
		t.Fatalf("observed fingerprint: %v", tgt["observed_fingerprint"])
	}
	alpha.post(t, "/api/v1/bmc-targets/"+targetID+"/trust", obj{"fingerprint": strings.Repeat("cd", 32)}, 409)
	alpha.post(t, "/api/v1/bmc-targets/"+targetID+"/trust", obj{"fingerprint": strings.ToUpper(fp[:2]) + ":" + fp[2:]}, 204)
	if s := alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)["certificate_status"]; s != "pinned" {
		t.Fatalf("certificate_status after trust: %v", s)
	}

	// Pinned: the password arrives sealed to the collector's key.
	tl = targets(coll)
	if len(tl) != 1 || tl[0].TLSFingerprint != fp || tl[0].Username != "rmm-monitor" || tl[0].PasswordBox == "" {
		t.Fatalf("pinned target: %+v", tl)
	}
	sealed, _ := base64.StdEncoding.DecodeString(tl[0].PasswordBox)
	tenantID, _ := coll.enrolled["tenant_id"].(string)
	if tenantID == "" {
		t.Fatalf("enrollment response has no tenant_id: %v", coll.enrolled)
	}
	ad := hardware.PasswordAD(tenantID, coll.id, targetID)
	pw, err := credbox.Open(coll.boxPriv, credbox.PurposeBMCPassword, ad, sealed)
	if err != nil || string(pw) != "s3cret-iLO-pass" {
		t.Fatalf("password box: %v %q", err, pw)
	}
	otherBox, _, _ := credbox.GenerateKey()
	if _, err := credbox.Open(otherBox, credbox.PurposeBMCPassword, ad, sealed); err == nil {
		t.Fatal("box opened with the wrong key")
	}
	// Bound to tenant, collector and target: another target's (or tenant's)
	// associated data does not open it.
	for _, wrong := range [][]byte{
		hardware.PasswordAD(tenantID, coll.id, "00000000-0000-0000-0000-000000000000"),
		hardware.PasswordAD("00000000-0000-0000-0000-000000000000", coll.id, targetID),
		hardware.PasswordAD(tenantID, "00000000-0000-0000-0000-000000000000", targetID),
	} {
		if _, err := credbox.Open(coll.boxPriv, credbox.PurposeBMCPassword, wrong, sealed); err == nil {
			t.Fatal("box opened with another context's associated data")
		}
	}
	if !strings.HasPrefix(string(sealed[:1]), "\x01") || len(sealed) != credbox.Overhead+len("s3cret-iLO-pass") {
		t.Fatalf("sealed form: %d bytes", len(sealed))
	}

	// --- snapshots: matching by serial, hardware alerts ---
	snapshot := func(fanHealth string) hardware.SnapshotsRequest {
		return hardware.SnapshotsRequest{Version: "0.0.0-test", Snapshots: []hardware.Snapshot{{
			TargetID: targetID, CollectedAt: time.Now(), ObservedFingerprint: fp,
			System: hardware.System{Manufacturer: "HPE", Model: "ProLiant DL380 Gen10", SerialNumber: " czj1234abc ",
				PowerState: "On", HealthRollup: fanHealth},
			BMC: hardware.BMC{Model: "iLO 5", FirmwareVersion: "3.10"},
			Components: []hardware.Component{
				{Kind: "fan", Name: "Fan 1", Health: "OK", State: "Enabled"},
				{Kind: "fan", Name: "Fan 3", Health: fanHealth, State: "Enabled"},
			},
		}}}
	}
	if got := signedPost(coll, "/collector/v1/snapshots", snapshot("Critical"), 200); got["accepted"] != float64(1) {
		t.Fatalf("accepted: %v", got)
	}
	tgt = alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)
	if tgt["device_id"] != dl380 || tgt["device_hostname"] != "dl380-01" || tgt["match_note"] != "" {
		t.Fatalf("serial match: device=%v note=%v", tgt["device_id"], tgt["match_note"])
	}
	hw := alpha.get(t, "/api/v1/devices/"+dl380+"/hardware", 200)["target"].(obj)
	if hw["data"].(obj)["bmc"].(obj)["model"] != "iLO 5" {
		t.Fatalf("device hardware: %v", hw)
	}
	if alpha.get(t, "/api/v1/devices/"+cloudDev+"/hardware", 200)["target"] != nil {
		t.Fatal("unlinked device shows a BMC")
	}

	// Another collector can't write this target.
	collTok2 := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID, "kind": "collector"}, 201)["token"].(string)
	coll2 := enrollCollector(collTok2, "44444444444444444444444444444444", 201)
	if got := signedPost(coll2, "/collector/v1/snapshots", snapshot("OK"), 200); got["accepted"] != float64(0) {
		t.Fatalf("foreign collector accepted: %v", got)
	}

	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "bad", "pack_id": "core.hardware", "scope_type": "tenant",
		"overrides": obj{"health": obj{"params": obj{"kinds": []string{"gpu"}}}}}, 400)
	alpha.post(t, "/api/v1/pack-assignments", obj{"name": "Hardware", "pack_id": "core.hardware", "scope_type": "tenant",
		"enabled": true, "channel_ids": []string{}}, 201)
	wk := worker.New(appStore, quiet, nil)
	firing := func() []string {
		t.Helper()
		wk.Tick(ctx)
		var msgs []string
		list, _ := alpha.get(t, "/api/v1/alerts?status=firing&device_id="+dl380, 200)["alerts"].([]any)
		for _, a := range list {
			am := a.(obj)
			if am["rule_type"] != "pack" || am["pack_id"] != "core.hardware" {
				t.Fatalf("unexpected alert %v", am)
			}
			msgs = append(msgs, am["severity"].(string)+": "+am["message"].(string))
		}
		return msgs
	}
	if got := firing(); len(got) != 1 || !strings.Contains(got[0], "critical: Hardware fan Fan 3 on dl380-01 is Critical") {
		t.Fatalf("firing: %v", got)
	}
	// The BMC becomes unreachable: the fan alert is held, a bmc alert fires.
	signedPost(coll, "/collector/v1/snapshots", hardware.SnapshotsRequest{Snapshots: []hardware.Snapshot{{
		TargetID: targetID, CollectedAt: time.Now(), Error: "dial tcp 10.99.0.11:443: i/o timeout",
	}}}, 200)
	if got := firing(); len(got) != 2 {
		t.Fatalf("bmc down: %v", got)
	}
	signedPost(coll, "/collector/v1/snapshots", snapshot("OK"), 200)
	if got := firing(); len(got) != 0 {
		t.Fatalf("after repair: %v", got)
	}

	// --- revocation: no more targets, no more credentials ---
	alpha.post(t, "/api/v1/collectors/"+coll.id+"/revoke", nil, 204)
	signedGet(coll, "/collector/v1/targets", 401)
	tgt = alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)
	if tgt["collector_id"] != nil {
		t.Fatalf("revoked collector still assigned: %v", tgt["collector_id"])
	}
	alpha.req(t, "PATCH", "/api/v1/bmc-targets/"+targetID, obj{"collector_id": coll.id}, 400)
	alpha.req(t, "PATCH", "/api/v1/bmc-targets/"+targetID, obj{"collector_id": coll2.id, "address": "10.99.0.12"}, 204)
	tgt = alpha.get(t, "/api/v1/bmc-targets/"+targetID, 200)
	if tgt["certificate_status"] != "unpinned" || tgt["snapshot"] != nil {
		t.Fatalf("new address keeps old certificate or data: %v", tgt)
	}
	if tl := targets(coll2); len(tl) != 1 || tl[0].PasswordBox != "" {
		t.Fatalf("moved target: %+v", tl)
	}
	alpha.req(t, "DELETE", "/api/v1/bmc-targets/"+targetID, nil, 204)
	alpha.req(t, "DELETE", "/api/v1/collectors/"+coll.id, nil, 204)
}

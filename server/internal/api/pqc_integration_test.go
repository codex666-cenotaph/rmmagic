package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/clientip"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// TestPQCIntegration drives the post-quantum switch on the real database:
// enrollment with hybrid keys, the gateway challenge and signed requests,
// classical keys refused (at enrollment, and for devices and collectors
// enrolled before the switch, with the re-enroll error), TLS facts from
// the trusted front recorded per connection (and ignored from an
// untrusted peer), and the status endpoint: content, classification,
// order, and tenant isolation.
func TestPQCIntegration(t *testing.T) {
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

	// The loopback peer plays the bundled nginx: a trusted proxy.
	trusted := clientip.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")})
	srv := NewServer(appStore, box, quiet, false)
	srv.ClientIP = trusted
	gw := gateway.New(appStore, quiet)
	gw.Box, gw.ClientIP = box, trusted
	srv.Gateway = gw
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent/v1/connect", gw.HandleConnect)
	mux.Handle("/", srv.Handler())
	ts := httptest.NewServer(mux)
	defer ts.Close()

	alpha, beta := newClient(t, ts.URL), newClient(t, ts.URL)
	alpha.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	beta.post(t, "/api/v1/auth/login", obj{"email": "owner@beta.test", "password": "beta-owner-pass-12"}, 200)
	site := func(c *client) string {
		cust := c.post(t, "/api/v1/customers", obj{"name": "Cust"}, 201)["id"].(string)
		return c.post(t, "/api/v1/customers/"+cust+"/sites", obj{"name": "HQ", "timezone": "UTC"}, 201)["id"].(string)
	}
	alphaSite, betaSite := site(alpha), site(beta)

	enroll := func(c *client, siteID, host string, pubkey string, want int) obj {
		tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)["token"].(string)
		return newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok, "hostname": host, "os": "linux", "arch": "amd64",
			"agent_version": "0.1.1", "pubkey": pubkey,
		}, want)
	}

	// --- enrollment: a classical Ed25519 key is refused ---
	edPub, edPriv, _ := ed25519.GenerateKey(nil)
	tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": alphaSite}, 201)["token"].(string)
	raw, _ := json.Marshal(obj{"token": tok, "hostname": "old", "os": "linux", "arch": "amd64",
		"agent_version": "0.1.0", "pubkey": base64.StdEncoding.EncodeToString(edPub)})
	resp, err := http.Post(ts.URL+"/agent/v1/enroll", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(body), "classical Ed25519") {
		t.Fatalf("classical enrollment: %d %s", resp.StatusCode, body)
	}

	// --- hybrid devices ---
	keyA, keyB := newTestKey(t), newTestKey(t)
	devA := enroll(alpha, alphaSite, "hybrid-a", pubText(keyA), 201)["device_id"].(string)
	devB := enroll(alpha, alphaSite, "classic-kex-b", pubText(keyB), 201)["device_id"].(string)
	devD := enroll(alpha, alphaSite, "never-connected-d", pubText(newTestKey(t)), 201)["device_id"].(string)
	devC := enroll(alpha, alphaSite, "old-agent-c", pubText(newTestKey(t)), 201)["device_id"].(string)
	betaDev := enroll(beta, betaSite, "beta-1", pubText(newTestKey(t)), 201)["device_id"].(string)

	// connect runs the gateway handshake with the TLS headers nginx would
	// set, and returns the HelloAck (nil if refused) and the close error.
	connect := func(id string, k *hybridsig.PrivateKey, group string) (*rmmpb.HelloAck, error) {
		h := http.Header{}
		h.Set("X-RMM-TLS-Protocol", "TLSv1.3")
		h.Set("X-RMM-TLS-Cipher", "TLS_AES_256_GCM_SHA384")
		h.Set("X-RMM-TLS-Group", group)
		ws, _, err := websocket.Dial(ctx, strings.Replace(ts.URL, "http://", "ws://", 1)+"/agent/v1/connect",
			&websocket.DialOptions{HTTPHeader: h})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close(websocket.StatusNormalClosure, "")
		ch := wsRead(t, ctx, ws)
		wsWrite(t, ctx, ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_AuthResponse{AuthResponse: &rmmpb.AuthResponse{
			DeviceId: id, Signature: challengeSig(t, k, id, ch.GetAuthChallenge().GetNonce())}}})
		wsWrite(t, ctx, ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_Hello{Hello: &rmmpb.Hello{
			ProtocolVersion: 1, AgentVersion: "0.1.1", Os: "linux", Arch: "amd64", Hostname: "x",
			TlsVersion: "TLSv1.3", TlsGroup: group}}})
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		env, err := readEnvelope(rctx, ws)
		if err != nil {
			return nil, err
		}
		ack := env.GetHelloAck()
		if ack != nil {
			// The advertised command key is the hybrid key, as agents pin it.
			pub, perr := hybridsig.ParsePublicKey(ack.CommandPubkey)
			if perr != nil || !pub.Equal(gateway.CommandSigningKey(box).Public()) {
				t.Fatalf("HelloAck command key: %v", perr)
			}
			time.Sleep(100 * time.Millisecond) // let the TLS facts land
		}
		return ack, nil
	}
	if ack, err := connect(devA, keyA, "0x11ec"); ack == nil {
		t.Fatalf("hybrid device refused: %v", err)
	}
	if ack, err := connect(devB, keyB, "x25519"); ack == nil {
		t.Fatalf("device B refused: %v", err)
	}
	// A challenge signed with another key, or for another device id, fails.
	if ack, _ := connect(devA, keyB, "X25519MLKEM768"); ack != nil {
		t.Fatal("challenge signed with the wrong key accepted")
	}

	// Signed request: accepted; bound to endpoint.
	statsBody := []byte(`{"samples":[{"ts":"` + time.Now().UTC().Format(time.RFC3339) + `","cpu_pct":1,"mem_used":1,"mem_total":2}]}`)
	post := func(path, id string, k *hybridsig.PrivateKey, signedPath string, body []byte) (int, string) {
		req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(body))
		h := signedHeaders(t, devicesig.RoleDevice, id, k, "POST", signedPath, body)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := post("/agent/v1/stats", devA, keyA, "/agent/v1/stats", statsBody); code != 202 {
		t.Fatalf("hybrid stats: %d %s", code, b)
	}
	if code, _ := post("/agent/v1/stats", devA, keyA, "/agent/v1/inventory", statsBody); code != 401 {
		t.Fatalf("signature for another endpoint: %d", code)
	}

	// --- a device enrolled before the switch: classical key in the DB ---
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		fp := sha256.Sum256(edPub)
		_, err := tx.Exec(ctx, `UPDATE device_credentials SET pubkey = $2, fingerprint = $3, key_scheme = 'ed25519'
			WHERE device_id = $1`, devC, []byte(edPub), fp[:])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Its old-format request (Ed25519 over the v1 message) is refused with
	// the re-enroll message, whatever it signed.
	ts0 := time.Now().Unix()
	oldMsg := append([]byte("rmm-request-v1:"+strconv.FormatInt(ts0, 10)+":"), sha256.New().Sum(nil)...)
	req, _ := http.NewRequest("POST", ts.URL+"/agent/v1/stats", bytes.NewReader(statsBody))
	req.Header.Set("X-Device-Id", devC)
	req.Header.Set("X-Timestamp", strconv.FormatInt(ts0, 10))
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(edPriv, oldMsg)))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(string(body), "Re-enroll") {
		t.Fatalf("classical device request: %d %s", resp.StatusCode, body)
	}
	// ... and at the gateway, with a close reason that says so.
	if ack, err := connect(devC, newTestKey(t), "X25519MLKEM768"); ack != nil || err == nil || !strings.Contains(err.Error(), "re-enroll") {
		t.Fatalf("classical device at the gateway: ack=%v err=%v", ack, err)
	}
	if d := alpha.get(t, "/api/v1/devices/"+devC, 200); d["must_reenroll"] != true || d["identity_scheme"] != "ed25519" {
		t.Fatalf("device C: %v", d)
	}
	if d := alpha.get(t, "/api/v1/devices/"+devA, 200); d["must_reenroll"] != false || d["identity_scheme"] != store.KeySchemeHybrid {
		t.Fatalf("device A: %v", d)
	}

	// --- collectors: hybrid enrollment, classical one refused ---
	collTok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": alphaSite, "kind": "collector", "max_uses": 5}, 201)["token"].(string)
	collKey := newTestKey(t)
	_, boxPub, _ := credbox.GenerateKey()
	enrollColl := func(pub, boxPubText string, want int) obj {
		raw, _ := json.Marshal(hardware.EnrollRequest{Token: collTok, Hostname: "mgmt", MachineID: "",
			OS: "linux", Arch: "amd64", Version: "0.1.1", Pubkey: pub, BoxPubkey: boxPubText})
		resp, err := http.Post(ts.URL+"/collector/v1/enroll", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := obj{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != want {
			t.Fatalf("collector enroll: %d %v", resp.StatusCode, out)
		}
		return out
	}
	enrollColl(base64.StdEncoding.EncodeToString(edPub), base64.StdEncoding.EncodeToString(boxPub), 400)
	enrollColl(pubText(collKey), base64.StdEncoding.EncodeToString(make([]byte, 32)), 400) // X25519-sized box key
	coll := enrollColl(pubText(collKey), base64.StdEncoding.EncodeToString(boxPub), 201)
	collID := coll["collector_id"].(string)
	if coll["tenant_id"] == "" || coll["tenant_id"] == nil {
		t.Fatalf("collector enrollment returns no tenant_id: %v", coll)
	}
	getTargets := func(id string, k *hybridsig.PrivateKey, group string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+"/collector/v1/targets", nil)
		for hk, v := range signedHeaders(t, devicesig.RoleCollector, id, k, "GET", "/collector/v1/targets", nil) {
			req.Header.Set(hk, v)
		}
		req.Header.Set("X-RMM-TLS-Protocol", "TLSv1.3")
		req.Header.Set("X-RMM-TLS-Group", group)
		req.Header.Set(hardware.HeaderClientTLS, "TLSv1.3; X25519MLKEM768")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := getTargets(collID, collKey, "X25519MLKEM768"); code != 200 {
		t.Fatalf("hybrid collector: %d %s", code, b)
	}
	// A device-role signature by the collector's key is no collector signature.
	req, _ = http.NewRequest("GET", ts.URL+"/collector/v1/targets", nil)
	h := signedHeaders(t, devicesig.RoleDevice, collID, collKey, "GET", "/collector/v1/targets", nil)
	req.Header.Set(hardware.HeaderCollectorID, collID)
	req.Header.Set(devicesig.HeaderTimestamp, h[devicesig.HeaderTimestamp])
	req.Header.Set(devicesig.HeaderSignature, h[devicesig.HeaderSignature])
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("device-domain signature accepted for a collector: %d", resp.StatusCode)
	}
	// A second collector, downgraded in the DB to the pre-switch keys.
	oldColl := enrollColl(pubText(newTestKey(t)), base64.StdEncoding.EncodeToString(boxPub), 201)["collector_id"].(string)
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE collectors SET pubkey = $2, box_pubkey = $3, key_scheme = 'ed25519',
			box_scheme = 'x25519-sealedbox' WHERE id = $1`, oldColl, []byte(edPub), make([]byte, 32))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code, b := getTargets(oldColl, newTestKey(t), "X25519MLKEM768"); code != 401 || !strings.Contains(b, "Re-enroll") {
		t.Fatalf("classical collector: %d %s", code, b)
	}
	cl := alpha.get(t, "/api/v1/collectors", 200)["collectors"].([]any)
	reenroll := map[string]bool{}
	for _, c := range cl {
		m := c.(map[string]any)
		reenroll[m["id"].(string)] = m["must_reenroll"].(bool)
	}
	if reenroll[collID] || !reenroll[oldColl] {
		t.Fatalf("collector must_reenroll flags: %v", reenroll)
	}

	// --- status endpoint ---
	statusReq := func(c *client, headers map[string]string) obj {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/settings/pqc-status", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp := c.do(t, req)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status: %d %s", resp.StatusCode, b)
		}
		out := obj{}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	front := map[string]string{
		"X-RMM-TLS-Protocol": "TLSv1.3", "X-RMM-TLS-Cipher": "TLS_AES_128_GCM_SHA256", "X-RMM-TLS-Group": "X25519MLKEM768",
		"X-RMM-Front-TLS": "tls=on; protocols=TLSv1.3; groups=X25519MLKEM768:X25519; hybrid=available; openssl=OpenSSL 3.5.4; cert_key=EC P-256; cert_sig=ecdsa-with-SHA256",
	}
	st := statusReq(alpha, front)
	row := func(st obj, section, id string) obj {
		for _, s := range st["server"].([]any) {
			sm := s.(map[string]any)
			if sm["id"] != section {
				continue
			}
			for _, r := range sm["rows"].([]any) {
				if rm := r.(map[string]any); rm["id"] == id {
					return rm
				}
			}
		}
		t.Fatalf("no row %s/%s", section, id)
		return nil
	}
	if r := row(st, "signatures", "command_signing"); r["status"] != "hybrid" ||
		!strings.Contains(r["detail"].(string), gateway.CommandSigningKey(box).Public().FingerprintString()) {
		t.Fatalf("command signing row: %v", r)
	}
	if r := row(st, "encryption", "credential_sealing"); r["status"] != "hybrid" || !strings.Contains(r["detail"].(string), "1 active collector") {
		t.Fatalf("sealing row: %v", r)
	}
	if r := row(st, "encryption", "password_hashing"); r["status"] != "symmetric" {
		t.Fatalf("password row: %v", r)
	}
	if r := row(st, "tls", "front"); r["status"] != "hybrid" || r["value"] != "TLSv1.3" {
		t.Fatalf("front row: %v", r)
	}
	if r := row(st, "tls", "this_session"); r["status"] != "hybrid" || !strings.Contains(r["value"].(string), "X25519MLKEM768") {
		t.Fatalf("session row: %v", r)
	}
	if r := row(st, "tls", "certificate"); r["status"] != "classical" || r["value"] != "EC P-256" {
		t.Fatalf("certificate row: %v", r)
	}
	if r := row(st, "internal", "postgres"); r["status"] != "plaintext" && r["status"] != "classical" {
		t.Fatalf("postgres row: %v", r)
	}
	if r := row(st, "internal", "nats"); r["status"] != "not_used" {
		t.Fatalf("nats row: %v", r)
	}
	fleet := st["fleet"].(map[string]any)
	sum := fleet["summary"].(map[string]any)
	// Agents A (hybrid), B (classical kex), C (must re-enroll), D (unknown);
	// collectors coll (hybrid), oldColl (must re-enroll).
	if sum["total"] != 6.0 || sum["hybrid"] != 2.0 || sum["classical_kex"] != 1.0 || sum["must_reenroll"] != 2.0 || sum["unknown"] != 1.0 {
		t.Fatalf("summary: %v", sum)
	}
	items := fleet["items"].([]any)
	byID := map[string]map[string]any{}
	for i, it := range items {
		m := it.(map[string]any)
		byID[m["id"].(string)] = m
		if i < 2 && m["status"] != "must_reenroll" {
			t.Fatalf("must-re-enroll entries are not listed first: %v", items)
		}
	}
	if a := byID[devA]; a["status"] != "hybrid" || a["tls_group"] != "X25519MLKEM768" || a["client_tls"] != "TLSv1.3 X25519MLKEM768" {
		t.Fatalf("device A: %v", a)
	}
	if b := byID[devB]; b["status"] != "classical_kex" || b["tls_group"] != "X25519" || !strings.Contains(b["reason"].(string), "classical") {
		t.Fatalf("device B: %v", b)
	}
	if c := byID[devC]; c["status"] != "must_reenroll" || c["identity"] != "Ed25519" {
		t.Fatalf("device C: %v", c)
	}
	if d := byID[devD]; d["status"] != "unknown" {
		t.Fatalf("device D: %v", d)
	}
	if c := byID[collID]; c["status"] != "hybrid" || c["kind"] != "collector" || c["sealing"] != "HPKE X-Wing" {
		t.Fatalf("collector: %v", c)
	}
	if byID[betaDev] != nil {
		t.Fatal("alpha sees beta's device")
	}

	// Tenant isolation: beta sees only its own (never-connected) device.
	bst := statusReq(beta, nil)
	bsum := bst["fleet"].(map[string]any)["summary"].(map[string]any)
	bitems := bst["fleet"].(map[string]any)["items"].([]any)
	if bsum["total"] != 1.0 || len(bitems) != 1 || bitems[0].(map[string]any)["id"] != betaDev {
		t.Fatalf("beta fleet: %v", bst["fleet"])
	}
	// Without front headers nothing is claimed about the session.
	if r := row(bst, "tls", "this_session"); r["status"] != "unknown" {
		t.Fatalf("beta session row without headers: %v", r)
	}

	// The same headers from a peer that is not a trusted proxy are ignored.
	srv2 := NewServer(appStore, box, quiet, false)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	other := newClient(t, ts2.URL)
	other.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	req, _ = http.NewRequest("GET", ts2.URL+"/api/v1/settings/pqc-status", nil)
	for k, v := range front {
		req.Header.Set(k, v)
	}
	resp = other.do(t, req)
	spoof := obj{}
	_ = json.NewDecoder(resp.Body).Decode(&spoof)
	resp.Body.Close()
	if r := row(spoof, "tls", "this_session"); r["status"] != "unknown" {
		t.Fatalf("spoofed session facts believed: %v", r)
	}
	if r := row(spoof, "tls", "front"); r["status"] != "unknown" {
		t.Fatalf("spoofed front facts believed: %v", r)
	}

	// An unauthenticated caller gets nothing.
	if resp, _ := http.Get(ts.URL + "/api/v1/settings/pqc-status"); resp.StatusCode != 401 {
		t.Fatalf("anonymous status: %d", resp.StatusCode)
	}
}

// do sends a prepared request with the client's session.
func (c *client) do(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

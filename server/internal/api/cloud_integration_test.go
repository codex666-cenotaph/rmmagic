package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// testCloudFlow drives CloudManager end to end over a fake agent: every
// host-side operation must arrive as a script CommandRequest on the
// device's agent connection, and its result must move server/tenant state.
func testCloudFlow(t *testing.T, baseURL string, alpha, beta *client, siteID string,
	appStore *store.Store, gw *gateway.Gateway) {
	ctx := context.Background()

	tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := newClient(t, baseURL).post(t, "/agent/v1/enroll", obj{
		"token": tok["token"].(string), "hostname": "cloud-box", "os": "linux", "arch": "amd64",
		"agent_version": "0.0.0-test", "pubkey": base64.StdEncoding.EncodeToString(pub),
	}, 201)
	deviceID := enrolled["device_id"].(string)

	wsURL := strings.Replace(baseURL, "http://", "ws://", 1) + "/agent/v1/connect"
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	ch := wsRead(t, ctx, ws)
	wsWrite(t, ctx, ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_AuthResponse{AuthResponse: &rmmpb.AuthResponse{
		DeviceId: deviceID, Signature: devicesig.SignChallenge(priv, ch.GetAuthChallenge().GetNonce())}}})
	wsWrite(t, ctx, ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_Hello{Hello: &rmmpb.Hello{
		ProtocolVersion: 1, AgentVersion: "0.0.0-test", Os: "linux", Arch: "amd64", Hostname: "cloud-box"}}})
	if wsRead(t, ctx, ws).GetHelloAck() == nil {
		t.Fatal("expected hello ack")
	}

	type scriptSpec struct {
		Language   string            `json:"language"`
		Body       string            `json:"body"`
		Parameters map[string]string `json:"parameters"`
	}
	nextCommand := func(what string) (*rmmpb.CommandRequest, scriptSpec) {
		t.Helper()
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for {
			env, err := readEnvelope(rctx, ws)
			if err != nil {
				t.Fatalf("no CommandRequest for %s: %v", what, err)
			}
			if cmd := env.GetCommandRequest(); cmd != nil {
				if cmd.Kind != rmmpb.CommandKind_COMMAND_KIND_SCRIPT {
					t.Fatalf("%s: cloud tasks must be script commands, got %v", what, cmd.Kind)
				}
				var spec scriptSpec
				if err := json.Unmarshal(cmd.Spec, &spec); err != nil {
					t.Fatal(err)
				}
				if spec.Language != "bash" {
					t.Fatalf("%s: language %q", what, spec.Language)
				}
				return cmd, spec
			}
		}
	}
	reply := func(cmd *rmmpb.CommandRequest, ok bool, output string) {
		t.Helper()
		st := rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED
		var code int32
		if !ok {
			st = rmmpb.CommandStatus_COMMAND_STATUS_FAILED
			code = 1
		}
		wsWrite(t, ctx, ws, &rmmpb.Envelope{MessageId: "r-" + cmd.CommandId, Payload: &rmmpb.Envelope_CommandResult{
			CommandResult: &rmmpb.CommandResult{CommandId: cmd.CommandId, Status: st, ExitCode: code, Output: []byte(output)}}})
	}
	waitFor := func(what string, get func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if get() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	tenantStatus := func(id string) string {
		return alpha.get(t, "/api/v1/cloud/tenants/"+id, 200)["status"].(string)
	}

	// --- non-Linux devices can't be cloud servers ---
	alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": uuid.NewString()}, 404)
	alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": deviceID, "data_root": "/opt/../etc"}, 400)

	// --- designate the device; a probe task goes to its agent ---
	created := alpha.post(t, "/api/v1/cloud/servers", obj{
		"device_id": deviceID, "name": "dl360-01", "public_host": "cloud.example.test",
		"data_root": "/srv/cloud/",
	}, 201)
	serverID := created["id"].(string)
	cmd, spec := nextCommand("probe")
	if spec.Parameters["DATA_ROOT"] != "/srv/cloud" {
		t.Fatalf("probe DATA_ROOT = %q", spec.Parameters["DATA_ROOT"])
	}
	if !strings.Contains(spec.Body, "PROBE_OK") {
		t.Fatal("probe body is not the probe script")
	}
	reply(cmd, true, "CM:cpu_cores=8\nCM:ram_kb=33554432\nCM:disk_total_kb=1048576000\nCM:disk_used_kb=104857600\n"+
		"CM:os=Ubuntu 24.04 LTS\nCM:kernel=6.8.0\nCM:docker_version=27.0.1\nCM:docker_containers=0\nCM:compose=1\nPROBE_OK\n")
	waitFor("probe applied", func() bool {
		s := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200)
		return s["cpu_cores"] == float64(8)
	})
	// A new server also gets a discovery of the stacks already on its disk.
	cmd, spec = nextCommand("discover")
	if !strings.Contains(spec.Body, "DISCOVER_OK") || spec.Parameters["DATA_ROOT"] != "/srv/cloud" {
		t.Fatalf("second task after create must be a discovery: %v", spec.Parameters)
	}
	reply(cmd, true, "CM:stack_legacy=old-stack\nDISCOVER_OK\n")
	srvJSON := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200)
	if srvJSON["ram_gb"] != float64(32) || srvJSON["os_info"] != "Ubuntu 24.04 LTS" || srvJSON["status"] != "online" {
		t.Fatalf("server facts not applied: %v", srvJSON)
	}
	// One server per device.
	alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": deviceID, "name": "dup"}, 409)

	// --- browse returns the directory listing through the task API ---
	br := alpha.post(t, "/api/v1/cloud/servers/"+serverID+"/browse", obj{"path": "/srv"}, 202)
	cmd, spec = nextCommand("browse")
	if spec.Parameters["PATH"] != "/srv" {
		t.Fatalf("browse PATH = %q", spec.Parameters["PATH"])
	}
	reply(cmd, true, "CM:exists=1\nCM:dir=cloud\nCM:dir=data\n")
	waitFor("browse result", func() bool {
		task := alpha.get(t, "/api/v1/cloud/tasks/"+br["task_id"].(string), 200)
		res, _ := task["result"].(map[string]any)
		return res != nil && len(res["dirs"].([]any)) == 2 && res["parent"] == "/"
	})

	// --- provision a tenant ---
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "Bad Name", "display_name": "x",
		"admin_email": "a@b.co", "admin_password": "long-enough-pw", "server_id": serverID}, 400)
	tn := alpha.post(t, "/api/v1/cloud/tenants", obj{
		"name": "acme", "display_name": "Acme Corp", "admin_email": "admin@acme.test",
		"admin_password": "acme-admin-pass-1", "server_id": serverID,
	}, 201)
	tenantID := tn["id"].(string)
	cmd, spec = nextCommand("provision")
	p := spec.Parameters
	if p["NAME"] != "acme" || p["DATA_PATH"] != "/srv/cloud/acme" || p["NC_PORT"] != "8100" ||
		p["OO_PORT"] != "8200" || p["PUBLIC_HOST"] != "cloud.example.test" {
		t.Fatalf("provision params: %v", p)
	}
	if p["SECRET_ADMIN_PASSWORD"] != "acme-admin-pass-1" || len(p["SECRET_DB_PASSWORD"]) != 24 || len(p["SECRET_JWT_SECRET"]) != 32 {
		t.Fatal("provision task must carry the tenant secrets to the agent")
	}
	if strings.Contains(spec.Body, "acme-admin-pass-1") {
		t.Fatal("secrets must never be spliced into the script body")
	}
	// Users browsing jobs see the secrets redacted while queued.
	jobView := alpha.get(t, "/api/v1/jobs/"+tn["task_id"].(string), 200)
	if raw, _ := json.Marshal(jobView); strings.Contains(string(raw), "acme-admin-pass-1") {
		t.Fatalf("jobs API leaks tenant secrets: %s", raw)
	}
	if got := tenantStatus(tenantID); got != "provisioning" {
		t.Fatalf("status during provisioning = %q", got)
	}
	// Second tenant on the same server gets the next ports.
	tn2 := alpha.post(t, "/api/v1/cloud/tenants", obj{
		"name": "globex", "display_name": "Globex", "admin_email": "admin@globex.test",
		"admin_password": "globex-admin-pass", "server_id": serverID,
	}, 201)
	cmd2, spec2 := nextCommand("provision 2")
	if spec2.Parameters["NC_PORT"] != "8101" || spec2.Parameters["OO_PORT"] != "8201" {
		t.Fatalf("second tenant ports: %v", spec2.Parameters)
	}
	// Duplicate slug.
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "acme", "display_name": "Again",
		"admin_email": "a@acme.test", "admin_password": "acme-admin-pass-2", "server_id": serverID}, 409)
	// No concurrent tasks on one tenant.
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "stop"}, 409)

	reply(cmd, true, "==> Pulling images\nPROVISIONED_OK\nEuro-Office integrated into Nextcloud.\nCM:post_install=ok\nPOST_INSTALL_OK\n")
	waitFor("tenant running", func() bool { return tenantStatus(tenantID) == "running" })
	detail := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200)
	if !strings.Contains(detail["provision_log"].(string), "PROVISIONED_OK") || strings.Contains(detail["provision_log"].(string), "CM:") {
		t.Fatalf("provision log: %q", detail["provision_log"])
	}
	if detail["nextcloud_url"] != "http://cloud.example.test:8100" {
		t.Fatalf("nextcloud_url = %v", detail["nextcloud_url"])
	}
	// Applied tasks no longer hold the secrets at all.
	var params string
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT parameters::text FROM jobs WHERE id = $1`, tn["task_id"]).Scan(&params)
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(params, "SECRET_") || !strings.Contains(params, "acme") {
		t.Fatalf("secrets not scrubbed after apply: %s", params)
	}

	// A failed provision surfaces the script's error.
	reply(cmd2, false, "==> Pulling images\nERROR: image pull failed\n")
	waitFor("tenant 2 error", func() bool { return tenantStatus(tn2["id"].(string)) == "error" })
	if le := alpha.get(t, "/api/v1/cloud/tenants/"+tn2["id"].(string), 200)["last_error"]; le != "image pull failed" {
		t.Fatalf("last_error = %v", le)
	}

	// --- stop / start ---
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "stop"}, 202)
	cmd, spec = nextCommand("stop")
	if spec.Parameters["OP"] != "stop" || spec.Parameters["DATA_PATH"] != "/srv/cloud/acme" {
		t.Fatalf("stop params: %v", spec.Parameters)
	}
	reply(cmd, true, "LIFECYCLE_OK\n")
	waitFor("tenant stopped", func() bool { return tenantStatus(tenantID) == "stopped" })
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "start"}, 202)
	cmd, _ = nextCommand("start")
	reply(cmd, true, "LIFECYCLE_OK\n")
	waitFor("tenant running again", func() bool { return tenantStatus(tenantID) == "running" })

	// --- worker health sweep through the agent ---
	wk := worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), gw)
	wk.Tick(ctx)
	cmd, spec = nextCommand("health")
	if !strings.Contains(spec.Parameters["TENANTS"], tenantID+":8100:8200:/srv/cloud/acme") {
		t.Fatalf("health TENANTS = %q", spec.Parameters["TENANTS"])
	}
	if strings.Contains(spec.Parameters["TENANTS"], tn2["id"].(string)) {
		t.Fatal("non-running tenants must not be health-checked")
	}
	reply(cmd, true, "CM:"+tenantID+".nc=200 0.042\nCM:"+tenantID+".oo=200 0.010\n"+
		"CM:"+tenantID+".ct=db=running\nCM:"+tenantID+".ct=nextcloud=running\nCM:docker_containers=3\nHEALTH_OK\n")
	waitFor("health recorded", func() bool {
		checks := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID+"/health", 200)["checks"].([]any)
		return len(checks) == 1 && checks[0].(map[string]any)["nextcloud_reachable"] == true &&
			checks[0].(map[string]any)["db_running"] == true
	})
	// Not re-queued before the interval.
	wk.Tick(ctx)
	sum := alpha.get(t, "/api/v1/cloud/summary", 200)
	if sum["tenants"].(map[string]any)["healthy"] != float64(1) || sum["servers"].(map[string]any)["online"] != float64(1) {
		t.Fatalf("summary: %v", sum)
	}

	// --- cross-tenant isolation ---
	beta.get(t, "/api/v1/cloud/servers/"+serverID, 404)
	beta.get(t, "/api/v1/cloud/tenants/"+tenantID, 404)
	beta.get(t, "/api/v1/cloud/tasks/"+br["task_id"].(string), 404)
	beta.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "deprovision"}, 404)
	beta.post(t, "/api/v1/cloud/tenants", obj{"name": "evil", "display_name": "Evil", "admin_email": "e@evil.test",
		"admin_password": "evil-admin-pass", "server_id": serverID}, 404)
	if n := len(beta.get(t, "/api/v1/cloud/servers", 200)["servers"].([]any)); n != 0 {
		t.Fatalf("beta sees %d cloud servers", n)
	}
	if n := len(beta.get(t, "/api/v1/cloud/tenants", 200)["tenants"].([]any)); n != 0 {
		t.Fatalf("beta sees %d cloud tenants", n)
	}

	// --- teardown ---
	alpha.req(t, "DELETE", "/api/v1/cloud/servers/"+serverID, nil, 409) // still has tenants
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tenantID, nil, 409) // not deprovisioned
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "deprovision"}, 202)
	cmd, _ = nextCommand("deprovision")
	reply(cmd, true, "DEPROVISIONED_OK\n")
	waitFor("tenant deprovisioned", func() bool { return tenantStatus(tenantID) == "deprovisioned" })
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tenantID, nil, 200)
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tn2["id"].(string)+"?force=true", nil, 200)
	alpha.req(t, "DELETE", "/api/v1/cloud/servers/"+serverID, nil, 200)
}

func mustTenantOf(t *testing.T, c *client) uuid.UUID {
	t.Helper()
	me := c.get(t, "/api/v1/auth/me", 200)
	id, err := uuid.Parse(me["tenant"].(map[string]any)["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

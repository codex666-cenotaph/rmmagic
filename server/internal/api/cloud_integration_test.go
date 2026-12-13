package api

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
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
	alphaTenant := mustTenantOf(t, alpha)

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
	// Like the real agent: deploy tasks carry the template (2 MiB limit).
	ws.SetReadLimit(2 << 20)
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
			if cmd := skipOSScan(env.GetCommandRequest()); cmd != nil {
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
		waitJobDone(t, ctx, appStore, alphaTenant, cmd.CommandId)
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
	if p["NAME"] != "acme" || p["DATA_PATH"] != "/srv/cloud/acme" || p["VAR_NC_PORT"] != "8100" ||
		p["VAR_OO_PORT"] != "8200" || p["VAR_DB_PORT"] != "13306" || p["PUBLIC_HOST"] != "cloud.example.test" ||
		p["VAR_NC_IMAGE"] != "nextcloud:28-apache" || p["ENV_SECRETS"] != "JWT_SECRET" || p["COMPOSE_B64"] == "" ||
		p["POST_INSTALL_B64"] == "" || p["ADMIN_EMAIL"] != "admin@acme.test" {
		t.Fatalf("provision params: %v", p)
	}
	if p["SECRET_ADMIN_PASSWORD"] != "acme-admin-pass-1" || len(p["SECRET_DB_PASSWORD"]) != 24 ||
		len(p["SECRET_JWT_SECRET"]) != 32 || len(p["SECRET_DB_ROOT_PASSWORD"]) != 32 {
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
	if spec2.Parameters["VAR_NC_PORT"] != "8101" || spec2.Parameters["VAR_OO_PORT"] != "8201" {
		t.Fatalf("second tenant ports: %v", spec2.Parameters)
	}
	// Duplicate slug.
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "acme", "display_name": "Again",
		"admin_email": "a@acme.test", "admin_password": "acme-admin-pass-2", "server_id": serverID}, 409)
	// No concurrent tasks on one tenant.
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/action", obj{"action": "stop"}, 409)

	// --- tenants belong to RMM customers ---
	custA := alpha.post(t, "/api/v1/customers", obj{"name": "Acme Cloud Customer"}, 201)["id"].(string)
	custB := beta.post(t, "/api/v1/customers", obj{"name": "Beta Customer"}, 201)["id"].(string)
	// Another tenant's customer is refused, on create and on assign.
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "foreign", "display_name": "Foreign", "customer_id": custB,
		"admin_email": "a@acme.test", "admin_password": "acme-admin-pass-3", "server_id": serverID}, 400)
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+tenantID+"/customer", obj{"customer_id": custB}, 400)
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+tenantID+"/customer", obj{"customer_id": custA}, 200)
	beta.req(t, "PUT", "/api/v1/cloud/tenants/"+tenantID+"/customer", obj{"customer_id": custB}, 404)
	if ct := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200); ct["customer_id"] != custA || ct["customer_name"] != "Acme Cloud Customer" {
		t.Fatalf("tenant customer: %v %v", ct["customer_id"], ct["customer_name"])
	}
	if ct := alpha.get(t, "/api/v1/cloud/tenants/"+tn2["id"].(string), 200); ct["customer_id"] != nil {
		t.Fatalf("unassigned tenant has customer %v", ct["customer_id"])
	}
	// Deleting the customer unassigns its tenants.
	alpha.req(t, "DELETE", "/api/v1/customers/"+custA, nil, 204)
	if ct := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200); ct["customer_id"] != nil {
		t.Fatalf("tenant kept a deleted customer: %v", ct["customer_id"])
	}
	custA = alpha.post(t, "/api/v1/customers", obj{"name": "Acme Cloud Customer"}, 201)["id"].(string)
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+tenantID+"/customer", obj{"customer_id": custA}, 200)

	reply(cmd, true, "==> Pulling images\nPROVISIONED_OK\nEuro-Office integrated into Nextcloud.\nCM:post_install=ok\nPOST_INSTALL_OK\n")
	waitFor("tenant running", func() bool { return tenantStatus(tenantID) == "running" })
	detail := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200)
	if !strings.Contains(detail["provision_log"].(string), "PROVISIONED_OK") || strings.Contains(detail["provision_log"].(string), "CM:") {
		t.Fatalf("provision log: %q", detail["provision_log"])
	}
	if detail["url"] != "http://cloud.example.test:8100" || detail["template_name"] != "Nextcloud + Euro-Office" ||
		detail["template_outdated"] != false {
		t.Fatalf("tenant detail: url=%v template=%v outdated=%v", detail["url"], detail["template_name"], detail["template_outdated"])
	}
	if ports := detail["ports"].([]any); len(ports) != 3 || ports[1].(map[string]any)["url"] != "http://cloud.example.test:8200" {
		t.Fatalf("ports = %v", ports)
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
	if !strings.Contains(spec.Parameters["CHECKS"], tenantID+" NC_PORT 8100 /status.php") ||
		!strings.Contains(spec.Parameters["CHECKS"], tenantID+" OO_PORT 8200 /healthcheck") ||
		strings.Contains(spec.Parameters["CHECKS"], "DB_PORT") ||
		!strings.Contains(spec.Parameters["STACKS"], tenantID+" /srv/cloud/acme") {
		t.Fatalf("health CHECKS = %q STACKS = %q", spec.Parameters["CHECKS"], spec.Parameters["STACKS"])
	}
	if strings.Contains(spec.Parameters["CHECKS"]+spec.Parameters["STACKS"], tn2["id"].(string)) {
		t.Fatal("non-running tenants must not be health-checked")
	}
	reply(cmd, true, "CM:"+tenantID+".http.NC_PORT=200 0.042\nCM:"+tenantID+".http.OO_PORT=200 0.010\n"+
		"CM:"+tenantID+".ct=db=running\nCM:"+tenantID+".ct=nextcloud=running\nCM:docker_containers=3\nHEALTH_OK\n")
	waitFor("health recorded", func() bool {
		checks := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID+"/health", 200)["checks"].([]any)
		if len(checks) != 1 {
			return false
		}
		c := checks[0].(map[string]any)
		nc := c["checks"].(map[string]any)["NC_PORT"].(map[string]any)
		return c["healthy"] == true && nc["ok"] == true && nc["ms"] == float64(42)
	})
	// Not re-queued before the interval.
	wk.Tick(ctx)
	sum := alpha.get(t, "/api/v1/cloud/summary", 200)
	if sum["tenants"].(map[string]any)["healthy"] != float64(1) || sum["servers"].(map[string]any)["online"] != float64(1) {
		t.Fatalf("summary: %v", sum)
	}

	// --- environment template library ---
	// Upgrade path: a tenant from before templates (no template) is
	// attached to the built-in on the next library access.
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE cloud_tenants SET template_id = NULL, template_version = NULL WHERE id = $1`, tn2["id"])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if d := alpha.get(t, "/api/v1/cloud/tenants/"+tn2["id"].(string), 200); d["template_id"] != nil {
		t.Fatalf("legacy tenant setup: %v", d["template_id"])
	}
	lib := alpha.get(t, "/api/v1/cloud/templates", 200)
	if d := alpha.get(t, "/api/v1/cloud/tenants/"+tn2["id"].(string), 200); d["template_name"] != "Nextcloud + Euro-Office" {
		t.Fatalf("legacy tenant not attached to the built-in: %v", d["template_name"])
	}
	// The built-ins: Nextcloud (with the legacy tenants) and Keycloak.
	byBuiltin := func(list []any, key string) map[string]any {
		for _, x := range list {
			if m := x.(map[string]any); m["builtin_key"] == key {
				return m
			}
		}
		return nil
	}
	tpls := lib["templates"].([]any)
	nct := byBuiltin(tpls, "nextcloud-eurooffice")
	if len(tpls) != 2 || nct == nil || nct["tenant_count"] != float64(2) || byBuiltin(tpls, "keycloak") == nil ||
		len(lib["builtins"].([]any)) < 2 {
		t.Fatalf("template library: %v", lib)
	}
	if u := nct["uses"].([]any); len(u) != 1 || u[0].(map[string]any)["key"] != "SSO" {
		t.Fatalf("built-in Nextcloud uses: %v", nct["uses"])
	}
	builtinID := nct["id"].(string)
	webTpl := obj{
		"slug": "static-web", "name": "Static website", "description": "nginx",
		"compose":      "services:\n  web:\n    image: ${WEB_IMAGE}\n    ports: [\"${WEB_PORT}:80\"]\n",
		"post_install": "echo configured $SITE_TITLE\n",
		"ports":        []obj{{"key": "WEB_PORT", "label": "Website", "base": 8100, "public": true, "health_path": "/"}},
		"variables": []obj{
			{"key": "WEB_IMAGE", "label": "Image", "kind": "constant", "type": "image", "default": "nginx:1.27"},
			{"key": "SITE_TITLE", "label": "Site title", "kind": "input", "type": "text", "required": true},
			{"key": "API_TOKEN", "label": "API token", "kind": "generated", "length": 16},
		},
		"data_dirs": []string{"html"},
	}
	alpha.post(t, "/api/v1/cloud/templates", obj{"slug": "bad", "name": "Bad", "compose": "services:\n",
		"ports": []obj{{"key": "PATH", "base": 9000}}}, 400)
	webID := alpha.post(t, "/api/v1/cloud/templates", webTpl, 201)["id"].(string)
	alpha.post(t, "/api/v1/cloud/templates", webTpl, 409) // slug taken
	// Required input missing / unknown input.
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "site1", "display_name": "Site", "admin_email": "a@site.test",
		"server_id": serverID, "template_id": webID}, 400)
	alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "site1", "display_name": "Site", "admin_email": "a@site.test",
		"server_id": serverID, "template_id": webID, "variables": obj{"SITE_TITLE": "x", "WEB_IMAGE": "evil"}}, 400)
	webTenant := alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "site1", "display_name": "Site", "admin_email": "a@site.test",
		"server_id": serverID, "template_id": webID, "variables": obj{"SITE_TITLE": "Hello"}}, 201)
	webTenantID := webTenant["id"].(string)
	cmd, spec = nextCommand("provision custom template")
	p = spec.Parameters
	// Port 8100 is taken by acme's Nextcloud, 8101 by globex: next free.
	if p["VAR_WEB_PORT"] != "8102" || p["VAR_SITE_TITLE"] != "Hello" || p["VAR_WEB_IMAGE"] != "nginx:1.27" ||
		len(p["SECRET_API_TOKEN"]) != 16 || p["DATA_DIRS"] != "html" || p["VAR_NC_PORT"] != "" {
		t.Fatalf("custom template params: %v", p)
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:img=WEB_IMAGE|nginx:1.27|sha256:"+strings.Repeat("ab", 32)+"\nconfigured Hello\nCM:post_install=ok\nPOST_INSTALL_OK\n")
	waitFor("site running", func() bool { return tenantStatus(webTenantID) == "running" })
	sd := alpha.get(t, "/api/v1/cloud/tenants/"+webTenantID, 200)
	if sd["url"] != "http://cloud.example.test:8102" || sd["variables"].(map[string]any)["SITE_TITLE"] != "Hello" {
		t.Fatalf("site detail: %v", sd)
	}
	// Editing a template bumps its version: its tenants are outdated.
	// A redeploy keeps what the tenant runs; an upgrade moves it to the
	// new version (new ports allocated, secrets kept).
	webTpl["ports"] = []obj{{"key": "WEB_PORT", "label": "Website", "base": 8100, "public": true},
		{"key": "ADMIN_PORT", "label": "Admin", "base": 8100}}
	webTpl["variables"].([]obj)[0]["default"] = "nginx:1.28"
	upd := alpha.req(t, "PUT", "/api/v1/cloud/templates/"+webID, webTpl, 200)
	if upd["version"] != float64(2) {
		t.Fatalf("update: %v", upd)
	}
	if alpha.get(t, "/api/v1/cloud/tenants/"+webTenantID, 200)["template_outdated"] != true {
		t.Fatal("tenant should be outdated after a template edit")
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+webTenantID+"/action", obj{"action": "redeploy"}, 202)
	cmd, spec = nextCommand("redeploy custom template")
	if spec.Parameters["VAR_WEB_PORT"] != "8102" || spec.Parameters["VAR_ADMIN_PORT"] != "" ||
		spec.Parameters["VAR_WEB_IMAGE"] != "nginx:1.27@sha256:"+strings.Repeat("ab", 32) ||
		spec.Parameters["TEMPLATE_VERSION"] != "1" {
		t.Fatalf("a redeploy must keep the tenant's spec and pinned image: %v", spec.Parameters)
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("site redeployed", func() bool {
		d := alpha.get(t, "/api/v1/cloud/tenants/"+webTenantID, 200)
		return d["status"] == "running" && d["template_outdated"] == true
	})
	alpha.post(t, "/api/v1/cloud/tenants/"+webTenantID+"/action", obj{"action": "upgrade"}, 202)
	cmd, spec = nextCommand("upgrade custom template")
	if spec.Parameters["VAR_WEB_PORT"] != "8102" || spec.Parameters["VAR_ADMIN_PORT"] != "8103" ||
		spec.Parameters["VAR_WEB_IMAGE"] != "nginx:1.28" || spec.Parameters["TEMPLATE_VERSION"] != "2" ||
		spec.Parameters["SECRET_API_TOKEN"] != p["SECRET_API_TOKEN"] {
		t.Fatalf("upgrade params: %v", spec.Parameters)
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:img=WEB_IMAGE|nginx:1.28|sha256:"+strings.Repeat("cd", 32)+"\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("site upgraded", func() bool {
		d := alpha.get(t, "/api/v1/cloud/tenants/"+webTenantID, 200)
		return d["status"] == "running" && d["template_outdated"] == false && len(d["ports"].([]any)) == 2
	})
	if im := alpha.get(t, "/api/v1/cloud/tenants/"+webTenantID, 200)["images"].(map[string]any)["WEB_IMAGE"].(map[string]any); im["ref"] != "nginx:1.28" || im["digest"] != "sha256:"+strings.Repeat("cd", 32) {
		t.Fatalf("upgraded image not recorded: %v", im)
	}
	// --- customers: shared settings and links between their tenants ---
	alpha.req(t, "PUT", "/api/v1/cloud/customers/"+custA, obj{"domain": "not a domain"}, 400)
	alpha.req(t, "PUT", "/api/v1/cloud/customers/"+custA, obj{"admin_email": "nope"}, 400)
	alpha.req(t, "PUT", "/api/v1/cloud/customers/"+custA, obj{"domain": "Acme.Example.", "admin_email": "it@acme.example"}, 200)
	if cs := alpha.get(t, "/api/v1/cloud/customers/"+custA, 200); cs["domain"] != "acme.example" || cs["admin_email"] != "it@acme.example" {
		t.Fatalf("customer settings: %v", cs)
	}
	beta.get(t, "/api/v1/cloud/customers/"+custA, 404)
	beta.req(t, "PUT", "/api/v1/cloud/customers/"+custA, obj{"domain": "evil.example"}, 404)
	if l := alpha.get(t, "/api/v1/cloud/customers", 200)["customers"].([]any); len(l) != 1 {
		t.Fatalf("customer settings list: %v", l)
	}
	// A template with a link that isn't a capability name is refused.
	alpha.post(t, "/api/v1/cloud/templates", obj{"slug": "badlink", "name": "Bad link", "compose": "services:\n  a:\n    image: x\n",
		"uses": []obj{{"key": "SSO", "provides": "OIDC!"}}}, 400)
	ssoID := alpha.post(t, "/api/v1/cloud/templates", obj{
		"slug": "sso", "name": "Single sign-on", "compose": "services:\n  kc:\n    image: ${KC_IMAGE}\n",
		"ports": []obj{{"key": "KC_PORT", "label": "Login", "base": 9100, "public": true},
			{"key": "LDAP_PORT", "label": "LDAP", "base": 9389}},
		"variables": []obj{{"key": "KC_IMAGE", "kind": "constant", "type": "image", "default": "keycloak:26"},
			{"key": "REALM", "kind": "input", "type": "text", "default": "acme"}},
		"provides": []obj{{"name": "oidc", "label": "OpenID Connect", "ports": []string{"LDAP_PORT"}, "values": []string{"REALM"}}},
	}, 201)["id"].(string)
	appTplID := alpha.post(t, "/api/v1/cloud/templates", obj{
		"slug": "sso-app", "name": "App with SSO", "compose": "services:\n  app:\n    image: ${APP_IMAGE}\n    environment: [\"OIDC=${LINK_SSO_URL}\"]\n",
		"ports":     []obj{{"key": "APP_PORT", "label": "App", "base": 9200, "public": true}},
		"variables": []obj{{"key": "APP_IMAGE", "kind": "constant", "type": "image", "default": "app:1"}},
		"uses":      []obj{{"key": "SSO", "label": "Single sign-on", "provides": "oidc", "required": true}},
	}, 201)["id"].(string)
	if tp := alpha.get(t, "/api/v1/cloud/templates/"+ssoID, 200); len(tp["provides"].([]any)) != 1 {
		t.Fatalf("template provides not stored: %v", tp["provides"])
	}
	ssoTenant := alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "acme-sso", "display_name": "Acme SSO", "admin_email": "it@acme.example",
		"server_id": serverID, "template_id": ssoID, "customer_id": custA}, 201)["id"].(string)
	cmd, spec = nextCommand("provision sso")
	if spec.Parameters["VAR_CUSTOMER_DOMAIN"] != "acme.example" || spec.Parameters["VAR_CUSTOMER_NAME"] != "Acme Cloud Customer" {
		t.Fatalf("customer values not deployed: %v", spec.Parameters)
	}
	ldapPort := spec.Parameters["VAR_LDAP_PORT"]
	reply(cmd, true, "PROVISIONED_OK\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("sso running", func() bool { return tenantStatus(ssoTenant) == "running" })
	appTenant := alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "acme-app", "display_name": "Acme App", "admin_email": "it@acme.example",
		"server_id": serverID, "template_id": appTplID, "customer_id": custA}, 201)["id"].(string)
	cmd, spec = nextCommand("provision sso app")
	if spec.Parameters["VAR_LINK_SSO_ENABLED"] != "0" || spec.Parameters["VAR_LINK_SSO_URL"] != "" {
		t.Fatalf("unlinked use: %v", spec.Parameters)
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("app running", func() bool { return tenantStatus(appTenant) == "running" })
	if a := alpha.get(t, "/api/v1/cloud/tenants/"+appTenant, 200); len(a["links"].([]any)) != 1 ||
		a["links"].([]any)[0].(map[string]any)["target_id"] != nil {
		t.Fatalf("app links before linking: %v", a["links"])
	}
	if sd := alpha.get(t, "/api/v1/cloud/tenants/"+ssoTenant, 200); len(sd["provides"].([]any)) != 1 || sd["provides"].([]any)[0] != "oidc" {
		t.Fatalf("sso provides: %v", sd["provides"])
	}
	links := "/api/v1/cloud/tenants/" + appTenant + "/links"
	alpha.req(t, "PUT", links, obj{"links": obj{"NOPE": ssoTenant}}, 400)         // not a use
	alpha.req(t, "PUT", links, obj{"links": obj{"SSO": tenantID}}, 400)           // doesn't provide oidc
	alpha.req(t, "PUT", links, obj{"links": obj{"SSO": appTenant}}, 400)          // itself
	alpha.req(t, "PUT", links, obj{"links": obj{"SSO": tn2["id"].(string)}}, 400) // no customer
	beta.req(t, "PUT", links, obj{"links": obj{"SSO": ssoTenant}}, 404)
	alpha.req(t, "PUT", links, obj{"links": obj{"SSO": ssoTenant}}, 200)
	if l := alpha.get(t, "/api/v1/cloud/tenants/"+appTenant, 200)["links"].([]any)[0].(map[string]any); l["target_id"] != ssoTenant || l["target_name"] != "Acme SSO" {
		t.Fatalf("link not shown: %v", l)
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+appTenant+"/action", obj{"action": "redeploy"}, 202)
	cmd, spec = nextCommand("redeploy linked app")
	lp := spec.Parameters
	if lp["VAR_LINK_SSO_ENABLED"] != "1" || lp["VAR_LINK_SSO_TENANT"] != "acme-sso" ||
		!strings.HasPrefix(lp["VAR_LINK_SSO_URL"], "http://cloud.example.test:") || lp["VAR_LINK_SSO_HOST"] != "cloud.example.test" ||
		lp["VAR_LINK_SSO_ADDR"] == "" || lp["VAR_LINK_SSO_PORT_LDAP_PORT"] != ldapPort || lp["VAR_LINK_SSO_REALM"] != "acme" ||
		lp["VAR_LINK_SSO_URL_KC_PORT"] != lp["VAR_LINK_SSO_URL"] || lp["VAR_CUSTOMER_DOMAIN"] != "acme.example" {
		t.Fatalf("link values not deployed: %v", lp)
	}
	clientSecret := lp["SECRET_LINK_SSO_CLIENT_SECRET"]
	if lp["VAR_LINK_SSO_CLIENT_ID"] != "acme-app" || len(clientSecret) != 32 {
		t.Fatalf("link client: id=%q secret len %d", lp["VAR_LINK_SSO_CLIENT_ID"], len(clientSecret))
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("app redeployed", func() bool { return tenantStatus(appTenant) == "running" })
	// The provider is told its linked consumers, with the same secret.
	ssoTask := alpha.post(t, "/api/v1/cloud/tenants/"+ssoTenant+"/action", obj{"action": "redeploy"}, 202)["task_id"].(string)
	cmd, spec = nextCommand("redeploy sso provider")
	if c := spec.Parameters["VAR_LINKED_OIDC_CONSUMERS"]; !strings.HasPrefix(c, "acme-app=http://cloud.example.test:") {
		t.Fatalf("provider consumers: %q", c)
	}
	if cl := spec.Parameters["SECRET_LINKED_OIDC_CLIENTS"]; !strings.HasPrefix(cl, "acme-app http://cloud.example.test:") ||
		!strings.HasSuffix(cl, " "+clientSecret) {
		t.Fatalf("provider clients: %q", cl)
	}
	if raw, _ := json.Marshal(alpha.get(t, "/api/v1/jobs/"+ssoTask, 200)); strings.Contains(string(raw), clientSecret) {
		t.Fatal("jobs API shows a link secret")
	}
	reply(cmd, true, "PROVISIONED_OK\nCM:post_install=none\nPOST_INSTALL_OK\n")
	waitFor("sso redeployed", func() bool { return tenantStatus(ssoTenant) == "running" })
	// Moving the provider to another customer drops the link.
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+ssoTenant+"/customer", obj{"customer_id": nil}, 200)
	if l := alpha.get(t, "/api/v1/cloud/tenants/"+appTenant, 200)["links"].([]any)[0].(map[string]any); l["target_id"] != nil {
		t.Fatalf("cross-customer link kept: %v", l)
	}
	// Deleting a provider removes the links to it; clean up for the
	// cluster checks below.
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+ssoTenant+"/customer", obj{"customer_id": custA}, 200)
	alpha.req(t, "PUT", links, obj{"links": obj{"SSO": ssoTenant}}, 200)
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+ssoTenant+"?force=true", nil, 200)
	if l := alpha.get(t, "/api/v1/cloud/tenants/"+appTenant, 200)["links"].([]any)[0].(map[string]any); l["target_id"] != nil {
		t.Fatalf("link to a deleted tenant kept: %v", l)
	}
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+appTenant+"?force=true", nil, 200)

	// In-use templates can't be deleted; the RMM tenant boundary holds.
	alpha.req(t, "DELETE", "/api/v1/cloud/templates/"+webID, nil, 409)
	beta.get(t, "/api/v1/cloud/templates/"+webID, 404)
	beta.req(t, "PUT", "/api/v1/cloud/templates/"+webID, webTpl, 404)
	// Beta saved Cloud Settings before templates existed (set up right
	// after bootstrap): its images and port bases seed the built-in.
	bl := beta.get(t, "/api/v1/cloud/templates", 200)["templates"].([]any)
	bt := byBuiltin(bl, "nextcloud-eurooffice")
	if len(bl) != 2 || bt == nil || bt["id"] == builtinID {
		t.Fatalf("beta's library: %v", bl)
	}
	if bt["ports"].([]any)[0].(map[string]any)["base"] != float64(9100) ||
		bt["variables"].([]any)[0].(map[string]any)["default"] != "nextcloud:29-apache" {
		t.Fatalf("legacy settings not carried into the built-in: %v", bt)
	}
	// Deleting the built-in sticks (it isn't re-seeded).
	beta.req(t, "DELETE", "/api/v1/cloud/templates/"+bt["id"].(string), nil, 200)
	if byBuiltin(beta.get(t, "/api/v1/cloud/templates", 200)["templates"].([]any), "nextcloud-eurooffice") != nil {
		t.Fatal("deleted built-in came back")
	}
	beta.post(t, "/api/v1/cloud/tenants", obj{"name": "evil2", "display_name": "Evil", "admin_email": "e@evil.test",
		"server_id": serverID, "template_id": webID}, 404)
	alpha.post(t, "/api/v1/cloud/tenants/"+webTenantID+"/action", obj{"action": "deprovision"}, 202)
	cmd, _ = nextCommand("deprovision site")
	reply(cmd, true, "DEPROVISIONED_OK\n")
	waitFor("site deprovisioned", func() bool { return tenantStatus(webTenantID) == "deprovisioned" })
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+webTenantID, nil, 200)
	alpha.req(t, "DELETE", "/api/v1/cloud/templates/"+webID, nil, 200)
	// A built-in can be re-added from the shipped definition.
	alpha.post(t, "/api/v1/cloud/templates", obj{"from_builtin": "nextcloud-eurooffice", "slug": "nc-copy",
		"name": "Nextcloud copy"}, 201)

	// --- clusters: one proxy, https host names ---
	alpha.post(t, "/api/v1/cloud/clusters", obj{"name": "c1", "public_ip": "not-an-ip", "base_domain": "c.example.test"}, 400)
	alpha.post(t, "/api/v1/cloud/clusters", obj{"name": "c1", "public_ip": "203.0.113.10", "base_domain": "*.bad"}, 400)
	cluster := alpha.post(t, "/api/v1/cloud/clusters", obj{"name": "c1", "public_ip": "203.0.113.10",
		"base_domain": "C.Example.Test", "proxy_server_id": serverID, "acme_email": "ops@example.test"}, 201)
	clusterID := cluster["id"].(string)
	alpha.post(t, "/api/v1/cloud/clusters", obj{"name": "c2", "public_ip": "203.0.113.11",
		"base_domain": "c.example.test"}, 409) // base domain taken
	if s := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200); s["cluster_id"] != clusterID {
		t.Fatalf("proxy server did not join its cluster: %v", s["cluster_id"])
	}
	// The proxy server gets the cluster's config: every tenant's generated names.
	cmd, spec = nextCommand("proxy_sync")
	if !strings.Contains(spec.Body, "PROXY_SYNC_OK") || spec.Parameters["CLUSTER_ID"] != clusterID {
		t.Fatalf("proxy_sync task: %v", spec.Parameters)
	}
	hosts := " " + spec.Parameters["HOSTS"] + " "
	if !strings.Contains(hosts, " acme.c.example.test ") || !strings.Contains(hosts, " acme-oo.c.example.test ") {
		t.Fatalf("proxy hosts = %q", hosts)
	}
	caddyCfg, err := base64.StdEncoding.DecodeString(spec.Parameters["SECRET_CONFIG_B64"])
	if err != nil || !strings.Contains(string(caddyCfg), `"dial": "cloud.example.test:8100"`) ||
		!strings.Contains(string(caddyCfg), `"email": "ops@example.test"`) {
		t.Fatalf("caddy config: %v\n%s", err, caddyCfg)
	}
	reply(cmd, true, "==> Reloading the proxy\nCM:caddy_version=v2.10.0\nCM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")
	waitFor("proxy in sync", func() bool {
		c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any)
		return c["proxy_status"] == "in_sync" && c["caddy_version"] == "v2.10.0"
	})
	if d := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200); d["url"] != "https://acme.c.example.test" {
		t.Fatalf("tenant url in a cluster = %v", d["url"])
	}
	doms := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", 200)["domains"].([]any)
	if len(doms) != 2 || doms[0].(map[string]any)["status"] != "active" || doms[0].(map[string]any)["kind"] != "generated" {
		t.Fatalf("generated domains: %v", doms)
	}
	// Custom names: checked before they are served.
	custom := alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", obj{"hostname": "Cloud.Acme.Invalid"}, 201)
	if custom["status"] != "pending_dns" || custom["hostname"] != "cloud.acme.invalid" || custom["port_key"] != "NC_PORT" {
		t.Fatalf("custom domain: %v", custom)
	}
	if dns := custom["dns"].([]any); len(dns) != 1 || dns[0].(map[string]any)["value"] != "203.0.113.10" ||
		dns[0].(map[string]any)["type"] != "A" {
		t.Fatalf("dns instructions: %v", custom["dns"])
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", obj{"hostname": "cloud.acme.invalid"}, 409)
	alpha.post(t, "/api/v1/cloud/tenants/"+tn2["id"].(string)+"/domains", obj{"hostname": "cloud.acme.invalid"}, 409)
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", obj{"hostname": "x.c.example.test"}, 400)
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", obj{"hostname": "y.acme.invalid", "port_key": "DB_PORT"}, 400)
	alpha.post(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", obj{"hostname": "z.acme.invalid", "validation": "dns01"}, 409)
	beta.get(t, "/api/v1/cloud/clusters/"+clusterID, 404)
	beta.get(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", 404)
	if n := len(beta.get(t, "/api/v1/cloud/clusters", 200)["clusters"].([]any)); n != 0 {
		t.Fatalf("beta sees %d clusters", n)
	}
	// The customer's DNS is in place (as the worker's check would find).
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE cloud_tenant_domains SET status = 'verified' WHERE hostname = 'cloud.acme.invalid'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Next tick: the proxy serves the name, and the running stack learns
	// its new addresses (without a redeploy; that needs the master key).
	if wk.Box, err = secrets.NewBox(strings.Repeat("0badc0de", 8)); err != nil {
		t.Fatal(err)
	}
	wk.Tick(ctx)
	var sawSync, sawReconf bool
	for i := 0; i < 6 && !(sawSync && sawReconf); i++ {
		cmd, spec = nextCommand("proxy_sync / reconfigure")
		switch {
		case strings.Contains(spec.Body, "PROXY_SYNC_OK"):
			sawSync = true
			if !strings.Contains(" "+spec.Parameters["HOSTS"]+" ", " cloud.acme.invalid ") {
				t.Fatalf("custom name not served: %q", spec.Parameters["HOSTS"])
			}
			reply(cmd, true, "CM:caddy_version=v2.10.0\nPROXY_SYNC_OK\n")
		case strings.Contains(spec.Body, "RECONFIGURED_OK"):
			sawReconf = true
			p := spec.Parameters
			if p["VAR_URL_NC_PORT"] != "https://cloud.acme.invalid" || p["VAR_URL_OO_PORT"] != "https://acme-oo.c.example.test" ||
				p["VAR_PUBLIC_SCHEME"] != "https" || p["VAR_TRUSTED_PROXIES"] != "cloud.example.test" ||
				!strings.Contains(p["VAR_PUBLIC_DOMAINS"], "cloud.acme.invalid") {
				t.Fatalf("reconfigure params: %v", p)
			}
			reply(cmd, true, "CM:post_install=ok\nRECONFIGURED_OK\n")
		case spec.Parameters["SPEC_B64"] != "" && spec.Parameters["COMPOSE_B64"] == "":
			reply(cmd, true, "MANIFEST_OK\n") // the key also enables the manifest back-fill
		default:
			t.Fatalf("unexpected task with %d parameters: %.200q", len(spec.Parameters), spec.Body)
		}
	}
	if !sawSync || !sawReconf {
		t.Fatalf("sync=%v reconfigure=%v", sawSync, sawReconf)
	}
	waitFor("custom name active", func() bool {
		for _, d := range alpha.get(t, "/api/v1/cloud/tenants/"+tenantID+"/domains", 200)["domains"].([]any) {
			if m := d.(map[string]any); m["hostname"] == "cloud.acme.invalid" {
				return m["status"] == "active"
			}
		}
		return false
	})
	if d := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200); d["url"] != "https://cloud.acme.invalid" {
		t.Fatalf("tenant url with a custom name = %v", d["url"])
	}
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tenantID+"/domains/"+doms[0].(map[string]any)["id"].(string), nil, 409)
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tenantID+"/domains/"+custom["id"].(string), nil, 200)
	cmd, spec = nextCommand("proxy_sync after removing a name")
	if strings.Contains(spec.Parameters["HOSTS"], "cloud.acme.invalid") {
		t.Fatalf("removed name still served: %q", spec.Parameters["HOSTS"])
	}
	reply(cmd, true, "PROXY_SYNC_OK\n")

	// The cluster page: its servers, every name it serves with the tenant
	// it routes to, and the proxy's task history.
	cd := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)
	if sv := cd["servers"].([]any); len(sv) != 1 || sv[0].(map[string]any)["id"] != serverID {
		t.Fatalf("cluster servers: %v", cd["servers"])
	}
	cdoms := cd["domains"].([]any)
	if len(cdoms) != 4 || cdoms[0].(map[string]any)["tenant_name"] != "acme" ||
		cdoms[3].(map[string]any)["tenant_name"] != "globex" ||
		cdoms[0].(map[string]any)["server_id"] != serverID {
		t.Fatalf("cluster domains: %v", cdoms)
	}
	ctasks := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID+"/tasks", 200)["tasks"].([]any)
	if len(ctasks) < 3 {
		t.Fatalf("cluster log has %d tasks", len(ctasks))
	}
	for _, x := range ctasks {
		if a := x.(map[string]any)["action"]; a != "proxy_sync" && a != "reconfigure" {
			t.Fatalf("unexpected task in the cluster log: %v", a)
		}
	}
	beta.get(t, "/api/v1/cloud/clusters/"+clusterID+"/tasks", 404)
	// Membership from the cluster: the proxy can't leave while it is the
	// proxy; setting a member's private address re-routes the proxy.
	alpha.req(t, "DELETE", "/api/v1/cloud/clusters/"+clusterID+"/servers/"+serverID, nil, 409)
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": "bad address!"}, 400)
	beta.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID}, 404)
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": "10.9.9.9"}, 200)
	cmd, spec = nextCommand("proxy_sync after setting a private address")
	if cfg, _ := base64.StdEncoding.DecodeString(spec.Parameters["SECRET_CONFIG_B64"]); !strings.Contains(string(cfg), `"dial": "10.9.9.9:8100"`) {
		t.Fatalf("proxy not routed to the private address:\n%s", cfg)
	}
	reply(cmd, true, "PROXY_SYNC_OK\n")
	if s := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200); s["private_address"] != "10.9.9.9" || s["name"] == "" {
		t.Fatalf("server after setting its private address: %v", s)
	}
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": ""}, 200)
	cmd, _ = nextCommand("proxy_sync after clearing the private address")
	reply(cmd, true, "PROXY_SYNC_OK\n")

	// Failover: a floating IP and shared certificate storage.
	base := obj{"name": "c1", "public_ip": "203.0.113.10", "base_domain": "c.example.test",
		"acme_email": "ops@example.test", "proxy_server_ids": []string{serverID}}
	with := func(extra obj) obj {
		o := obj{}
		for k, v := range base {
			o[k] = v
		}
		for k, v := range extra {
			o[k] = v
		}
		return o
	}
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"proxy_server_ids": []string{serverID, serverID}}), 400)
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"proxy_vip": "not-an-ip"}), 400)
	storage := obj{"endpoint": "http://10.0.1.3:9500", "bucket": "certs"}
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"cert_storage": storage}), 400) // no keys
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"proxy_vip": "10.9.9.250", "cert_storage": storage,
		"cert_storage_access_key": "AKCERTS", "cert_storage_secret_key": "certs-secret"}), 200)
	cmd, spec = nextCommand("proxy_sync with a floating IP")
	kc, _ := base64.StdEncoding.DecodeString(spec.Parameters["SECRET_VRRP_CONF_B64"])
	cfg, _ := base64.StdEncoding.DecodeString(spec.Parameters["SECRET_CONFIG_B64"])
	if spec.Parameters["VIP"] != "10.9.9.250" || !strings.Contains(string(kc), "10.9.9.250/32") ||
		!strings.Contains(string(kc), "priority 200") || !strings.Contains(string(cfg), `"access_key": "AKCERTS"`) ||
		!strings.Contains(string(cfg), `"bucket": "certs"`) {
		t.Fatalf("failover sync: %v\n%s\n%s", spec.Parameters["VIP"], kc, cfg)
	}
	// The VRRP secret is random, not derived from the cluster id.
	derived := sha256.Sum256([]byte("vrrp:" + clusterID))
	if strings.Contains(string(kc), hex.EncodeToString(derived[:])[:8]) || !strings.Contains(string(kc), "auth_pass ") {
		t.Fatalf("VRRP secret derived from the cluster id:\n%s", kc)
	}
	reply(cmd, true, "CM:vrrp_state=MASTER\nCM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")
	waitFor("proxy holds the VIP", func() bool {
		c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any)
		px := c["proxies"].([]any)
		return c["proxy_status"] == "in_sync" && c["active_proxy_id"] == serverID && len(px) == 1 &&
			px[0].(map[string]any)["vrrp_state"] == "MASTER"
	})
	c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any)
	if c["cert_storage_keys_set"] != true || c["vrrp_id"] == nil || c["proxy_vip"] != "10.9.9.250" {
		t.Fatalf("cluster with failover: %v", c)
	}
	if raw, _ := json.Marshal(c); strings.Contains(string(raw), "certs-secret") || strings.Contains(string(raw), "AKCERTS") {
		t.Fatal("certificate storage keys leak through the API")
	}
	// Saving without keys keeps them: same config, nothing to push.
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"proxy_vip": "10.9.9.250", "cert_storage": storage}), 200)
	// Proxies face the internet: no new tenants on them.
	alpha.req(t, "POST", "/api/v1/cloud/tenants", obj{"name": "onproxy", "display_name": "On proxy",
		"admin_email": "a@example.test", "admin_password": "onproxy-admin-pass", "server_id": serverID}, 409)
	// Host firewall: only the proxies, the VIP and the allowed networks
	// reach tenant ports; VRRP only from peer proxies.
	fw := func(on bool, allow []string) obj {
		return with(obj{"proxy_vip": "10.9.9.250", "cert_storage": storage, "host_firewall": on, "firewall_allow": allow})
	}
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, fw(true, []string{"admin.lan"}), 400)
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, fw(true, []string{"10.10.0.7/24"}), 200)
	cmd, spec = nextCommand("firewall_sync")
	fp := spec.Parameters
	if !strings.Contains(spec.Body, "FIREWALL_SYNC_OK") || fp["ENABLED"] != "1" || !strings.Contains(" "+fp["PORTS"]+" ", " 8100 ") ||
		!strings.Contains(fp["ALLOW"], "10.10.0.0/24") || !strings.Contains(fp["ALLOW"], "10.9.9.250") || fp["VRRP"] != "1" {
		t.Fatalf("firewall_sync params %v", fp)
	}
	reply(cmd, true, "CM:firewall_hash="+fp["CONFIG_HASH"]+"\nFIREWALL_SYNC_OK\n")
	waitFor("firewall in sync", func() bool {
		return alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200)["firewall_status"] == "in_sync"
	})
	if c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any); c["host_firewall"] != true ||
		fmt.Sprint(c["firewall_allow"]) != "[10.10.0.0/24]" {
		t.Fatalf("cluster firewall settings %v %v", c["host_firewall"], c["firewall_allow"])
	}
	// Saving without the firewall fields keeps them: nothing to push.
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, with(obj{"proxy_vip": "10.9.9.250", "cert_storage": storage}), 200)
	// Off: the table is removed.
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, fw(false, nil), 200)
	cmd, spec = nextCommand("firewall_sync off")
	if spec.Parameters["ENABLED"] != "0" || spec.Parameters["CONFIG_HASH"] != "" {
		t.Fatalf("firewall off params %v", spec.Parameters)
	}
	reply(cmd, true, "CM:firewall_hash=\nFIREWALL_SYNC_OK\n")
	waitFor("firewall off", func() bool {
		return alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200)["firewall_status"] == "off"
	})

	// --- segmentation wizard: check, then apply addresses in one go ---
	segPlan := obj{"environment": "physical",
		"dmz":     obj{"vlan": 20, "cidr": "10.9.9.0/24", "gateway": "10.9.9.1"},
		"backend": obj{"vlan": 30, "cidr": "10.30.0.0/24", "gateway": "10.30.0.1"},
		"backup":  obj{"vlan": 40, "cidr": "10.40.0.0/24"}}
	segURL := "/api/v1/cloud/clusters/" + clusterID + "/segmentation"
	alpha.post(t, segURL+"/check", obj{"plan": obj{"environment": "moon"}}, 400)
	beta.post(t, segURL+"/check", obj{"plan": segPlan}, 404)
	chk := alpha.post(t, segURL+"/check", obj{"plan": segPlan, "addresses": obj{serverID: "10.30.0.11"}}, 200)
	if b, _ := json.Marshal(chk["check"]); !strings.Contains(string(b), "not a host address in the DMZ") ||
		!strings.Contains(string(b), "hasn't reported") {
		t.Fatalf("check of a proxy in the backend: %s", b)
	}
	// The agent reports the DMZ address on bond0.
	devUUID := uuid.MustParse(deviceID)
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		return store.UpsertHardware(ctx, tx, mustTenantOf(t, alpha), devUUID, store.Hardware{Hostname: "dl360-01",
			NICs: []store.HardwareNIC{{Name: "bond0", IPs: []string{"10.9.9.11/24"}}}}, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	apply := obj{"plan": segPlan, "addresses": obj{serverID: "10.9.9.11"}, "proxy_vip": "10.9.9.250", "host_firewall": false}
	chk = alpha.post(t, segURL+"/check", apply, 200)
	if b, _ := json.Marshal(chk["check"]); strings.Contains(string(b), `"error"`) ||
		!strings.Contains(string(b), `"address_nic":"bond0"`) || !strings.Contains(string(b), "is a proxy but still hosts") {
		t.Fatalf("check with inventory: %s", b)
	}
	// Warnings (tenants on the proxy) must be acknowledged; nothing changes.
	alpha.post(t, segURL, apply, 422)
	beta.post(t, segURL, apply, 404)
	if s := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200); s["private_address"] != "" {
		t.Fatalf("refused apply changed the server: %v", s["private_address"])
	}
	apply["acknowledge_warnings"] = true
	if r := alpha.post(t, segURL, apply, 200); r["applied"] != true {
		t.Fatalf("apply: %v", r)
	}
	cmd, spec = nextCommand("proxy_sync after the segmentation apply")
	if cfg, _ := base64.StdEncoding.DecodeString(spec.Parameters["SECRET_CONFIG_B64"]); !strings.Contains(string(cfg), `"dial": "10.9.9.11:8100"`) {
		t.Fatalf("proxy not routed to the applied address:\n%s", cfg)
	}
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")
	if s := alpha.get(t, "/api/v1/cloud/servers/"+serverID, 200); s["private_address"] != "10.9.9.11" {
		t.Fatalf("private address after apply: %v", s["private_address"])
	}
	cl := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any)
	if np, _ := cl["network_plan"].(map[string]any); np == nil || np["environment"] != "physical" ||
		np["data_ports"] == nil || cl["proxy_vip"] != "10.9.9.250" {
		t.Fatalf("stored plan: %v", cl["network_plan"])
	}
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": ""}, 200)
	cmd, spec = nextCommand("proxy_sync after clearing the address")
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")

	// --- floating IP monitor: keepalived says MASTER, the VIP is gone ---
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": "10.9.9.11"}, 200)
	cmd, spec = nextCommand("proxy_sync reporting the VIP missing")
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nCM:vrrp_state=MASTER\nCM:vip_held=0\nPROXY_SYNC_OK\n")
	if p := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any)["proxies"].([]any)[0].(map[string]any); p["vip_held"] != false {
		t.Fatalf("vip_held not recorded: %v", p["vip_held"])
	}
	monitor := func(at time.Time) []cloud.Task {
		t.Helper()
		var tasks []cloud.Task
		if err := appStore.WithTenant(ctx, alphaTenant, func(tx pgx.Tx) error {
			var err error
			tasks, err = cloud.MonitorClusterVIPs(ctx, tx, wk.Box, alphaTenant, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return tasks
	}
	vipAlerts := func() []map[string]any {
		var out []map[string]any
		list, _ := alpha.get(t, "/api/v1/alerts?status=firing", 200)["alerts"].([]any)
		for _, a := range list {
			if m := a.(map[string]any); m["rule_type"] == "cloud_vip" {
				out = append(out, m)
			}
		}
		return out
	}
	t0 := time.Now()
	if tasks := monitor(t0); len(tasks) != 0 || len(vipAlerts()) != 0 {
		t.Fatalf("acted before the grace period: %d tasks, %v", len(tasks), vipAlerts())
	}
	if c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any); c["vip_lost_since"] == nil {
		t.Fatal("vip_lost_since not set")
	}
	tasks := monitor(t0.Add(cloud.VIPLostGrace + time.Second))
	if len(tasks) != 1 {
		t.Fatalf("want one keepalived restart, got %d tasks", len(tasks))
	}
	if va := vipAlerts(); len(va) != 1 || va[0]["severity"] != "critical" || !strings.Contains(va[0]["message"].(string), "10.9.9.250") {
		t.Fatalf("VIP alert: %v", va)
	}
	// Within the back-off: no second restart, still one alert.
	if more := monitor(t0.Add(cloud.VIPLostGrace + time.Minute)); len(more) != 0 || len(vipAlerts()) != 1 {
		t.Fatalf("second restart within the back-off: %d", len(more))
	}
	// The policy evaluator leaves the monitor's alert alone.
	wk.Tick(ctx)
	if len(vipAlerts()) != 1 {
		t.Fatal("the alert evaluator resolved the monitor's alert")
	}
	gw.DispatchJob(ctx, alphaTenant, tasks[0].DeviceID, tasks[0].JobID, tasks[0].CommandID)
	for {
		cmd, spec = nextCommand("keepalived restart")
		if spec.Parameters["VRRP_RESTART"] == "1" {
			break
		}
		reply(cmd, true, "HEALTH_OK\nMANIFEST_OK\n") // the tick's other tasks
	}
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nCM:vrrp_state=MASTER\nCM:vip_held=1\nPROXY_SYNC_OK\n")
	if more := monitor(t0.Add(cloud.VIPLostGrace + 2*time.Minute)); len(more) != 0 || len(vipAlerts()) != 0 {
		t.Fatalf("after recovery: %d tasks, alerts %v", len(more), vipAlerts())
	}
	if c := alpha.get(t, "/api/v1/cloud/clusters/"+clusterID, 200)["cluster"].(map[string]any); c["vip_lost_since"] != nil ||
		c["vip_remediations"] != float64(0) || c["vip_remediated_at"] == nil {
		t.Fatalf("cluster after recovery: lost=%v remediations=%v at=%v", c["vip_lost_since"], c["vip_remediations"], c["vip_remediated_at"])
	}
	alpha.post(t, "/api/v1/cloud/clusters/"+clusterID+"/servers", obj{"server_id": serverID, "private_address": ""}, 200)
	cmd, spec = nextCommand("proxy_sync after the monitor test")
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")
	// Back to a single proxy without a VIP: keepalived goes.
	alpha.req(t, "PATCH", "/api/v1/cloud/clusters/"+clusterID, base, 200)
	cmd, spec = nextCommand("proxy_sync without a floating IP")
	if spec.Parameters["VIP"] != "" || spec.Parameters["VRRP_CONF_B64"] != "" {
		t.Fatalf("VIP still sent: %v", spec.Parameters["VIP"])
	}
	reply(cmd, true, "CM:config_hash="+spec.Parameters["CONFIG_HASH"]+"\nPROXY_SYNC_OK\n")

	// Leaving the cluster: no generated names any more, the proxy empties.
	alpha.req(t, "DELETE", "/api/v1/cloud/clusters/"+clusterID, nil, 409) // still has servers
	alpha.req(t, "PATCH", "/api/v1/cloud/servers/"+serverID, obj{"cluster_id": ""}, 200)
	cmd, spec = nextCommand("proxy_sync after leaving")
	if spec.Parameters["HOSTS"] != "" {
		t.Fatalf("hosts after leaving = %q", spec.Parameters["HOSTS"])
	}
	reply(cmd, true, "PROXY_SYNC_OK\n")
	if d := alpha.get(t, "/api/v1/cloud/tenants/"+tenantID, 200); d["url"] != "http://cloud.example.test:8100" {
		t.Fatalf("tenant url after leaving = %v", d["url"])
	}
	alpha.req(t, "DELETE", "/api/v1/cloud/clusters/"+clusterID, nil, 200)
	// Its proxy server is cleaned up.
	cmd, spec = nextCommand("proxy_remove")
	if !strings.Contains(spec.Body, "PROXY_REMOVE_OK") {
		t.Fatal("expected a proxy_remove task")
	}
	reply(cmd, true, "PROXY_REMOVE_OK\n")
	// An agent resending a result (outbox after a reconnect) changes nothing.
	reply(cmd, false, "ERROR: late duplicate\n")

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

// waitJobDone waits until the server has recorded an agent's result for a
// command. The agent's reply is only written to the socket; the server
// completes the job and applies a cloud task's outcome in one transaction
// shortly after. A test that acts again straight away (changes a cluster,
// ticks the worker) would otherwise race it: the earlier task still counts
// as pending, so the next one is skipped or a duplicate is queued.
func waitJobDone(t *testing.T, ctx context.Context, st *store.Store, tenantID uuid.UUID, commandID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status string
		err := st.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT status FROM jobs WHERE command_id = $1`, commandID).Scan(&status)
		})
		if err == nil && status != "pending" && status != "sent" && status != "running" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("result of command %s not recorded (status %q, err %v)", commandID, status, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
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

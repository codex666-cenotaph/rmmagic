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
	"strconv"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
)

// testRemoteAccessFlow covers the ScreenConnect button inputs: the URL
// template setting and per-device detection from the services inventory.
func testRemoteAccessFlow(t *testing.T, baseURL string, alpha, beta *client, siteID string,
	appStore *store.Store, gw *gateway.Gateway) {
	// --- settings ---
	got := alpha.get(t, "/api/v1/settings/remote-access", 200)
	if got["screenconnect_url"] != "https://help.knoworries.nl/Host#Access/All%20Machines/{$INVENTORY_NUMBER}" {
		t.Fatalf("default screenconnect_url = %v", got["screenconnect_url"])
	}
	alpha.req(t, "PUT", "/api/v1/settings/remote-access", obj{"screenconnect_url": "https://sc.example.com/Host"}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/remote-access",
		obj{"screenconnect_url": "https://sc.example.com/Host#Access/All%20Machines/{$INVENTORY_NUMBER}"}, 200)
	if u := alpha.get(t, "/api/v1/settings/remote-access", 200)["screenconnect_url"]; u != "https://sc.example.com/Host#Access/All%20Machines/{$INVENTORY_NUMBER}" {
		t.Fatalf("saved url = %v", u)
	}
	// Tenant-local: beta still has the default.
	if u := beta.get(t, "/api/v1/settings/remote-access", 200)["screenconnect_url"]; u == "https://sc.example.com/Host#Access/All%20Machines/{$INVENTORY_NUMBER}" {
		t.Fatal("remote access settings leaked across tenants")
	}

	// --- detection ---
	enroll := func(hostname string) (string, ed25519.PrivateKey) {
		tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		e := newClient(t, baseURL).post(t, "/agent/v1/enroll", obj{
			"token": tok["token"].(string), "hostname": hostname, "os": "windows", "arch": "amd64",
			"agent_version": "0.0.0-test", "pubkey": base64.StdEncoding.EncodeToString(pub),
		}, 201)
		return e["device_id"].(string), priv
	}
	inventory := func(deviceID string, priv ed25519.PrivateKey, services []map[string]string) {
		body, _ := json.Marshal(map[string]any{"hw": map[string]any{}, "packages": []any{}, "services": services})
		unix := time.Now().Unix()
		req, _ := http.NewRequest("POST", baseURL+"/agent/v1/inventory", bytes.NewReader(body))
		req.Header.Set("X-Device-Id", deviceID)
		req.Header.Set("X-Timestamp", strconv.FormatInt(unix, 10))
		req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(devicesig.SignRequest(priv, unix, body)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 202 {
			t.Fatalf("inventory upload: %d", resp.StatusCode)
		}
	}
	state := func(id string) any { return alpha.get(t, "/api/v1/devices/"+id, 200)["screenconnect"] }

	withSC, privA := enroll("ws-with-sc")
	withoutSC, privB := enroll("ws-without-sc")
	noInv, _ := enroll("ws-no-inventory")
	if s := state(withSC); s != "unknown" {
		t.Fatalf("before inventory: %v", s)
	}
	inventory(withSC, privA, []map[string]string{
		{"name": "Dnscache", "state": "running"},
		{"name": "ScreenConnect Client (4b2e9c1f0a7d3e65)", "state": "running"},
	})
	inventory(withoutSC, privB, []map[string]string{{"name": "Dnscache", "state": "running"}})
	if s := state(withSC); s != "installed" {
		t.Fatalf("with ScreenConnect service: %v", s)
	}
	if s := state(withoutSC); s != "missing" {
		t.Fatalf("without ScreenConnect service: %v", s)
	}
	list := map[string]any{}
	for _, d := range alpha.get(t, "/api/v1/devices", 200)["devices"].([]any) {
		m := d.(map[string]any)
		list[m["id"].(string)] = m["screenconnect"]
	}
	if list[withSC] != "installed" || list[withoutSC] != "missing" || list[noInv] != "unknown" {
		t.Fatalf("device list screenconnect states: %v", list)
	}
	// The flag follows the latest upload (stored per upload, not scanned).
	inventory(withSC, privA, []map[string]string{{"name": "Dnscache", "state": "running"}})
	if s := state(withSC); s != "missing" {
		t.Fatalf("after ScreenConnect was removed: %v", s)
	}
	inventory(withSC, privA, []map[string]string{{"name": "connectwisecontrol-4b2e9c1f0a7d3e65", "state": "running"}})
	if s := state(withSC); s != "installed" {
		t.Fatalf("Linux ScreenConnect service: %v", s)
	}
	// Back to the Windows client, as the deployment checks below expect.
	inventory(withSC, privA, []map[string]string{
		{"name": "Dnscache", "state": "running"},
		{"name": "ScreenConnect Client (4b2e9c1f0a7d3e65)", "state": "running"},
	})

	// --- push the client with a script-based app package ---
	sc := alpha.post(t, "/api/v1/scripts", obj{
		"name": "Install ScreenConnect", "language": "powershell",
		"body":       "Start-Process msiexec -ArgumentList '/i', $env:RMM_PARAM_MSI_URL, '/qn' -Wait",
		"parameters": []any{obj{"name": "MSI_URL", "required": true}},
	}, 201)
	scriptID := sc["id"].(string)
	bash := alpha.post(t, "/api/v1/scripts", obj{"name": "bash thing", "language": "bash", "body": "true", "parameters": []any{}}, 201)
	pkgBody := func(over obj) obj {
		b := obj{
			"name": "ScreenConnect client", "os": "windows", "install_method": "script",
			"script_id": scriptID, "script_parameters": obj{"MSI_URL": "https://help.knoworries.nl/Bin/client.msi"},
			"detection_method": "service_contains", "detection_names": []string{"ScreenConnect Client"},
			"timeout_s": 900,
		}
		for k, v := range over {
			b[k] = v
		}
		return b
	}
	alpha.post(t, "/api/v1/app-packages", pkgBody(obj{"script_id": bash["id"]}), 400)                            // bash on windows
	alpha.post(t, "/api/v1/app-packages", pkgBody(obj{"script_parameters": obj{}}), 400)                         // required param
	alpha.post(t, "/api/v1/app-packages", pkgBody(obj{"script_parameters": obj{"X": "1", "MSI_URL": "u"}}), 400) // unknown param
	alpha.post(t, "/api/v1/app-packages", pkgBody(obj{"detection_names": []string{}}), 400)                      // no detection
	beta.post(t, "/api/v1/app-packages", pkgBody(nil), 400)                                                      // foreign script
	pkg := alpha.post(t, "/api/v1/app-packages", pkgBody(nil), 201)
	got = alpha.get(t, "/api/v1/app-packages/"+pkg["id"].(string), 200)
	if got["script_name"] != "Install ScreenConnect" || got["install"].(map[string]any)["method"] != "script" {
		t.Fatalf("script package view: %v", got)
	}
	alpha.post(t, "/api/v1/deployment-rules", obj{
		"package_id": pkg["id"], "name": "ScreenConnect everywhere", "scope_type": "tenant", "enabled": true,
	}, 201)

	worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), gw).Tick(context.Background())
	scriptJobs := func(deviceID string) []map[string]any {
		var out []map[string]any
		for _, j := range alpha.get(t, "/api/v1/jobs?device_id="+deviceID, 200)["jobs"].([]any) {
			m := j.(map[string]any)
			if m["kind"] == "script" && m["script_id"] == scriptID {
				out = append(out, m)
			}
		}
		return out
	}
	if n := len(scriptJobs(withSC)); n != 0 {
		t.Fatalf("device that already runs ScreenConnect got %d install jobs", n)
	}
	jobs := scriptJobs(withoutSC)
	if len(jobs) != 1 {
		t.Fatalf("device without ScreenConnect: %d install jobs", len(jobs))
	}
	if p := jobs[0]["parameters"].(map[string]any); p["MSI_URL"] != "https://help.knoworries.nl/Bin/client.msi" {
		t.Fatalf("install job parameters: %v", p)
	}
	if jobs[0]["script_name"] != "Install ScreenConnect" || jobs[0]["timeout_s"] != float64(900) {
		t.Fatalf("install job: %v", jobs[0])
	}
	// No inventory yet counts as "not installed".
	if n := len(scriptJobs(noInv)); n != 1 {
		t.Fatalf("device without inventory: %d install jobs", n)
	}
}

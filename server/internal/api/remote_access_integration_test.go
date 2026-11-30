package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
)

// testRemoteAccessFlow covers the ScreenConnect button inputs: the URL
// template setting and per-device detection from the services inventory.
func testRemoteAccessFlow(t *testing.T, baseURL string, alpha, beta *client, siteID string) {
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
}

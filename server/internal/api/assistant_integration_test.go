package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
)

// testAssistantWritesFlow drives an audited write (create_script) through
// the assistant's in-process tool bridge, as the chat handler does, and
// checks it succeeds and is audited as made via the assistant. Regression:
// executeInternal used to put the marker "assistant" in the IP slot, which
// is not a valid inet value, so every audited assistant write failed with
// "internal error".
func testAssistantWritesFlow(t *testing.T, srv *Server, baseURL string, alpha *client, me obj) {
	t.Helper()
	tenantID := uuid.MustParse(me["tenant"].(map[string]any)["id"].(string))
	userID := uuid.MustParse(me["user"].(map[string]any)["id"].(string))

	// The chat request's context carries the user's real client IP.
	ctx := context.WithValue(context.Background(), ctxIP, "192.0.2.10")
	p, err := srv.principalForUser(ctx, tenantID, userID)
	if err != nil {
		t.Fatalf("principal: %v", err)
	}

	tl := findTool(t, "create_script")
	method, path, body, err := tl.build(map[string]any{
		"name": "assistant upgrade", "language": "bash",
		"body": "apt-get install --only-upgrade -y docker.io",
	})
	if err != nil {
		t.Fatal(err)
	}
	status, resp := srv.executeInternal(ctx, p, method, path, body)
	if status != http.StatusCreated {
		t.Fatalf("assistant create_script: HTTP %d: %s", status, resp)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp, &created); err != nil || created.ID == "" {
		t.Fatalf("create_script response: %s", resp)
	}

	// Audited with the user's IP and marked as made via the assistant.
	entries := alpha.get(t, "/api/v1/audit?limit=200", 200)["entries"].([]any)
	for _, e := range entries {
		m := e.(map[string]any)
		if m["action"] != "script.create" || m["target_id"] != created.ID {
			continue
		}
		if d, _ := m["details"].(map[string]any); d["via"] != "assistant" {
			t.Errorf("audit details should mark via=assistant: %v", m["details"])
		}
		if ip, _ := m["ip"].(string); ip != "192.0.2.10" && ip != "192.0.2.10/32" {
			t.Errorf("audit ip = %v, want the user's IP", m["ip"])
		}
		testAIClearanceFlow(t, srv, baseURL, alpha, ctx, p, created.ID)
		return
	}
	t.Fatal("no script.create audit entry for the assistant-created script")
}

// testAIClearanceFlow checks the "cleared for AI" gate: the assistant can
// publish but not run an unapproved script, can't approve it itself, a
// person can, and changing what the script runs revokes the approval.
func testAIClearanceFlow(t *testing.T, srv *Server, baseURL string, alpha *client,
	ctx context.Context, p *auth.Principal, scriptID string) {
	t.Helper()
	assistant := func(name string, args map[string]any) (int, string) {
		t.Helper()
		method, path, body, err := findTool(t, name).build(args)
		if err != nil {
			t.Fatalf("%s build: %v", name, err)
		}
		status, resp := srv.executeInternal(ctx, p, method, path, body)
		return status, string(resp)
	}
	// A device ID that resolves to nothing: a dispatch that gets past the
	// clearance gate then fails target resolution with 404 instead of 403.
	ghostDevice := uuid.NewString()
	dispatch := func() (int, string) {
		return assistant("dispatch_script", map[string]any{"script_id": scriptID, "device_id": ghostDevice})
	}

	if st := alpha.get(t, "/api/v1/scripts/"+scriptID, 200); st["ai_cleared"] != false {
		t.Fatalf("new script must start uncleared: %v", st["ai_cleared"])
	}
	if status, resp := dispatch(); status != http.StatusForbidden || !strings.Contains(resp, "not cleared for AI") {
		t.Fatalf("assistant dispatch of uncleared script: HTTP %d %s, want 403", status, resp)
	}
	// The assistant has no route to approve scripts.
	if status, _ := srv.executeInternal(ctx, p, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance",
		[]byte(`{"cleared":true}`)); status == http.StatusOK {
		t.Fatal("assistant must not be able to approve a script")
	}
	// Neither can an API token (what the MCP server uses).
	tok := alpha.post(t, "/api/v1/api-tokens", obj{"name": "mcp", "permissions": []string{"scripts.read", "scripts.manage"}}, 201)
	bearer := newClient(t, baseURL)
	bearer.authHeader = "Bearer " + tok["token"].(string)
	bearer.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": true}, 403)

	// A person approves it.
	approved := alpha.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": true}, 200)
	if approved["ai_cleared"] != true || approved["ai_cleared_at"] == nil {
		t.Fatalf("approval not recorded: %v", approved)
	}
	if status, resp := dispatch(); status == http.StatusForbidden {
		t.Fatalf("assistant dispatch of cleared script still refused: %s", resp)
	}

	// Renaming keeps the approval; changing the body revokes it.
	update := func(name, body string) {
		t.Helper()
		if status, resp := assistant("update_script", map[string]any{
			"script_id": scriptID, "name": name, "language": "bash", "body": body,
		}); status != http.StatusOK {
			t.Fatalf("update_script: HTTP %d %s", status, resp)
		}
	}
	update("assistant upgrade (renamed)", "apt-get install --only-upgrade -y docker.io")
	if st := alpha.get(t, "/api/v1/scripts/"+scriptID, 200); st["ai_cleared"] != true {
		t.Fatal("renaming must keep AI clearance")
	}
	update("assistant upgrade (renamed)", "rm -rf /tmp/whatever")
	if st := alpha.get(t, "/api/v1/scripts/"+scriptID, 200); st["ai_cleared"] != false || st["ai_cleared_at"] != nil {
		t.Fatalf("changing the body must revoke AI clearance: %v", st)
	}
	if status, _ := dispatch(); status != http.StatusForbidden {
		t.Fatalf("dispatch after body change: HTTP %d, want 403", status)
	}

	// Revoking by a person works too.
	alpha.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": true}, 200)
	if st := alpha.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": false}, 200); st["ai_cleared"] != false {
		t.Fatalf("revoke failed: %v", st)
	}
}

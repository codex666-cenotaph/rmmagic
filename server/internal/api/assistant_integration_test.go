package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// testAssistantWritesFlow drives an audited write (create_script) through
// the assistant's in-process tool bridge, as the chat handler does, and
// checks it succeeds and is audited as made via the assistant. Regression:
// executeInternal used to put the marker "assistant" in the IP slot, which
// is not a valid inet value, so every audited assistant write failed with
// "internal error".
func testAssistantWritesFlow(t *testing.T, srv *Server, alpha *client, me obj) {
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
		return
	}
	t.Fatal("no script.create audit entry for the assistant-created script")
}

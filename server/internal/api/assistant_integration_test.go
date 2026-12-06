package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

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
		// The API surfaces both, so the audit page can say "AI assistant
		// for owner@alpha.test" instead of a bare user ID.
		if m["via"] != "assistant" || m["actor_name"] != "owner@alpha.test" {
			t.Errorf("audit entry via=%v actor_name=%v, want assistant / owner@alpha.test", m["via"], m["actor_name"])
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

// echoProvider is a fake model: it calls list_devices once and replies
// with the last user message and how much history it was given.
type echoProvider struct{}

func (echoProvider) chat(ctx context.Context, _ string, _ []assistantTool, history []assistantMessage, exec toolExecutor) (string, []assistantToolCall, error) {
	exec(ctx, "list_devices", json.RawMessage(`{}`))
	last := history[len(history)-1].Content
	return fmt.Sprintf("echo: %s (history %d)", last, len(history)),
		[]assistantToolCall{{Name: "list_devices", Input: json.RawMessage(`{}`)}}, nil
}

// testAssistantHistoryFlow checks stored conversations: chat turns are
// saved and fed back as history, conversations are private to their user,
// streaming reports the conversation ID, and deletion works.
func testAssistantHistoryFlow(t *testing.T, srv *Server, baseURL string, alpha, beta *client) {
	t.Helper()
	srv.testProvider = echoProvider{}
	defer func() { srv.testProvider = nil }()

	first := alpha.post(t, "/api/v1/assistant/chat", obj{"message": "why is office down?"}, 200)
	convID, _ := first["conversation_id"].(string)
	if convID == "" || first["reply"] != "echo: why is office down? (history 1)" {
		t.Fatalf("first turn: %v", first)
	}
	second := alpha.post(t, "/api/v1/assistant/chat", obj{"message": "and now?", "conversation_id": convID}, 200)
	if second["reply"] != "echo: and now? (history 3)" || second["conversation_id"] != convID {
		t.Fatalf("second turn should see stored history: %v", second)
	}

	list := alpha.get(t, "/api/v1/assistant/conversations", 200)["conversations"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["title"] != "why is office down?" {
		t.Fatalf("conversations: %v", list)
	}
	conv := alpha.get(t, "/api/v1/assistant/conversations/"+convID, 200)
	msgs := conv["messages"].([]any)
	if len(msgs) != 4 || conv["pending"] != false {
		t.Fatalf("expected 4 stored messages, not pending: %v", conv)
	}
	if tc := msgs[1].(map[string]any)["tool_calls"].([]any); len(tc) != 1 {
		t.Errorf("assistant message should keep its tool calls: %v", msgs[1])
	}

	// Private: other tenants and other users can't read or continue it.
	beta.get(t, "/api/v1/assistant/conversations/"+convID, 404)
	beta.post(t, "/api/v1/assistant/chat", obj{"message": "hi", "conversation_id": convID}, 404)
	beta.req(t, "DELETE", "/api/v1/assistant/conversations/"+convID, nil, 404)

	// Streaming reports the conversation ID first and on the final event.
	req, _ := http.NewRequest("POST", baseURL+"/api/v1/assistant/chat",
		strings.NewReader(`{"message":"stream it","conversation_id":"`+convID+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", assistantStreamType)
	resp, err := alpha.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"type":"done"`) || !strings.Contains(string(body), `"conversation_id":"`+convID+`"`) {
		t.Fatalf("stream done event missing conversation_id: %s", body)
	}
	if first, _, _ := strings.Cut(string(body), "\n"); first != `{"type":"conversation","conversation_id":"`+convID+`"}` {
		t.Fatalf("stream should open with the conversation event, got %s", first)
	}

	alpha.req(t, "DELETE", "/api/v1/assistant/conversations/"+convID, nil, 204)
	alpha.get(t, "/api/v1/assistant/conversations/"+convID, 404)
}

// slowProvider answers after a delay, to simulate a long turn.
type slowProvider struct{ delay time.Duration }

func (p slowProvider) chat(ctx context.Context, _ string, _ []assistantTool, history []assistantMessage, _ toolExecutor) (string, []assistantToolCall, error) {
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	return "done: " + history[len(history)-1].Content, nil, nil
}

// testAssistantSurvivesRefresh: the client goes away mid-turn (page
// refresh); the turn still completes and its reply is stored, and the
// conversation reports pending=true meanwhile.
func testAssistantSurvivesRefresh(t *testing.T, srv *Server, baseURL string, alpha *client) {
	t.Helper()
	srv.testProvider = slowProvider{delay: 1500 * time.Millisecond}
	defer func() { srv.testProvider = nil }()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", baseURL+"/api/v1/assistant/chat",
		strings.NewReader(`{"message":"long task"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", assistantStreamType)
	resp, err := alpha.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// The stream starts right away; the conversation exists by then.
	time.Sleep(200 * time.Millisecond)
	cancel() // "refresh"
	resp.Body.Close()

	list := alpha.get(t, "/api/v1/assistant/conversations", 200)["conversations"].([]any)
	var convID string
	for _, c := range list {
		if c.(map[string]any)["title"] == "long task" {
			convID = c.(map[string]any)["id"].(string)
		}
	}
	if convID == "" {
		t.Fatalf("conversation not created: %v", list)
	}
	if conv := alpha.get(t, "/api/v1/assistant/conversations/"+convID, 200); conv["pending"] != true {
		t.Fatalf("conversation should be pending mid-turn: %v", conv)
	}
	// A second message while the first is being answered is refused.
	alpha.post(t, "/api/v1/assistant/chat", obj{"message": "x", "conversation_id": convID}, 409)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conv := alpha.get(t, "/api/v1/assistant/conversations/"+convID, 200)
		msgs := conv["messages"].([]any)
		if len(msgs) == 2 {
			if msgs[1].(map[string]any)["content"] != "done: long task" || conv["pending"] != false {
				t.Fatalf("unexpected stored reply: %v", conv)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("reply was not stored after the client disconnected")
}

// promptProbe reports whether its system prompt contains a marker.
type promptProbe struct{ marker string }

func (p promptProbe) chat(_ context.Context, system string, _ []assistantTool, _ []assistantMessage, _ toolExecutor) (string, []assistantToolCall, error) {
	return fmt.Sprintf("marker:%v", strings.Contains(system, p.marker)), nil, nil
}

// testAssistantCustomPrompt: the tenant's own instructions are stored,
// returned with the built-in prompt, kept on partial updates, bounded, and
// actually sent to the model.
func testAssistantCustomPrompt(t *testing.T, srv *Server, alpha *client) {
	t.Helper()
	const marker = "Werkwijze-ACME-42: altijd eerst de klant noemen."
	alpha.req(t, "PUT", "/api/v1/assistant/settings", obj{
		"enabled": false, "provider": "mistral", "model": "", "custom_prompt": "  " + marker + "  ",
	}, 204)
	got := alpha.get(t, "/api/v1/assistant/settings", 200)
	if got["custom_prompt"] != marker || got["default_prompt"] != assistantSystemPrompt {
		t.Fatalf("settings: custom=%q default set=%v", got["custom_prompt"], got["default_prompt"] != nil)
	}
	// Omitting custom_prompt keeps it.
	alpha.req(t, "PUT", "/api/v1/assistant/settings", obj{"enabled": false, "provider": "anthropic", "model": ""}, 204)
	if got := alpha.get(t, "/api/v1/assistant/settings", 200); got["custom_prompt"] != marker {
		t.Fatalf("custom prompt lost on partial update: %v", got["custom_prompt"])
	}
	alpha.req(t, "PUT", "/api/v1/assistant/settings", obj{
		"enabled": false, "provider": "anthropic", "custom_prompt": strings.Repeat("x", maxCustomPromptLen+1),
	}, 400)

	srv.testProvider = promptProbe{marker: marker}
	defer func() { srv.testProvider = nil }()
	if r := alpha.post(t, "/api/v1/assistant/chat", obj{"message": "hi"}, 200); r["reply"] != "marker:true" {
		t.Fatalf("custom prompt not sent to the model: %v", r["reply"])
	}

	// Clearing it removes it from the prompt.
	alpha.req(t, "PUT", "/api/v1/assistant/settings", obj{"enabled": false, "provider": "anthropic", "custom_prompt": ""}, 204)
	if r := alpha.post(t, "/api/v1/assistant/chat", obj{"message": "hi"}, 200); r["reply"] != "marker:false" {
		t.Fatalf("cleared prompt still sent: %v", r["reply"])
	}
}

// testScriptCategory: category is stored on create, kept when an update
// omits it (older clients, the assistant), and changed when sent.
func testScriptCategory(t *testing.T, alpha *client) {
	t.Helper()
	id := alpha.post(t, "/api/v1/scripts", obj{
		"name": "Disk usage", "category": "  Diagnostics  ", "language": "bash", "body": "df -h",
	}, 201)["id"].(string)
	if c := alpha.get(t, "/api/v1/scripts/"+id, 200)["category"]; c != "Diagnostics" {
		t.Fatalf("category on create = %v", c)
	}
	alpha.req(t, "PATCH", "/api/v1/scripts/"+id, obj{"name": "Disk usage", "language": "bash", "body": "df -h /"}, 200)
	if c := alpha.get(t, "/api/v1/scripts/"+id, 200)["category"]; c != "Diagnostics" {
		t.Fatalf("category should be kept when omitted, got %v", c)
	}
	alpha.req(t, "PATCH", "/api/v1/scripts/"+id, obj{"name": "Disk usage", "category": "Storage", "language": "bash", "body": "df -h /"}, 200)
	if c := alpha.get(t, "/api/v1/scripts/"+id, 200)["category"]; c != "Storage" {
		t.Fatalf("category not updated: %v", c)
	}
	alpha.post(t, "/api/v1/scripts", obj{
		"name": "x", "category": strings.Repeat("c", 61), "language": "bash", "body": "true",
	}, 400)
}

// testScriptTags: tags are normalized on create, kept when an update
// omits them, replaced when sent, and invalid ones are refused.
func testScriptTags(t *testing.T, alpha *client) {
	t.Helper()
	tagsOf := func(id string) string {
		raw, _ := json.Marshal(alpha.get(t, "/api/v1/scripts/"+id, 200)["tags"])
		return string(raw)
	}
	id := alpha.post(t, "/api/v1/scripts", obj{
		"name": "Clean temp", "tags": []string{" Windows ", "cleanup", "windows"}, "language": "powershell", "body": "Remove-Item $env:TEMP\\* -Recurse",
	}, 201)["id"].(string)
	if got := tagsOf(id); got != `["cleanup","windows"]` {
		t.Fatalf("tags on create = %s", got)
	}
	alpha.req(t, "PATCH", "/api/v1/scripts/"+id, obj{"name": "Clean temp", "language": "powershell", "body": "exit 0"}, 200)
	if got := tagsOf(id); got != `["cleanup","windows"]` {
		t.Fatalf("tags should be kept when omitted, got %s", got)
	}
	alpha.req(t, "PATCH", "/api/v1/scripts/"+id, obj{"name": "Clean temp", "tags": []string{"disk"}, "language": "powershell", "body": "exit 0"}, 200)
	if got := tagsOf(id); got != `["disk"]` {
		t.Fatalf("tags not replaced: %s", got)
	}
	alpha.req(t, "PATCH", "/api/v1/scripts/"+id, obj{"name": "Clean temp", "tags": []string{}, "language": "powershell", "body": "exit 0"}, 200)
	if got := tagsOf(id); got != `[]` {
		t.Fatalf("tags not cleared: %s", got)
	}
	alpha.post(t, "/api/v1/scripts", obj{"name": "x", "tags": []string{"no spaces!"}, "language": "bash", "body": "true"}, 400)
	// A script created without tags lists them as an empty array.
	plain := alpha.post(t, "/api/v1/scripts", obj{"name": "plain", "language": "bash", "body": "true"}, 201)["id"].(string)
	if got := tagsOf(plain); got != `[]` {
		t.Fatalf("untagged script tags = %s", got)
	}
}

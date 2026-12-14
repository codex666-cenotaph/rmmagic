package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// testAssistantRunProposalFlow: the assistant can't run an uncleared
// script, but can propose one run of it; only the person it was proposed
// to can approve it, once; approval runs the script without clearing it;
// a script edit voids an open proposal.
func testAssistantRunProposalFlow(t *testing.T, srv *Server, baseURL string, alpha, beta *client, me obj) {
	t.Helper()
	tenantID := uuid.MustParse(me["tenant"].(map[string]any)["id"].(string))
	userID := uuid.MustParse(me["user"].(map[string]any)["id"].(string))
	ctx := context.WithValue(context.Background(), ctxIP, "192.0.2.10")
	p, err := srv.principalForUser(ctx, tenantID, userID)
	if err != nil {
		t.Fatal(err)
	}
	assistant := func(name string, args map[string]any) (int, obj) {
		t.Helper()
		method, path, body, err := findTool(t, name).build(args)
		if err != nil {
			t.Fatalf("%s build: %v", name, err)
		}
		status, resp := srv.executeInternal(ctx, p, method, path, body)
		var out obj
		_ = json.Unmarshal(resp, &out)
		return status, out
	}

	devices := alpha.get(t, "/api/v1/devices", 200)["devices"].([]any)
	if len(devices) == 0 {
		t.Fatal("no device to propose a run on")
	}
	deviceID := devices[0].(map[string]any)["id"].(string)
	scriptID := alpha.post(t, "/api/v1/scripts", obj{
		"name": "disk usage", "language": "bash", "body": "df -h",
	}, 201)["id"].(string)
	propose := func() string {
		t.Helper()
		status, resp := assistant("propose_script_run", map[string]any{
			"script_id": scriptID, "device_id": deviceID, "reason": "check free disk space",
		})
		if status != http.StatusCreated {
			t.Fatalf("propose_script_run: HTTP %d %v", status, resp)
		}
		prop := resp["proposal"].(map[string]any)
		if prop["status"] != "pending" {
			t.Fatalf("new proposal status %v", prop["status"])
		}
		return prop["id"].(string)
	}

	// The script is uncleared: dispatch is refused, a proposal is not.
	if status, _ := assistant("dispatch_script", map[string]any{"script_id": scriptID, "device_id": deviceID}); status != http.StatusForbidden {
		t.Fatalf("assistant dispatch of uncleared script: HTTP %d, want 403", status)
	}
	id := propose()

	// The person sees the exact script.
	view := alpha.get(t, "/api/v1/assistant/proposals/"+id, 200)
	if view["script"].(map[string]any)["body"] != "df -h" || view["device_id"] != deviceID {
		t.Fatalf("proposal view: %v", view)
	}
	// Another tenant can't see or approve it.
	beta.get(t, "/api/v1/assistant/proposals/"+id, 404)
	beta.post(t, "/api/v1/assistant/proposals/"+id+"/approve", nil, 404)
	// The assistant can't approve it (no route on its bridge).
	if status, _ := srv.executeInternal(ctx, p, "POST", "/api/v1/assistant/proposals/"+id+"/approve", nil); status == http.StatusOK {
		t.Fatal("assistant must not be able to approve its own proposal")
	}
	// Neither can an API token.
	tok := alpha.post(t, "/api/v1/api-tokens", obj{"name": "proposals", "permissions": []string{"scripts.execute"}}, 201)
	bearer := newClient(t, baseURL)
	bearer.authHeader = "Bearer " + tok["token"].(string)
	bearer.req(t, "POST", "/api/v1/assistant/proposals/"+id+"/approve", nil, 403)
	// A person can't create one directly: they would just run the script.
	alpha.post(t, "/api/v1/assistant/proposals", obj{"script_id": scriptID, "device_id": deviceID}, 400)

	approved := alpha.post(t, "/api/v1/assistant/proposals/"+id+"/approve", nil, 200)
	if approved["status"] != "approved" || approved["job_id"] == nil {
		t.Fatalf("approve: %v", approved)
	}
	job := alpha.get(t, "/api/v1/jobs/"+approved["job_id"].(string), 200)
	if job["script_id"] != scriptID || job["device_id"] != deviceID {
		t.Fatalf("approved job: %v", job)
	}
	// Once only.
	alpha.post(t, "/api/v1/assistant/proposals/"+id+"/approve", nil, 409)
	alpha.post(t, "/api/v1/assistant/proposals/"+id+"/reject", nil, 409)
	// Approving one run does not clear the script for AI.
	if st := alpha.get(t, "/api/v1/scripts/"+scriptID, 200); st["ai_cleared"] != false {
		t.Fatal("approving a run must not clear the script for AI")
	}

	// A script edit voids an open proposal.
	id2 := propose()
	alpha.req(t, "PATCH", "/api/v1/scripts/"+scriptID, obj{"name": "disk usage", "language": "bash", "body": "rm -rf /tmp/x"}, 200)
	if v := alpha.get(t, "/api/v1/assistant/proposals/"+id2, 200); v["status"] != "outdated" || v["script"].(map[string]any)["body"] != nil {
		t.Fatalf("proposal after script edit: %v", v)
	}
	alpha.post(t, "/api/v1/assistant/proposals/"+id2+"/approve", nil, 409)

	// Rejecting.
	id3 := propose()
	if v := alpha.post(t, "/api/v1/assistant/proposals/"+id3+"/reject", nil, 200); v["status"] != "rejected" {
		t.Fatalf("reject: %v", v)
	}
	alpha.post(t, "/api/v1/assistant/proposals/"+id3+"/approve", nil, 409)
}

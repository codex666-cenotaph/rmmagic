package api

import (
	"fmt"
	"testing"
)

// testScriptVersionsFlow covers script version history: edits keep the
// replaced versions up to the tenant's keep_versions, and restoring one
// saves it as a new version.
func testScriptVersionsFlow(t *testing.T, alpha, beta *client) {
	if got := alpha.get(t, "/api/v1/settings/script-versions", 200); got["keep_versions"].(float64) != 10 {
		t.Fatalf("default keep_versions: %v", got)
	}
	id := alpha.post(t, "/api/v1/scripts", obj{"name": "versioned", "language": "bash", "body": "echo v1"}, 201)["id"].(string)
	for i := 2; i <= 4; i++ {
		alpha.req(t, "PATCH", "/api/v1/scripts/"+id,
			obj{"name": "versioned", "language": "bash", "body": fmt.Sprintf("echo v%d", i)}, 200)
	}
	h := alpha.get(t, "/api/v1/scripts/"+id+"/versions", 200)
	cur := h["current"].(map[string]any)
	vs := h["versions"].([]any)
	if cur["version"].(float64) != 4 || cur["body"] != "echo v4" || cur["author"] != "owner@alpha.test" {
		t.Fatalf("current: %v", cur)
	}
	if len(vs) != 3 || vs[0].(map[string]any)["version"].(float64) != 3 || vs[2].(map[string]any)["body"] != "echo v1" {
		t.Fatalf("versions: %v", vs)
	}
	if vs[0].(map[string]any)["author"] != "owner@alpha.test" {
		t.Fatalf("version author: %v", vs[0])
	}
	beta.get(t, "/api/v1/scripts/"+id+"/versions", 404)

	// Lowering the setting prunes every script's history.
	alpha.req(t, "PUT", "/api/v1/settings/script-versions", obj{"keep_versions": 0}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/script-versions", obj{"keep_versions": 101}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/script-versions", obj{"keep_versions": 2}, 200)
	vs = alpha.get(t, "/api/v1/scripts/"+id+"/versions", 200)["versions"].([]any)
	if len(vs) != 2 || vs[1].(map[string]any)["version"].(float64) != 2 {
		t.Fatalf("after keep=2: %v", vs)
	}

	// Restoring saves the old content as a new version.
	alpha.post(t, "/api/v1/scripts/"+id+"/versions/1/restore", nil, 400) // pruned
	alpha.post(t, "/api/v1/scripts/"+id+"/versions/x/restore", nil, 400)
	beta.post(t, "/api/v1/scripts/"+id+"/versions/3/restore", nil, 404)
	if v := alpha.post(t, "/api/v1/scripts/"+id+"/versions/3/restore", nil, 200)["version"].(float64); v != 5 {
		t.Fatalf("restore returned version %v", v)
	}
	sc := alpha.get(t, "/api/v1/scripts/"+id, 200)
	if sc["version"].(float64) != 5 || sc["body"] != "echo v3" {
		t.Fatalf("restored script: %v", sc)
	}
	vs = alpha.get(t, "/api/v1/scripts/"+id+"/versions", 200)["versions"].([]any)
	if len(vs) != 2 || vs[0].(map[string]any)["body"] != "echo v4" || vs[1].(map[string]any)["version"].(float64) != 3 {
		t.Fatalf("history after restore: %v", vs)
	}

	alpha.req(t, "DELETE", "/api/v1/scripts/"+id, nil, 200)
	alpha.post(t, "/api/v1/scripts/"+id+"/versions/4/restore", nil, 400) // archived
	alpha.req(t, "PUT", "/api/v1/settings/script-versions", obj{"keep_versions": 10}, 200)
}

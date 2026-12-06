package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/server/internal/winget"
)

// testWingetFlow covers the winget package search and winget app packages:
// creating one generates Install/Update/Uninstall scripts, editing it
// regenerates them in place, and rules run the install script.
func testWingetFlow(t *testing.T, srv *Server, alpha, beta *client) {
	// --- search ---
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "blocked", http.StatusForbidden)
	}))
	srv.Winget = winget.NewCatalog(down.URL)
	alpha.get(t, "/api/v1/winget/search?q=chrome", 503)
	down.Close()

	srv.Winget.SetPackages([]winget.Package{
		{ID: "Google.Chrome", Name: "Google Chrome", Publisher: "Google", Moniker: "chrome", Version: "124.0.6367.60"},
		{ID: "Google.Chrome.Beta", Name: "Google Chrome Beta", Publisher: "Google", Version: "125.0"},
		{ID: "Mozilla.Firefox", Name: "Mozilla Firefox", Publisher: "Mozilla", Moniker: "firefox", Version: "125.0.2"},
	})
	res := alpha.get(t, "/api/v1/winget/search?q=chrome", 200)
	pkgs := res["packages"].([]any)
	if len(pkgs) != 2 || pkgs[0].(map[string]any)["id"] != "Google.Chrome" {
		t.Fatalf("search chrome: %v", res)
	}
	if res["catalog"].(map[string]any)["packages"].(float64) != 3 {
		t.Fatalf("catalog status: %v", res["catalog"])
	}
	if n := len(alpha.get(t, "/api/v1/winget/search?q=", 200)["packages"].([]any)); n != 0 {
		t.Fatalf("empty query returned %d", n)
	}
	alpha.get(t, "/api/v1/winget/search?q=chrome&limit=0", 400)

	// --- create ---
	body := func(over obj) obj {
		b := obj{"name": "Google Chrome", "os": "windows", "install_method": "winget",
			"winget": obj{"id": "Google.Chrome", "name": "Google Chrome"}}
		for k, v := range over {
			b[k] = v
		}
		return b
	}
	alpha.post(t, "/api/v1/app-packages", body(obj{"os": "linux"}), 400)
	alpha.post(t, "/api/v1/app-packages", body(obj{"winget": obj{"id": "Bad'Id"}}), 400)
	alpha.post(t, "/api/v1/app-packages", body(obj{"winget": obj{"id": "Google.Chrome", "scope": "user"}}), 400)
	alpha.post(t, "/api/v1/app-packages", body(obj{"winget": nil}), 400)
	alpha.post(t, "/api/v1/app-packages", body(obj{"packages": []string{"chrome"}}), 400)
	id := alpha.post(t, "/api/v1/app-packages", body(nil), 201)["id"].(string)

	pkg := alpha.get(t, "/api/v1/app-packages/"+id, 200)
	install := pkg["install"].(map[string]any)
	if install["method"] != "winget" || pkg["script_name"] != "Install Google Chrome (winget)" {
		t.Fatalf("winget package view: %v", pkg)
	}
	if w := install["winget"].(map[string]any); w["id"] != "Google.Chrome" || w["scope"] != "machine" {
		t.Fatalf("winget spec: %v", w)
	}
	det := pkg["detection"].(map[string]any)
	if det["method"] != "package_contains" || det["names"].([]any)[0] != "Google Chrome" {
		t.Fatalf("default detection: %v", det)
	}
	scriptIDs := map[string]string{}
	for key, verb := range map[string]string{"script_id": "install", "update_script_id": "upgrade", "uninstall_script_id": "uninstall"} {
		sid, _ := install[key].(string)
		if sid == "" {
			t.Fatalf("missing %s: %v", key, install)
		}
		scriptIDs[key] = sid
		sc := alpha.get(t, "/api/v1/scripts/"+sid, 200)
		b := sc["body"].(string)
		if sc["language"] != "powershell" || !strings.Contains(b, "$PackageId   = 'Google.Chrome'") || !strings.Contains(b, "@('"+verb+"')") {
			t.Fatalf("%s script: %v", key, sc)
		}
		if tags := sc["tags"].([]any); sc["category"] != "App deployment" || len(tags) != 2 || tags[0] != "google-chrome" {
			t.Fatalf("%s category: %v", key, sc["category"])
		}
		beta.get(t, "/api/v1/scripts/"+sid, 404)
	}

	// --- update regenerates the same scripts ---
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id,
		body(obj{"winget": obj{"id": "Google.Chrome", "name": "Google Chrome", "version": "124.0.6367.60"}}), 204)
	install = alpha.get(t, "/api/v1/app-packages/"+id, 200)["install"].(map[string]any)
	if install["script_id"] != scriptIDs["script_id"] || install["uninstall_script_id"] != scriptIDs["uninstall_script_id"] {
		t.Fatalf("update replaced scripts: %v vs %v", install, scriptIDs)
	}
	sc := alpha.get(t, "/api/v1/scripts/"+scriptIDs["script_id"], 200)
	if sc["version"].(float64) != 2 || !strings.Contains(sc["body"].(string), "$Version     = '124.0.6367.60'") {
		t.Fatalf("install script not regenerated: v%v", sc["version"])
	}
	// Saving unchanged doesn't bump versions.
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id,
		body(obj{"winget": obj{"id": "Google.Chrome", "name": "Google Chrome", "version": "124.0.6367.60"}}), 204)
	if v := alpha.get(t, "/api/v1/scripts/"+scriptIDs["script_id"], 200)["version"].(float64); v != 2 {
		t.Fatalf("unchanged save bumped the script to v%v", v)
	}
	// An archived generated script is recreated.
	alpha.req(t, "DELETE", "/api/v1/scripts/"+scriptIDs["uninstall_script_id"], nil, 200)
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id, body(nil), 204)
	install = alpha.get(t, "/api/v1/app-packages/"+id, 200)["install"].(map[string]any)
	if u, _ := install["uninstall_script_id"].(string); u == "" || u == scriptIDs["uninstall_script_id"] {
		t.Fatalf("archived uninstall script not recreated: %v", install)
	}

	// --- rules accept winget packages ---
	alpha.post(t, "/api/v1/deployment-rules", obj{
		"package_id": id, "name": "Chrome everywhere", "scope_type": "tenant", "enabled": true,
	}, 201)
}

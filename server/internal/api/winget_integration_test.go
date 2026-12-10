package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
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
	if install["method"] != "winget" || pkg["script_name"] != "Install winget package" {
		t.Fatalf("winget package view: %v", pkg)
	}
	if w := install["winget"].(map[string]any); w["id"] != "Google.Chrome" || w["scope"] != "machine" {
		t.Fatalf("winget spec: %v", w)
	}
	if p := install["parameters"].(map[string]any); p["PackageId"] != "Google.Chrome" || p["PackageName"] != "Google Chrome" || p["Scope"] != "machine" {
		t.Fatalf("winget parameters: %v", p)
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
		if sc["language"] != "powershell" || !strings.Contains(b, "$env:RMM_PARAM_PackageId") || strings.Contains(b, "Google.Chrome") || !strings.Contains(b, "@('"+verb+"')") {
			t.Fatalf("%s script: %v", key, sc)
		}
		if tags := sc["tags"].([]any); sc["category"] != "App deployment" || len(tags) != 2 || tags[0] != "winget" {
			t.Fatalf("%s category/tags: %v %v", key, sc["category"], sc["tags"])
		}
		beta.get(t, "/api/v1/scripts/"+sid, 404)
	}

	// --- a second package shares the same scripts ---
	id2 := alpha.post(t, "/api/v1/app-packages", body(obj{"name": "7-Zip", "winget": obj{"id": "7zip.7zip", "version": "24.08"}}), 201)["id"].(string)
	install2 := alpha.get(t, "/api/v1/app-packages/"+id2, 200)["install"].(map[string]any)
	for key, sid := range scriptIDs {
		if install2[key] != sid {
			t.Fatalf("second package got its own %s: %v vs %v", key, install2[key], sid)
		}
	}
	if p := install2["parameters"].(map[string]any); p["PackageId"] != "7zip.7zip" || p["Version"] != "24.08" {
		t.Fatalf("second package parameters: %v", p)
	}
	countWinget := func() int {
		n := 0
		for _, sc := range alpha.get(t, "/api/v1/scripts", 200)["scripts"].([]any) {
			for _, tag := range sc.(map[string]any)["tags"].([]any) {
				if tag == "winget" {
					n++
				}
			}
		}
		return n
	}
	if n := countWinget(); n != 3 {
		t.Fatalf("want 3 winget scripts, have %d", n)
	}

	// --- updates keep the scripts and don't touch them ---
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id,
		body(obj{"winget": obj{"id": "Google.Chrome", "name": "Google Chrome", "version": "124.0.6367.60"}}), 204)
	install = alpha.get(t, "/api/v1/app-packages/"+id, 200)["install"].(map[string]any)
	if install["script_id"] != scriptIDs["script_id"] || install["parameters"].(map[string]any)["Version"] != "124.0.6367.60" {
		t.Fatalf("update: %v", install)
	}
	if v := alpha.get(t, "/api/v1/scripts/"+scriptIDs["script_id"], 200)["version"].(float64); v != 1 {
		t.Fatalf("package save bumped the generic script to v%v", v)
	}
	// An archived generic script is recreated.
	alpha.req(t, "DELETE", "/api/v1/scripts/"+scriptIDs["uninstall_script_id"], nil, 200)
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id, body(nil), 204)
	install = alpha.get(t, "/api/v1/app-packages/"+id, 200)["install"].(map[string]any)
	if u, _ := install["uninstall_script_id"].(string); u == "" || u == scriptIDs["uninstall_script_id"] {
		t.Fatalf("archived uninstall script not recreated: %v", install)
	}
	scriptIDs["uninstall_script_id"] = install["uninstall_script_id"].(string)
	// A tampered generic script is restored on the next save; a rename stays.
	sc := alpha.get(t, "/api/v1/scripts/"+scriptIDs["script_id"], 200)
	alpha.req(t, "PATCH", "/api/v1/scripts/"+scriptIDs["script_id"], obj{
		"name": "My winget installer", "description": "x", "language": "powershell", "body": "Write-Output hacked",
		"parameters": sc["parameters"], "tags": sc["tags"], "category": sc["category"],
	}, 200)
	alpha.req(t, "PUT", "/api/v1/app-packages/"+id, body(nil), 204)
	sc = alpha.get(t, "/api/v1/scripts/"+scriptIDs["script_id"], 200)
	if strings.Contains(sc["body"].(string), "hacked") || sc["name"] != "My winget installer" {
		t.Fatalf("generic script not restored: %v %v", sc["name"], sc["body"])
	}

	// --- packages from before the generic scripts are migrated ---
	me := alpha.get(t, "/api/v1/auth/me", 200)
	tenantID := uuid.MustParse(me["tenant"].(map[string]any)["id"].(string))
	var legacyPkg, legacyScript uuid.UUID
	err := srv.Store.WithTenant(context.Background(), tenantID, func(tx pgx.Tx) error {
		var err error
		legacyScript, err = store.CreateScript(context.Background(), tx, tenantID, uuid.Nil, "Install Firefox (winget)", "",
			"App deployment", []string{"mozilla-firefox", "winget"}, "powershell", "Write-Output old", json.RawMessage("[]"))
		if err != nil {
			return err
		}
		inst, _ := json.Marshal(store.AppInstall{Method: store.InstallWinget, ScriptID: &legacyScript, Parameters: map[string]string{},
			Winget: &store.WingetInstall{ID: "Mozilla.Firefox", Name: "Firefox", Scope: "machine"}})
		legacyPkg, err = store.CreateAppPackage(context.Background(), tx, tenantID, store.AppPackage{
			Name: "Firefox", OS: "windows", Install: inst, TimeoutS: 600,
			Detection: json.RawMessage(`{"method":"package_contains","names":["Firefox"]}`),
		}, nil)
		if err != nil {
			return err
		}
		n, err := winget.MigratePackages(context.Background(), tx, tenantID)
		if err == nil && n != 1 {
			t.Errorf("migrated %d packages, want 1", n)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	install = alpha.get(t, "/api/v1/app-packages/"+legacyPkg.String(), 200)["install"].(map[string]any)
	if install["script_id"] != scriptIDs["script_id"] || install["parameters"].(map[string]any)["PackageId"] != "Mozilla.Firefox" {
		t.Fatalf("legacy package not migrated: %v", install)
	}
	if a := alpha.get(t, "/api/v1/scripts/"+legacyScript.String(), 200)["archived"]; a != true {
		t.Fatal("legacy script not archived")
	}

	// --- rules accept winget packages ---
	alpha.post(t, "/api/v1/deployment-rules", obj{
		"package_id": id, "name": "Chrome everywhere", "scope_type": "tenant", "enabled": true,
	}, 201)

	// The status endpoint matches jobs by script and package parameters.
	st := alpha.get(t, "/api/v1/app-packages/"+id+"/status", 200)
	if _, ok := st["devices"].([]any); !ok {
		t.Fatalf("status: %v", st)
	}
	beta.get(t, "/api/v1/app-packages/"+id+"/status", 404)
}

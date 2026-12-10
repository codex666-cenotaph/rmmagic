package winget

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// buildSource writes a minimal source2.msix: a zip with Public/index.db in
// the v2 schema the community index uses.
func buildSource(t *testing.T, pkgs [][4]string, tags map[string][]string) []byte {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "index.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE packages(rowid INTEGER PRIMARY KEY, id TEXT NOT NULL, name TEXT NOT NULL, moniker TEXT, latest_version TEXT NOT NULL, arp_min_version TEXT, arp_max_version TEXT, hash BLOB)`,
		`CREATE TABLE tags2(rowid INTEGER PRIMARY KEY, tag TEXT NOT NULL)`,
		`CREATE TABLE tags2_map(tag INT64 NOT NULL, package INT64 NOT NULL, PRIMARY KEY(tag, package)) WITHOUT ROWID`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	tagIDs := map[string]int64{}
	for i, p := range pkgs {
		var moniker any
		if p[2] != "" {
			moniker = p[2]
		}
		if _, err := db.Exec(`INSERT INTO packages(rowid, id, name, moniker, latest_version) VALUES (?,?,?,?,?)`,
			i+1, p[0], p[1], moniker, p[3]); err != nil {
			t.Fatal(err)
		}
		for _, tag := range tags[p[0]] {
			id, ok := tagIDs[tag]
			if !ok {
				res, err := db.Exec(`INSERT INTO tags2(tag) VALUES (?)`, tag)
				if err != nil {
					t.Fatal(err)
				}
				id, _ = res.LastInsertId()
				tagIDs[tag] = id
			}
			if _, err := db.Exec(`INSERT INTO tags2_map(tag, package) VALUES (?,?)`, id, i+1); err != nil {
				t.Fatal(err)
			}
		}
	}
	db.Close()
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string][]byte{"AppxManifest.xml": []byte("<Package/>"), "Public/index.db": raw} {
		w, _ := zw.Create(name)
		_, _ = w.Write(body)
	}
	_ = zw.Close()
	return buf.Bytes()
}

var fixture = [][4]string{
	{"Google.Chrome", "Google Chrome", "chrome", "124.0.6367.60"},
	{"Google.Chrome.Beta", "Google Chrome Beta", "", "125.0.6422.4"},
	{"Google.ChromeRemoteDesktopHost", "Chrome Remote Desktop Host", "chrome-remote-desktop", "124.0.6367.18"},
	{"Mozilla.Firefox", "Mozilla Firefox", "firefox", "125.0.2"},
	{"7zip.7zip", "7-Zip", "7zip", "24.05"},
	{"Microsoft.VisualStudioCode", "Microsoft Visual Studio Code", "vscode", "1.89.0"},
	{"Notepad++.Notepad++", "Notepad++", "notepad++", "8.6.5"},
}

func TestParseSourceAndSearch(t *testing.T) {
	msix := buildSource(t, fixture, map[string][]string{
		"Mozilla.Firefox":            {"browser", "web"},
		"Google.Chrome":              {"browser"},
		"Microsoft.VisualStudioCode": {"editor", "developer-tools"},
	})
	pkgs, err := ParseSource(msix)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != len(fixture) {
		t.Fatalf("parsed %d packages", len(pkgs))
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(msix)
	}))
	defer srv.Close()
	c := NewCatalog(srv.URL)
	ctx := context.Background()

	ids := func(q string) []string {
		t.Helper()
		res, st, err := c.Search(ctx, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		if st.Packages != len(fixture) || st.LoadedAt == nil {
			t.Fatalf("status: %+v", st)
		}
		out := []string{}
		for _, p := range res {
			out = append(out, p.ID)
		}
		return out
	}
	// The exact moniker/name wins over longer names containing it.
	if got := ids("chrome"); len(got) != 3 || got[0] != "Google.Chrome" {
		t.Fatalf("chrome: %v", got)
	}
	// Every word must match.
	if got := ids("chrome beta"); len(got) != 1 || got[0] != "Google.Chrome.Beta" {
		t.Fatalf("chrome beta: %v", got)
	}
	// Tags count, below names.
	if got := ids("browser"); len(got) != 2 {
		t.Fatalf("browser: %v", got)
	}
	if got := ids("VSCODE"); len(got) != 1 || got[0] != "Microsoft.VisualStudioCode" {
		t.Fatalf("vscode: %v", got)
	}
	if got := ids("7-zip"); len(got) == 0 || got[0] != "7zip.7zip" {
		t.Fatalf("7-zip: %v", got)
	}
	if got := ids("   "); len(got) != 0 {
		t.Fatalf("blank: %v", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("catalog downloaded %d times, want once", hits.Load())
	}

	p, ok, err := c.Get(ctx, "mozilla.firefox")
	if err != nil || !ok || p.Name != "Mozilla Firefox" || p.Publisher != "Mozilla" || p.Version != "125.0.2" {
		t.Fatalf("get: %+v %v %v", p, ok, err)
	}
	if len(p.Tags) != 2 {
		t.Fatalf("tags: %v", p.Tags)
	}
}

func TestCatalogUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	c := NewCatalog(srv.URL)
	if _, _, err := c.Search(context.Background(), "chrome", 10); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("want unavailable error, got %v", err)
	}
}

func TestScripts(t *testing.T) {
	for _, action := range Actions {
		body, err := Script(action)
		if err != nil {
			t.Fatal(err)
		}
		// Generic: the package comes from the agent's parameter env vars.
		if !strings.Contains(body, "$env:RMM_PARAM_PackageId") || !strings.Contains(body, "'--exact'") {
			t.Fatalf("%s script doesn't read the package id parameter:\n%s", action, body)
		}
		if strings.Contains(body, "Google.Chrome") {
			t.Fatalf("%s script is package specific", action)
		}
		verb := map[string]string{ActionInstall: "@('install')", ActionUpdate: "@('upgrade')", ActionUninstall: "@('uninstall')"}[action]
		if !strings.Contains(body, verb) {
			t.Fatalf("%s script doesn't run %s", action, verb)
		}
		if strings.Count(body, "{{") > 0 {
			t.Fatalf("unrendered template in %s", action)
		}
		// The id is validated in the script before winget sees it.
		if !strings.Contains(body, `$PackageId -notmatch '^[A-Za-z0-9][A-Za-z0-9._+\-]{0,127}$'`) {
			t.Fatalf("%s script doesn't validate the id", action)
		}
	}
	if _, err := Script("explode"); err == nil {
		t.Fatal("accepted an unknown action")
	}
	var defs []map[string]any
	if err := json.Unmarshal(ScriptParameters(ActionInstall), &defs); err != nil || len(defs) != 4 || defs[0]["name"] != ParamPackageID || defs[0]["required"] != true {
		t.Fatalf("install parameters: %v %v", defs, err)
	}
	spec := Spec{ID: "Mozilla.Firefox", Version: "125.0.2", Scope: ScopeAny}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	if p := spec.Params(); p[ParamPackageID] != "Mozilla.Firefox" || p[ParamVersion] != "125.0.2" || p[ParamScope] != "any" || p[ParamPackageName] != "Mozilla.Firefox" {
		t.Fatalf("params: %v", p)
	}
	// Ids and versions are validated.
	for _, bad := range []Spec{{ID: "Bad'Id"}, {ID: "Bad Id"}, {ID: ""}, {ID: "Ok.Id", Version: "1.0'"}, {ID: "Ok.Id", Scope: "user"}} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if Tag("Notepad++.Notepad++") != "notepad---notepad" || Tag("Microsoft.VisualStudioCode.Insiders.Extra.LongName") != "microsoft-visualstudiocode-insid" {
		t.Fatal(Tag("Notepad++.Notepad++"), Tag("Microsoft.VisualStudioCode.Insiders.Extra.LongName"))
	}
	if ScriptName(ActionUninstall) != "Uninstall winget package" || len(MarkerTag(ActionUninstall)) > 32 {
		t.Fatal(ScriptName(ActionUninstall), MarkerTag(ActionUninstall))
	}
}

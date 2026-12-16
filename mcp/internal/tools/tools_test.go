package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/mcp/internal/mcp"
	"github.com/codex666-cenotaph/rmmagic/mcp/internal/rmm"
)

// fixedClient returns a ClientFor that always uses the given base URL and
// a test token.
func fixedClient(baseURL string) ClientFor {
	return func(context.Context) (*rmm.Client, error) {
		return rmm.New(baseURL, "rmm_x"), nil
	}
}

func TestRegisterAdvertisesToolsOverProtocol(t *testing.T) {
	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient("http://example.invalid"))

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	var out strings.Builder
	if err := s.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	for _, want := range []string{
		"rmm_list_devices", "rmm_dispatch_script", "rmm_get_job_output",
		"rmm_list_alerts", "rmm_ack_alert", "rmm_set_device_tags",
		"rmm_create_script", "rmm_update_script",
		"rmm_list_packs", "rmm_get_pack", "rmm_get_pack_knowledge", "rmm_list_pack_assignments",
		"rmm_get_pack_assignment", "rmm_create_pack_assignment", "rmm_update_pack_assignment",
		"rmm_delete_pack_assignment", "rmm_get_effective_packs", "rmm_get_device_health", "rmm_get_alert_knowledge",
		"rmm_list_pack_reports", "rmm_run_pack_report", "rmm_get_rule_history", "rmm_get_device_tags", "rmm_get_pack_tags",
	} {
		if !strings.Contains(out.String(), `"`+want+`"`) {
			t.Errorf("tools/list missing %s", want)
		}
	}
}

func TestPolicyToolsRemoved(t *testing.T) {
	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient("http://example.invalid"))
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	// Packs are read-only over MCP: no import, update, delete, approve or
	// reject tools.
	for _, gone := range []string{"rmm_list_policies", "rmm_get_effective_policy",
		"rmm_import_pack", "rmm_update_pack", "rmm_delete_pack", "rmm_approve_pack", "rmm_reject_pack"} {
		if strings.Contains(out.String(), `"`+gone+`"`) {
			t.Errorf("%s should be gone", gone)
		}
	}
}

func TestPackToolsCallEndpoints(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))
	call := func(name, args string) string {
		req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
		var out strings.Builder
		if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
			t.Fatalf("Serve: %v", err)
		}
		return out.String()
	}
	const a = "11111111-1111-1111-1111-111111111111"
	call("rmm_get_pack", `{"pack_id":"core.disk"}`)
	call("rmm_get_pack_knowledge", `{"pack_id":"example.sqlserver"}`)
	call("rmm_list_pack_assignments", `{"pack_id":"core.cpu"}`)
	call("rmm_get_effective_packs", `{"device_id":"`+a+`"}`)
	call("rmm_get_alert_knowledge", `{"alert_id":"`+a+`"}`)
	call("rmm_create_pack_assignment", `{"pack_id":"core.disk","scope_type":"tag","scope_tag":"server","overrides":{"usage":{"thresholds":{"critical":90}}}}`)
	call("rmm_delete_pack_assignment", `{"assignment_id":"`+a+`"}`)
	call("rmm_run_pack_report", `{"pack_id":"core.disk","report_id":"capacity","scope":"device","scope_id":"`+a+`","from":"2026-11-01"}`)
	call("rmm_get_rule_history", `{"device_id":"`+a+`","pack_id":"core.disk","rule_id":"usage","instance":"/var"}`)
	want := []string{
		"GET /api/v1/packs/core.disk ",
		"GET /api/v1/packs/example.sqlserver/knowledge ",
		"GET /api/v1/pack-assignments?pack_id=core.cpu ",
		"GET /api/v1/devices/" + a + "/effective-packs ",
		"GET /api/v1/alerts/" + a + "/knowledge ",
		`POST /api/v1/pack-assignments {"overrides":{"usage":{"thresholds":{"critical":90}}},"pack_id":"core.disk","scope_tag":"server","scope_type":"tag"}`,
		"DELETE /api/v1/pack-assignments/" + a + " ",
		"GET /api/v1/packs/core.disk/reports/capacity?from=2026-11-01&scope=device&scope_id=" + a + " ",
		"GET /api/v1/devices/" + a + "/rule-history?instance=%2Fvar&pack_id=core.disk&rule_id=usage ",
	}
	if len(got) != len(want) {
		t.Fatalf("calls %q", got)
	}
	for i := range want {
		if strings.TrimSpace(got[i]) != strings.TrimSpace(want[i]) {
			t.Errorf("call %d: got %q, want %q", i, got[i], want[i])
		}
	}
	if out := call("rmm_run_pack_report", `{"pack_id":"core.disk","report_id":"../../users"}`); !strings.Contains(out, "not a valid id") {
		t.Errorf("bad report id: %s", out)
	}
	// A pack id that would change the path is refused before any request.
	if out := call("rmm_get_pack", `{"pack_id":"../users"}`); !strings.Contains(out, "not a valid pack id") {
		t.Errorf("bad pack id: %s", out)
	}
	if len(got) != len(want) {
		t.Errorf("bad pack id reached the API: %q", got[len(want):])
	}
}

func TestDispatchScriptValidatesUUIDClientSide(t *testing.T) {
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))

	// device_id is not a UUID: should fail before any HTTP call.
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` +
		`{"name":"rmm_dispatch_script","arguments":{"script_id":"11111111-1111-1111-1111-111111111111","device_id":"not-a-uuid"}}}`
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if hit {
		t.Error("client called the API despite an invalid UUID argument")
	}
	if !strings.Contains(out.String(), "not a valid UUID") {
		t.Errorf("expected UUID validation error, got %s", out.String())
	}
	if !strings.Contains(out.String(), `"isError":true`) {
		t.Errorf("expected isError true, got %s", out.String())
	}
}

func TestListDevicesCallsEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/devices" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"devices":[{"hostname":"web-1"}]}`)
	}))
	defer srv.Close()

	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rmm_list_devices","arguments":{}}}`
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if !strings.Contains(out.String(), "web-1") {
		t.Errorf("response missing device data: %s", out.String())
	}
}

func TestCreateScriptPostsBody(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"77777777-7777-7777-7777-777777777777"}`)
	}))
	defer srv.Close()

	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rmm_create_script","arguments":` +
		`{"name":"docker logs","language":"bash","body":"docker logs \"$RMM_PARAM_c\"","parameters":[{"name":"c"}]}}}`
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if gotMethod != "POST" || gotPath != "/api/v1/scripts" {
		t.Errorf("got %s %s", gotMethod, gotPath)
	}
	for _, want := range []string{`"name":"docker logs"`, `"language":"bash"`, `"parameters":[{"name":"c"}]`} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("body %s missing %s", gotBody, want)
		}
	}
	if !strings.Contains(out.String(), "77777777") {
		t.Errorf("response missing id: %s", out.String())
	}
}

func TestCreateScriptRejectsBadLanguageClientSide(t *testing.T) {
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()

	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rmm_create_script","arguments":` +
		`{"name":"x","language":"ruby","body":"puts 1"}}}`
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if hit {
		t.Error("API called despite invalid language")
	}
	if !strings.Contains(out.String(), `"isError":true`) {
		t.Errorf("expected isError, got %s", out.String())
	}
}

func TestUpdateScriptPatchesByID(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	s := mcp.NewServer("rmmagic", "test")
	Register(s, fixedClient(srv.URL))

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rmm_update_script","arguments":` +
		`{"script_id":"66666666-6666-6666-6666-666666666666","name":"x","language":"bash","body":"echo hi"}}}`
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if gotMethod != "PATCH" || gotPath != "/api/v1/scripts/66666666-6666-6666-6666-666666666666" {
		t.Errorf("got %s %s", gotMethod, gotPath)
	}
}

func TestDispatchScriptRequiresAIClearance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		script   string
		wantPost bool
	}{
		{"uncleared", `{"name":"x","ai_cleared":false}`, false},
		{"old server without field", `{"name":"x"}`, false},
		{"cleared", `{"name":"x","ai_cleared":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posted bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posted = true
					_, _ = io.WriteString(w, `{"job_ids":["j"]}`)
					return
				}
				_, _ = io.WriteString(w, tc.script)
			}))
			defer srv.Close()

			s := mcp.NewServer("rmmagic", "test")
			Register(s, fixedClient(srv.URL))
			req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rmm_dispatch_script","arguments":` +
				`{"script_id":"11111111-1111-1111-1111-111111111111","device_id":"22222222-2222-2222-2222-222222222222"}}}`
			var out strings.Builder
			if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
				t.Fatalf("Serve: %v", err)
			}
			if posted != tc.wantPost {
				t.Fatalf("dispatch posted=%v, want %v (%s)", posted, tc.wantPost, out.String())
			}
			if !tc.wantPost && !strings.Contains(out.String(), "not cleared for AI") {
				t.Errorf("expected clearance error, got %s", out.String())
			}
		})
	}
}

// No MCP tool writes to /api/v1/packs (import, update, delete, approve,
// reject): over MCP, packs are read-only.
func TestNoPackWritesOverMCP(t *testing.T) {
	src, err := os.ReadFile("tools.go")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`"(POST|PUT|PATCH|DELETE)",\s*"/api/v1/packs`).Find(src); m != nil {
		t.Fatalf("MCP tool writes to packs: %s", m)
	}
}

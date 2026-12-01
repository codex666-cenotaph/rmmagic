package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
	} {
		if !strings.Contains(out.String(), `"`+want+`"`) {
			t.Errorf("tools/list missing %s", want)
		}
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

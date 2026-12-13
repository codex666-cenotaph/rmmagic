package conn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
)

func TestCheckServerURL(t *testing.T) {
	cases := []struct {
		in       string
		allow    bool
		want     string
		insecure bool
		refused  bool // wraps ErrInsecureServerURL
		invalid  bool // any other error
	}{
		{in: "https://rmm.example.com", want: "https://rmm.example.com"},
		{in: " https://rmm.example.com:8443/ ", want: "https://rmm.example.com:8443"},
		{in: "HTTPS://rmm.example.com", want: "HTTPS://rmm.example.com"},
		{in: "http://localhost:8080", want: "http://localhost:8080"},
		{in: "http://LOCALHOST:8080/", want: "http://LOCALHOST:8080"},
		{in: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{in: "http://127.1.2.3", want: "http://127.1.2.3"},
		{in: "http://[::1]:8080", want: "http://[::1]:8080"},
		{in: "http://rmm.example.com", refused: true},
		{in: "http://10.0.0.5:8080", refused: true},
		// Hosts that merely start like a loopback name are remote.
		{in: "http://localhost.evil.example", refused: true},
		{in: "http://127.0.0.1.nip.io", refused: true},
		{in: "http://rmm.example.com", allow: true, want: "http://rmm.example.com", insecure: true},
		{in: "http://localhost:8080", allow: true, want: "http://localhost:8080"},
		{in: "https://rmm.example.com", allow: true, want: "https://rmm.example.com"},
		{in: "ws://rmm.example.com", invalid: true},
		{in: "ftp://rmm.example.com", allow: true, invalid: true},
		{in: "rmm.example.com", invalid: true},
		{in: "https://", invalid: true},
		{in: "", invalid: true},
	}
	for _, c := range cases {
		got, insecure, err := CheckServerURL(c.in, c.allow)
		switch {
		case c.refused:
			if !errors.Is(err, ErrInsecureServerURL) {
				t.Errorf("%q allow=%v: want ErrInsecureServerURL, got %v", c.in, c.allow, err)
			} else if !strings.Contains(err.Error(), "--allow-insecure") {
				t.Errorf("%q: refusal should name the opt-in: %v", c.in, err)
			}
		case c.invalid:
			if err == nil || errors.Is(err, ErrInsecureServerURL) {
				t.Errorf("%q allow=%v: want invalid-URL error, got %v", c.in, c.allow, err)
			}
		default:
			if err != nil || got != c.want || insecure != c.insecure {
				t.Errorf("%q allow=%v = (%q, %v, %v), want (%q, %v, nil)",
					c.in, c.allow, got, insecure, err, c.want, c.insecure)
			}
		}
	}
}

func TestInsecureAllowedByEnv(t *testing.T) {
	for v, want := range map[string]bool{"": false, "0": false, "no": false, "1": true, "true": true, "YES": true, "on": true} {
		t.Setenv(AllowInsecureEnv, v)
		if got := InsecureAllowedByEnv(); got != want {
			t.Errorf("%s=%q: got %v, want %v", AllowInsecureEnv, v, got, want)
		}
	}
}

// enrollServer answers /agent/v1/enroll and, through the default HTTP
// client, receives every enrollment request whatever host it names, so a
// "remote" http:// URL can be exercised without leaving the machine.
func enrollServer(t *testing.T) *int {
	t.Helper()
	hits := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if r.URL.Path != "/agent/v1/enroll" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"device_id": "dev-1"})
	}))
	t.Cleanup(srv.Close)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	prev := http.DefaultClient.Transport
	http.DefaultClient.Transport = tr
	t.Cleanup(func() { http.DefaultClient.Transport = prev; tr.CloseIdleConnections() })
	return hits
}

func TestEnrollRefusesRemotePlainHTTP(t *testing.T) {
	hits := enrollServer(t)
	dir := t.TempDir()
	err := Enroll(context.Background(), "http://rmm.example.com", "rmme_x", dir, false)
	if !errors.Is(err, ErrInsecureServerURL) {
		t.Fatalf("want ErrInsecureServerURL, got %v", err)
	}
	if *hits != 0 {
		t.Fatal("the token must not be sent before the URL is accepted")
	}
	if identity.Exists(dir) {
		t.Fatal("no identity should be written")
	}
}

func TestEnrollLoopbackHTTP(t *testing.T) {
	enrollServer(t)
	dir := t.TempDir()
	if err := Enroll(context.Background(), "http://localhost:8080/", "rmme_x", dir, false); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if id.ServerURL != "http://localhost:8080" || id.AllowInsecure {
		t.Fatalf("got server_url %q allow_insecure %v", id.ServerURL, id.AllowInsecure)
	}
}

func TestEnrollOptInIsRecorded(t *testing.T) {
	enrollServer(t)
	dir := t.TempDir()
	if err := Enroll(context.Background(), "http://rmm.example.com", "rmme_x", dir, true); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !id.AllowInsecure {
		t.Fatal("an enrollment that needed the opt-in must record it for `run`")
	}
	// The recorded opt-in is what lets the agent start afterwards.
	if _, err := NewAgent(id, quietLog(), nil, t.TempDir()); err != nil {
		t.Fatalf("enrolled agent should start: %v", err)
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testIdentity(t *testing.T, serverURL string) *identity.Identity {
	t.Helper()
	_, priv, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return &identity.Identity{DeviceID: "dev-1", ServerURL: serverURL,
		PrivateKeyB64: base64.StdEncoding.EncodeToString(priv)}
}

func TestNewAgentServerURL(t *testing.T) {
	t.Setenv(AllowInsecureEnv, "")
	cases := []struct {
		name, url string
		optIn     bool
		env       string
		wantWS    string
		refused   bool
	}{
		{name: "https", url: "https://rmm.example.com", wantWS: "wss://rmm.example.com/agent/v1/connect"},
		{name: "loopback http", url: "http://127.0.0.1:8080", wantWS: "ws://127.0.0.1:8080/agent/v1/connect"},
		{name: "remote http (existing identity)", url: "http://rmm.example.com", refused: true},
		{name: "remote http, identity opt-in", url: "http://rmm.example.com", optIn: true,
			wantWS: "ws://rmm.example.com/agent/v1/connect"},
		{name: "remote http, env opt-in", url: "http://rmm.example.com", env: "1",
			wantWS: "ws://rmm.example.com/agent/v1/connect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(AllowInsecureEnv, c.env)
			id := testIdentity(t, c.url)
			id.AllowInsecure = c.optIn
			a, err := NewAgent(id, quietLog(), nil, t.TempDir())
			if c.refused {
				if !errors.Is(err, ErrInsecureServerURL) {
					t.Fatalf("want ErrInsecureServerURL, got %v", err)
				}
				for _, hint := range []string{"server_url", "https://", "allow_insecure", AllowInsecureEnv, "--allow-insecure"} {
					if !strings.Contains(err.Error(), hint) {
						t.Errorf("refusal should explain the fix (%q): %v", hint, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ws, err := a.wsURL()
			if err != nil || ws != c.wantWS {
				t.Fatalf("wsURL = %q, %v; want %q", ws, err, c.wantWS)
			}
		})
	}
}

// The connect path re-checks the URL, so a remote plain-HTTP server is not
// dialled even if the identity changes under a running agent.
func TestConnectRefusesRemotePlainHTTP(t *testing.T) {
	t.Setenv(AllowInsecureEnv, "")
	a, err := NewAgent(testIdentity(t, "https://rmm.example.com"), quietLog(), nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.ID.ServerURL = "http://rmm.example.com"
	if err := a.connectAndServe(context.Background()); !errors.Is(err, ErrInsecureServerURL) {
		t.Fatalf("want ErrInsecureServerURL, got %v", err)
	}
}

package conn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func redirectReq(t *testing.T, raw string, hdr http.Header) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if hdr == nil {
		hdr = http.Header{}
	}
	return &http.Request{URL: u, Header: hdr}
}

func TestRedirectPolicy(t *testing.T) {
	signed := http.Header{"X-Signature": {"c2ln"}}
	cases := []struct {
		name          string
		from, to      string
		hdr           http.Header
		allowInsecure bool
		wantErr       bool
	}{
		{"https to https same host", "https://rmm.example.com/a", "https://rmm.example.com/b", nil, false, false},
		{"https to https other host (unsigned)", "https://github.com/x", "https://objects.githubusercontent.com/y", nil, false, false},
		{"https to http remote", "https://rmm.example.com/a", "http://10.1.2.3/a", nil, false, true},
		{"https to http remote with opt-in is still a downgrade", "https://rmm.example.com/a", "http://10.1.2.3/a", nil, true, true},
		{"https to http loopback is a downgrade", "https://rmm.example.com/a", "http://127.0.0.1/a", nil, false, true},
		{"loopback http to remote http", "http://127.0.0.1:8080/a", "http://10.1.2.3/a", nil, false, true},
		{"loopback http to remote http with opt-in", "http://127.0.0.1:8080/a", "http://10.1.2.3/a", nil, true, false},
		{"loopback http to loopback http", "http://127.0.0.1:8080/a", "http://localhost:8080/b", nil, false, false},
		{"signed request to another host", "https://rmm.example.com/a", "https://evil.example/a", signed, false, true},
		{"signed request same host", "https://rmm.example.com/a", "https://rmm.example.com/b", signed, false, false},
		{"bad scheme", "https://rmm.example.com/a", "ftp://rmm.example.com/a", nil, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := redirectReq(t, tc.from, tc.hdr)
			err := RedirectPolicy(tc.allowInsecure)(redirectReq(t, tc.to, nil), []*http.Request{first})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestRedirectPolicyCapsHops(t *testing.T) {
	first := redirectReq(t, "https://rmm.example.com/a", nil)
	via := make([]*http.Request, maxRedirects)
	for i := range via {
		via[i] = first
	}
	if err := RedirectPolicy(false)(redirectReq(t, "https://rmm.example.com/b", nil), via); err == nil {
		t.Fatal("expected redirect cap error")
	}
}

// TestEnrollDoesNotFollowRedirectToRemoteHTTP: a server answering the
// enrollment POST with a 307 to a plain-HTTP remote host must not get the
// token sent there.
func TestEnrollDoesNotFollowRedirectToRemoteHTTP(t *testing.T) {
	var reached atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "127.0.0.1") {
			// The target never resolves to us; reaching the client's
			// transport for it at all is what the policy must prevent.
			http.Redirect(w, r, "http://10.255.255.1:9/agent/v1/enroll", http.StatusTemporaryRedirect)
			return
		}
		reached.Store(true)
	}))
	defer srv.Close()

	err := Enroll(context.Background(), srv.URL, "rmme_test", t.TempDir(), false)
	if err == nil || !errors.Is(err, ErrInsecureServerURL) {
		t.Fatalf("Enroll error = %v, want ErrInsecureServerURL from the redirect policy", err)
	}
	if reached.Load() {
		t.Fatal("redirect target was contacted")
	}
}

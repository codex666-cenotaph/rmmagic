package api

import (
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseAllowedOrigins(t *testing.T) {
	got, err := ParseAllowedOrigins(" HTTPS://Rmm.Example.com:443/dashboard , http://localhost:5173,")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://rmm.example.com", "http://localhost:5173"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v want %v", got, want)
	}
	for _, bad := range []string{"rmm.example.com", "ftp://x", "https://"} {
		if _, err := ParseAllowedOrigins(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestCheckSameOrigin(t *testing.T) {
	s := &Server{AllowedOrigins: []string{"https://dash.example.com"}}
	cases := []struct {
		name string
		host string
		tls  bool
		hdr  map[string]string
		want bool
	}{
		{"sec-fetch same-origin", "rmm.example.com", false, map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"origin equals host", "rmm.example.com", false, map[string]string{"Origin": "http://rmm.example.com"}, true},
		{"origin with default port", "rmm.example.com:443", true, map[string]string{"Origin": "https://rmm.example.com"}, true},
		{"tls scheme", "rmm.example.com", true, map[string]string{"Origin": "https://rmm.example.com"}, true},
		{"forwarded", "server:8080", false, map[string]string{
			"Origin": "https://rmm.example.com", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "rmm.example.com"}, true},
		{"forwarded list", "server:8080", false, map[string]string{
			"Origin": "https://rmm.example.com", "X-Forwarded-Proto": "https, http", "X-Forwarded-Host": "rmm.example.com, server"}, true},
		{"vite dev proxy", "localhost:5173", false, map[string]string{"Origin": "http://localhost:5173"}, true},
		{"configured origin", "server:8080", false, map[string]string{"Origin": "https://dash.example.com"}, true},
		{"configured origin, same-site", "server:8080", false, map[string]string{"Origin": "https://dash.example.com", "Sec-Fetch-Site": "same-site"}, true},

		{"no headers", "rmm.example.com", false, nil, false},
		{"null origin", "rmm.example.com", false, map[string]string{"Origin": "null"}, false},
		{"cross-site", "rmm.example.com", false, map[string]string{"Origin": "https://evil.example"}, false},
		{"sibling sub-domain", "rmm.example.com", false, map[string]string{"Origin": "http://customer.example.com"}, false},
		{"other port", "rmm.example.com", false, map[string]string{"Origin": "http://rmm.example.com:8080"}, false},
		{"scheme downgrade", "rmm.example.com", true, map[string]string{"Origin": "http://rmm.example.com"}, false},
		{"suffix trick", "rmm.example.com", false, map[string]string{"Origin": "http://rmm.example.com.evil.example"}, false},
		{"origin with path", "rmm.example.com", false, map[string]string{"Origin": "http://rmm.example.com/x"}, false},
		{"sec-fetch same-site", "rmm.example.com", false, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://rmm.example.com"}, false},
		{"sec-fetch cross-site", "rmm.example.com", false, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://rmm.example.com"}, false},
		{"sec-fetch none", "rmm.example.com", false, map[string]string{"Sec-Fetch-Site": "none"}, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "http://"+c.host+"/api/v1/x", nil)
		r.Host = c.host
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		if got := s.checkSameOrigin(r); got != c.want {
			t.Errorf("%s: got %v want %v (derived %s)", c.name, got, c.want, requestOrigin(r))
		}
	}
}

// TestCSRFMiddleware drives the real Handler(): cross-origin cookie
// requests are refused before any session lookup (the Store is nil here,
// so reaching it would panic), and login is guarded too.
func TestCSRFMiddleware(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()
	do := func(method, path, cookie string, hdr map[string]string) int {
		r := httptest.NewRequest(method, "http://rmm.example.com"+path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: s.sessionCookieName(), Value: cookie})
		}
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	evil := map[string]string{"Origin": "https://evil.example"}
	sibling := map[string]string{"Origin": "https://customer.example.com"}
	for _, c := range []struct {
		name   string
		method string
		path   string
		cookie string
		hdr    map[string]string
		want   int
	}{
		{"cross-origin POST", "POST", "/api/v1/customers", "tok", evil, 403},
		{"sibling PATCH", "PATCH", "/api/v1/customers/1", "tok", sibling, 403},
		{"cross-origin PUT", "PUT", "/api/v1/settings/maintenance", "tok", evil, 403},
		{"cross-origin DELETE", "DELETE", "/api/v1/customers/1", "tok", evil, 403},
		{"no Origin", "POST", "/api/v1/customers", "tok", nil, 403},
		{"logout", "POST", "/api/v1/auth/logout", "tok", evil, 403},
		{"upload", "POST", "/api/v1/agent-releases/1/binary", "tok", evil, 403},
		{"login", "POST", "/api/v1/auth/login", "", evil, 403},
		{"login without Origin", "POST", "/api/v1/auth/login", "", nil, 403},
		// No cookie at all: plain 401, the origin is irrelevant.
		{"no session", "POST", "/api/v1/customers", "", evil, 401},
	} {
		if got := do(c.method, c.path, c.cookie, c.hdr); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
}

func TestStateChangingMethods(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		r := httptest.NewRequest(m, "/", nil)
		r.Header.Set("Origin", "https://evil.example")
		if (&Server{}).rejectCrossOrigin(httptest.NewRecorder(), r) {
			t.Errorf("%s must not be origin-checked", m)
		}
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if !isStateChanging(m) {
			t.Errorf("%s must be origin-checked", m)
		}
	}
}

func TestDecodeJSONRequiresJSONContentType(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json":                  true,
		"application/json; charset=utf-8":   true,
		"Application/JSON":                  true,
		"text/plain":                        false,
		"text/plain; charset=utf-8":         false,
		"application/x-www-form-urlencoded": false,
		"multipart/form-data; boundary=x":   false,
		"":                                  false,
		"application/jsonx":                 false,
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		var dst struct {
			A int `json:"a"`
		}
		if got := decodeJSON(w, r, &dst); got != want {
			t.Errorf("%q: got %v want %v", ct, got, want)
		}
		if !want && w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%q: status %d, want 415", ct, w.Code)
		}
	}
}

func TestSessionCookieName(t *testing.T) {
	if n := (&Server{CookieSecure: true}).sessionCookieName(); n != "__Host-rmm_session" {
		t.Errorf("secure: %s", n)
	}
	if n := (&Server{}).sessionCookieName(); n != "rmm_session" {
		t.Errorf("insecure: %s", n)
	}
	// Login sets the __Host- cookie (Secure, Path=/, no Domain) and
	// expires the legacy one.
	s := &Server{CookieSecure: true, SessionTTL: 3600e9}
	w := httptest.NewRecorder()
	s.setSessionCookie(w, "tok")
	cs := (&http.Response{Header: w.Header()}).Cookies()
	if len(cs) != 2 || cs[0].Name != "__Host-rmm_session" || !cs[0].Secure || cs[0].Path != "/" || cs[0].Domain != "" ||
		cs[1].Name != "rmm_session" || cs[1].MaxAge >= 0 {
		t.Fatalf("unexpected cookies: %+v", cs)
	}
	// A legacy cookie alone does not authenticate a secure deployment.
	r := httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	r.AddCookie(&http.Cookie{Name: "rmm_session", Value: "tok"})
	w = httptest.NewRecorder()
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("legacy cookie: got %d want 401", w.Code)
	}
}

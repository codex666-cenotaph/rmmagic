package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func mustProxies(t *testing.T, s string) TrustedProxies {
	t.Helper()
	p, err := ParseTrustedProxies(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClientIP(t *testing.T) {
	docker := mustProxies(t, "172.16.0.0/12, 10.0.0.0/8, fd00::/8")
	cases := []struct {
		name    string
		proxies TrustedProxies
		remote  string
		xff     []string
		want    string
	}{
		{"no proxies configured ignores header", nil, "203.0.113.9:1234", []string{"1.2.3.4"}, "203.0.113.9"},
		{"untrusted peer cannot spoof", docker, "203.0.113.9:1234", []string{"1.2.3.4"}, "203.0.113.9"},
		{"caddy then nginx", docker, "172.18.0.4:5555", []string{"198.51.100.7, 172.18.0.5"}, "198.51.100.7"},
		{"client-supplied prefix is skipped", docker, "172.18.0.4:5555", []string{"6.6.6.6, 198.51.100.7, 172.18.0.5"}, "198.51.100.7"},
		{"multiple header lines", docker, "172.18.0.4:5555", []string{"198.51.100.7", "172.18.0.5"}, "198.51.100.7"},
		{"ipv6 client", docker, "[fd00::4]:5555", []string{"2001:db8::1, fd00::5"}, "2001:db8::1"},
		{"garbage stops the walk", docker, "172.18.0.4:5555", []string{"198.51.100.7, nonsense"}, "172.18.0.4"},
		{"no header from proxy", docker, "172.18.0.4:5555", nil, "172.18.0.4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = c.remote
			for _, v := range c.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := c.proxies.ClientIP(r); got != c.want {
				t.Fatalf("ClientIP = %q, want %q", got, c.want)
			}
		})
	}
}

func TestIsHTTPS(t *testing.T) {
	docker := mustProxies(t, "172.16.0.0/12")
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:1"
	r.Header.Set("X-Forwarded-Proto", "https")
	if docker.IsHTTPS(r) {
		t.Fatal("untrusted peer must not be able to claim https")
	}
	r.RemoteAddr = "172.18.0.4:1"
	if !docker.IsHTTPS(r) {
		t.Fatal("trusted proxy https not honoured")
	}
	r.Header.Set("X-Forwarded-Proto", "http")
	if docker.IsHTTPS(r) {
		t.Fatal("http reported as https")
	}
}

func TestParseTrustedProxiesRejectsGarbage(t *testing.T) {
	if _, err := ParseTrustedProxies("10.0.0.0/8, banana"); err == nil {
		t.Fatal("expected error")
	}
	p := mustProxies(t, "192.0.2.1")
	if !p.contains("192.0.2.1") || p.contains("192.0.2.2") {
		t.Fatal("single IP entry not matched exactly")
	}
}

func TestNormalizeDomain(t *testing.T) {
	ok := map[string]string{
		"rmm.example.com":    "rmm.example.com",
		" RMM.Example.EU. ":  "rmm.example.eu",
		"":                   "",
		"a-b.c-d.example.io": "a-b.c-d.example.io",
	}
	for in, want := range ok {
		got, msg := NormalizeDomain(in)
		if msg != "" || got != want {
			t.Errorf("NormalizeDomain(%q) = %q, %q; want %q", in, got, msg, want)
		}
	}
	for _, bad := range []string{
		"https://rmm.example.com", "rmm.example.com:443", "rmm.example.com/x",
		"203.0.113.9", "::1", "localhost", "rmm", "rmm.local", "-a.example.com",
		"under_score.example.com", "rmm..example.com",
	} {
		if got, msg := NormalizeDomain(bad); msg == "" {
			t.Errorf("NormalizeDomain(%q) = %q, want an error", bad, got)
		}
	}
}

// serverWithPlatform returns a Server whose cached platform settings are
// ps (no database).
func serverWithPlatform(ps store.PlatformSettings) *Server {
	s := &Server{Log: slog.Default()}
	s.platformCache = platformCacheEntry{ps: ps, at: time.Now().Add(time.Hour)}
	return s
}

func TestTLSAsk(t *testing.T) {
	s := serverWithPlatform(store.PlatformSettings{PublicDomain: "rmm.example.com"})
	h := s.EdgeHandler()
	for domain, want := range map[string]int{
		"rmm.example.com":  200,
		"RMM.example.com.": 200,
		"evil.example.com": 404,
		"":                 404,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/tls/ask?domain="+domain, nil))
		if rec.Code != want {
			t.Errorf("ask %q = %d, want %d", domain, rec.Code, want)
		}
	}
	// No domain configured: nothing is approved.
	s = serverWithPlatform(store.PlatformSettings{})
	rec := httptest.NewRecorder()
	s.EdgeHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/tls/ask?domain=x.example.com", nil))
	if rec.Code != 404 {
		t.Fatalf("ask without domain = %d", rec.Code)
	}
}

func TestHTTPGate(t *testing.T) {
	gate := func(ps store.PlatformSettings, uri string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/http-gate", nil)
		r.Header.Set("X-Forwarded-Uri", uri)
		serverWithPlatform(ps).EdgeHandler().ServeHTTP(rec, r)
		return rec
	}
	if rec := gate(store.PlatformSettings{PublicDomain: "rmm.example.com"}, "/devices"); rec.Code != 200 {
		t.Fatalf("redirect off: %d", rec.Code)
	}
	on := store.PlatformSettings{PublicDomain: "rmm.example.com", ForceHTTPS: true}
	rec := gate(on, "/devices?x=1")
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://rmm.example.com/devices?x=1" {
		t.Fatalf("redirect on: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := gate(on, "/.well-known/acme-challenge/tok"); rec.Code != 200 {
		t.Fatalf("acme challenge must pass: %d", rec.Code)
	}
	// A malformed URI can't turn the redirect into an open redirect.
	rec = gate(on, "//evil.example/")
	if loc := rec.Header().Get("Location"); loc != "https://rmm.example.com//evil.example/" {
		t.Fatalf("location = %q", loc)
	}
}

type fakeProber struct {
	info TLSCertInfo
	err  error
}

func (f fakeProber) Probe(context.Context, string) (TLSCertInfo, error) { return f.info, f.err }

func TestCheckTLS(t *testing.T) {
	t.Setenv("RMM_PUBLIC_IP", "203.0.113.9")
	orig := lookupHost
	defer func() { lookupHost = orig }()

	s := serverWithPlatform(store.PlatformSettings{})
	s.TLSProbe = fakeProber{info: TLSCertInfo{Issuer: "Let's Encrypt (R11)"}}

	lookupHost = func(context.Context, string) ([]string, error) { return []string{"198.51.100.1"}, nil }
	st := s.checkTLS(context.Background(), "rmm.example.com")
	if st.DNS.OK || st.Ready || st.Certificate.OK {
		t.Fatalf("DNS mismatch must not be ready: %+v", st)
	}

	lookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.9"}, nil }
	st = s.checkTLS(context.Background(), "rmm.example.com")
	if !st.Ready || st.Certificate.Cert.Issuer != "Let's Encrypt (R11)" {
		t.Fatalf("expected ready: %+v", st)
	}

	s.TLSProbe = fakeProber{err: errors.New("handshake failure")}
	st = s.checkTLS(context.Background(), "rmm.example.com")
	if st.Ready || st.Certificate.Error == "" {
		t.Fatalf("cert failure must not be ready: %+v", st)
	}

	lookupHost = func(context.Context, string) ([]string, error) { return nil, errors.New("nxdomain") }
	st = s.checkTLS(context.Background(), "rmm.example.com")
	if st.DNS.OK || st.DNS.Error == "" {
		t.Fatalf("missing record: %+v", st)
	}
}

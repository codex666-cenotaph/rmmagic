package api

import (
	"net/http"
	"net/url"
	"testing"
)

func TestNormalizeServerURL(t *testing.T) {
	ok := []string{"https://rmm.example.com", "https://rmm.example.com/", "http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080"}
	bad := []string{"http://rmm.example.com", "http://localhost.evil.example", "http://127.0.0.1.nip.io:8080",
		"http://localhost@evil.example", "ftp://rmm.example.com", "https://", "rmm.example.com"}
	for _, u := range ok {
		if _, err := NormalizeServerURL(u); err != nil {
			t.Errorf("%q refused: %v", u, err)
		}
	}
	for _, u := range bad {
		if _, err := NormalizeServerURL(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
}

func TestSameOriginRedirect(t *testing.T) {
	req := func(raw string) *http.Request { u, _ := url.Parse(raw); return &http.Request{URL: u} }
	first := []*http.Request{req("https://rmm.example.com/collector/v1/targets")}
	if err := sameOriginRedirect(req("https://rmm.example.com/other"), first); err != nil {
		t.Fatalf("same origin refused: %v", err)
	}
	for _, to := range []string{"http://rmm.example.com/x", "https://evil.example/x", "https://rmm.example.com:8443/x"} {
		if err := sameOriginRedirect(req(to), first); err == nil {
			t.Errorf("redirect to %s allowed", to)
		}
	}
}

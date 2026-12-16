package tlsconf

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestClientNegotiatesHybrid(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, g := Describe(r.TLS)
		_, _ = w.Write([]byte(g))
	}))
	srv.StartTLS()
	defer srv.Close()
	cfg := Client()
	cfg.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	p, _, g := Describe(resp.TLS)
	if p != "TLSv1.3" || g != "X25519MLKEM768" || !IsHybrid(g) {
		t.Fatalf("negotiated %s %s", p, g)
	}
}

func TestClientRefusesTLS12(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	cfg := Client()
	cfg.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	if _, err := c.Get(srv.URL); err == nil {
		t.Fatal("TLS 1.2 server accepted")
	}
}

func TestClassicalFallbackIsReported(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}
	srv.StartTLS()
	defer srv.Close()
	cfg := Client()
	cfg.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, _, g := Describe(resp.TLS); g != "X25519" || IsHybrid(g) {
		t.Fatalf("group %s", g)
	}
	if !slices.Contains(Apply(&tls.Config{}).CurvePreferences, tls.X25519MLKEM768) {
		t.Fatal("Apply")
	}
}

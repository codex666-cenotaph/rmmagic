package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/server/internal/api"
)

// TestMuxReachesEveryRoute sends a request for every route the API server
// registers through the top-level mux as main builds it (mountAPI plus the
// gateway's websocket) and checks it arrives at that route of the API
// handler, not at a 404 of the outer mux.
func TestMuxReachesEveryRoute(t *testing.T) {
	routes := api.NewServer(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), false).Routes()
	if len(routes) < 100 {
		t.Fatalf("only %d routes", len(routes))
	}
	// Stand-in for srv.Handler(): the same patterns, answering which
	// route was hit (the real one needs a database).
	inner := http.NewServeMux()
	for _, rt := range routes {
		pattern := rt.Method + " " + rt.Pattern
		inner.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Route", pattern)
			w.WriteHeader(299)
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent/v1/connect", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Route", "gateway")
		w.WriteHeader(299)
	})
	mountAPI(mux, inner)

	param := regexp.MustCompile(`\{[a-z_]+(\.\.\.)?\}`)
	seen := map[string]bool{}
	agent := 0
	for _, rt := range routes {
		path := param.ReplaceAllString(rt.Pattern, "x")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(rt.Method, path, nil))
		want := rt.Method + " " + rt.Pattern
		if rec.Code != 299 {
			t.Errorf("%s %s: status %d through the server mux", rt.Method, path, rec.Code)
			continue
		}
		if got := rec.Header().Get("X-Route"); got != want && !seen[want] {
			// Another route with the same shape (e.g. a literal segment
			// beating a wildcard) is fine as long as the request reached
			// the API handler.
			t.Logf("%s reached %s", want, got)
		}
		seen[want] = true
		if len(rt.Pattern) > 10 && rt.Pattern[:10] == "/agent/v1/" {
			agent++
		}
	}
	if agent < 8 {
		t.Fatalf("only %d agent routes checked", agent)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/agent/v1/connect", nil))
	if rec.Header().Get("X-Route") != "gateway" {
		t.Fatal("the gateway websocket does not reach the gateway")
	}
}

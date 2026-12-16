package main

import "net/http"

// mountAPI routes everything the API server handles to it: the dashboard
// API, every agent endpoint (enroll, stats, inventory, discovery,
// monitors, packs, pack results, release downloads, ...), the hardware
// collectors and the public installer downloads.
//
// Agent paths are mounted as a subtree rather than one by one: a new
// agent route in api.Server.Routes works without touching this file
// (mounting them singly once left two endpoints answering 404). The
// gateway's websocket, "GET /agent/v1/connect", is registered on the
// same mux by the gateway role and wins as the more specific pattern.
// TestMuxReachesEveryRoute checks every route through this mux.
func mountAPI(mux *http.ServeMux, api http.Handler) {
	mux.Handle("/api/v1/", api)
	mux.Handle("/agent/v1/", api)
	mux.Handle("/collector/v1/", api)
	mux.Handle("/releases/", api)
}

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Deciding on a run proposal must never be reachable by the assistant.
func TestRunProposalDecisionsAreHumanOnly(t *testing.T) {
	s := &Server{}
	want := map[string]bool{
		"POST /api/v1/assistant/proposals/{id}/approve": false,
		"POST /api/v1/assistant/proposals/{id}/reject":  false,
	}
	for _, rt := range s.Routes() {
		key := rt.Method + " " + rt.Pattern
		if _, ok := want[key]; ok {
			if !rt.HumanOnly {
				t.Errorf("%s must be HumanOnly", key)
			}
			want[key] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Errorf("route %s missing", k)
		}
	}
}

func TestRefuseNonHuman(t *testing.T) {
	user := &auth.Principal{TenantID: uuid.New(), UserID: uuid.New()}
	tokID := uuid.New()
	token := &auth.Principal{TenantID: uuid.New(), UserID: uuid.New(), APITokenID: &tokID}
	cases := []struct {
		name    string
		ctx     context.Context
		refused bool
	}{
		{"person", auth.WithPrincipal(context.Background(), user), false},
		{"assistant", context.WithValue(auth.WithPrincipal(context.Background(), user), ctxVia, "assistant"), true},
		{"api token", auth.WithPrincipal(context.Background(), token), true},
		{"no principal", context.Background(), true},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/x", nil).WithContext(c.ctx)
		w := httptest.NewRecorder()
		if got := refuseNonHuman(w, r); got != c.refused {
			t.Errorf("%s: refused=%v, want %v", c.name, got, c.refused)
		}
		if c.refused && w.Code != http.StatusForbidden {
			t.Errorf("%s: HTTP %d, want 403", c.name, w.Code)
		}
	}
}

func TestRunProposalStatus(t *testing.T) {
	now := time.Now()
	p := store.RunProposal{Status: "pending", ScriptVersion: 3, ExpiresAt: now.Add(time.Hour)}
	sc := store.Script{Version: 3}
	if got := runProposalStatus(p, sc, now); got != "pending" {
		t.Errorf("open: %s", got)
	}
	if got := runProposalStatus(p, store.Script{Version: 4}, now); got != "outdated" {
		t.Errorf("edited script: %s", got)
	}
	archived := sc
	archived.ArchivedAt = &now
	if got := runProposalStatus(p, archived, now); got != "outdated" {
		t.Errorf("archived script: %s", got)
	}
	if got := runProposalStatus(p, sc, now.Add(2*time.Hour)); got != "expired" {
		t.Errorf("past expiry: %s", got)
	}
	p.Status = "approved"
	if got := runProposalStatus(p, store.Script{Version: 9}, now.Add(48*time.Hour)); got != "approved" {
		t.Errorf("decided: %s", got)
	}
}

func TestAttachProposals(t *testing.T) {
	id := uuid.New()
	calls := []assistantToolCall{
		{Name: "list_scripts"},
		{Name: "propose_script_run"},
		{Name: "propose_script_run"}, // failed: no proposal
	}
	got := attachProposals(calls, map[int]uuid.UUID{1: id, 7: uuid.New(), 0: uuid.New()})
	if got[1].ProposalID == nil || *got[1].ProposalID != id {
		t.Errorf("proposal not attached to its call: %+v", got[1])
	}
	if got[0].ProposalID != nil || got[2].ProposalID != nil {
		t.Errorf("proposal attached to the wrong call: %+v", got)
	}
}

func TestProposeScriptRunTool(t *testing.T) {
	tl := findTool(t, "propose_script_run")
	sid, did := uuid.NewString(), uuid.NewString()
	method, path, body, err := tl.build(map[string]any{
		"script_id": sid, "device_id": did, "reason": "why", "parameters": map[string]any{"a": "b"},
	})
	if err != nil || method != "POST" || path != "/api/v1/assistant/proposals" {
		t.Fatalf("build: %s %s %v", method, path, err)
	}
	if string(body) == "" {
		t.Fatal("empty body")
	}
	if _, _, _, err := tl.build(map[string]any{"script_id": sid, "device_id": did, "parameters": "x"}); err == nil {
		t.Error("non-object parameters accepted")
	}
}

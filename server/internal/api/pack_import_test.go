package api

import "testing"

// Approving a pack lets its scripts run on devices: never reachable by
// the assistant (HumanOnly) — the handler also refuses API tokens.
func TestPackDecisionsAreHumanOnly(t *testing.T) {
	s := &Server{}
	want := map[string]bool{
		"POST /api/v1/packs/{pack_id}/approve": false,
		"POST /api/v1/packs/{pack_id}/reject":  false,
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

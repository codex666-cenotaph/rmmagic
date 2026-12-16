package api

import (
	"context"
	"encoding/json"
	"testing"
)

// findTool returns the assistant tool with the given model-facing name.
func findTool(t *testing.T, name string) assistantTool {
	t.Helper()
	for _, tl := range assistantTools() {
		if tl.def.name == name {
			return tl
		}
	}
	t.Fatalf("tool %q not registered", name)
	return assistantTool{}
}

func TestAssistantToolBuildsPaths(t *testing.T) {
	cases := []struct {
		tool       string
		args       map[string]any
		wantMethod string
		wantPath   string
	}{
		{"list_devices", nil, "GET", "/api/v1/devices"},
		{"get_device", map[string]any{"device_id": "11111111-1111-1111-1111-111111111111"},
			"GET", "/api/v1/devices/11111111-1111-1111-1111-111111111111"},
		{"list_sites", map[string]any{"customer_id": "22222222-2222-2222-2222-222222222222"},
			"GET", "/api/v1/customers/22222222-2222-2222-2222-222222222222/sites"},
		{"ack_alert", map[string]any{"alert_id": "33333333-3333-3333-3333-333333333333"},
			"POST", "/api/v1/alerts/33333333-3333-3333-3333-333333333333/ack"},
		{"list_alerts", map[string]any{"status": "firing"}, "GET", "/api/v1/alerts?status=firing"},
		{"list_packs", nil, "GET", "/api/v1/packs"},
		{"list_pack_assignments", map[string]any{"pack_id": "core.disk"}, "GET", "/api/v1/pack-assignments?pack_id=core.disk"},
		{"get_effective_packs", map[string]any{"device_id": "11111111-1111-1111-1111-111111111111"},
			"GET", "/api/v1/devices/11111111-1111-1111-1111-111111111111/effective-packs"},
		{"get_alert_knowledge", map[string]any{"alert_id": "33333333-3333-3333-3333-333333333333"},
			"GET", "/api/v1/alerts/33333333-3333-3333-3333-333333333333/knowledge"},
		{"create_pack_assignment", map[string]any{"pack_id": "core.disk", "scope_type": "tenant"}, "POST", "/api/v1/pack-assignments"},
		{"run_pack_report", map[string]any{"pack_id": "core.agent", "report_id": "availability", "scope": "customer",
			"scope_id": "22222222-2222-2222-2222-222222222222", "from": "2026-11-01"},
			"GET", "/api/v1/packs/core.agent/reports/availability?from=2026-11-01&scope=customer&scope_id=22222222-2222-2222-2222-222222222222"},
		{"get_rule_history", map[string]any{"device_id": "11111111-1111-1111-1111-111111111111", "pack_id": "core.disk", "rule_id": "usage", "instance": "/"},
			"GET", "/api/v1/devices/11111111-1111-1111-1111-111111111111/rule-history?instance=%2F&pack_id=core.disk&rule_id=usage"},
		{"list_pack_reports", nil, "GET", "/api/v1/pack-reports"},
		{"update_pack_assignment", map[string]any{"assignment_id": "44444444-4444-4444-4444-444444444444", "scope_type": "tenant"},
			"PUT", "/api/v1/pack-assignments/44444444-4444-4444-4444-444444444444"},
	}
	for _, c := range cases {
		tl := findTool(t, c.tool)
		method, path, _, err := tl.build(c.args)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.tool, err)
			continue
		}
		if method != c.wantMethod || path != c.wantPath {
			t.Errorf("%s: got %s %s, want %s %s", c.tool, method, path, c.wantMethod, c.wantPath)
		}
	}
}

func TestAssistantToolRejectsBadUUID(t *testing.T) {
	tl := findTool(t, "get_device")
	if _, _, _, err := tl.build(map[string]any{"device_id": "not-a-uuid"}); err == nil {
		t.Error("expected error for non-UUID device_id")
	}
	if _, _, _, err := tl.build(map[string]any{}); err == nil {
		t.Error("expected error for missing device_id")
	}
}

func TestAssistantDispatchBuildsBody(t *testing.T) {
	tl := findTool(t, "dispatch_script")
	method, path, body, err := tl.build(map[string]any{
		"script_id":  "44444444-4444-4444-4444-444444444444",
		"device_id":  "55555555-5555-5555-5555-555555555555",
		"timeout_s":  float64(600),
		"parameters": map[string]any{"key": "val"},
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if method != "POST" || path != "/api/v1/scripts/44444444-4444-4444-4444-444444444444/dispatch" {
		t.Fatalf("got %s %s", method, path)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body not JSON: %s", body)
	}
	if got["device_id"] != "55555555-5555-5555-5555-555555555555" {
		t.Errorf("device_id missing: %v", got)
	}
	if got["timeout_s"] != float64(600) {
		t.Errorf("timeout_s missing: %v", got)
	}
}

func TestAssistantToolsAreUniqueAndValid(t *testing.T) {
	seen := map[string]bool{}
	for _, tl := range assistantTools() {
		name := tl.def.name
		if name == "" {
			t.Error("tool with empty name")
		}
		if seen[name] {
			t.Errorf("duplicate tool name %q", name)
		}
		seen[name] = true
		if tl.build == nil {
			t.Errorf("tool %q has no build function", name)
		}
	}
}

func TestAssistantCreateScriptBuildsBody(t *testing.T) {
	tl := findTool(t, "create_script")
	method, path, body, err := tl.build(map[string]any{
		"name":     "docker logs",
		"language": "bash",
		"body":     "docker logs --tail 200 \"$RMM_PARAM_container\"",
		"parameters": []any{
			map[string]any{"name": "container", "required": true},
		},
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if method != "POST" || path != "/api/v1/scripts" {
		t.Fatalf("got %s %s", method, path)
	}
	var got scriptBody
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body not JSON: %s", body)
	}
	if msg := got.validate(); msg != "" {
		t.Errorf("body fails API validation: %s (%s)", msg, body)
	}
	if got.Name != "docker logs" || got.Language != "bash" {
		t.Errorf("unexpected body: %s", body)
	}
}

func TestAssistantUpdateScriptBuildsPath(t *testing.T) {
	tl := findTool(t, "update_script")
	method, path, _, err := tl.build(map[string]any{
		"script_id": "66666666-6666-6666-6666-666666666666",
		"name":      "x", "language": "bash", "body": "echo hi",
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if method != "PATCH" || path != "/api/v1/scripts/66666666-6666-6666-6666-666666666666" {
		t.Fatalf("got %s %s", method, path)
	}
	if _, _, _, err := tl.build(map[string]any{"name": "x"}); err == nil {
		t.Error("expected error without script_id")
	}
	if _, _, _, err := findTool(t, "create_script").build(map[string]any{"parameters": "nope"}); err == nil {
		t.Error("expected error for non-array parameters")
	}
}

func TestJobPendingResultStopsSecondPoll(t *testing.T) {
	polls := map[string]int{}
	msg, isErr, handled := jobPendingResult(polls, "j1", "running")
	if !handled || isErr {
		t.Fatalf("first poll: handled=%v isErr=%v", handled, isErr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(msg), &got); err != nil || got["finished"] != false {
		t.Fatalf("first poll result: %s", msg)
	}
	msg, isErr, handled = jobPendingResult(polls, "j1", "running")
	if !handled || !isErr {
		t.Fatalf("second poll should be a stop error, got handled=%v isErr=%v", handled, isErr)
	}
	if _, _, _ = jobPendingResult(polls, "j2", "sent"); polls["j2"] != 1 {
		t.Error("polls should be tracked per job")
	}
}

func TestJobTerminal(t *testing.T) {
	for _, s := range []string{"succeeded", "failed", "timed_out", "expired"} {
		if !jobTerminal(s) {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []string{"pending", "sent", "running"} {
		if jobTerminal(s) {
			t.Errorf("%s should not be terminal", s)
		}
	}
}

func TestAuditIPRejectsNonAddresses(t *testing.T) {
	cases := map[string]string{"10.0.0.5": "10.0.0.5", "::1": "::1", "assistant": "", "": ""}
	for in, want := range cases {
		ctx := context.WithValue(context.Background(), ctxIP, in)
		if got := auditIP(ctx); got != want {
			t.Errorf("auditIP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAssistantPackAssignmentBody(t *testing.T) {
	tl := findTool(t, "create_pack_assignment")
	_, _, body, err := tl.build(map[string]any{
		"pack_id": "core.disk", "scope_type": "tag", "scope_tag": "server", "unexpected": "dropped",
		"overrides": map[string]any{"usage": map[string]any{"thresholds": map[string]any{"critical": 90}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["pack_id"] != "core.disk" || got["scope_tag"] != "server" || got["overrides"] == nil {
		t.Fatalf("body %s", body)
	}
	if _, ok := got["unexpected"]; ok {
		t.Fatalf("unknown argument passed through: %s", body)
	}
	if _, _, _, err := tl.build(map[string]any{"scope_type": "tenant"}); err == nil {
		t.Fatal("missing pack_id must be an error")
	}
	if _, _, _, err := tl.build(map[string]any{"pack_id": "core.disk", "scope_type": "site", "scope_id": "x"}); err == nil {
		t.Fatal("bad scope_id must be an error")
	}
}

func TestAssistantPackReportRejectsBadIDs(t *testing.T) {
	tl := findTool(t, "run_pack_report")
	for _, a := range []map[string]any{
		{"pack_id": "../users", "report_id": "x"},
		{"pack_id": "core.disk", "report_id": "../../users"},
	} {
		if _, _, _, err := tl.build(a); err == nil {
			t.Errorf("%v accepted", a)
		}
	}
}

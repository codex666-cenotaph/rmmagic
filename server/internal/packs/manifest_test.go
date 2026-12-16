package packs

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestBuiltinPacksLoad(t *testing.T) {
	reg := Builtin()
	want := []string{CoreAgent, CoreOS, CoreCPU, CoreMemory, CoreDisk, CoreHardware, CoreDocker, CoreKubernetes}
	got := reg.List()
	if len(got) != len(want) {
		t.Fatalf("built-in packs: got %d, want %d", len(got), len(want))
	}
	// List order: the fixed device children first, then by name.
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("List()[%d] = %s, want %s", i, got[i].ID, id)
		}
		if !got[i].Builtin() || got[i].HasScripts() {
			t.Errorf("%s: builtin=%v scripts=%v", id, got[i].Builtin(), got[i].HasScripts())
		}
		for _, r := range got[i].Rules {
			if strings.TrimSpace(r.Knowledge) == "" {
				t.Errorf("%s/%s has no knowledge", id, r.ID)
			}
		}
	}
	// Every legacy rule type has a home.
	for rt, lr := range LegacyRules {
		p, ok := reg.Get(lr.PackID)
		if !ok || p.Rule(lr.RuleID) == nil {
			t.Errorf("legacy %s -> %s/%s does not exist", rt, lr.PackID, lr.RuleID)
		}
	}
}

func readExample(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/example.sqlserver.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseExample(t *testing.T) {
	p, err := Parse(readExample(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Builtin() || !p.HasScripts() || len(p.Reports) != 1 {
		t.Fatalf("builtin=%v scripts=%v reports=%d", p.Builtin(), p.HasScripts(), len(p.Reports))
	}
	// Export = marshal; re-import gives the same pack and digest.
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Parse(out)
	if err != nil {
		t.Fatalf("re-import of export: %v", err)
	}
	if p.Digest() != p2.Digest() {
		t.Fatal("digest changed across export/import")
	}
	reg, err := Builtin().With(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("example.sqlserver"); !ok {
		t.Fatal("imported pack missing from registry")
	}
	if _, ok := Builtin().Get("example.sqlserver"); ok {
		t.Fatal("With must not modify the built-in registry")
	}
	if _, err := reg.With(p); err == nil {
		t.Fatal("duplicate import accepted")
	}
}

// mutate applies a JSON edit to the example manifest.
func mutate(t *testing.T, edit func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(readExample(t), &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	b, _ := json.Marshal(m)
	return b
}

func rule(m map[string]any, i int) map[string]any {
	return m["rules"].([]any)[i].(map[string]any)
}

func monitor(m map[string]any, i int) map[string]any {
	return m["monitors"].([]any)[i].(map[string]any)
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name string
		edit func(m map[string]any)
		want string
	}{
		{"unknown field", func(m map[string]any) { m["colour"] = "red" }, "unknown field"},
		{"format version", func(m map[string]any) { m["format_version"] = 2 }, "format_version"},
		{"core prefix", func(m map[string]any) { m["id"] = "core.sql" }, "reserved"},
		{"bad id", func(m map[string]any) { m["id"] = "SQL" }, "id must"},
		{"single segment id", func(m map[string]any) { m["id"] = "sql" }, "id must"},
		{"bad version", func(m map[string]any) { m["version"] = "1.2" }, "semantic"},
		{"app under device", func(m map[string]any) { m["parent"] = "device" }, "parent os"},
		{"agent kind imported", func(m map[string]any) { m["kind"] = "agent"; m["parent"] = "device" }, "reserved"},
		{"no probes", func(m map[string]any) { m["detection"] = map[string]any{"probes": []any{}} }, "probes"},
		{"probe extra field", func(m map[string]any) {
			m["detection"] = map[string]any{"probes": []any{map[string]any{"type": "always", "name": "x"}}}
		}, "no fields"},
		{"unknown builtin monitor", func(m map[string]any) { monitor(m, 0)["builtin"] = "stats.gpu" }, "unknown builtin"},
		{"builtin with values", func(m map[string]any) {
			monitor(m, 0)["values"] = []any{map[string]any{"name": "x", "type": "number"}}
		}, "take no"},
		{"wrong source for catalogue", func(m map[string]any) { monitor(m, 0)["source"] = "server" }, "has source"},
		{"script without interval", func(m map[string]any) { delete(monitor(m, 1), "interval_s") }, "interval_s"},
		{"script bad language", func(m map[string]any) {
			monitor(m, 1)["scripts"].([]any)[0].(map[string]any)["language"] = "ruby"
		}, "language"},
		{"duplicate rule", func(m map[string]any) { rule(m, 2)["id"] = "log_usage"; rule(m, 1)["id"] = "log_usage" }, "duplicate"},
		{"threshold unknown value", func(m map[string]any) { rule(m, 2)["value"] = "nope" }, "no value"},
		{"string with >=", func(m map[string]any) { rule(m, 1)["operator"] = ">=" }, "string values"},
		{"number threshold for string", func(m map[string]any) { rule(m, 1)["critical"] = 3 }, "must be a string"},
		{"no levels", func(m map[string]any) { delete(rule(m, 2), "warning"); delete(rule(m, 2), "critical") }, "required"},
		{"warning above critical", func(m map[string]any) { rule(m, 2)["warning"] = 99 }, "above critical"},
		{"out of bounds", func(m map[string]any) { rule(m, 2)["critical"] = 120 }, "within"},
		{"evaluator on wrong monitor", func(m map[string]any) { rule(m, 0)["monitor"] = "databases" }, "needs a services monitor"},
		{"builtin with thresholds", func(m map[string]any) { rule(m, 0)["warning"] = 1 }, "take no"},
		{"bad builtin params", func(m map[string]any) {
			rule(m, 0)["params"] = map[string]any{"services": []any{"x"}, "severity": "page-me"}
		}, "severity"},
		{"unknown builtin param", func(m map[string]any) {
			rule(m, 0)["params"] = map[string]any{"servics": []any{"x"}}
		}, "unknown field"},
		{"instances on pack-level monitor", func(m map[string]any) {
			delete(monitor(m, 1), "instances")
			rule(m, 2)["params"] = map[string]any{"instances": []any{"master"}}
		}, "instances needs"},
		{"report without id", func(m map[string]any) { m["reports"] = []any{map[string]any{"name": "x"}} }, "reports"},
	}
	for _, c := range cases {
		_, err := Parse(mutate(t, c.edit))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want containing %q", c.name, err, c.want)
		}
	}
}

func TestBuiltinPrefixRequired(t *testing.T) {
	p, err := decode(mutate(t, func(m map[string]any) {}))
	if err != nil {
		t.Fatal(err)
	}
	p.builtin = true
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "prefix") {
		t.Fatalf("built-in without core. prefix: %v", err)
	}
}

func TestParseScriptOutput(t *testing.T) {
	p, err := Parse(readExample(t))
	if err != nil {
		t.Fatal(err)
	}
	m := p.Monitor("databases")
	good := `{"instances":[{"name":"master","values":{"state":"ONLINE","log_used_pct":12}},{"name":"shop","values":{"state":"SUSPECT"}}]}`
	out, err := ParseScriptOutput(m, []byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Instances) != 2 || out.Instances[0].Values["log_used_pct"].Num != 12 || out.Instances[1].Values["state"].Str != "SUSPECT" {
		t.Fatalf("parsed %+v", out)
	}
	bad := map[string]string{
		"not json":         `HEALTH=ok`,
		"undeclared value": `{"values":{"qps":1}}`,
		"wrong type":       `{"instances":[{"name":"a","values":{"state":3}}]}`,
		"duplicate":        `{"instances":[{"name":"a","values":{}},{"name":"a","values":{}}]}`,
		"empty name":       `{"instances":[{"name":"","values":{}}]}`,
		"bool value":       `{"instances":[{"name":"a","values":{"state":true}}]}`,
	}
	for name, s := range bad {
		if _, err := ParseScriptOutput(m, []byte(s)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseScriptOutput(p.Monitor("services"), []byte(good)); err == nil {
		t.Error("builtin monitor accepted script output")
	}
}

func TestWorst(t *testing.T) {
	cases := []struct {
		in   []State
		want State
	}{
		{nil, StateNone},
		{[]State{StateNone}, StateNone},
		{[]State{StateHealthy, StateNone}, StateHealthy},
		{[]State{StateHealthy, StateUnknown}, StateUnknown},
		{[]State{StateWarning, StateUnknown}, StateWarning},
		{[]State{StateWarning, StateCritical, StateHealthy}, StateCritical},
	}
	for _, c := range cases {
		if got := Worst(c.in...); got != c.want {
			t.Errorf("Worst(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// The digest must not depend on how the free-form parts (params,
// reports) are spelled: Postgres jsonb reorders keys and rewrites
// numbers, and a stored pack must keep the digest it was approved at.
func TestDigestIgnoresRawJSONSpelling(t *testing.T) {
	const a = `{"format_version":1,"id":"acme.ntp","name":"NTP","version":"1.0.0","kind":"app","parent":"os",
		"detection":{"probes":[{"type":"service","name":"chronyd"}]},
		"monitors":[{"id":"services","source":"builtin","builtin":"services"}],
		"rules":[{"id":"chrony","name":"chrony","kind":"builtin","evaluator":"service_state","monitor":"services",
		          "params":{"severity":"critical","services":["chronyd"]}}],
		"reports":[{"name":"Inventory","id":"inv","sections":[{"type":"current_state","limit":100}]}]}`
	const b = `{"format_version":1,"id":"acme.ntp","name":"NTP","version":"1.0.0","kind":"app","parent":"os",
		"detection":{"probes":[{"type":"service","name":"chronyd"}]},
		"monitors":[{"id":"services","source":"builtin","builtin":"services"}],
		"rules":[{"id":"chrony","name":"chrony","kind":"builtin","evaluator":"service_state","monitor":"services",
		          "params":{"services":["chronyd"], "severity":"critical"}}],
		"reports":[{"id":"inv","sections":[{"limit":100,"type":"current_state"}],"name":"Inventory"}]}`
	pa, err := Parse([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	pb, err := Parse([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	if pa.Digest() != pb.Digest() {
		t.Fatal("digest depends on key order or number spelling of raw parts")
	}
	c := strings.Replace(b, `"critical"`, `"warning"`, 1)
	pc, err := Parse([]byte(c))
	if err != nil {
		t.Fatal(err)
	}
	if pc.Digest() == pb.Digest() {
		t.Fatal("a changed param must change the digest")
	}
}

// A built-in pack exported as an example is refused on import because of
// the reserved prefix, and imports once it is given its own id.
func TestBuiltinExportNeedsNewID(t *testing.T) {
	for _, p := range Builtin().List() {
		out, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(out); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("%s: import of a built-in export: %v", p.ID, err)
		}
		if p.Kind == KindAgent || p.ID == CoreOS {
			continue // agent kind and the OS root are reserved as such
		}
		renamed := strings.Replace(string(out), `"id": "`+p.ID+`"`, `"id": "acme.`+strings.TrimPrefix(p.ID, BuiltinPrefix)+`"`, 1)
		if _, err := Parse([]byte(renamed)); err != nil {
			t.Fatalf("%s re-identified: %v", p.ID, err)
		}
	}
}

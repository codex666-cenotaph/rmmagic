package packs

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

const scriptPack = `{"format_version":1,"id":"acme.queue","name":"Queue","version":"1.0.0","kind":"app","parent":"os",
 "detection":{"match":"all","probes":[{"type":"os","os":["linux","windows"]},
   {"type":"file","path":"/etc/queue.conf"},
   {"type":"script","scripts":[{"os":"windows","language":"powershell","body":"exit 0"}]}]},
 "monitors":[
   {"id":"depth","name":"Queue depth","source":"script","interval_s":120,"timeout_s":30,
    "values":[{"name":"depth","type":"number"}],
    "scripts":[{"os":"linux","language":"bash","body":"echo '{\"values\":{\"depth\":3}}'"},
               {"os":"windows","language":"powershell","body":"'{\"values\":{\"depth\":3}}'"}]},
   {"id":"unused","source":"script","interval_s":60,"timeout_s":10,"values":[{"name":"x","type":"number"}],
    "scripts":[{"os":"linux","language":"bash","body":"echo '{}'"}]},
   {"id":"svc","source":"builtin","builtin":"services"}],
 "rules":[
   {"id":"depth","name":"Queue depth","kind":"threshold","monitor":"depth","value":"depth","operator":">=","warning":10,"critical":100},
   {"id":"off","name":"Unused","kind":"threshold","monitor":"unused","value":"x","operator":">=","critical":1,"enabled":false}]}`

func mustParse(t *testing.T, raw string) *Pack {
	t.Helper()
	p, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// AgentPacks delivers only what the agent of this OS runs: every probe,
// script bodies for this OS only, and the script monitors enabled rules
// read.
func TestAgentPacks(t *testing.T) {
	p := mustParse(t, scriptPack)
	reg, err := Builtin().With(p)
	if err != nil {
		t.Fatal(err)
	}
	eff := Merge(reg, []ScopedAssignment{assign("acme.queue", 0, nil), assign(CoreCPU, 0, nil)})
	got := AgentPacks(eff, "linux")
	if len(got) != 1 || got[0].PackID != "acme.queue" || got[0].Digest != p.Digest() || got[0].Match != "all" {
		t.Fatalf("packs: %+v", got)
	}
	bp := got[0]
	if len(bp.Probes) != 3 || bp.Probes[2].Script != nil || bp.Probes[1].Path != "/etc/queue.conf" {
		t.Fatalf("probes: %+v", bp.Probes)
	}
	if len(bp.Monitors) != 1 || bp.Monitors[0].MonitorID != "depth" || bp.Monitors[0].Script.Language != "bash" ||
		bp.Monitors[0].IntervalS != 120 || bp.Monitors[0].TimeoutS != 30 {
		t.Fatalf("monitors: %+v", bp.Monitors)
	}
	win := AgentPacks(eff, "windows")[0]
	if win.Probes[2].Script == nil || win.Monitors[0].Script.Language != "powershell" {
		t.Fatalf("windows: %+v", win)
	}
	// A darwin device: no script for it, but the file probe still needs
	// the agent, so the pack is delivered without monitors.
	if mac := AgentPacks(eff, "darwin"); len(mac) != 1 || len(mac[0].Monitors) != 0 {
		t.Fatalf("darwin: %+v", mac)
	}
	// Enabling the unused rule delivers its monitor.
	on := true
	eff = Merge(reg, []ScopedAssignment{assign("acme.queue", 0, map[string]Override{"off": {Enabled: &on}})})
	if m := AgentPacks(eff, "linux")[0].Monitors; len(m) != 2 {
		t.Fatalf("enabled rule: %+v", m)
	}
	// Built-in packs need nothing from the agent.
	if out := AgentPacks(Merge(Builtin(), allCore()), "linux"); len(out) != 0 {
		t.Fatalf("built-in: %+v", out)
	}
	// What is delivered is a valid bundle.
	pl := packbundle.Payload{Packs: AgentPacks(eff, "linux")}
	if err := pl.Validate(); err != nil {
		t.Fatal(err)
	}
	if !NeedsAgent(p) || NeedsAgent(Builtin().List()[0]) {
		t.Fatal("NeedsAgent")
	}
}

func TestRegistryProbeValidation(t *testing.T) {
	base := strings.Replace(scriptPack, `{"type":"file","path":"/etc/queue.conf"}`, `%s`, 1)
	for probe, ok := range map[string]bool{
		`{"type":"registry","key":"HKLM\\SOFTWARE\\Acme"}`:                                true,
		`{"type":"registry","key":"HKEY_LOCAL_MACHINE\\SOFTWARE\\Acme","value":"Ver"}`:    true,
		`{"type":"registry","key":"HKLM\\SOFTWARE\\Acme","value":"Ver","match":"^15\\."}`: true,
		`{"type":"registry","key":"HKLM\\SOFTWARE\\Acme","match":"x"}`:                    false,
		`{"type":"registry","key":"HKLM\\SOFTWARE\\Acme","value":"Ver","match":"("}`:      false,
		`{"type":"registry","key":"HKCU\\Software\\Acme"}`:                                false,
		`{"type":"registry","key":"HKLM"}`:                                                false,
		`{"type":"file","path":"/x","match":"y"}`:                                         false,
	} {
		_, err := Parse([]byte(strings.Replace(base, "%s", probe, 1)))
		if (err == nil) != ok {
			t.Errorf("%s: err=%v, want ok=%v", probe, err, ok)
		}
	}
}

// A failed or missing script run is unknown with a message saying why;
// a stale one is unknown; a current one is judged.
func TestScriptMonitorStates(t *testing.T) {
	p := mustParse(t, scriptPack)
	reg, _ := Builtin().With(p)
	eff := Merge(reg, []ScopedAssignment{assign("acme.queue", 0, nil)})
	id := uuid.New()
	st := healthyState(id)
	st.Detections = map[string]bool{ProbeKey("acme.queue", 1): true, ProbeKey("acme.queue", 2): true}
	depth := func(st DeviceState) RuleResult {
		for _, r := range Evaluate(testNow, eff, st).Rules {
			if r.RuleID == "depth" && r.Instance == "" {
				return r
			}
		}
		t.Fatal("no depth rule")
		return RuleResult{}
	}
	if r := depth(st); r.State != StateUnknown || r.Evaluated || !strings.Contains(r.Message, "not reported") {
		t.Fatalf("no result: %+v", r)
	}
	st.ScriptResults = map[string]ScriptResult{MonitorKey("acme.queue", "depth"): {CollectedAt: testNow.Add(-time.Minute), Error: "exit code 2"}}
	if r := depth(st); r.State != StateUnknown || r.Evaluated || r.Message != "script failed: exit code 2" {
		t.Fatalf("failed: %+v", r)
	}
	out, err := ParseScriptOutput(p.Monitor("depth"), []byte(`{"values":{"depth":150}}`))
	if err != nil {
		t.Fatal(err)
	}
	st.ScriptResults[MonitorKey("acme.queue", "depth")] = ScriptResult{CollectedAt: testNow.Add(-7 * time.Minute), Output: out}
	if r := depth(st); r.State != StateUnknown || !strings.Contains(r.Message, "older than") {
		t.Fatalf("stale: %+v", r)
	}
	st.ScriptResults[MonitorKey("acme.queue", "depth")] = ScriptResult{CollectedAt: testNow.Add(-time.Minute), Output: out}
	res := Evaluate(testNow, eff, st)
	if r := depth(st); r.State != StateCritical || !r.Evaluated {
		t.Fatalf("current: %+v", r)
	}
	if len(res.Findings) != 1 || res.Findings[0].Severity != SeverityCritical {
		t.Fatalf("findings: %+v", res.Findings)
	}
	// Detection: the agent-side file probe unreported -> unknown, no tree node.
	delete(st.Detections, ProbeKey("acme.queue", 1))
	if res := Evaluate(testNow, eff, st); res.Detections["acme.queue"] != DetectUnknown || len(res.Findings) != 0 {
		t.Fatalf("detection unknown: %+v", res.Detections)
	}
}

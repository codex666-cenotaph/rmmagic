package packs

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/alerts"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

// These tests prove the conversion from monitoring policies to pack
// assignments changes nothing in alerting: for random policy sets and
// device states, the old alerts.Merge + alerts.Evaluate and the new
// Merge + Evaluate on the converted assignments fire the same
// conditions (mapped dedup key, severity, message, attribution,
// channels), agree on which open alerts may resolve, and agree on which
// rules are configured ("rule removed" closes). When the alerts package
// is removed, this file goes with it.

func TestLegacyAssignmentID(t *testing.T) {
	policy := uuid.MustParse("3f1c1d5e-9a43-4f0e-8a51-2b7d0c4e6a10")
	got := LegacyAssignmentID(policy, CoreCPU)
	// md5(policy_id::text || ':' || pack_id)::uuid in Postgres.
	sum := md5.Sum([]byte("3f1c1d5e-9a43-4f0e-8a51-2b7d0c4e6a10:core.cpu"))
	want := uuid.MustParse(hex.EncodeToString(sum[:]))
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if LegacyAssignmentID(policy, CoreMemory) == got {
		t.Fatal("ids must differ per pack")
	}
}

func TestConvertLegacyAlert(t *testing.T) {
	d := "3f1c1d5e-9a43-4f0e-8a51-2b7d0c4e6a10"
	cases := []struct {
		ruleType, key string
		want          LegacyAlert
		ok            bool
	}{
		{"cpu_pct", d + ":cpu_pct", LegacyAlert{CoreCPU, "usage", "", d + ":core.cpu/usage"}, true},
		{"mem_pct", d + ":mem_pct", LegacyAlert{CoreMemory, "usage", "", d + ":core.memory/usage"}, true},
		{"offline", d + ":offline", LegacyAlert{CoreAgent, "offline", "", d + ":core.agent/offline"}, true},
		{"disk_pct", d + ":disk_pct:/var/lib", LegacyAlert{CoreDisk, "usage", "/var/lib", d + ":core.disk/usage:/var/lib"}, true},
		{"disk_pct", d + ":disk_pct:C:\\", LegacyAlert{CoreDisk, "usage", "C:\\", d + ":core.disk/usage:C:\\"}, true},
		{"service_down", d + ":service_down:nginx.service", LegacyAlert{CoreOS, "service_down", "nginx.service", d + ":core.os/service_down:nginx.service"}, true},
		{"docker", d + ":docker:daemon", LegacyAlert{CoreDocker, "health", "", d + ":core.docker/health:daemon"}, true},
		{"docker", d + ":docker:container:web", LegacyAlert{CoreDocker, "health", "web", d + ":core.docker/health:container:web"}, true},
		{"kubernetes", d + ":kubernetes:node:w1", LegacyAlert{CoreKubernetes, "health", "w1", d + ":core.kubernetes/health:node:w1"}, true},
		{"kubernetes", d + ":kubernetes:pod:shop/api", LegacyAlert{CoreKubernetes, "health", "", d + ":core.kubernetes/health:pod:shop/api"}, true},
		{"kubernetes", d + ":kubernetes:api", LegacyAlert{CoreKubernetes, "health", "", d + ":core.kubernetes/health:api"}, true},
		{"hardware", d + ":hardware:component:fan:Fan 3", LegacyAlert{CoreHardware, "health", "fan:Fan 3", d + ":core.hardware/health:component:fan:Fan 3"}, true},
		{"hardware", d + ":hardware:iml:12", LegacyAlert{CoreHardware, "health", "", d + ":core.hardware/health:iml:12"}, true},
		{"hardware", d + ":hardware:stale", LegacyAlert{CoreHardware, "health", "", d + ":core.hardware/health:stale"}, true},
		{"cloud_vip", d + ":cloud_vip:x", LegacyAlert{}, false},
		{"cpu_pct", d + ":mem_pct", LegacyAlert{}, false},
		{"cpu_pct", "not-a-uuid:cpu_pct", LegacyAlert{}, false},
		{"disk_pct", d + ":disk_pct:", LegacyAlert{}, false},
	}
	for _, c := range cases {
		got, ok := ConvertLegacyAlert(c.ruleType, c.key)
		if ok != c.ok || got != c.want {
			t.Errorf("%s %s: got %+v %v, want %+v %v", c.ruleType, c.key, got, ok, c.want, c.ok)
		}
	}
}

func TestConvertLegacyRules(t *testing.T) {
	raw := `{"cpu_pct":{"threshold":95,"severity":"critical"},"mem_pct":{"threshold":90},
	 "disk_pct":{"threshold":80,"mounts":["/"]},"offline":{"after_s":300},
	 "service_down":{"services":["nginx.service"]},"docker":{"ignore":["x"]},
	 "kubernetes":{"restart_threshold":5},"hardware":{"iml":true},"unknown_future_rule":{}}`
	got, err := ConvertLegacyRules(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, a := range got {
		ids = append(ids, a.PackID)
		p, _ := Builtin().Get(a.PackID)
		if err := ValidateOverrides(p, a.Overrides); err != nil {
			t.Errorf("%s: converted overrides invalid: %v", a.PackID, err)
		}
	}
	want := []string{CoreAgent, CoreOS, CoreCPU, CoreMemory, CoreDisk, CoreHardware, CoreDocker, CoreKubernetes}
	if !slices.Equal(ids, want) {
		t.Fatalf("packs %v, want %v", ids, want)
	}
	cpu := got[2].Overrides["usage"]
	if cpu.Thresholds.Warning != nil || cpu.Thresholds.Critical.Num != 95 || !*cpu.Enabled {
		t.Fatalf("cpu: critical-only expected, got %+v", cpu.Thresholds)
	}
	mem := got[3].Overrides["usage"]
	if mem.Thresholds.Critical != nil || mem.Thresholds.Warning.Num != 90 {
		t.Fatalf("mem: warning-only expected (severity unset), got %+v", mem.Thresholds)
	}
	if s := string(got[4].Overrides["usage"].Params); s != `{"instances":["/"]}` {
		t.Fatalf("disk params %s", s)
	}
	if s := string(got[6].Overrides["health"].Params); s != `{"containers":[],"ignore":["x"],"severity":"warning"}` {
		t.Fatalf("docker params %s", s)
	}
	if _, err := ConvertLegacyRules(json.RawMessage(`{"cpu_pct":"high"}`)); err == nil {
		t.Fatal("undecodable rules must be an error")
	}
	if got, err := ConvertLegacyRules(json.RawMessage(`{"cpu_pct":null}`)); err != nil || len(got) != 0 {
		t.Fatalf("null rule: %v %v", got, err)
	}
}

// --- randomized equivalence ---

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.Intn(len(xs))] }

func randSeverity(r *rand.Rand) alerts.Severity {
	return pick(r, "", alerts.SeverityWarning, alerts.SeverityCritical)
}

func randRules(r *rand.Rand) alerts.Rules {
	var rules alerts.Rules
	coin := func() bool { return r.Intn(2) == 0 }
	if coin() {
		rules.CPUPct = &alerts.ThresholdRule{Threshold: pick[float64](r, 10, 50, 90, 95, 100, 33.3), Severity: randSeverity(r)}
	}
	if coin() {
		rules.MemPct = &alerts.ThresholdRule{Threshold: pick[float64](r, 10, 50, 90, 97.5, 100), Severity: randSeverity(r)}
	}
	if coin() {
		rules.DiskPct = &alerts.DiskRule{Threshold: pick[float64](r, 5, 50, 90), Severity: randSeverity(r),
			Mounts: pick(r, nil, []string{"/"}, []string{"/data", "/gone"}, []string{"C:\\"})}
	}
	if coin() {
		rules.Offline = &alerts.OfflineRule{AfterS: pick(r, 90, 300, 3600), Severity: randSeverity(r)}
	}
	if coin() {
		rules.ServiceDown = &alerts.ServiceRule{Severity: randSeverity(r),
			Services: pick(r, []string{"nginx.service"}, []string{"cron.service", "missing.service"}, []string{"nginx.service", "cron.service", "Spooler"})}
	}
	if coin() {
		rules.Docker = &alerts.DockerRule{Severity: randSeverity(r),
			Containers: pick(r, nil, []string{"batch", "api-*"}, []string{"web"}),
			Ignore:     pick(r, nil, []string{"noisy-*"}, []string{"db", "crashed"})}
	}
	if coin() {
		rules.Kubernetes = &alerts.KubernetesRule{Severity: randSeverity(r),
			Namespaces:       pick(r, nil, []string{"kube-*"}, []string{"shop"}),
			IgnoreNamespaces: pick(r, nil, []string{"ci"}),
			RestartThreshold: pick(r, 0, 5, 100)}
	}
	if coin() {
		rules.Hardware = &alerts.HardwareRule{Severity: randSeverity(r),
			MinHealth: pick(r, "", "warning", "critical"), Kinds: pick(r, nil, []string{"fan"}, []string{"temperature", "power_supply"}),
			Ignore: pick(r, nil, []string{"Temp *"}), IML: coin(), StaleAfterS: pick(r, 0, 600, 3600)}
	}
	return rules
}

func randState(t *testing.T, r *rand.Rand, id uuid.UUID, now time.Time) alerts.DeviceState {
	st := alerts.DeviceState{DeviceID: id, Hostname: "host-1"}
	// Offsets keep clear of minute boundaries so message rounding agrees.
	if seen := pick(r, -1, 10, 200, 7210, 400); seen >= 0 {
		ts := now.Add(-time.Duration(seen) * time.Second)
		st.LastSeenAt = &ts
	}
	st.HasRecentStats = r.Intn(4) > 0
	st.AvgCPUPct = pick[float64](r, 5, 50, 90, 95, 99.9, 100, 33.3)
	st.MemUsedPct = pick[float64](r, 5, 50, 90, 97.5, 100)
	st.Disks = []alerts.DiskUsage{
		{Mount: "/", Used: pick[int64](r, 3, 50, 93, 100), Total: 100},
		{Mount: "/data", Used: pick[int64](r, 1, 95), Total: 100},
		{Mount: "/proc", Used: 0, Total: 0},
		{Mount: "C:\\", Used: pick[int64](r, 10, 99), Total: 100},
	}
	st.ServicesFresh = r.Intn(4) > 0
	st.Services = map[string]string{"nginx.service": pick(r, "running", "failed"), "cron.service": pick(r, "running", "exited"), "Spooler": "running"}

	switch r.Intn(4) {
	case 0: // never discovered
	case 1:
		st.Software.Evaluated = map[string]bool{"docker": true, "kubernetes": true}
		st.Software.Installed = map[string]bool{}
	default:
		st.Software.Evaluated = map[string]bool{"docker": true, "kubernetes": true}
		st.Software.Installed = map[string]bool{"docker": r.Intn(3) > 0, "kubernetes": r.Intn(3) > 0}
	}
	if st.Software.Installed["docker"] || (st.Software.Evaluated == nil && r.Intn(2) == 0) {
		switch r.Intn(3) {
		case 0:
			st.Software.Docker = &alerts.MonitorState[alerts.DockerData]{Data: mustJSON[alerts.DockerData](t, dockerFixture)}
		case 1:
			st.Software.Docker = &alerts.MonitorState[alerts.DockerData]{Error: "connection refused"}
		}
	}
	if st.Software.Installed["kubernetes"] || (st.Software.Evaluated == nil && r.Intn(2) == 0) {
		f, tr := false, true
		switch r.Intn(4) {
		case 0:
			st.Software.Kubernetes = &alerts.MonitorState[alerts.KubeData]{Data: mustJSON[alerts.KubeData](t, kubeFixture)}
		case 1:
			st.Software.Kubernetes = &alerts.MonitorState[alerts.KubeData]{Error: "refused", Data: alerts.KubeData{KubeletHealthy: &f, KubeletError: "refused"}}
		case 2:
			st.Software.Kubernetes = &alerts.MonitorState[alerts.KubeData]{Data: alerts.KubeData{KubeletHealthy: &tr, ClusterError: "connection refused"}}
		}
	}

	snap := hardware.Snapshot{
		Components: []hardware.Component{
			{Kind: "fan", Name: "Fan 1", Health: "OK", State: "Enabled"},
			{Kind: "fan", Name: "Fan 3", Health: pick(r, "OK", "Critical"), State: "Enabled", Reading: f64(0), Units: "%"},
			{Kind: "power_supply", Name: "PSU 2", Health: pick(r, "OK", "Warning"), State: "Enabled"},
			{Kind: "drive", Name: "Bay 4", Health: "Critical", State: "Absent"},
			{Kind: "temperature", Name: "Temp 30 Sys", Health: "Warning", Reading: f64(71), Units: "Cel"},
		},
		Events: []hardware.Event{
			{ID: "12", Severity: "Critical", Message: "Uncorrectable memory error"},
			{ID: "13", Severity: "Warning", Message: "Fan redundancy lost", Repaired: r.Intn(2) == 0},
		},
	}
	switch r.Intn(5) {
	case 0: // no BMC
	case 1:
		st.Hardware = &alerts.HardwareState{TargetName: "ilo", CollectedAt: now.Add(-20*time.Minute - 10*time.Second), Data: snap}
	case 2:
		st.Hardware = &alerts.HardwareState{TargetName: "ilo", CollectedAt: now.Add(-time.Minute), Error: "refused"}
	default:
		st.Hardware = &alerts.HardwareState{TargetName: "ilo", CollectedAt: now.Add(-time.Minute), Data: snap}
	}
	return st
}

// toPackState converts the alerts input into the packs input; the
// worker's evalState will build the latter directly.
func toPackState(t *testing.T, s alerts.DeviceState) DeviceState {
	out := DeviceState{
		DeviceID: s.DeviceID, Hostname: s.Hostname, LastSeenAt: s.LastSeenAt,
		HasRecentStats: s.HasRecentStats, AvgCPUPct: s.AvgCPUPct, MemUsedPct: s.MemUsedPct,
		ServicesFresh: s.ServicesFresh, Services: s.Services,
	}
	for _, d := range s.Disks {
		out.Disks = append(out.Disks, DiskUsage{Mount: d.Mount, Used: d.Used, Total: d.Total})
	}
	out.Software.Evaluated, out.Software.Installed = s.Software.Evaluated, s.Software.Installed
	if d := s.Software.Docker; d != nil {
		b, _ := json.Marshal(d.Data)
		out.Software.Docker = &MonitorState[DockerData]{Error: d.Error, Data: mustJSON[DockerData](t, string(b))}
	}
	if k := s.Software.Kubernetes; k != nil {
		b, _ := json.Marshal(k.Data)
		out.Software.Kubernetes = &MonitorState[KubeData]{Error: k.Error, Data: mustJSON[KubeData](t, string(b))}
	}
	if h := s.Hardware; h != nil {
		out.Hardware = &HardwareState{TargetName: h.TargetName, Error: h.Error, CollectedAt: h.CollectedAt, Data: h.Data}
	}
	return out
}

// legacyConfigured mirrors worker.ruleConfigured.
func legacyConfigured(eff alerts.Effective, rt string) bool {
	switch rt {
	case "cpu_pct":
		return eff.CPUPct != nil
	case "mem_pct":
		return eff.MemPct != nil
	case "disk_pct":
		return eff.DiskPct != nil
	case "offline":
		return eff.Offline != nil
	case "service_down":
		return eff.ServiceDown != nil
	case "docker":
		return eff.Docker != nil
	case "kubernetes":
		return eff.Kubernetes != nil
	case "hardware":
		return eff.Hardware != nil
	}
	return false
}

// openAlertCandidates: legacy conditions an alert could be open for.
var openAlertCandidates = map[string][]string{
	"cpu_pct": {""}, "mem_pct": {""}, "offline": {""},
	"disk_pct":     {"/", "/data", "/gone", "/proc", "C:\\"},
	"service_down": {"nginx.service", "cron.service", "missing.service", "Spooler", "removed.service"},
	"docker":       {"daemon", "container:db", "container:web", "container:api-*", "container:gone"},
	"kubernetes":   {"kubelet", "api", "node:w1", "node:cp1", "pod:shop/api-7d9", "pod:ci/job-x"},
	"hardware":     {"stale", "bmc", "component:fan:Fan 3", "component:power_supply:PSU 2", "component:temperature:Temp 30 Sys", "iml:12", "iml:13"},
}

type firedCond struct {
	Key, Severity, Message, Pack, Rule string
	Assignment                         uuid.UUID
	Channels                           string
}

func TestLegacyEquivalence(t *testing.T) {
	r := rand.New(rand.NewSource(20261215))
	now := testNow
	reg := Builtin()
	fired, resolvable := 0, 0
	for iter := 0; iter < 4000; iter++ {
		// A random policy set: 1-4 policies at random scopes.
		var oldPol []alerts.ScopedPolicy
		var newAsg []ScopedAssignment
		for n := 1 + r.Intn(4); n > 0; n-- {
			p := alerts.ScopedPolicy{ID: uuid.New(), ScopeRank: r.Intn(5), Rules: randRules(r)}
			if r.Intn(2) == 0 {
				p.ChannelIDs = []uuid.UUID{uuid.New()}
			}
			oldPol = append(oldPol, p)
			raw, _ := json.Marshal(p.Rules)
			conv, err := ConvertLegacyRules(raw)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range conv {
				newAsg = append(newAsg, ScopedAssignment{
					ID: LegacyAssignmentID(p.ID, a.PackID), PackID: a.PackID,
					ScopeRank: p.ScopeRank, Overrides: a.Overrides, ChannelIDs: p.ChannelIDs,
				})
			}
		}
		oldEff := alerts.Merge(oldPol)
		newEff := Merge(reg, newAsg)

		devID := uuid.New()
		ost := randState(t, r, devID, now)
		oldF, oldEval := alerts.Evaluate(now, oldEff, ost)
		res := Evaluate(now, newEff, toPackState(t, ost))

		ctx := func() string {
			b, _ := json.Marshal(oldPol)
			return fmt.Sprintf("iter %d\npolicies %s\nstate %+v", iter, b, ost)
		}

		// Same conditions fire, with the same severity, message,
		// attribution and channels.
		var want, got []firedCond
		for _, f := range oldF {
			la, ok := ConvertLegacyAlert(f.RuleType, f.DedupKey)
			if !ok {
				t.Fatalf("unmappable legacy finding %+v", f)
			}
			want = append(want, firedCond{la.DedupKey, string(f.Severity), f.Message, la.PackID, la.RuleID,
				LegacyAssignmentID(f.PolicyID, la.PackID), fmt.Sprint(f.ChannelIDs)})
		}
		for _, f := range res.Findings {
			got = append(got, firedCond{f.DedupKey, string(f.Severity), f.Message, f.PackID, f.RuleID,
				f.AssignmentID, fmt.Sprint(f.ChannelIDs)})
		}
		less := func(a, b firedCond) int {
			if a.Key < b.Key {
				return -1
			}
			if a.Key > b.Key {
				return 1
			}
			return 0
		}
		slices.SortFunc(want, less)
		slices.SortFunc(got, less)
		if !slices.Equal(want, got) {
			t.Fatalf("findings differ\n old %+v\n new %+v\n%s", want, got, ctx())
		}
		fired += len(got)

		// Same rules configured, same open alerts resolvable.
		for rt, extras := range openAlertCandidates {
			lr := LegacyRules[rt]
			if o, n := legacyConfigured(oldEff, rt), newEff.Configured(lr.PackID, lr.RuleID); o != n {
				t.Fatalf("%s configured: old %v new %v\n%s", rt, o, n, ctx())
			}
			for _, extra := range extras {
				key := alerts.DedupKey(devID, rt, extra)
				la, ok := ConvertLegacyAlert(rt, key)
				if !ok {
					t.Fatalf("cannot map %s %s", rt, key)
				}
				o := alerts.Resolvable(oldEval, rt, key)
				n := Resolvable(res.Evaluated, la.PackID, la.RuleID, la.DedupKey)
				if o != n {
					t.Fatalf("%s resolvable: old %v new %v (old evaluated %v, new %v)\n%s", key, o, n, oldEval, res.Evaluated, ctx())
				}
				if o {
					resolvable++
				}
			}
		}
	}
	// Guard against a generator that never exercises anything.
	if fired < 2000 || resolvable < 2000 {
		t.Fatalf("weak coverage: %d findings, %d resolvable checks", fired, resolvable)
	}
	t.Logf("compared %d fired conditions and %d resolvable alerts", fired, resolvable)
}

// The tree must never claim healthy what the old evaluator could not
// assess: every rule without current data is unknown.
func TestLegacyTreeUnknownWhenNotEvaluated(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for iter := 0; iter < 500; iter++ {
		var asg []ScopedAssignment
		raw, _ := json.Marshal(randRules(r))
		conv, _ := ConvertLegacyRules(raw)
		for _, a := range conv {
			asg = append(asg, ScopedAssignment{ID: uuid.New(), PackID: a.PackID, Overrides: a.Overrides})
		}
		st := toPackState(t, randState(t, r, uuid.New(), testNow))
		res := Evaluate(testNow, Merge(Builtin(), asg), st)
		for _, rr := range res.Rules {
			if !rr.Evaluated && rr.State != StateUnknown {
				t.Fatalf("%s/%s %q: not evaluated but %s", rr.PackID, rr.RuleID, rr.Instance, rr.State)
			}
			if rr.Instance == "" && rr.Evaluated && !Resolvable(res.Evaluated, rr.PackID, rr.RuleID, "") {
				// Partially evaluated rules list condition keys only.
				prefix := st.DeviceID.String() + ":" + RuleKey(rr.PackID, rr.RuleID) + ":"
				if !slices.ContainsFunc(res.Evaluated, func(k string) bool { return strings.HasPrefix(k, prefix) }) {
					t.Fatalf("%s/%s evaluated but nothing in the evaluated set", rr.PackID, rr.RuleID)
				}
			}
		}
	}
}

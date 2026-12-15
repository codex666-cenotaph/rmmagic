package packs

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// Tests of the policy -> pack conversion functions. The randomized
// equivalence proof against the removed alerts package lived here until
// the server switched to packs (commit 3d88ff5); the data migration is
// checked against these functions in
// api/packs_migration_integration_test.go.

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

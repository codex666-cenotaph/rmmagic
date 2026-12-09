package cloud

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestPlanFirewall(t *testing.T) {
	cid := uuid.New()
	p1 := store.CloudServer{ID: uuid.New(), ClusterID: &cid, PrivateAddress: "10.20.0.11"}
	p2 := store.CloudServer{ID: uuid.New(), ClusterID: &cid, PrivateAddress: "10.20.0.12"}
	node := store.CloudServer{ID: uuid.New(), ClusterID: &cid, PrivateAddress: "10.30.0.13"}
	tenants := []store.CloudTenant{
		{Status: "running", Ports: map[string]int{"NC_PORT": 8100, "OO_PORT": 8200, "DB_PORT": 13306}},
		{Status: "stopped", Ports: map[string]int{"NC_PORT": 8101}},
		{Status: "deprovisioned", Ports: map[string]int{"NC_PORT": 8102}},
	}
	cl := store.CloudCluster{ID: cid, ProxyVIP: "10.20.0.10", FirewallAllow: []string{"10.10.0.0/24"}}

	if p := PlanFirewall(&cl, []store.CloudServer{p1, p2}, node, tenants); p.Enabled || p.Hash() != "" {
		t.Fatalf("firewall planned while host_firewall is off: %+v", p)
	}
	if p := PlanFirewall(nil, nil, node, tenants); p.Enabled {
		t.Fatal("firewall planned outside a cluster")
	}

	cl.HostFirewall = true
	p := PlanFirewall(&cl, []store.CloudServer{p1, p2}, node, tenants)
	if got := joinInts(p.Ports); got != "8100 8101 8200 13306" {
		t.Errorf("ports %q", got)
	}
	if got := strings.Join(p.Allow, " "); got != "10.10.0.0/24 10.20.0.10 10.20.0.11 10.20.0.12" {
		t.Errorf("allow %q", got)
	}
	if p.VRRP || len(p.VRRPPeers) != 0 {
		t.Errorf("VRRP filtered on a node that isn't a proxy: %+v", p)
	}
	if p.Hash() == "" || p.Params()["ENABLED"] != "1" || p.Params()["CONFIG_HASH"] != p.Hash() {
		t.Errorf("params %v", p.Params())
	}

	// A proxy accepts VRRP only from the other proxy.
	pp := PlanFirewall(&cl, []store.CloudServer{p1, p2}, p1, nil)
	if !pp.VRRP || strings.Join(pp.VRRPPeers, " ") != "10.20.0.12" {
		t.Errorf("proxy VRRP peers %+v", pp)
	}
	if pp.Hash() == p.Hash() {
		t.Error("node and proxy share a firewall hash")
	}

	// Changes that matter change the hash.
	more := append([]store.CloudTenant{}, tenants...)
	more = append(more, store.CloudTenant{Status: "running", Ports: map[string]int{"NC_PORT": 8103}})
	if PlanFirewall(&cl, []store.CloudServer{p1, p2}, node, more).Hash() == p.Hash() {
		t.Error("a new tenant port didn't change the hash")
	}
}

func TestNormalizeFirewallAllow(t *testing.T) {
	got, err := NormalizeFirewallAllow([]string{" 10.10.0.7/24 ", "10.10.0.0/24", "fd00::1", "", "192.168.1.5"})
	if err != nil || strings.Join(got, " ") != "10.10.0.0/24 192.168.1.5 fd00::1" {
		t.Fatalf("got %v %v", got, err)
	}
	for _, bad := range []string{"host.lan", "10.0.0.0/33", "1.2.3.4; drop"} {
		if _, err := NormalizeFirewallAllow([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestFirewallSyncScript runs firewall_sync against a fake nft: the
// ruleset is checked before it is applied, lists only the tenant ports and
// allowed sources, filters VRRP on proxies, and is removed again when the
// cluster turns the firewall off.
func TestFirewallSyncScript(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "nft.log")
	stub := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
  "-c -f "*) [ -n "$FAIL_CHECK" ] && { echo "Error: bad ruleset"; exit 1; } ; exit 0 ;;
  "list table inet rmmagic") [ -f "` + bin + `/loaded" ] && exit 0; exit 1 ;;
  "-f "*) touch "` + bin + `/loaded"; exit 0 ;;
  "delete table inet rmmagic") rm -f "` + bin + `/loaded"; exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "nft"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CM_RW_PROBE", filepath.Join(t.TempDir(), "probe"))
	dir := filepath.Join(t.TempDir(), "etc")
	unit := filepath.Join(t.TempDir(), "rmmagic-firewall.service")
	t.Setenv("CM_FIREWALL_DIR", dir)
	t.Setenv("CM_FIREWALL_UNIT", unit)

	plan := FirewallPlan{Enabled: true, Ports: []int{8100, 8200}, Allow: []string{"10.20.0.11", "10.10.0.0/24", "fd00::5"},
		VRRP: true, VRRPPeers: []string{"10.20.0.12"}}
	out, err := runScript(t, ActionFirewallSync, plan.Params())
	if err != nil || !strings.Contains(out, "FIREWALL_SYNC_OK") {
		t.Fatalf("firewall_sync: %v\n%s", err, out)
	}
	if v, _ := firstValue(ParseOutput(out), "firewall_hash"); v != plan.Hash() {
		t.Errorf("firewall_hash %q, want %q", v, plan.Hash())
	}
	rules, _ := os.ReadFile(filepath.Join(dir, "firewall.nft"))
	for _, w := range []string{
		"add table inet rmmagic\ndelete table inet rmmagic\n",
		"elements = { 8100, 8200 }",
		"elements = { 10.10.0.0/24, 10.20.0.11 }",
		"elements = { fd00::5 }",
		"ct status dnat meta l4proto tcp ct original proto-dst @tenant_ports ip saddr @allow4 accept",
		"tcp dport @tenant_ports counter drop",
		"ip protocol vrrp ip saddr @vrrp4 accept",
		"elements = { 10.20.0.12 }",
	} {
		if !strings.Contains(string(rules), w) {
			t.Errorf("ruleset lacks %q:\n%s", w, rules)
		}
	}
	calls, _ := os.ReadFile(log)
	if c := string(calls); strings.Index(c, "-c -f") < 0 || strings.Index(c, "-c -f") > strings.Index(c, "\n-f ") {
		t.Errorf("ruleset applied without a check first:\n%s", c)
	}
	if u, _ := os.ReadFile(unit); !strings.Contains(string(u), "ExecStart=") || !strings.Contains(string(u), "firewall.nft") {
		t.Errorf("boot unit:\n%s", u)
	}

	// A ruleset that doesn't check leaves the running one alone.
	t.Setenv("FAIL_CHECK", "1")
	os.Remove(log)
	plan.Ports = []int{9999}
	if out, err := runScript(t, ActionFirewallSync, plan.Params()); err == nil || !strings.Contains(out, "does not load") {
		t.Fatalf("bad ruleset accepted: %v\n%s", err, out)
	}
	if calls, _ := os.ReadFile(log); strings.Contains(string(calls), "\n-f ") || strings.HasPrefix(string(calls), "-f ") {
		t.Errorf("bad ruleset applied:\n%s", calls)
	}
	if r, _ := os.ReadFile(filepath.Join(dir, "firewall.nft")); !strings.Contains(string(r), "8100") {
		t.Error("the applied ruleset was replaced by one that doesn't check")
	}
	t.Setenv("FAIL_CHECK", "")

	// Off: table, unit and rules go.
	out, err = runScript(t, ActionFirewallSync, FirewallPlan{}.Params())
	if err != nil || !strings.Contains(out, "FIREWALL_SYNC_OK") {
		t.Fatalf("firewall off: %v\n%s", err, out)
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Error("boot unit left behind")
	}
	if _, err := os.Stat(filepath.Join(bin, "loaded")); !os.IsNotExist(err) {
		t.Error("table not deleted")
	}
}

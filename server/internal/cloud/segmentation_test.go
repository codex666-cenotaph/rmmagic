package cloud

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testPlan() NetworkPlan {
	return NetworkPlan{
		Environment: EnvPhysical,
		DMZ:         Segment{VLAN: 20, CIDR: "10.20.0.0/24", Gateway: "10.20.0.1"},
		Backend:     Segment{VLAN: 30, CIDR: "10.30.0.5/24", Gateway: "10.30.0.1"},
		Backup:      &Segment{VLAN: 40, CIDR: "10.40.0.0/24"},
		Mgmt:        &Segment{VLAN: 10, CIDR: "10.10.0.0/24"},
	}
}

func TestNetworkPlanNormalize(t *testing.T) {
	p := testPlan()
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	if p.Backend.CIDR != "10.30.0.0/24" {
		t.Errorf("CIDR not masked: %s", p.Backend.CIDR)
	}
	if strings.Join(p.DataPorts, ",") != "eno1,eno2" || strings.Join(p.BackupPorts, ",") != "eno3,eno4" {
		t.Errorf("default bonds: %v %v", p.DataPorts, p.BackupPorts)
	}

	bad := []struct {
		name string
		mod  func(*NetworkPlan)
		want string
	}{
		{"env", func(p *NetworkPlan) { p.Environment = "cloud" }, "environment"},
		{"vlan", func(p *NetworkPlan) { p.DMZ.VLAN = 5000 }, "VLAN"},
		{"same vlan", func(p *NetworkPlan) { p.Backup.VLAN = 20 }, "same VLAN"},
		{"overlap", func(p *NetworkPlan) { p.Backup.CIDR = "10.30.0.128/25" }, "overlap"},
		{"gateway outside", func(p *NetworkPlan) { p.DMZ.Gateway = "10.30.0.1" }, "gateway"},
		{"gateway required", func(p *NetworkPlan) { p.Backend.Gateway = "" }, "required"},
		{"ipv6", func(p *NetworkPlan) { p.DMZ.CIDR = "fd00::/64" }, "IPv4"},
		{"iface", func(p *NetworkPlan) { p.DataPorts = []string{"eno1; rm -rf /"} }, "interface"},
		{"both bonds", func(p *NetworkPlan) { p.DataPorts = []string{"eno1"}; p.BackupPorts = []string{"eno1"} }, "both bonds"},
		{"dns", func(p *NetworkPlan) { p.DNS = []string{"dns.example"} }, "DNS"},
		{"server key", func(p *NetworkPlan) { p.Servers = map[string]PlanServer{"x": {}} }, "server ids"},
	}
	for _, c := range bad {
		p := testPlan()
		c.mod(&p)
		err := p.Normalize()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", c.name, err, c.want)
		}
	}

	inc := testPlan()
	inc.Environment = EnvIncus
	inc.DataPorts = []string{"x"}
	if err := inc.Normalize(); err != nil || inc.IncusParent != "enp3s0" || inc.DataPorts != nil {
		t.Errorf("incus defaults: %v %q %v", err, inc.IncusParent, inc.DataPorts)
	}
}

func issues(c SegCheck, level string) []string {
	var out []string
	for _, i := range c.Issues {
		if i.Level == level {
			out = append(out, i.Message)
		}
	}
	return out
}

func hasIssue(c SegCheck, level, sub string) bool {
	for _, m := range issues(c, level) {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

func TestCheckSegmentation(t *testing.T) {
	p := testPlan()
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	px1, px2, n1 := uuid.New(), uuid.New(), uuid.New()
	ok := []SegServer{
		{ID: px1, Name: "proxy1", Role: RoleProxy, Address: "10.20.0.11",
			NICs: map[string][]string{"bond0": {"10.20.0.11/24", "fe80::1/64"}}},
		{ID: px2, Name: "proxy2", Role: RoleProxy, Address: "10.20.0.12",
			NICs: map[string][]string{"bond0": {"10.20.0.12/24"}}},
		{ID: n1, Name: "node1", Role: RoleNode, Address: "10.30.0.13", BackupAddress: "10.40.0.13",
			NICs: map[string][]string{"bond0": {"10.30.0.13/24"}, "bond1": {"10.40.0.13/24"}}},
	}
	c := CheckSegmentation(p, ok, "10.20.0.10")
	if len(c.Issues) != 0 {
		t.Fatalf("clean plan has issues: %+v", c.Issues)
	}
	if c.Servers[2].AddressNIC != "bond0" || c.Servers[2].BackupAddressNIC != "bond1" ||
		strings.Join(c.Servers[2].Segments, ",") != "backend,backup" {
		t.Errorf("node status: %+v", c.Servers[2])
	}

	clone := func() []SegServer {
		out := make([]SegServer, len(ok))
		copy(out, ok)
		return out
	}

	// Two proxies without a VIP; VIP outside the DMZ.
	if c := CheckSegmentation(p, ok, ""); !hasIssue(c, "error", "floating IP") {
		t.Errorf("missing VIP: %v", c.Issues)
	}
	if c := CheckSegmentation(p, ok, "10.30.0.10"); !hasIssue(c, "error", "not a host address in the DMZ") {
		t.Errorf("VIP outside DMZ: %v", c.Issues)
	}
	// Proxy in the backend, node without backup address, duplicates,
	// gateway, broadcast.
	s := clone()
	s[0].Address = "10.30.0.11"
	s[2].BackupAddress = ""
	c = CheckSegmentation(p, s, "10.20.0.10")
	if !hasIssue(c, "error", "proxy1: 10.30.0.11 is not a host address in the DMZ") ||
		!hasIssue(c, "error", "address in the backup segment") {
		t.Errorf("roles: %v", c.Issues)
	}
	s = clone()
	s[1].Address = "10.20.0.10"
	if c := CheckSegmentation(p, s, "10.20.0.10"); !hasIssue(c, "error", "also used by the floating IP") {
		t.Errorf("duplicate: %v", c.Issues)
	}
	s = clone()
	s[2].Address = "10.30.0.1"
	if c := CheckSegmentation(p, s, "10.20.0.10"); !hasIssue(c, "error", "the gateway") {
		t.Errorf("gateway: %v", c.Issues)
	}
	s = clone()
	s[2].Address = "10.30.0.255"
	if c := CheckSegmentation(p, s, "10.20.0.10"); !hasIssue(c, "error", "not a host address") {
		t.Errorf("broadcast: %v", c.Issues)
	}

	// Warnings: address not on the server, node with a DMZ leg, no
	// inventory, tenants on a proxy.
	s = clone()
	s[2].NICs = map[string][]string{"eth0": {"10.30.0.99/24"}, "eth1": {"10.20.0.50/24"}, "bond1": {"10.40.0.13/24"}}
	s[1].NICs = nil
	s[0].Tenants = 2
	c = CheckSegmentation(p, s, "10.20.0.10")
	if len(issues(c, "error")) != 0 {
		t.Errorf("unexpected errors: %v", issues(c, "error"))
	}
	for _, want := range []string{"doesn't have 10.30.0.13", "also has an address in the DMZ (eth1 10.20.0.50)",
		"hasn't reported", "still hosts 2 tenant"} {
		if !hasIssue(c, "warning", want) {
			t.Errorf("missing warning %q: %v", want, c.Issues)
		}
	}
	if !c.Warnings() || c.Errors() {
		t.Errorf("Warnings/Errors: %v %v", c.Warnings(), c.Errors())
	}
}

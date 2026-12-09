package cloud

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
)

// Segmentation wizard: a cluster's network plan and the checks run on it
// before addresses and the host firewall are applied. See
// docs/SEGMENTATION.md.
//
// The plan describes the network (VLANs and subnets) so the portal can
// generate the Incus, netplan and switch configuration and the edge
// firewall rules. What RMMagic enforces is still the servers' private
// addresses, the floating IP and the host firewall.

// Environments of a plan.
const (
	EnvIncus    = "incus"    // lab: VMs on Incus hosts, VLANs on a trunk
	EnvPhysical = "physical" // servers on switch access ports (e.g. HP DL380)
)

// Segment is one VLAN of the plan.
type Segment struct {
	VLAN    int    `json:"vlan"`
	CIDR    string `json:"cidr"`
	Gateway string `json:"gateway,omitempty"`
}

// PlanServer is per-server plan data (keyed by server id).
type PlanServer struct {
	// Address on the backup segment (nodes).
	BackupAddress string `json:"backup_address,omitempty"`
	// Incus instance name (lab; default the server's name).
	Instance string `json:"instance,omitempty"`
}

// NetworkPlan is a cluster's segmentation plan.
type NetworkPlan struct {
	Environment string   `json:"environment"`
	DMZ         Segment  `json:"dmz"`
	Backend     Segment  `json:"backend"`
	Backup      *Segment `json:"backup,omitempty"`
	Mgmt        *Segment `json:"mgmt,omitempty"`
	DNS         []string `json:"dns,omitempty"`
	// Incus: the host NIC carrying the VLAN trunk.
	IncusParent string `json:"incus_parent,omitempty"`
	// Physical: bond members for the data and the backup bond.
	DataPorts   []string `json:"data_ports,omitempty"`
	BackupPorts []string `json:"backup_ports,omitempty"`
	// For the generated edge firewall rules.
	BackupTarget string `json:"backup_target,omitempty"`
	RMMAddress   string `json:"rmm_address,omitempty"`

	Servers map[string]PlanServer `json:"servers,omitempty"`
}

var (
	ifaceRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)
	instanceRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,62}$`)
)

func parsePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("%q is not an IPv4 network (e.g. 10.30.0.0/24)", s)
	}
	if p.Bits() < 8 || p.Bits() > 30 {
		return netip.Prefix{}, fmt.Errorf("%s: use a prefix between /8 and /30", s)
	}
	return p.Masked(), nil
}

func parseIPv4(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	return a, err == nil && a.Is4()
}

// usable reports whether a is a host address of p (not the network or
// broadcast address).
func usable(p netip.Prefix, a netip.Addr) bool {
	if !p.Contains(a) || a == p.Addr() {
		return false
	}
	b := a.As4()
	n := p.Addr().As4()
	hostBits := 32 - p.Bits()
	bcast := uint32(n[0])<<24 | uint32(n[1])<<16 | uint32(n[2])<<8 | uint32(n[3]) | (1<<hostBits - 1)
	return uint32(b[0])<<24|uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3]) != bcast
}

func normSegment(name string, s *Segment, gatewayRequired bool) error {
	if s.VLAN < 1 || s.VLAN > 4094 {
		return fmt.Errorf("%s: VLAN must be 1-4094", name)
	}
	p, err := parsePrefix(s.CIDR)
	if err != nil {
		return fmt.Errorf("%s: %v", name, err)
	}
	s.CIDR = p.String()
	s.Gateway = strings.TrimSpace(s.Gateway)
	if s.Gateway == "" {
		if gatewayRequired {
			return fmt.Errorf("%s: the gateway (the firewall's address in it) is required", name)
		}
		return nil
	}
	g, ok := parseIPv4(s.Gateway)
	if !ok || !usable(p, g) {
		return fmt.Errorf("%s: gateway %s is not a host address in %s", name, s.Gateway, s.CIDR)
	}
	s.Gateway = g.String()
	return nil
}

func normIfaces(name string, in []string, max int) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !ifaceRe.MatchString(s) {
			return nil, fmt.Errorf("%s: %q is not an interface name", name, s)
		}
		if seen[s] {
			return nil, fmt.Errorf("%s: %s is listed twice", name, s)
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) > max {
		return nil, fmt.Errorf("%s: at most %d interfaces", name, max)
	}
	return out, nil
}

// Normalize checks the plan's own consistency and canonicalises it
// (user-facing error). Per-server addresses are checked by
// CheckSegmentation.
func (p *NetworkPlan) Normalize() error {
	switch p.Environment {
	case EnvIncus, EnvPhysical:
	default:
		return errors.New("environment must be incus or physical")
	}
	if err := normSegment("DMZ", &p.DMZ, true); err != nil {
		return err
	}
	if err := normSegment("backend", &p.Backend, true); err != nil {
		return err
	}
	segs := []struct {
		name string
		s    *Segment
	}{{"DMZ", &p.DMZ}, {"backend", &p.Backend}}
	if p.Backup != nil {
		if err := normSegment("backup", p.Backup, false); err != nil {
			return err
		}
		segs = append(segs, struct {
			name string
			s    *Segment
		}{"backup", p.Backup})
	}
	if p.Mgmt != nil {
		if err := normSegment("management", p.Mgmt, false); err != nil {
			return err
		}
		segs = append(segs, struct {
			name string
			s    *Segment
		}{"management", p.Mgmt})
	}
	for i := range segs {
		for j := i + 1; j < len(segs); j++ {
			a, b := segs[i], segs[j]
			if a.s.VLAN == b.s.VLAN {
				return fmt.Errorf("%s and %s use the same VLAN %d", a.name, b.name, a.s.VLAN)
			}
			pa, _ := netip.ParsePrefix(a.s.CIDR)
			pb, _ := netip.ParsePrefix(b.s.CIDR)
			if pa.Overlaps(pb) {
				return fmt.Errorf("%s (%s) and %s (%s) overlap", a.name, a.s.CIDR, b.name, b.s.CIDR)
			}
		}
	}
	dns := []string{}
	for _, d := range p.DNS {
		if strings.TrimSpace(d) == "" {
			continue
		}
		a, ok := parseIPv4(d)
		if !ok {
			return fmt.Errorf("DNS server %q is not an IPv4 address", d)
		}
		dns = append(dns, a.String())
	}
	if len(dns) > 3 {
		return errors.New("at most 3 DNS servers")
	}
	p.DNS = dns
	var err error
	switch p.Environment {
	case EnvIncus:
		p.IncusParent = strings.TrimSpace(p.IncusParent)
		if p.IncusParent == "" {
			p.IncusParent = "enp3s0"
		}
		if !ifaceRe.MatchString(p.IncusParent) {
			return fmt.Errorf("%q is not an interface name", p.IncusParent)
		}
		p.DataPorts, p.BackupPorts = nil, nil
	case EnvPhysical:
		p.IncusParent = ""
		if p.DataPorts, err = normIfaces("data bond", p.DataPorts, 4); err != nil {
			return err
		}
		if len(p.DataPorts) == 0 {
			p.DataPorts = []string{"eno1", "eno2"}
		}
		if p.BackupPorts, err = normIfaces("backup bond", p.BackupPorts, 4); err != nil {
			return err
		}
		if p.Backup != nil && len(p.BackupPorts) == 0 {
			p.BackupPorts = []string{"eno3", "eno4"}
		}
		for _, a := range p.BackupPorts {
			for _, b := range p.DataPorts {
				if a == b {
					return fmt.Errorf("%s is in both bonds", a)
				}
			}
		}
	}
	for _, f := range []*string{&p.BackupTarget, &p.RMMAddress} {
		*f = strings.TrimSpace(*f)
		if *f != "" && net.ParseIP(*f) == nil && !HostRe.MatchString(*f) {
			return fmt.Errorf("%q is not an IP address or host name", *f)
		}
	}
	for id, s := range p.Servers {
		if _, err := uuid.Parse(id); err != nil {
			return errors.New("servers: keys must be server ids")
		}
		s.Instance = strings.TrimSpace(s.Instance)
		if s.Instance != "" && !instanceRe.MatchString(s.Instance) {
			return fmt.Errorf("%q is not an Incus instance name", s.Instance)
		}
		s.BackupAddress = strings.TrimSpace(s.BackupAddress)
		if p.Backup == nil {
			s.BackupAddress = ""
		}
		p.Servers[id] = s
	}
	return nil
}

// Roles of a cluster member.
const (
	RoleProxy = "proxy"
	RoleNode  = "node"
)

// SegServer is one cluster member as CheckSegmentation sees it.
type SegServer struct {
	ID   uuid.UUID
	Name string
	Role string
	// Proposed private address (DMZ for proxies, backend for nodes).
	Address string
	// Proposed backup address (nodes, when the plan has a backup segment).
	BackupAddress string
	// Addresses the agent last reported on the server's NICs, by NIC
	// ("10.30.0.13/24" or "10.30.0.13"); nil: no inventory.
	NICs    map[string][]string
	Tenants int
}

// SegIssue is a finding. Errors block applying; warnings need to be
// acknowledged.
type SegIssue struct {
	Level    string     `json:"level"` // error | warning
	ServerID *uuid.UUID `json:"server_id,omitempty"`
	Field    string     `json:"field,omitempty"`
	Message  string     `json:"message"`
}

// SegServerStatus is what the check found on a server.
type SegServerStatus struct {
	ServerID uuid.UUID `json:"server_id"`
	// NIC carrying the proposed address ("" = not found).
	AddressNIC       string `json:"address_nic"`
	BackupAddressNIC string `json:"backup_address_nic"`
	// Inventory missing: the agent hasn't reported NICs.
	NoInventory bool `json:"no_inventory"`
	// Segments of the plan the server has an address in.
	Segments []string `json:"segments"`
}

// SegCheck is CheckSegmentation's result.
type SegCheck struct {
	Issues  []SegIssue        `json:"issues"`
	Servers []SegServerStatus `json:"servers"`
}

// Errors reports whether the check found a blocking problem.
func (c SegCheck) Errors() bool {
	for _, i := range c.Issues {
		if i.Level == "error" {
			return true
		}
	}
	return false
}

// Warnings reports whether the check found a warning.
func (c SegCheck) Warnings() bool {
	for _, i := range c.Issues {
		if i.Level == "warning" {
			return true
		}
	}
	return false
}

func nicAddr(s string) (netip.Addr, bool) {
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	a, err := netip.ParseAddr(s)
	return a, err == nil
}

// CheckSegmentation checks proposed addresses against a normalised plan
// and the servers' reported NICs. vip is the proposed floating IP ("" =
// none); proxies counts the cluster's proxies.
func CheckSegmentation(plan NetworkPlan, servers []SegServer, vip string) SegCheck {
	out := SegCheck{Issues: []SegIssue{}, Servers: []SegServerStatus{}}
	add := func(level string, id *uuid.UUID, field, format string, a ...any) {
		out.Issues = append(out.Issues, SegIssue{Level: level, ServerID: id, Field: field,
			Message: fmt.Sprintf(format, a...)})
	}
	dmz, _ := netip.ParsePrefix(plan.DMZ.CIDR)
	be, _ := netip.ParsePrefix(plan.Backend.CIDR)
	var bk, mg netip.Prefix
	if plan.Backup != nil {
		bk, _ = netip.ParsePrefix(plan.Backup.CIDR)
	}
	if plan.Mgmt != nil {
		mg, _ = netip.ParsePrefix(plan.Mgmt.CIDR)
	}
	segOf := func(a netip.Addr) string {
		switch {
		case dmz.Contains(a):
			return "dmz"
		case be.Contains(a):
			return "backend"
		case bk.IsValid() && bk.Contains(a):
			return "backup"
		case mg.IsValid() && mg.Contains(a):
			return "mgmt"
		}
		return ""
	}
	reserved := map[netip.Addr]string{}
	for _, g := range []string{plan.DMZ.Gateway, plan.Backend.Gateway} {
		if a, ok := parseIPv4(g); ok {
			reserved[a] = "the gateway"
		}
	}
	if plan.Backup != nil {
		if a, ok := parseIPv4(plan.Backup.Gateway); ok {
			reserved[a] = "the gateway"
		}
	}
	used := map[netip.Addr]string{}
	claim := func(a netip.Addr, who string, id *uuid.UUID, field string) {
		if r, ok := reserved[a]; ok {
			add("error", id, field, "%s is %s of its segment", a, r)
			return
		}
		if prev, ok := used[a]; ok {
			add("error", id, field, "%s is also used by %s", a, prev)
			return
		}
		used[a] = who
	}

	proxies := 0
	for _, s := range servers {
		if s.Role == RoleProxy {
			proxies++
		}
	}
	switch {
	case vip == "" && proxies > 1:
		add("error", nil, "proxy_vip", "more than one proxy needs a floating IP in the DMZ")
	case vip != "":
		a, ok := parseIPv4(vip)
		if !ok || !usable(dmz, a) {
			add("error", nil, "proxy_vip", "the floating IP %s is not a host address in the DMZ (%s)", vip, plan.DMZ.CIDR)
		} else {
			claim(a, "the floating IP", nil, "proxy_vip")
		}
	}
	if proxies == 0 {
		add("warning", nil, "", "the cluster has no proxy server yet; set one on the cluster first")
	}

	for _, s := range servers {
		id := s.ID
		st := SegServerStatus{ServerID: s.ID, Segments: []string{}, NoInventory: s.NICs == nil}
		want, segName, segP := "dmz", "DMZ", dmz
		if s.Role != RoleProxy {
			want, segName, segP = "backend", "backend", be
		}
		addr, ok := parseIPv4(s.Address)
		switch {
		case strings.TrimSpace(s.Address) == "":
			add("error", &id, "address", "%s: give its address in the %s (%s)", s.Name, segName, segP)
		case !ok:
			add("error", &id, "address", "%s: %q is not an IPv4 address", s.Name, s.Address)
		case !usable(segP, addr):
			add("error", &id, "address", "%s: %s is not a host address in the %s (%s)", s.Name, addr, segName, segP)
		default:
			claim(addr, s.Name, &id, "address")
		}
		var bAddr netip.Addr
		if s.Role == RoleNode && plan.Backup != nil {
			b, okb := parseIPv4(s.BackupAddress)
			switch {
			case strings.TrimSpace(s.BackupAddress) == "":
				add("error", &id, "backup_address", "%s: give its address in the backup segment (%s)", s.Name, plan.Backup.CIDR)
			case !okb || !usable(bk, b):
				add("error", &id, "backup_address", "%s: %s is not a host address in the backup segment (%s)",
					s.Name, s.BackupAddress, plan.Backup.CIDR)
			default:
				claim(b, s.Name+" (backup)", &id, "backup_address")
				bAddr = b
			}
		}
		if s.Role == RoleProxy && s.Tenants > 0 {
			add("warning", &id, "", "%s is a proxy but still hosts %d tenant(s); move them to a node, proxies face the internet",
				s.Name, s.Tenants)
		}

		if s.NICs == nil {
			add("warning", &id, "", "%s: the agent hasn't reported its network interfaces yet, so the addresses can't be checked",
				s.Name)
			out.Servers = append(out.Servers, st)
			continue
		}
		segs := map[string]string{}
		nics := make([]string, 0, len(s.NICs))
		for n := range s.NICs {
			nics = append(nics, n)
		}
		sort.Strings(nics)
		for _, n := range nics {
			for _, raw := range s.NICs[n] {
				a, ok := nicAddr(raw)
				if !ok || !a.Is4() {
					continue
				}
				if addr.IsValid() && a == addr {
					st.AddressNIC = n
				}
				if bAddr.IsValid() && a == bAddr {
					st.BackupAddressNIC = n
				}
				if g := segOf(a); g != "" {
					if _, dup := segs[g]; !dup {
						segs[g] = n + " " + a.String()
					}
				}
			}
		}
		for g := range segs {
			st.Segments = append(st.Segments, g)
		}
		sort.Strings(st.Segments)
		if addr.IsValid() && st.AddressNIC == "" {
			add("warning", &id, "address",
				"%s doesn't have %s yet. Configure its network first: until then the proxy can't reach its tenants",
				s.Name, addr)
		}
		if bAddr.IsValid() && st.BackupAddressNIC == "" {
			add("warning", &id, "backup_address", "%s doesn't have its backup address %s yet", s.Name, bAddr)
		}
		// A member in a segment its role doesn't belong to is the lateral
		// path the segmentation is meant to close.
		allowed := map[string]bool{want: true}
		if s.Role == RoleNode {
			allowed["backup"] = true
		}
		for _, g := range st.Segments {
			if !allowed[g] {
				add("warning", &id, "", "%s also has an address in the %s (%s): a %s should only be in %s",
					s.Name, segLabel(g), segs[g], s.Role, roleSegments(s.Role, plan))
			}
		}
		out.Servers = append(out.Servers, st)
	}
	return out
}

func segLabel(g string) string {
	switch g {
	case "dmz":
		return "DMZ"
	case "mgmt":
		return "management network"
	}
	return g + " segment"
}

func roleSegments(role string, plan NetworkPlan) string {
	if role == RoleProxy {
		return "the DMZ"
	}
	if plan.Backup != nil {
		return "the backend and backup segments"
	}
	return "the backend"
}

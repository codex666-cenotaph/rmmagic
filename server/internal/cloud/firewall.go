package cloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Host firewall: on a cluster with host_firewall on, every server runs an
// nftables table (inet rmmagic) that lets only the cluster's proxies, its
// VIP and the cluster's extra allowed sources reach tenant ports, and
// accepts VRRP on proxies only from the other proxies. It is desired
// state, like the proxy config: built here, pushed by a firewall_sync task
// whenever its hash differs from what the server last applied.
//
// The table only ever drops traffic to the tenant ports it lists (and
// VRRP); SSH, the agent and everything else stay as the server's own
// firewall has them, so a mistake can't lock anyone out of the server.

// ActionFirewallSync installs (or removes) a server's host firewall.
const ActionFirewallSync = "firewall_sync"

// FirewallPlan is what a server's host firewall enforces.
type FirewallPlan struct {
	Enabled bool
	// Ports of the tenants on the server (published host ports).
	Ports []int
	// Sources let to those ports: IPs, CIDRs or host names (resolved on
	// the server).
	Allow []string
	// VRRP: on a proxy of a cluster with a VIP, the other proxies'
	// addresses (empty: VRRP is not filtered).
	VRRPPeers []string
	// VRRP is only accepted from VRRPPeers (the server is a VIP proxy).
	VRRP bool
	// Links let linked consumers reach provider ports on this server
	// (see PlanFirewallLinks).
	Links []FirewallLink
}

// linksParam encodes the links: "port=src,src port=src".
func (p FirewallPlan) linksParam() string {
	parts := make([]string, 0, len(p.Links))
	for _, l := range p.Links {
		if len(l.Sources) > 0 {
			parts = append(parts, strconv.Itoa(l.Port)+"="+strings.Join(l.Sources, ","))
		}
	}
	return strings.Join(parts, " ")
}

// Hash identifies a plan ("" for a disabled one: nothing installed).
func (p FirewallPlan) Hash() string {
	if !p.Enabled {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "v1\nports=%s\nallow=%s\nvrrp=%v %s\n", joinInts(p.Ports),
		strings.Join(p.Allow, " "), p.VRRP, strings.Join(p.VRRPPeers, " "))
	// Only when there are links: plans without keep their hash.
	if l := p.linksParam(); l != "" {
		fmt.Fprintf(h, "links=%s\n", l)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Params are the firewall_sync parameters.
func (p FirewallPlan) Params() map[string]string {
	en, vrrp := "0", "0"
	if p.Enabled {
		en = "1"
	}
	if p.VRRP {
		vrrp = "1"
	}
	return map[string]string{
		"ENABLED":     en,
		"PORTS":       joinInts(p.Ports),
		"ALLOW":       strings.Join(p.Allow, " "),
		"VRRP":        vrrp,
		"VRRP_PEERS":  strings.Join(p.VRRPPeers, " "),
		"LINKS":       p.linksParam(),
		"CONFIG_HASH": p.Hash(),
	}
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, " ")
}

// ValidFirewallSource reports whether s is an IP address or a CIDR.
func ValidFirewallSource(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

// NormalizeFirewallAllow checks and canonicalises a cluster's extra
// allowed sources (user-facing error).
func NormalizeFirewallAllow(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if ip := net.ParseIP(s); ip != nil {
			s = ip.String()
		} else if _, n, err := net.ParseCIDR(s); err == nil {
			s = n.String()
		} else {
			return nil, fmt.Errorf("%q is not an IP address or network (e.g. 10.10.0.0/24)", s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) > 50 {
		return nil, errors.New("at most 50 allowed sources")
	}
	sort.Strings(out)
	return out, nil
}

// PlanFirewall works out a server's host firewall. cl is the server's
// cluster (nil: none), proxies the cluster's proxy servers, tenants the
// tenants on the server.
func PlanFirewall(cl *store.CloudCluster, proxies []store.CloudServer, srv store.CloudServer,
	tenants []store.CloudTenant) FirewallPlan {
	if cl == nil || !cl.HostFirewall {
		return FirewallPlan{}
	}
	p := FirewallPlan{Enabled: true, Ports: []int{}, Allow: []string{}, VRRPPeers: []string{}}
	seen := map[int]bool{}
	for _, t := range tenants {
		if t.Status == "deprovisioned" {
			continue
		}
		for _, n := range t.Ports {
			if n > 0 && !seen[n] {
				seen[n] = true
				p.Ports = append(p.Ports, n)
			}
		}
	}
	sort.Ints(p.Ports)
	allow := map[string]bool{}
	add := func(a string) {
		a = strings.TrimSpace(a)
		if a != "" && !allow[a] {
			allow[a] = true
			p.Allow = append(p.Allow, a)
		}
	}
	isProxy := false
	for _, ps := range proxies {
		add(UpstreamAddress(ps))
		if ps.ID == srv.ID {
			isProxy = true
		}
	}
	add(cl.ProxyVIP)
	for _, a := range cl.FirewallAllow {
		add(a)
	}
	sort.Strings(p.Allow)
	if isProxy && cl.ProxyVIP != "" {
		p.VRRP = true
		for _, ps := range proxies {
			if ps.ID != srv.ID {
				if a := UpstreamAddress(ps); a != "" {
					p.VRRPPeers = append(p.VRRPPeers, a)
				}
			}
		}
		sort.Strings(p.VRRPPeers)
	}
	return p
}

// ReconcileFirewalls queues a firewall_sync for every server whose host
// firewall differs from its plan: servers of clusters with host_firewall
// on, and servers that still run one they no longer should (the cluster
// turned it off, or the server left the cluster). Tasks are returned for
// delivery after commit.
func ReconcileFirewalls(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, createdBy *uuid.UUID) ([]Task, error) {
	clusters, err := store.ListCloudClusters(ctx, tx)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]*store.CloudCluster{}
	for i := range clusters {
		byID[clusters[i].ID] = &clusters[i]
	}
	servers, err := store.ListCloudServers(ctx, tx)
	if err != nil {
		return nil, err
	}
	srvByID := map[uuid.UUID]store.CloudServer{}
	for _, s := range servers {
		srvByID[s.ID] = s
	}
	tenants, err := store.ListCloudTenants(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	onServer := map[uuid.UUID][]store.CloudTenant{}
	for _, t := range tenants {
		onServer[t.ServerID] = append(onServer[t.ServerID], t)
	}
	links, err := store.ListCloudTenantLinks(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	var linksByServer map[uuid.UUID][]FirewallLink
	if len(links) > 0 {
		specs, err := TemplateSpecs(ctx, tx)
		if err != nil {
			return nil, err
		}
		linksByServer = PlanFirewallLinks(tenants, srvByID, links, specs)
	}
	var out []Task
	for _, srv := range servers {
		var cl *store.CloudCluster
		if srv.ClusterID != nil {
			cl = byID[*srv.ClusterID]
		}
		var proxies []store.CloudServer
		if cl != nil {
			for _, p := range cl.Proxies {
				if ps, ok := srvByID[p.ServerID]; ok {
					proxies = append(proxies, ps)
				}
			}
		}
		plan := PlanFirewall(cl, proxies, srv, onServer[srv.ID])
		if plan.Enabled {
			plan.Links = linksByServer[srv.ID]
		}
		want := plan.Hash()
		have := ""
		if srv.FirewallAppliedHash != nil {
			have = *srv.FirewallAppliedHash
		}
		if want == have {
			continue
		}
		if srv.FirewallSyncHash != nil && *srv.FirewallSyncHash == want && srv.FirewallSyncAt != nil &&
			time.Since(*srv.FirewallSyncAt) < proxyRetry {
			continue
		}
		if !serverOnline(srv) {
			continue
		}
		pending, err := store.HasPendingCloudTask(ctx, tx, srv.ID, ActionFirewallSync)
		if err != nil {
			return nil, err
		}
		if pending {
			continue
		}
		t, err := CreateTask(ctx, tx, tenantID, srv, nil, ActionFirewallSync, plan.Params(), createdBy, 0)
		if err != nil {
			return nil, err
		}
		if err := store.MarkCloudFirewallSyncSent(ctx, tx, srv.ID, want); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// applyFirewallSync records what a firewall_sync did.
func applyFirewallSync(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	var p struct {
		Hash string `json:"CONFIG_HASH"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	if v, has := firstValue(kvs, "firewall_hash"); ok && (!has || v != p.Hash) {
		ok = false
	}
	msg := ""
	if !ok {
		msg = errorSummary(t.Status, out)
	}
	if err := store.MarkCloudFirewallApplied(ctx, tx, t.ServerID, ok, p.Hash, msg); err != nil {
		return nil, err
	}
	return map[string]any{"ok": ok, "error": errIf(!ok, t.Status, out)}, nil
}

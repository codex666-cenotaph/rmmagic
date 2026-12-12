package cloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// --- host names ---

// HostnameRe matches a fully qualified DNS name in lower case: labels of
// letters, digits and dashes (not at either end), at least two labels.
var HostnameRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeHostname lower-cases a host name, drops a trailing dot and
// checks it; wildcards, IP addresses and single labels are refused.
func NormalizeHostname(s string) (string, error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if h == "" {
		return "", fmt.Errorf("a host name is required")
	}
	if len(h) > 253 || !HostnameRe.MatchString(h) || !strings.Contains(h, ".") {
		return "", fmt.Errorf("%q is not a valid host name (e.g. cloud.example.com)", s)
	}
	if net.ParseIP(h) != nil {
		return "", fmt.Errorf("%q is an IP address, not a host name", s)
	}
	return h, nil
}

// PortSubdomain is the label a non-primary public port adds to a
// tenant's generated host name.
func PortSubdomain(p TemplatePort) string {
	if p.Subdomain != "" {
		return p.Subdomain
	}
	s := strings.ToLower(p.Key)
	s = strings.TrimSuffix(s, "_port")
	s = strings.ReplaceAll(s, "_", "-")
	return strings.Trim(s, "-")
}

// GeneratedHostnames are the host names a tenant's public ports get in a
// cluster with the given base domain, by port key: the primary port is
// <tenant>.<base>, every other public port <tenant>-<subdomain>.<base>.
func GeneratedHostnames(tenantName string, spec TemplateSpec, baseDomain string) map[string]string {
	out := map[string]string{}
	if baseDomain == "" {
		return out
	}
	primary, ok := spec.PrimaryPort()
	if !ok {
		return out
	}
	name := strings.Trim(tenantName, "-")
	for _, p := range spec.Ports {
		if !p.Public {
			continue
		}
		label := name
		if p.Key != primary.Key {
			label = name + "-" + PortSubdomain(p)
		}
		out[p.Key] = label + "." + baseDomain
	}
	return out
}

// --- access ---

// TenantAccess is how users reach a tenant's stack: the base URL of each
// public port, every host name it is served at, and the proxies in front
// of it. A deploy passes it to the stack (VAR_URL_<KEY>, PUBLIC_URL,
// PUBLIC_DOMAINS, TRUSTED_PROXIES), so applications build correct links
// and accept their host names.
type TenantAccess struct {
	Scheme         string            // http (direct) or https (cluster proxy)
	URLs           map[string]string // public port key → base URL (no trailing slash)
	PrimaryURL     string
	Domains        []string // host names, sorted
	TrustedProxies []string // proxy addresses (host names or IPs), sorted
	// BindAddr is the host address the stack publishes its ports on
	// (BIND_ADDR in .env): a cluster member's private address, so tenant
	// ports aren't reachable on its other networks. "" (direct access):
	// the template's default, every address.
	BindAddr string
	// Extra are the customer and link values (VAR_CUSTOMER_*,
	// VAR_LINK_<KEY>_*) the stack is deployed with; see StackExtras.
	Extra map[string]string
	// Secrets are link secrets (SECRET_LINK_*, SECRET_LINKED_*): written
	// to secrets/, given to hooks, redacted and scrubbed like the
	// template's own.
	Secrets map[string]string
}

// Hash identifies an access configuration, to tell when a running stack
// needs to be told about new addresses.
func (a TenantAccess) Hash() string {
	h := sha256.New()
	keys := make([]string, 0, len(a.URLs))
	for k := range a.URLs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintf(h, "scheme=%s\nprimary=%s\n", a.Scheme, a.PrimaryURL)
	for _, k := range keys {
		fmt.Fprintf(h, "url.%s=%s\n", k, a.URLs[k])
	}
	fmt.Fprintf(h, "domains=%s\nproxies=%s\n", strings.Join(a.Domains, " "), strings.Join(a.TrustedProxies, " "))
	// Only when set, so stacks deployed before bind addresses keep their
	// hash until there is one to push.
	if a.BindAddr != "" {
		fmt.Fprintf(h, "bind=%s\n", a.BindAddr)
	}
	// Likewise only when there are any: stacks without a customer or
	// links keep their hash.
	if len(a.Extra) > 0 {
		ek := make([]string, 0, len(a.Extra))
		for k := range a.Extra {
			ek = append(ek, k)
		}
		sort.Strings(ek)
		for _, k := range ek {
			fmt.Fprintf(h, "extra.%s=%s\n", k, a.Extra[k])
		}
	}
	// Secrets count by a digest only (the hash is stored and shown).
	if len(a.Secrets) > 0 {
		sk := make([]string, 0, len(a.Secrets))
		for k := range a.Secrets {
			sk = append(sk, k)
		}
		sort.Strings(sk)
		for _, k := range sk {
			d := sha256.Sum256([]byte(a.Secrets[k]))
			fmt.Fprintf(h, "secret.%s=%x\n", k, d[:8])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Params are the task parameters that carry the access to the stack.
func (a TenantAccess) Params() map[string]string {
	p := map[string]string{
		"VAR_PUBLIC_SCHEME":   a.Scheme,
		"VAR_PUBLIC_URL":      a.PrimaryURL,
		"VAR_PUBLIC_DOMAINS":  strings.Join(a.Domains, " "),
		"VAR_TRUSTED_PROXIES": strings.Join(a.TrustedProxies, " "),
		"ACCESS_HASH":         a.Hash(),
	}
	if a.BindAddr != "" {
		p["BIND_ADDR"] = a.BindAddr
	}
	for k, u := range a.URLs {
		p["VAR_URL_"+k] = u
	}
	for k, v := range a.Extra {
		p[k] = v
	}
	for k, v := range a.Secrets {
		p[k] = v
	}
	return p
}

// DirectAccess is a tenant reached on its server's own address and ports
// (a server outside any cluster): http://<public host>:<port>.
func DirectAccess(srv store.CloudServer, spec TemplateSpec, ports map[string]int) TenantAccess {
	a := TenantAccess{Scheme: "http", URLs: map[string]string{}, Domains: []string{}, TrustedProxies: []string{}}
	if srv.PublicHost != "" {
		a.Domains = append(a.Domains, srv.PublicHost)
	}
	for _, p := range spec.Ports {
		n, ok := ports[p.Key]
		if !p.Public || !ok {
			continue
		}
		u := "http://" + net.JoinHostPort(srv.PublicHost, fmt.Sprint(n))
		a.URLs[p.Key] = u
		if a.PrimaryURL == "" {
			a.PrimaryURL = u
		}
	}
	return a
}

// ClusterAccess is a tenant served by its cluster's proxy: https on the
// generated host names, or on a verified custom name of a port when it
// has one (the oldest). The server's own name stays a trusted domain so
// direct access on the local network keeps working.
//
// The proxies (and the cluster's VIP) are trusted to set X-Forwarded-*.
func ClusterAccess(cl store.CloudCluster, proxies []store.CloudServer, srv store.CloudServer,
	tenantName string, spec TemplateSpec, custom []store.CloudTenantDomain) TenantAccess {
	a := TenantAccess{Scheme: "https", URLs: map[string]string{}, Domains: []string{}, TrustedProxies: []string{}}
	gen := GeneratedHostnames(tenantName, spec, cl.BaseDomain)
	seen := map[string]bool{}
	add := func(h string) {
		if h != "" && !seen[h] {
			seen[h] = true
			a.Domains = append(a.Domains, h)
		}
	}
	for _, h := range gen {
		add(h)
	}
	sort.Slice(custom, func(i, j int) bool { return custom[i].CreatedAt.Before(custom[j].CreatedAt) })
	chosen := map[string]string{}
	for _, d := range custom {
		if d.Kind != "custom" || d.Status != "verified" {
			continue
		}
		add(d.Hostname)
		if _, ok := chosen[d.PortKey]; !ok {
			chosen[d.PortKey] = d.Hostname
		}
	}
	add(srv.PublicHost)
	sort.Strings(a.Domains)
	for _, p := range spec.Ports {
		if !p.Public {
			continue
		}
		h := chosen[p.Key]
		if h == "" {
			h = gen[p.Key]
		}
		if h == "" {
			continue
		}
		a.URLs[p.Key] = "https://" + h
		if a.PrimaryURL == "" {
			a.PrimaryURL = a.URLs[p.Key]
		}
	}
	trusted := map[string]bool{}
	for _, ps := range proxies {
		if addr := UpstreamAddress(ps); !trusted[addr] {
			trusted[addr] = true
			a.TrustedProxies = append(a.TrustedProxies, addr)
		}
	}
	if cl.ProxyVIP != "" && !trusted[cl.ProxyVIP] {
		a.TrustedProxies = append(a.TrustedProxies, cl.ProxyVIP)
	}
	a.BindAddr = BindAddress(srv)
	return a
}

// BindAddress is the address a cluster member's stacks publish their
// ports on: its private address, when that is an IP address (Docker binds
// to addresses, not names). "" for servers outside a cluster or without a
// private IP: ports stay on every address, as before.
func BindAddress(srv store.CloudServer) string {
	if srv.ClusterID == nil {
		return ""
	}
	ip := net.ParseIP(strings.TrimSpace(srv.PrivateAddress))
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() {
		return ""
	}
	return ip.String()
}

// UpstreamAddress is where a cluster's proxy reaches a server.
func UpstreamAddress(srv store.CloudServer) string {
	if srv.PrivateAddress != "" {
		return srv.PrivateAddress
	}
	return srv.PublicHost
}

// AccessFor works out a tenant's access on srv (its own server, or a
// move's target), with its customer and link values.
// box derives the link secrets (nil: none are passed).
func AccessFor(ctx context.Context, tx pgx.Tx, box *secrets.Box, t store.CloudTenant, srv store.CloudServer,
	spec TemplateSpec, ports map[string]int) (TenantAccess, error) {
	a, err := baseAccess(ctx, tx, t, srv, spec, ports)
	if err != nil {
		return a, err
	}
	a.Extra, a.Secrets, err = StackExtras(ctx, tx, box, t, spec)
	return a, err
}

// baseAccess is AccessFor without the customer and link values.
func baseAccess(ctx context.Context, tx pgx.Tx, t store.CloudTenant, srv store.CloudServer,
	spec TemplateSpec, ports map[string]int) (TenantAccess, error) {
	if srv.ClusterID == nil {
		return DirectAccess(srv, spec, ports), nil
	}
	cl, err := store.GetCloudCluster(ctx, tx, *srv.ClusterID)
	if err != nil {
		return TenantAccess{}, err
	}
	var proxies []store.CloudServer
	for _, p := range cl.Proxies {
		ps, err := store.GetCloudServer(ctx, tx, p.ServerID)
		if err != nil && err != store.ErrNotFound {
			return TenantAccess{}, err
		}
		if err == nil {
			proxies = append(proxies, ps)
		}
	}
	var custom []store.CloudTenantDomain
	if t.ID != uuid.Nil {
		if custom, err = store.ListCloudTenantDomains(ctx, tx, t.ID); err != nil {
			return TenantAccess{}, err
		}
	}
	return ClusterAccess(cl, proxies, srv, t.Name, spec, custom), nil
}

// --- tenant URLs for display ---

// AccessIndex answers TenantAccess for many tenants from one load of the
// clusters, servers and domains (list views).
type AccessIndex struct {
	clusters map[uuid.UUID]store.CloudCluster
	servers  map[uuid.UUID]store.CloudServer
	domains  map[uuid.UUID][]store.CloudTenantDomain
}

func LoadAccessIndex(ctx context.Context, tx pgx.Tx) (*AccessIndex, error) {
	ix := &AccessIndex{clusters: map[uuid.UUID]store.CloudCluster{},
		servers: map[uuid.UUID]store.CloudServer{}, domains: map[uuid.UUID][]store.CloudTenantDomain{}}
	cls, err := store.ListCloudClusters(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, c := range cls {
		ix.clusters[c.ID] = c
	}
	srvs, err := store.ListCloudServers(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, s := range srvs {
		ix.servers[s.ID] = s
	}
	doms, err := store.ListAllCloudTenantDomains(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, d := range doms {
		ix.domains[d.CloudTenantID] = append(ix.domains[d.CloudTenantID], d)
	}
	return ix, nil
}

// URLs are the base URLs to show for a tenant's public ports.
func (ix *AccessIndex) URLs(t store.CloudTenant, srv store.CloudServer, spec *TemplateSpec) map[string]string {
	if spec == nil {
		return map[string]string{}
	}
	if srv.ClusterID == nil {
		return DirectAccess(srv, *spec, t.Ports).URLs
	}
	cl, ok := ix.clusters[*srv.ClusterID]
	if !ok {
		return DirectAccess(srv, *spec, t.Ports).URLs
	}
	var proxies []store.CloudServer
	for _, p := range cl.Proxies {
		if ps, ok := ix.servers[p.ServerID]; ok {
			proxies = append(proxies, ps)
		}
	}
	return ClusterAccess(cl, proxies, srv, t.Name, *spec, ix.domains[t.ID]).URLs
}

// SetAccessParams replaces the access parameters of a deploy task.
func SetAccessParams(p map[string]string, a TenantAccess) {
	for k := range p {
		if strings.HasPrefix(k, "VAR_URL_") || strings.HasPrefix(k, "VAR_LINK_") || strings.HasPrefix(k, "VAR_LINKED_") ||
			strings.HasPrefix(k, "VAR_CUSTOMER_") || strings.HasPrefix(k, "SECRET_LINK_") || strings.HasPrefix(k, "SECRET_LINKED_") {
			delete(p, k)
		}
	}
	for k, v := range a.Params() {
		p[k] = v
	}
}

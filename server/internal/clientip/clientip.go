// Package clientip resolves the address of the client behind a request,
// honouring X-Forwarded-For / X-Real-IP only when the request arrived
// from a configured trusted reverse proxy.
package clientip

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver maps a request to its client address. The zero value (and a
// nil *Resolver) trusts no proxy and always returns the direct peer.
type Resolver struct {
	trusted []netip.Prefix
}

// New returns a Resolver that trusts forwarding headers from peers in
// the given prefixes.
func New(trusted []netip.Prefix) *Resolver {
	return &Resolver{trusted: trusted}
}

// ParseTrusted parses a comma- or whitespace-separated list of CIDRs or
// bare IP addresses (a bare address is a single-host prefix), as given
// in RMM_TRUSTED_PROXIES. An empty string yields no trusted proxies.
func ParseTrusted(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", f, err)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", f, err)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// Trusted reports the configured prefixes (for logging).
func (r *Resolver) Trusted() []netip.Prefix {
	if r == nil {
		return nil
	}
	return r.trusted
}

func (r *Resolver) isTrusted(a netip.Addr) bool {
	if r == nil {
		return false
	}
	a = a.Unmap()
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	// Tolerate "ip:port" and "[v6]:port" entries some proxies emit.
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

// Peer returns the direct peer address of the request (RemoteAddr
// without its port).
func Peer(req *http.Request) string {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return req.RemoteAddr
	}
	return host
}

// IP returns the client address for req. Forwarding headers are read
// only when the direct peer is a trusted proxy; then the right-most
// X-Forwarded-For entry that is not itself a trusted proxy is the
// client (entries to its left were supplied by the client and can be
// forged). X-Real-IP is the fallback when X-Forwarded-For is absent.
// In every other case the direct peer is returned.
func (r *Resolver) IP(req *http.Request) string {
	peer := Peer(req)
	pa, ok := parseAddr(peer)
	if !ok || !r.isTrusted(pa) {
		return peer
	}

	if xffs := req.Header.Values("X-Forwarded-For"); len(xffs) > 0 {
		// Multiple header lines are one comma-separated list in order.
		parts := strings.Split(strings.Join(xffs, ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			a, ok := parseAddr(parts[i])
			if !ok {
				// Malformed hop: nothing to its left can be trusted.
				break
			}
			if !r.isTrusted(a) {
				return a.String()
			}
		}
		// Every hop was a trusted proxy (or the list was malformed):
		// fall through to X-Real-IP, then the peer.
	}
	if a, ok := parseAddr(req.Header.Get("X-Real-IP")); ok {
		return a.String()
	}
	return peer
}

// FromTrustedProxy reports whether req's direct peer is a configured
// trusted proxy, i.e. whether headers that proxy sets about the client
// connection (forwarding, TLS facts) may be believed.
func (r *Resolver) FromTrustedProxy(req *http.Request) bool {
	pa, ok := parseAddr(Peer(req))
	return ok && r.isTrusted(pa)
}

package conn

import (
	"net/netip"
	"net/url"
	"strings"
)

// PlainHTTPToPublicHost reports whether server is an http:// URL to a
// host that isn't loopback or a private address: enrollment tokens and
// the device channel would cross the internet unencrypted. Used to warn,
// not to refuse, so LAN and lab setups keep working.
func PlainHTTPToPublicHost(server string) bool {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := u.Hostname()
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		a = a.Unmap()
		return !(a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast())
	}
	// Single-label names (intranet hosts) and .local/.lan are LAN names.
	if !strings.Contains(host, ".") {
		return false
	}
	for _, suf := range []string{".local", ".lan", ".internal", ".home.arpa", ".localhost"} {
		if strings.HasSuffix(strings.ToLower(host), suf) {
			return false
		}
	}
	return true
}

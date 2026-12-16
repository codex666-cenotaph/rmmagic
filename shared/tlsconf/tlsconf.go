// Package tlsconf is the TLS client configuration of every rmmagic
// program that talks to the server (agent, collector, MCP server): TLS
// 1.3 only, with the hybrid post-quantum key exchange X25519MLKEM768
// offered (and preferred by Go's own ordering). The classical groups stay
// as a fallback so a server whose TLS stack lacks the hybrid group still
// works; what was negotiated is recorded and reported (Describe), and the
// server's own observation of each connection is what the dashboard
// trusts.
//
// The list is explicit rather than Go's default so that GODEBUG settings
// (tlsmlkem=0) cannot silently drop the hybrid group.
package tlsconf

import (
	"crypto/tls"
	"strings"
)

// Groups offered, in Go's preference order (Go ignores the slice order).
var Groups = []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.X25519, tls.CurveP256}

// Client returns a fresh client config: TLS 1.3 minimum, hybrid key
// exchange offered.
func Client() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: append([]tls.CurveID(nil), Groups...)}
}

// Apply hardens an existing config the same way (keeps its roots etc.).
func Apply(c *tls.Config) *tls.Config {
	if c == nil {
		return Client()
	}
	c.MinVersion = tls.VersionTLS13
	c.CurvePreferences = append([]tls.CurveID(nil), Groups...)
	return c
}

// Describe names what a connection negotiated: protocol ("TLSv1.3"),
// cipher suite and key-exchange group ("X25519MLKEM768"), all empty for
// a nil state (plain HTTP).
func Describe(cs *tls.ConnectionState) (protocol, cipher, group string) {
	if cs == nil {
		return "", "", ""
	}
	switch cs.Version {
	case tls.VersionTLS13:
		protocol = "TLSv1.3"
	case tls.VersionTLS12:
		protocol = "TLSv1.2"
	default:
		protocol = "unknown"
	}
	cipher = tls.CipherSuiteName(cs.CipherSuite)
	if cs.CurveID != 0 {
		group = strings.TrimPrefix(cs.CurveID.String(), "Curve")
	}
	return protocol, cipher, group
}

// IsHybrid reports whether a group name is a hybrid post-quantum group.
func IsHybrid(group string) bool {
	switch group {
	case "X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024":
		return true
	}
	return false
}

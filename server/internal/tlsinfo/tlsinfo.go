// Package tlsinfo reads what is known about the TLS of a client's
// connection: what the bundled nginx front negotiated with the client
// (headers it sets on every proxied request, from $ssl_protocol,
// $ssl_cipher and $ssl_curve), or what the server negotiated itself when
// it terminates TLS directly. It also reads the front's own start-up
// facts (web/nginx/40-rmm-tls.sh): which protocols and key-exchange
// groups it offers, whether its OpenSSL has the hybrid post-quantum group,
// and what kind of certificate it serves.
//
// Headers are believed only from a trusted proxy (RMM_TRUSTED_PROXIES);
// nginx overwrites any copy a client sends (proxy_set_header), and the
// server ignores them from any other peer. These facts are for display:
// no access decision depends on them.
package tlsinfo

import (
	"crypto/tls"
	"net/http"
	"strings"
)

// Header names set by nginx (web/nginx/rmm-tls-headers.conf).
const (
	HeaderProtocol = "X-RMM-TLS-Protocol"
	HeaderCipher   = "X-RMM-TLS-Cipher"
	HeaderGroup    = "X-RMM-TLS-Group"
	HeaderFront    = "X-RMM-Front-TLS"
)

// Facts describe one connection. Empty fields are unknown.
type Facts struct {
	// Source: "proxy" (the TLS front told us), "direct" (this server
	// terminated TLS), "" (nothing known, e.g. plain HTTP without a
	// trusted proxy in front).
	Source   string `json:"source"`
	Protocol string `json:"protocol"` // "TLSv1.3", "TLSv1.2", "none" (plain HTTP at the front)
	Cipher   string `json:"cipher"`
	Group    string `json:"group"` // normalized: "X25519MLKEM768", "X25519", "P-256", ...
}

// Known reports whether anything was learned.
func (f Facts) Known() bool { return f.Source != "" }

// Trust decides whether a request came through a trusted proxy.
type Trust interface {
	FromTrustedProxy(*http.Request) bool
}

// FromRequest returns the facts for r's client connection.
func FromRequest(r *http.Request, trust Trust) Facts {
	if r.TLS != nil {
		return Facts{Source: "direct", Protocol: ProtocolName(r.TLS.Version),
			Cipher: tls.CipherSuiteName(r.TLS.CipherSuite), Group: GroupName(r.TLS.CurveID)}
	}
	if trust == nil || !trust.FromTrustedProxy(r) {
		return Facts{}
	}
	p := clean(r.Header.Get(HeaderProtocol))
	if p == "" {
		// A trusted proxy that sets none of our headers (not the bundled
		// nginx, or an old one): nothing known.
		return Facts{}
	}
	if p == "-" {
		return Facts{Source: "proxy", Protocol: "none"}
	}
	return Facts{Source: "proxy", Protocol: p, Cipher: clean(r.Header.Get(HeaderCipher)),
		Group: NormalizeGroup(clean(r.Header.Get(HeaderGroup)))}
}

// clean bounds and sanitizes a header value for storage and display.
func clean(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
}

// ProtocolName names a TLS version the way nginx does.
func ProtocolName(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLSv1.3"
	case tls.VersionTLS12:
		return "TLSv1.2"
	case tls.VersionTLS11:
		return "TLSv1.1"
	case tls.VersionTLS10:
		return "TLSv1"
	case 0:
		return ""
	}
	return "unknown"
}

// GroupName names a Go CurveID in our normalized form.
func GroupName(id tls.CurveID) string {
	if id == 0 {
		return ""
	}
	return NormalizeGroup(id.String())
}

// groupIDs maps IANA TLS group code points (as nginx prints groups it has
// no name for: "0x11ec") to names.
var groupIDs = map[string]string{
	"0x11ec": "X25519MLKEM768",
	"0x11eb": "SecP256r1MLKEM768",
	"0x11ed": "SecP384r1MLKEM1024",
	"0x0202": "MLKEM1024",
	"0x0201": "MLKEM768",
	"0x001d": "X25519",
	"0x001e": "X448",
	"0x0017": "P-256",
	"0x0018": "P-384",
	"0x0019": "P-521",
}

// NormalizeGroup maps the names OpenSSL, nginx and Go use for the same
// group onto one spelling.
func NormalizeGroup(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return ""
	}
	l := strings.ToLower(s)
	if n, ok := groupIDs[l]; ok {
		return n
	}
	if strings.HasPrefix(l, "0x") && len(l) < 6 {
		if n, ok := groupIDs["0x"+strings.Repeat("0", 6-len(l))+l[2:]]; ok {
			return n
		}
	}
	switch l {
	case "x25519mlkem768":
		return "X25519MLKEM768"
	case "secp256r1mlkem768":
		return "SecP256r1MLKEM768"
	case "secp384r1mlkem1024":
		return "SecP384r1MLKEM1024"
	case "mlkem768":
		return "MLKEM768"
	case "mlkem1024":
		return "MLKEM1024"
	case "x25519":
		return "X25519"
	case "x448":
		return "X448"
	case "prime256v1", "secp256r1", "p-256", "p256", "curvep256":
		return "P-256"
	case "secp384r1", "p-384", "p384", "curvep384":
		return "P-384"
	case "secp521r1", "p-521", "p521", "curvep521":
		return "P-521"
	}
	return s
}

// GroupKind classifies a normalized group: "hybrid" (a post-quantum KEM
// combined with a classical one), "pq" (ML-KEM alone), "classical", or ""
// when unknown.
func GroupKind(g string) string {
	switch g {
	case "X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024":
		return "hybrid"
	case "MLKEM768", "MLKEM1024":
		return "pq"
	case "":
		return ""
	}
	return "classical"
}

// Front is what the TLS front reported about itself at start-up.
type Front struct {
	// TLS: "on" (certificate mounted, HTTPS served), "off" (plain HTTP),
	// "" unknown.
	TLS       string `json:"tls"`
	Protocols string `json:"protocols,omitempty"` // as configured, e.g. "TLSv1.3"
	Groups    string `json:"groups,omitempty"`    // configured key-exchange groups, e.g. "X25519MLKEM768:X25519"
	// Hybrid: "available" (its OpenSSL accepted X25519MLKEM768 and it is
	// offered first), "unavailable" (OpenSSL lacks it), "" unknown.
	Hybrid       string `json:"hybrid,omitempty"`
	OpenSSL      string `json:"openssl,omitempty"`
	CertKey      string `json:"cert_key,omitempty"`       // e.g. "RSA 2048", "EC P-256"
	CertSig      string `json:"cert_sig,omitempty"`       // e.g. "sha256WithRSAEncryption"
	CertIssuer   string `json:"cert_issuer,omitempty"`    // e.g. "CN=R11,O=Let's Encrypt"
	CertNotAfter string `json:"cert_not_after,omitempty"` // as openssl prints it
}

// FrontFromRequest parses the front's start-up facts from a request that
// came through a trusted proxy ("key=value; key=value"). Zero when absent.
func FrontFromRequest(r *http.Request, trust Trust) Front {
	if trust == nil || !trust.FromTrustedProxy(r) {
		return Front{}
	}
	return ParseFront(r.Header.Get(HeaderFront))
}

// ParseFront parses the X-RMM-Front-TLS header value.
func ParseFront(v string) Front {
	var f Front
	if len(v) > 2048 {
		return f
	}
	for _, part := range strings.Split(v, ";") {
		k, val, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		val = cleanLong(val)
		switch strings.TrimSpace(k) {
		case "tls":
			f.TLS = val
		case "protocols":
			f.Protocols = val
		case "groups":
			f.Groups = val
		case "hybrid":
			f.Hybrid = val
		case "openssl":
			f.OpenSSL = val
		case "cert_key":
			f.CertKey = val
		case "cert_sig":
			f.CertSig = val
		case "cert_issuer":
			f.CertIssuer = val
		case "cert_not_after":
			f.CertNotAfter = val
		}
	}
	return f
}

func cleanLong(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
}

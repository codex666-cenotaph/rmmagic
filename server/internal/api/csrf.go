package api

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Cross-site request forgery defence (RMM-07).
//
// The dashboard authenticates with a session cookie. SameSite=Lax keeps it
// off cross-SITE POSTs, but not off requests from another host on the same
// registrable domain (a CloudManager customer environment served from a
// sibling sub-domain, say). Every cookie-authenticated request with a
// state-changing method therefore has to come from the dashboard's own
// origin:
//
//   - Sec-Fetch-Site: same-origin is accepted outright (every current
//     browser sends it, and page script cannot forge it).
//   - Otherwise the Origin header must name an allowed origin: one listed
//     in RMM_PUBLIC_URL, or (unless Sec-Fetch-Site says the request is
//     cross-origin) the origin the request itself was sent to, as derived
//     by requestOrigin.
//   - A request with neither header is refused: browsers always send
//     Origin on these methods, so its absence means we cannot tell.
//
// Bearer API tokens are not ambient credentials and are exempt, as are the
// agent and collector routes (signature-authenticated, no cookie) and the
// in-process assistant bridge (which never goes through Handler()).

// isStateChanging reports whether the method can change server state.
func isStateChanging(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return true
}

// ParseAllowedOrigins parses a comma-separated list of origins (e.g. the
// RMM_PUBLIC_URL setting: "https://rmm.example.com"). A path is ignored;
// the scheme must be http or https and a host is required.
func ParseAllowedOrigins(list string) ([]string, error) {
	var out []string
	for _, raw := range strings.Split(list, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid origin %q: want scheme://host[:port]", raw)
		}
		out = append(out, normalizeOrigin(u.Scheme, u.Host))
	}
	return out, nil
}

// normalizeOrigin lower-cases scheme and host and drops the scheme's
// default port, so "HTTPS://Rmm.Example.com:443" equals the Origin header
// "https://rmm.example.com".
func normalizeOrigin(scheme, host string) string {
	scheme = strings.ToLower(scheme)
	host = strings.ToLower(host)
	if h, port, err := net.SplitHostPort(host); err == nil {
		if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
			host = h
			if strings.Contains(h, ":") { // IPv6 literal
				host = "[" + h + "]"
			}
		}
	}
	return scheme + "://" + host
}

// parseOriginHeader normalizes an Origin header value; ok is false for
// "null", opaque or malformed values.
func parseOriginHeader(v string) (string, bool) {
	if v == "" || v == "null" {
		return "", false
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return "", false
	}
	return normalizeOrigin(u.Scheme, u.Host), true
}

// firstHeaderValue returns the first comma-separated element of a header.
func firstHeaderValue(r *http.Request, name string) string {
	v := r.Header.Get(name)
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// requestOrigin derives the origin the browser sent this request to. Behind
// nginx (web/nginx.conf) and the Vite dev proxy (web/vite.config.ts) the
// server sees X-Forwarded-Proto and X-Forwarded-Host; directly it sees Host
// and the connection's TLS state.
//
// Trusting X-Forwarded-* is safe for this purpose: a cross-origin page
// cannot attach them to a request without a CORS preflight, which this
// server never grants, so they can only make a legitimate request match,
// never a forged one.
func requestOrigin(r *http.Request) string {
	scheme := strings.ToLower(firstHeaderValue(r, "X-Forwarded-Proto"))
	if scheme != "http" && scheme != "https" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}
	host := firstHeaderValue(r, "X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return normalizeOrigin(scheme, host)
}

// checkSameOrigin reports whether a state-changing request may proceed.
func (s *Server) checkSameOrigin(r *http.Request) bool {
	site := strings.ToLower(r.Header.Get("Sec-Fetch-Site"))
	if site == "same-origin" {
		return true
	}
	origin, ok := parseOriginHeader(r.Header.Get("Origin"))
	if !ok {
		return false
	}
	for _, o := range s.AllowedOrigins {
		if o == origin {
			return true
		}
	}
	// The browser says the request is cross-origin (same-site, cross-site
	// or none); only an explicitly configured origin may override that.
	if site != "" {
		return false
	}
	return origin == requestOrigin(r)
}

// rejectCrossOrigin writes a 403 and returns true when r is a
// state-changing request that fails checkSameOrigin.
func (s *Server) rejectCrossOrigin(w http.ResponseWriter, r *http.Request) bool {
	if !isStateChanging(r.Method) || s.checkSameOrigin(r) {
		return false
	}
	s.Log.Warn("cross-origin request refused",
		"method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"),
		"sec_fetch_site", r.Header.Get("Sec-Fetch-Site"), "expected", requestOrigin(r))
	writeError(w, http.StatusForbidden, "cross-origin request refused")
	return true
}

// requireSameOrigin guards public browser endpoints (login) that carry no
// session yet but must not be driven by another origin (login CSRF).
func (s *Server) requireSameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.rejectCrossOrigin(w, r) {
			return
		}
		next(w, r)
	}
}

package api

// Platform domain & HTTPS. The operator sets the public domain in the
// dashboard; Caddy (deploy/Caddyfile) obtains a free Let's Encrypt
// certificate for it on demand. Caddy asks the internal endpoint
// /tls/ask before every issuance, so certificates are only ever requested
// for the configured domain, and /http-gate tells Caddy whether to
// redirect plain HTTP to HTTPS. No Caddy reloads are needed: a change
// here takes effect on the next request.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const platformCacheTTL = 5 * time.Second

type platformCacheEntry struct {
	ps store.PlatformSettings
	at time.Time
}

// platform returns the platform settings, cached briefly: Caddy consults
// them on TLS handshakes and plain-HTTP requests.
func (s *Server) platform(ctx context.Context) store.PlatformSettings {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if !s.platformCache.at.IsZero() && time.Since(s.platformCache.at) < platformCacheTTL {
		return s.platformCache.ps
	}
	if s.Store == nil {
		return s.platformCache.ps
	}
	var ps store.PlatformSettings
	err := s.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		ps, err = store.GetPlatformSettings(ctx, tx)
		return err
	})
	if err != nil {
		s.Log.Warn("platform settings unavailable", "error", err)
		return s.platformCache.ps // last known good
	}
	s.platformCache = platformCacheEntry{ps: ps, at: time.Now()}
	return ps
}

func (s *Server) invalidatePlatform() {
	s.platformMu.Lock()
	s.platformCache = platformCacheEntry{}
	s.platformMu.Unlock()
}

// --- domain validation ---

var domainLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeDomain lower-cases and validates a public DNS name. Returns ""
// and a message when invalid. Empty input means "no domain".
func NormalizeDomain(d string) (string, string) {
	d = strings.ToLower(strings.TrimSpace(d))
	d = strings.TrimSuffix(d, ".")
	if d == "" {
		return "", ""
	}
	if strings.Contains(d, "://") || strings.ContainsAny(d, "/:@ ") {
		return "", "enter just the host name, e.g. rmm.example.com (no https://, port or path)"
	}
	if _, err := netip.ParseAddr(d); err == nil {
		return "", "certificates need a domain name, not an IP address"
	}
	if len(d) > 253 {
		return "", "domain is too long"
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return "", "enter a fully qualified domain, e.g. rmm.example.com"
	}
	for _, l := range labels {
		if !domainLabelRe.MatchString(l) {
			return "", "invalid domain name"
		}
	}
	if tld := labels[len(labels)-1]; tld == "localhost" || tld == "local" || tld == "internal" || tld == "lan" {
		return "", "Let's Encrypt only issues certificates for public domains"
	}
	return d, ""
}

// --- status checks ---

// TLSCertInfo describes the certificate served for the domain.
type TLSCertInfo struct {
	Issuer   string    `json:"issuer"`
	NotAfter time.Time `json:"not_after"`
}

// TLSProber connects to the TLS edge and returns the verified
// certificate it serves for domain.
type TLSProber interface {
	Probe(ctx context.Context, domain string) (TLSCertInfo, error)
}

// edgeProber dials the TLS edge (Caddy) directly with the domain as SNI,
// so the check doesn't depend on hairpin routing to the public IP. The
// first handshake for a new domain makes Caddy obtain the certificate.
type edgeProber struct{ addr string }

func (p edgeProber) Probe(ctx context.Context, domain string) (TLSCertInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{ServerName: domain, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", p.addr)
	if err != nil {
		return TLSCertInfo{}, err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return TLSCertInfo{}, errors.New("no certificate presented")
	}
	issuer := certs[0].Issuer.Organization
	name := certs[0].Issuer.CommonName
	if len(issuer) > 0 {
		name = strings.Join(issuer, ", ") + " (" + certs[0].Issuer.CommonName + ")"
	}
	return TLSCertInfo{Issuer: name, NotAfter: certs[0].NotAfter}, nil
}

func (s *Server) tlsProber() TLSProber {
	if s.TLSProbe != nil {
		return s.TLSProbe
	}
	return edgeProber{addr: envOrDefault("RMM_TLS_PROBE_ADDR", "caddy:443")}
}

func envOrDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// publicIP is this server's public address: RMM_PUBLIC_IP, else asked
// from a what's-my-IP service (best effort, cached).
func (s *Server) publicIP(ctx context.Context) string {
	if v := strings.TrimSpace(os.Getenv("RMM_PUBLIC_IP")); v != "" {
		return v
	}
	s.platformMu.Lock()
	ip, at := s.publicIPCache, s.publicIPAt
	s.platformMu.Unlock()
	if ip != "" && time.Since(at) < 10*time.Minute {
		return ip
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		envOrDefault("RMM_PUBLIC_IP_URL", "https://api.ipify.org"), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ip
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	a, err := netip.ParseAddr(strings.TrimSpace(string(b)))
	if resp.StatusCode != http.StatusOK || err != nil {
		return ip
	}
	s.platformMu.Lock()
	s.publicIPCache, s.publicIPAt = a.String(), time.Now()
	s.platformMu.Unlock()
	return a.String()
}

type dnsStatus struct {
	OK        bool     `json:"ok"`
	Addresses []string `json:"addresses"`
	Expected  string   `json:"expected"`
	Error     string   `json:"error,omitempty"`
}

type certStatus struct {
	OK    bool         `json:"ok"`
	Cert  *TLSCertInfo `json:"cert,omitempty"`
	Error string       `json:"error,omitempty"`
}

type tlsStatus struct {
	Domain      string     `json:"domain"`
	DNS         dnsStatus  `json:"dns"`
	Certificate certStatus `json:"certificate"`
	// Ready: the domain serves a valid certificate, so forcing HTTPS is safe.
	Ready bool `json:"ready"`
}

// resolver is swappable in tests.
var lookupHost = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

func (s *Server) checkTLS(ctx context.Context, domain string) tlsStatus {
	st := tlsStatus{Domain: domain}
	st.DNS.Expected = s.publicIP(ctx)
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	addrs, err := lookupHost(lctx, domain)
	cancel()
	if err != nil {
		st.DNS.Error = "no DNS record found for " + domain
	} else {
		st.DNS.Addresses = addrs
		st.DNS.OK = st.DNS.Expected == "" // can't compare: don't block on it
		for _, a := range addrs {
			if a == st.DNS.Expected {
				st.DNS.OK = true
			}
		}
		if !st.DNS.OK {
			st.DNS.Error = fmt.Sprintf("%s points to %s, not this server (%s)",
				domain, strings.Join(addrs, ", "), st.DNS.Expected)
		}
	}
	// The certificate is only attempted once DNS is right: Let's Encrypt
	// validates through DNS, and failed attempts count against its rate
	// limits.
	if st.DNS.OK {
		info, err := s.tlsProber().Probe(ctx, domain)
		if err != nil {
			st.Certificate.Error = err.Error()
		} else {
			st.Certificate.OK = true
			st.Certificate.Cert = &info
		}
	}
	st.Ready = st.DNS.OK && st.Certificate.OK
	return st
}

// --- handlers (operator tenant Owners only) ---

// requireOperator admits only tenant-wide tenant.manage holders of the
// operator tenant: platform settings affect every tenant.
func (s *Server) requireOperator(w http.ResponseWriter, r *http.Request) (store.PlatformSettings, bool) {
	p, _ := auth.PrincipalFrom(r.Context())
	if p == nil || !p.HasTenantWide(auth.PermTenantManage) {
		writeError(w, http.StatusForbidden, "forbidden")
		return store.PlatformSettings{}, false
	}
	s.invalidatePlatform()
	ps := s.platform(r.Context())
	if ps.OperatorTenantID == nil || *ps.OperatorTenantID != p.TenantID {
		writeError(w, http.StatusForbidden, "only the operator of this installation can change platform settings")
		return store.PlatformSettings{}, false
	}
	return ps, true
}

type platformTLSJSON struct {
	Domain     string `json:"domain"`
	ForceHTTPS bool   `json:"force_https"`
	HSTS       bool   `json:"hsts"`
	PublicIP   string `json:"public_ip"`
	// How the caller reached us right now, so the UI can offer the switch.
	RequestHTTPS bool   `json:"request_https"`
	RequestHost  string `json:"request_host"`
}

func (s *Server) handleGetPlatformTLS(w http.ResponseWriter, r *http.Request) {
	ps, ok := s.requireOperator(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, platformTLSJSON{
		Domain: ps.PublicDomain, ForceHTTPS: ps.ForceHTTPS, HSTS: ps.HSTS,
		PublicIP: s.publicIP(r.Context()), RequestHTTPS: s.Proxies.IsHTTPS(r),
		RequestHost: r.Host,
	})
}

func (s *Server) handleCheckPlatformTLS(w http.ResponseWriter, r *http.Request) {
	ps, ok := s.requireOperator(w, r)
	if !ok {
		return
	}
	var req struct {
		Domain *string `json:"domain"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	domain := ps.PublicDomain
	if req.Domain != nil {
		d, msg := NormalizeDomain(*req.Domain)
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		domain = d
	}
	if domain == "" {
		writeError(w, http.StatusBadRequest, "no domain configured")
		return
	}
	if domain != ps.PublicDomain {
		// Caddy only gets a certificate for the saved domain (see
		// handleTLSAsk), so the certificate step can't pass yet.
		st := s.checkTLS(r.Context(), domain)
		if st.DNS.OK {
			st.Certificate = certStatus{Error: "save the domain to request its certificate"}
			st.Ready = false
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusOK, s.checkTLS(r.Context(), domain))
}

func (s *Server) handleUpdatePlatformTLS(w http.ResponseWriter, r *http.Request) {
	ps, ok := s.requireOperator(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		Domain     string `json:"domain"`
		ForceHTTPS bool   `json:"force_https"`
		HSTS       bool   `json:"hsts"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	domain, msg := NormalizeDomain(req.Domain)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if domain == "" {
		req.ForceHTTPS, req.HSTS = false, false
	}
	if req.HSTS && !req.ForceHTTPS {
		writeError(w, http.StatusBadRequest, "HSTS requires redirecting HTTP to HTTPS")
		return
	}
	// Turning on (or keeping, across a domain change) the HTTPS redirect is
	// only allowed when the domain verifiably serves a valid certificate:
	// otherwise the operator would lock everyone out of the dashboard.
	if req.ForceHTTPS && (!ps.ForceHTTPS || domain != ps.PublicDomain) {
		if domain != ps.PublicDomain {
			writeError(w, http.StatusConflict, "save the new domain first and check that its certificate is active, then enable the redirect")
			return
		}
		if st := s.checkTLS(ctx, domain); !st.Ready {
			writeJSONStatus(w, http.StatusConflict, "the domain doesn't serve a valid certificate yet — run the check first", st)
			return
		}
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := store.SavePlatformTLS(ctx, tx, domain, req.ForceHTTPS, req.HSTS, p.UserID); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "platform.tls.update", "tenant", p.TenantID, map[string]any{
			"domain": domain, "force_https": req.ForceHTTPS, "hsts": req.HSTS,
			"previous_domain": ps.PublicDomain,
		})
	})
	s.invalidatePlatform()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "domain": domain})
}

func writeJSONStatus(w http.ResponseWriter, code int, msg string, st tlsStatus) {
	writeJSON(w, code, map[string]any{"error": msg, "status": st})
}

// --- internal endpoints for the TLS edge (RMM_INTERNAL_LISTEN) ---

// EdgeHandler serves the endpoints Caddy calls. It must only be reachable
// from the proxy network, never published.
func (s *Server) EdgeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tls/ask", s.handleTLSAsk)
	mux.HandleFunc("GET /http-gate", s.handleHTTPGate)
	return mux
}

// handleTLSAsk approves on-demand certificate issuance only for the
// configured domain, so stray SNI names can't make us request (and burn
// rate limits on) arbitrary certificates.
func (s *Server) handleTLSAsk(w http.ResponseWriter, r *http.Request) {
	d := strings.ToLower(strings.TrimSuffix(r.URL.Query().Get("domain"), "."))
	ps := s.platform(r.Context())
	if d != "" && ps.PublicDomain != "" && d == ps.PublicDomain {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// handleHTTPGate is Caddy's forward_auth target for plain-HTTP requests:
// 200 lets the request through, a 308 is returned to the client as is.
func (s *Server) handleHTTPGate(w http.ResponseWriter, r *http.Request) {
	ps := s.platform(r.Context())
	uri := r.Header.Get("X-Forwarded-Uri")
	if uri == "" || !strings.HasPrefix(uri, "/") {
		uri = "/"
	}
	if !ps.ForceHTTPS || ps.PublicDomain == "" || strings.HasPrefix(uri, "/.well-known/acme-challenge/") {
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "https://"+ps.PublicDomain+uri, http.StatusPermanentRedirect)
}

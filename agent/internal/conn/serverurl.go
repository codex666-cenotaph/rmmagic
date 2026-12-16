package conn

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/tlsconf"
)

// AllowInsecureEnv is the environment variable that opts an agent into
// talking to a plain-HTTP server on a non-loopback host. Same effect as
// `--allow-insecure` on enroll/run or "allow_insecure": true in
// identity.json.
const AllowInsecureEnv = "RMM_ALLOW_INSECURE"

// ErrInsecureServerURL is returned (wrapped) when the server URL is plain
// HTTP to a remote host and no opt-in was given. Commands from the server
// run as root and their frames are not signed end to end, so the channel
// itself has to be authenticated: that is what TLS provides.
var ErrInsecureServerURL = errors.New("plain-HTTP server URL refused")

// InsecureAllowedByEnv reports whether RMM_ALLOW_INSECURE is set to a true
// value (1, true, yes, on).
func InsecureAllowedByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(AllowInsecureEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// CheckServerURL validates and normalizes a server base URL. https:// is
// always accepted; http:// only for a loopback host (localhost, 127.0.0.0/8,
// ::1) or when allowInsecure is set. insecure reports that the URL is plain
// HTTP to a remote host accepted only because of the opt-in, so the caller
// can warn loudly. Mirrors the collector's NormalizeServerURL.
func CheckServerURL(raw string, allowInsecure bool) (normalized string, insecure bool, err error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", false, fmt.Errorf("invalid server URL %q: want https://host[:port]", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return s, false, nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return s, false, nil
		}
		if allowInsecure {
			return s, true, nil
		}
		return "", false, fmt.Errorf("%w: %q is plain HTTP to a remote host. The agent runs the "+
			"server's commands as root, so it only talks to a remote server over https://. "+
			"Use the server's https:// address, or, on a trusted network only, pass "+
			"--allow-insecure (or set %s=1)", ErrInsecureServerURL, raw, AllowInsecureEnv)
	default:
		return "", false, fmt.Errorf("invalid server URL %q: scheme must be https://", raw)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// InsecureWarning is the message logged whenever the agent uses a
// plain-HTTP server URL under the opt-in.
const InsecureWarning = "INSECURE: plain-HTTP server URL allowed by opt-in. Commands from this " +
	"server run as root and travel unencrypted and unauthenticated: anyone on the network path " +
	"can run code on this device. Use https:// outside of isolated test networks."

// maxRedirects caps how many redirects one agent request follows.
const maxRedirects = 5

// RedirectPolicy is the CheckRedirect for every HTTP client the agent uses
// to reach its server (enrollment, uploads, release downloads, the gateway
// WebSocket handshake). Go follows redirects by default, which would let a
// response carry the agent past CheckServerURL; so each hop must pass:
//
//   - the same rule as the configured server URL (https://, or http:// to a
//     loopback host, or http:// anywhere only with the insecure opt-in);
//   - no downgrade: once a request started on https:// it never continues
//     on http://, opt-in or not;
//   - a request carrying the device signature (X-Signature) stays on the
//     host it was signed for. Go forwards custom headers to other hosts,
//     and a captured signature is replayable within the skew window.
func RedirectPolicy(allowInsecure bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		first := via[0]
		target := req.URL.Scheme + "://" + req.URL.Host
		if _, _, err := CheckServerURL(target, allowInsecure); err != nil {
			return fmt.Errorf("redirect to %s refused: %w", target, err)
		}
		if strings.EqualFold(first.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("%w: redirect from https:// to %s refused", ErrInsecureServerURL, target)
		}
		if first.Header.Get("X-Signature") != "" && !strings.EqualFold(req.URL.Host, first.URL.Host) {
			return fmt.Errorf("redirect of a signed request to another host (%s) refused", req.URL.Host)
		}
		return nil
	}
}

// NewHTTPClient returns an HTTP client for talking to the server, with
// RedirectPolicy applied. timeout 0 means none (required for the
// WebSocket dialer, which applies its own deadline).
func NewHTTPClient(timeout time.Duration, allowInsecure bool) *http.Client {
	return &http.Client{Transport: serverTransport, Timeout: timeout, CheckRedirect: RedirectPolicy(allowInsecure)}
}

// serverTransport is the transport of NewHTTPClient's clients: Go's
// default transport with the TLS client config of shared/tlsconf (TLS 1.3
// only, hybrid post-quantum key exchange X25519MLKEM768 offered). Tests
// replace it.
var serverTransport http.RoundTripper = defaultServerTransport()

func defaultServerTransport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = tlsconf.Apply(t.TLSClientConfig)
	return t
}

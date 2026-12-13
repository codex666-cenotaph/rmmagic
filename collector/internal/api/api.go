// Package api talks to the rmmagic server: enrollment and the two
// signed calls a collector can make (fetch targets, post snapshots).
package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/collector/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// HTTPClient builds the client for the server: system roots plus an
// optional extra CA bundle (private PKI).
func HTTPClient(caFile string) (*http.Client, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s holds no PEM certificates", caFile)
		}
		cfg.RootCAs = pool
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	return &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: sameOriginRedirect}, nil
}

// sameOriginRedirect keeps every request on the scheme and host it was
// sent to. All collector requests carry the enrollment token or the
// collector's signature, and Go forwards custom headers across hosts, so
// a redirect elsewhere (or a downgrade to http://) is refused.
func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("stopped after 5 redirects")
	}
	first := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, first.Scheme) || !strings.EqualFold(req.URL.Host, first.Host) {
		return fmt.Errorf("redirect to %s://%s refused: the collector only follows redirects on its server's own origin",
			req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// NormalizeServerURL requires https (http only for a loopback host:
// localhost, 127.0.0.0/8 or ::1, matched on the parsed host, not a
// prefix, so http://localhost.evil.example is refused).
func NormalizeServerURL(raw string) (string, error) {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	p, err := url.Parse(u)
	if err != nil || p.Host == "" || p.Hostname() == "" {
		return "", fmt.Errorf("server URL must start with https://")
	}
	switch strings.ToLower(p.Scheme) {
	case "https":
	case "http":
		h := p.Hostname()
		ip := net.ParseIP(h)
		if !strings.EqualFold(h, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("server URL must start with https://")
		}
	default:
		return "", fmt.Errorf("server URL must start with https://")
	}
	return u, nil
}

func readMachineID() string {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Enroll registers the identity with the server using a collector
// enrollment token and records the assigned collector id.
func Enroll(ctx context.Context, hc *http.Client, id *identity.Identity, token string) error {
	host, _ := os.Hostname()
	req := hardware.EnrollRequest{
		Token: token, Hostname: host, MachineID: readMachineID(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, Version: version.Version,
		Pubkey:    base64.StdEncoding.EncodeToString(id.SignKey.Public().(ed25519.PublicKey)),
		BoxPubkey: base64.StdEncoding.EncodeToString(id.BoxPub[:]),
	}
	raw, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, "POST", id.ServerURL+"/collector/v1/enroll", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(hr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("enrollment refused (%d): %s", resp.StatusCode, serverMessage(body))
	}
	var out hardware.EnrollResponse
	if err := json.Unmarshal(body, &out); err != nil || out.CollectorID == "" {
		return fmt.Errorf("unexpected enrollment response: %s", body)
	}
	id.CollectorID = out.CollectorID
	return nil
}

func serverMessage(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}
	return strings.TrimSpace(string(body))
}

// Client makes signed requests for an enrolled collector.
type Client struct {
	HTTP *http.Client
	ID   *identity.Identity
}

// ErrUnauthorized: the server no longer accepts this collector
// (revoked or deleted).
var ErrUnauthorized = fmt.Errorf("the server refused the collector's signature (revoked?)")

func (c *Client) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	signed := body
	if method == "GET" {
		signed = []byte(path)
	}
	hr, err := http.NewRequestWithContext(ctx, method, c.ID.ServerURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	hr.Header.Set(hardware.HeaderCollectorID, c.ID.CollectorID)
	hr.Header.Set(hardware.HeaderTimestamp, strconv.FormatInt(now, 10))
	hr.Header.Set(hardware.HeaderSignature, base64.StdEncoding.EncodeToString(devicesig.SignRequest(c.ID.SignKey, now, signed)))
	hr.Header.Set("X-Collector-Version", version.Version)
	if body != nil {
		hr.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, serverMessage(out))
	}
	return out, nil
}

// Targets fetches the BMC targets assigned to this collector.
func (c *Client) Targets(ctx context.Context) ([]hardware.Target, error) {
	b, err := c.do(ctx, "GET", "/collector/v1/targets", nil)
	if err != nil {
		return nil, err
	}
	var tr hardware.TargetsResponse
	if err := json.Unmarshal(b, &tr); err != nil {
		return nil, err
	}
	return tr.Targets, nil
}

// PostSnapshots uploads snapshots (at most MaxSnapshotsPerRequest).
func (c *Client) PostSnapshots(ctx context.Context, snaps []hardware.Snapshot) error {
	for len(snaps) > 0 {
		n := min(len(snaps), hardware.MaxSnapshotsPerRequest)
		raw, err := json.Marshal(hardware.SnapshotsRequest{Version: version.Version, Snapshots: snaps[:n]})
		if err != nil {
			return err
		}
		if _, err := c.do(ctx, "POST", "/collector/v1/snapshots", raw); err != nil {
			return err
		}
		snaps = snaps[n:]
	}
	return nil
}

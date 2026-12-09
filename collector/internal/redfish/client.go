// Package redfish polls a BMC (HPE iLO 5/6; generic Redfish where the
// resources are standard) read-only and normalizes what it finds into
// a hardware.Snapshot.
//
// Security properties:
//   - TLS is verified by pinning the SHA-256 of the BMC's leaf
//     certificate (BMCs ship self-signed certificates); the connection
//     is refused before any credential is sent when it does not match.
//   - Only GET requests, plus creating and deleting its own Redfish
//     session. Use an iLO account with the Login privilege only.
//   - No proxy from the environment, no redirects.
package redfish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrNotPinned: the target has no pinned certificate yet.
var ErrNotPinned = errors.New("certificate not pinned yet: compare the fingerprint and trust it in the RMM")

// ErrFingerprintMismatch: the BMC presented another certificate.
var ErrFingerprintMismatch = errors.New("the BMC certificate does not match the pinned fingerprint")

// FingerprintOf returns the lowercase hex SHA-256 of a DER certificate.
func FingerprintOf(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// BaseURL turns host[:port] into https://host[:port].
func BaseURL(address string) string {
	return "https://" + strings.TrimSuffix(address, "/")
}

func hostPort(address string) string {
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address
	}
	return net.JoinHostPort(strings.Trim(address, "[]"), "443")
}

// Fingerprint connects to the BMC and returns its leaf certificate's
// fingerprint, without sending anything else.
func Fingerprint(ctx context.Context, address string) (string, error) {
	d := tls.Dialer{Config: &tls.Config{
		InsecureSkipVerify: true, // fingerprint discovery only; nothing is sent
		MinVersion:         tls.VersionTLS12,
	}}
	d.NetDialer = &net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", hostPort(address))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("no certificate presented")
	}
	return FingerprintOf(certs[0].Raw), nil
}

// Client is a Redfish session to one BMC.
type Client struct {
	base     string
	user     string
	pass     string
	pinned   string
	http     *http.Client
	mu       sync.Mutex
	token    string
	session  string
	observed string
}

// New returns a client that only talks to a BMC presenting the
// certificate with the pinned fingerprint.
func New(address, pinnedFingerprint, user, pass string) *Client {
	c := &Client{base: BaseURL(address), user: user, pass: pass, pinned: strings.ToLower(pinnedFingerprint)}
	tr := &http.Transport{
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Chain/host verification is replaced by the pin below.
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("no certificate presented")
				}
				fp := FingerprintOf(cs.PeerCertificates[0].Raw)
				c.mu.Lock()
				c.observed = fp
				c.mu.Unlock()
				if c.pinned == "" {
					return ErrNotPinned
				}
				if subtle.ConstantTimeCompare([]byte(fp), []byte(c.pinned)) != 1 {
					return ErrFingerprintMismatch
				}
				return nil
			},
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
	}
	c.http = &http.Client{
		Transport: tr,
		Timeout:   60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not followed")
		},
	}
	return c
}

// Observed returns the fingerprint of the last certificate seen.
func (c *Client) Observed() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.observed
}

// Close logs out of the Redfish session and drops idle connections.
func (c *Client) Close(ctx context.Context) {
	c.mu.Lock()
	session, token := c.session, c.token
	c.session, c.token = "", ""
	c.mu.Unlock()
	if session != "" {
		req, err := http.NewRequestWithContext(ctx, "DELETE", c.abs(session), nil)
		if err == nil {
			req.Header.Set("X-Auth-Token", token)
			if resp, err := c.http.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}
	c.http.CloseIdleConnections()
}

func (c *Client) abs(path string) string {
	if strings.HasPrefix(path, "https://") {
		// Only same-origin absolute links.
		if strings.HasPrefix(path, c.base+"/") {
			return path
		}
		return c.base + "/invalid-cross-origin-link"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.base + path
}

func (c *Client) login(ctx context.Context) error {
	body, _ := json.Marshal(map[string]string{"UserName": c.user, "Password": c.pass})
	req, err := http.NewRequestWithContext(ctx, "POST", c.abs("/redfish/v1/SessionService/Sessions/"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errors.New("login refused: check the BMC account name and password")
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("login failed: HTTP %d", resp.StatusCode)
	}
	token := resp.Header.Get("X-Auth-Token")
	if token == "" {
		return errors.New("login returned no session token")
	}
	loc := resp.Header.Get("Location")
	if i := strings.Index(loc, "/redfish/"); i >= 0 {
		loc = loc[i:]
	}
	c.mu.Lock()
	c.token, c.session = token, loc
	c.mu.Unlock()
	return nil
}

// maxDoc bounds a single Redfish document.
const maxDoc = 8 << 20

// Get fetches a Redfish resource into out, logging in (again) when the
// session is missing or expired.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	loggedIn := false
	for {
		c.mu.Lock()
		token := c.token
		c.mu.Unlock()
		if token == "" {
			if loggedIn {
				return errors.New("the BMC refused a fresh session token")
			}
			if err := c.login(ctx); err != nil {
				return err
			}
			loggedIn = true
			continue
		}
		req, err := http.NewRequestWithContext(ctx, "GET", c.abs(path), nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-Auth-Token", token)
		req.Header.Set("Accept", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxDoc))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			c.mu.Lock()
			c.token, c.session = "", ""
			c.mu.Unlock()
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			return errNotFound
		}
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
		}
		return json.Unmarshal(b, out)
	}
}

var errNotFound = errors.New("not found")

package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
)

// acme-dns (github.com/joohoi/acme-dns) lets a customer authorize
// certificates for their own name with a one-time DNS change: they point
// _acme-challenge.<name> (CNAME) at a name we registered on our acme-dns
// server, and the proxy's Caddy answers DNS-01 challenges by updating that
// name's TXT record through acme-dns's API. A fixed TXT record can't do
// this: Let's Encrypt asks for a new token on every issuance and renewal.

// ACMEDNSConfig is the platform's acme-dns server: APIURL is how the
// control plane registers names; ProxyURL how the clusters' proxies
// update them (default: APIURL).
type ACMEDNSConfig struct {
	APIURL   string
	ProxyURL string
}

// ACMEDNS is read from RMM_ACMEDNS_URL / RMM_ACMEDNS_PROXY_URL; DNS-01
// validation is unavailable when APIURL is empty.
var ACMEDNS = ACMEDNSConfig{
	APIURL:   strings.TrimRight(os.Getenv("RMM_ACMEDNS_URL"), "/"),
	ProxyURL: strings.TrimRight(os.Getenv("RMM_ACMEDNS_PROXY_URL"), "/"),
}

func (c ACMEDNSConfig) Enabled() bool { return c.APIURL != "" }

func (c ACMEDNSConfig) proxyURL() string {
	if c.ProxyURL != "" {
		return c.ProxyURL
	}
	return c.APIURL
}

// ACMEDNSAccount is one acme-dns registration (one host name).
type ACMEDNSAccount struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	Subdomain  string `json:"subdomain"`
	FullDomain string `json:"fulldomain"`
	ServerURL  string `json:"server_url"`
}

var ErrACMEDNSDisabled = errors.New("DNS validation is not configured on this server (RMM_ACMEDNS_URL)")

var acmeDNSClient = &http.Client{Timeout: 15 * time.Second}

// Register creates an acme-dns account for one host name.
func (c ACMEDNSConfig) Register(ctx context.Context) (ACMEDNSAccount, error) {
	if !c.Enabled() {
		return ACMEDNSAccount{}, ErrACMEDNSDisabled
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL+"/register", bytes.NewReader([]byte("{}")))
	if err != nil {
		return ACMEDNSAccount{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := acmeDNSClient.Do(req)
	if err != nil {
		return ACMEDNSAccount{}, fmt.Errorf("acme-dns: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return ACMEDNSAccount{}, fmt.Errorf("acme-dns register: HTTP %d: %s", resp.StatusCode, tail(strings.TrimSpace(string(body)), 200))
	}
	var a ACMEDNSAccount
	if err := json.Unmarshal(body, &a); err != nil {
		return ACMEDNSAccount{}, fmt.Errorf("acme-dns register: %w", err)
	}
	if a.Username == "" || a.Password == "" || a.Subdomain == "" || a.FullDomain == "" {
		return ACMEDNSAccount{}, errors.New("acme-dns register: incomplete answer")
	}
	a.FullDomain = strings.TrimSuffix(strings.ToLower(a.FullDomain), ".")
	a.ServerURL = c.proxyURL()
	return a, nil
}

func acmeDNSAD(tenantID uuid.UUID, hostname string) []byte {
	return []byte("cloud-domain-acmedns:" + tenantID.String() + ":" + hostname)
}

func SealACMEDNS(box *secrets.Box, tenantID uuid.UUID, hostname string, a ACMEDNSAccount) ([]byte, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	return box.Seal(raw, acmeDNSAD(tenantID, hostname))
}

func OpenACMEDNS(box *secrets.Box, tenantID uuid.UUID, hostname string, sealed []byte) (ACMEDNSAccount, error) {
	var a ACMEDNSAccount
	raw, err := box.Open(sealed, acmeDNSAD(tenantID, hostname))
	if err != nil {
		return a, err
	}
	err = json.Unmarshal(raw, &a)
	return a, err
}

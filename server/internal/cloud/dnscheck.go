package cloud

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Resolver is the DNS lookups a domain check needs (net.Resolver).
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
}

// DNSInstruction is a record a customer has to create for a host name.
type DNSInstruction struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	Note  string `json:"note,omitempty"`
}

// DomainInstructions are the DNS records that make a custom host name
// work: the name itself pointing at the cluster, and for dns01 the
// _acme-challenge delegation (which alone is enough for the certificate).
func DomainInstructions(d store.CloudTenantDomain, cl store.CloudCluster) []DNSInstruction {
	if d.Kind != "custom" {
		return []DNSInstruction{}
	}
	typ := "A"
	if ip := net.ParseIP(cl.PublicIP); ip != nil && ip.To4() == nil {
		typ = "AAAA"
	}
	out := []DNSInstruction{{Name: d.Hostname, Type: typ, Value: cl.PublicIP,
		Note: "or a CNAME to a name that resolves to it; remove other A/AAAA records"}}
	if d.Validation == "dns01" && d.ACMEDNSTarget != nil {
		out = append(out, DNSInstruction{Name: "_acme-challenge." + d.Hostname, Type: "CNAME",
			Value: *d.ACMEDNSTarget, Note: "one-time; lets the certificate be issued before the name points here"})
	}
	return out
}

// VerifyDomain checks that a custom host name's DNS is ready for its
// certificate:
//   - http01: every address the name resolves to is the cluster's public
//     IP (Let's Encrypt connects to one of them, preferring IPv6);
//   - dns01:  _acme-challenge.<name> is a CNAME to our acme-dns name.
func VerifyDomain(ctx context.Context, r Resolver, d store.CloudTenantDomain, publicIP string) error {
	switch d.Validation {
	case "dns01":
		if d.ACMEDNSTarget == nil || *d.ACMEDNSTarget == "" {
			return fmt.Errorf("no acme-dns registration for %s", d.Hostname)
		}
		want := strings.ToLower(strings.TrimSuffix(*d.ACMEDNSTarget, "."))
		name := "_acme-challenge." + d.Hostname
		got, err := r.LookupCNAME(ctx, name)
		if err != nil {
			return fmt.Errorf("%s has no CNAME record yet (want %s)", name, want)
		}
		got = strings.ToLower(strings.TrimSuffix(got, "."))
		if got != want {
			return fmt.Errorf("%s points to %s, not %s", name, got, want)
		}
		return nil
	default:
		want := net.ParseIP(publicIP)
		if want == nil {
			return fmt.Errorf("the cluster's public IP %q is not an IP address", publicIP)
		}
		addrs, err := r.LookupHost(ctx, d.Hostname)
		if err != nil || len(addrs) == 0 {
			return fmt.Errorf("%s does not resolve yet (want %s)", d.Hostname, publicIP)
		}
		for _, a := range addrs {
			ip := net.ParseIP(a)
			if ip == nil || !ip.Equal(want) {
				return fmt.Errorf("%s resolves to %s, not only %s", d.Hostname, strings.Join(addrs, ", "), publicIP)
			}
		}
		return nil
	}
}

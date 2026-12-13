package clientip

import (
	"net/http/httptest"
	"testing"
)

func mustResolver(t *testing.T, s string) *Resolver {
	t.Helper()
	p, err := ParseTrusted(s)
	if err != nil {
		t.Fatal(err)
	}
	return New(p)
}

func TestParseTrusted(t *testing.T) {
	p, err := ParseTrusted(" 10.0.0.0/8, 172.16.0.0/12 192.0.2.7,fd00::/8 ")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 4 || p[2].String() != "192.0.2.7/32" {
		t.Fatalf("got %v", p)
	}
	if p, err := ParseTrusted(""); err != nil || len(p) != 0 {
		t.Fatalf("empty: %v %v", p, err)
	}
	for _, bad := range []string{"10.0.0.0/33", "nginx", "10.0.0.0/8,,x"} {
		if _, err := ParseTrusted(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestIP(t *testing.T) {
	r := mustResolver(t, "172.16.0.0/12,10.1.0.0/16")
	cases := []struct {
		name, remote, xff, xri, want string
	}{
		{"no proxy, no headers", "203.0.113.5:4000", "", "", "203.0.113.5"},
		{"untrusted peer spoofs XFF", "203.0.113.5:4000", "198.51.100.1", "", "203.0.113.5"},
		{"untrusted peer spoofs X-Real-IP", "203.0.113.5:4000", "", "198.51.100.1", "203.0.113.5"},
		{"trusted peer, X-Real-IP only", "172.18.0.3:5000", "", "198.51.100.9", "198.51.100.9"},
		{"trusted peer, XFF", "172.18.0.3:5000", "198.51.100.9", "198.51.100.9", "198.51.100.9"},
		// nginx appends $remote_addr to whatever the client sent: the
		// client-supplied left part is ignored.
		{"trusted peer, client-forged XFF prefix", "172.18.0.3:5000", "1.2.3.4, 198.51.100.9", "198.51.100.9", "198.51.100.9"},
		{"chain of trusted proxies", "172.18.0.3:5000", "1.2.3.4, 198.51.100.9, 10.1.2.3", "10.1.2.3", "198.51.100.9"},
		{"all hops trusted -> X-Real-IP", "172.18.0.3:5000", "10.1.2.3", "198.51.100.9", "198.51.100.9"},
		{"trusted peer, garbage headers", "172.18.0.3:5000", "nonsense", "also-nonsense", "172.18.0.3"},
		{"trusted peer, no headers", "172.18.0.3:5000", "", "", "172.18.0.3"},
		{"ipv6 client", "172.18.0.3:5000", "2001:db8::1", "", "2001:db8::1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = c.remote
			if c.xff != "" {
				req.Header.Set("X-Forwarded-For", c.xff)
			}
			if c.xri != "" {
				req.Header.Set("X-Real-IP", c.xri)
			}
			if got := r.IP(req); got != c.want {
				t.Fatalf("IP() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNilResolverUsesPeer(t *testing.T) {
	var r *Resolver
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "172.18.0.3:5000"
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	req.Header.Set("X-Real-IP", "198.51.100.9")
	if got := r.IP(req); got != "172.18.0.3" {
		t.Fatalf("got %q", got)
	}
}

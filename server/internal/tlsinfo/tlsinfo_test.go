package tlsinfo

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

type trustAll bool

func (t trustAll) FromTrustedProxy(*http.Request) bool { return bool(t) }

func TestFromRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set(HeaderProtocol, "TLSv1.3")
	r.Header.Set(HeaderCipher, "TLS_AES_256_GCM_SHA384")
	r.Header.Set(HeaderGroup, "0x11ec")

	if f := FromRequest(r, trustAll(false)); f.Known() {
		t.Fatalf("headers believed from an untrusted peer: %+v", f)
	}
	if f := FromRequest(r, nil); f.Known() {
		t.Fatalf("headers believed without a trust config: %+v", f)
	}
	f := FromRequest(r, trustAll(true))
	if f.Source != "proxy" || f.Protocol != "TLSv1.3" || f.Group != "X25519MLKEM768" || GroupKind(f.Group) != "hybrid" {
		t.Fatalf("%+v", f)
	}

	r.Header.Set(HeaderProtocol, "-")
	if f := FromRequest(r, trustAll(true)); f.Protocol != "none" || f.Group != "" {
		t.Fatalf("plain HTTP at the front: %+v", f)
	}
	r.Header.Del(HeaderProtocol)
	if f := FromRequest(r, trustAll(true)); f.Known() {
		t.Fatalf("no headers: %+v", f)
	}

	// Junk is bounded and stripped.
	r.Header.Set(HeaderProtocol, "TLSv1.3\x00<script>"+string(make([]byte, 200)))
	if f := FromRequest(r, trustAll(true)); len(f.Protocol) > 64 {
		t.Fatalf("unbounded: %q", f.Protocol)
	}

	// Direct TLS wins over headers.
	r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256, CurveID: tls.X25519}
	if f := FromRequest(r, trustAll(true)); f.Source != "direct" || f.Group != "X25519" || GroupKind(f.Group) != "classical" {
		t.Fatalf("direct: %+v", f)
	}
}

func TestNormalizeGroup(t *testing.T) {
	for in, want := range map[string]string{
		"X25519MLKEM768": "X25519MLKEM768", "x25519mlkem768": "X25519MLKEM768", "0x11EC": "X25519MLKEM768",
		"x25519": "X25519", "0x1d": "X25519", "prime256v1": "P-256", "secp384r1": "P-384",
		"SecP256r1MLKEM768": "SecP256r1MLKEM768", "": "", "-": "",
	} {
		if got := NormalizeGroup(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if GroupName(tls.X25519MLKEM768) != "X25519MLKEM768" || GroupName(tls.CurveP256) != "P-256" {
		t.Fatal(GroupName(tls.X25519MLKEM768), GroupName(tls.CurveP256))
	}
	if GroupKind("MLKEM1024") != "pq" || GroupKind("") != "" || GroupKind("P-256") != "classical" {
		t.Fatal("GroupKind")
	}
}

func TestParseFront(t *testing.T) {
	f := ParseFront("tls=on; protocols=TLSv1.3; groups=X25519MLKEM768:X25519; hybrid=available; openssl=OpenSSL 3.5.4 30 Sep 2025; cert_key=EC P-256; cert_sig=ecdsa-with-SHA256")
	if f.TLS != "on" || f.Hybrid != "available" || f.Groups != "X25519MLKEM768:X25519" || f.CertKey != "EC P-256" || f.OpenSSL != "OpenSSL 3.5.4 30 Sep 2025" {
		t.Fatalf("%+v", f)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set(HeaderFront, "tls=on; hybrid=available")
	if FrontFromRequest(r, trustAll(false)).TLS != "" {
		t.Fatal("front facts believed from an untrusted peer")
	}
}

package devicesig

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

func key(t *testing.T) *hybridsig.PrivateKey {
	t.Helper()
	k, err := hybridsig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestChallenge(t *testing.T) {
	k := key(t)
	nonce := bytes.Repeat([]byte{7}, 32)
	sig, err := SignChallenge(k, "dev-1", nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyChallenge(k.Public(), "dev-1", nonce, sig); err != nil {
		t.Fatalf("valid challenge refused: %v", err)
	}
	if VerifyChallenge(k.Public(), "dev-2", nonce, sig) == nil {
		t.Fatal("challenge for another device accepted")
	}
	if VerifyChallenge(k.Public(), "dev-1", bytes.Repeat([]byte{8}, 32), sig) == nil {
		t.Fatal("challenge for another nonce accepted")
	}
	if VerifyChallenge(key(t).Public(), "dev-1", nonce, sig) == nil {
		t.Fatal("challenge from another key accepted")
	}
	// A challenge signature is not a request signature and vice versa.
	reqSig, _ := SignRequest(k, RoleDevice, "dev-1", "POST", "/agent/v1/stats", 1, nonce)
	if VerifyChallenge(k.Public(), "dev-1", nonce, reqSig) == nil {
		t.Fatal("request signature accepted as challenge")
	}
}

func TestRequestBinding(t *testing.T) {
	k := key(t)
	body := []byte(`{"samples":[]}`)
	sig, err := SignRequest(k, RoleDevice, "dev-1", "POST", "/agent/v1/stats", 1000, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRequest(k.Public(), RoleDevice, "dev-1", "POST", "/agent/v1/stats", 1000, body, sig); err != nil {
		t.Fatalf("valid request refused: %v", err)
	}
	type mut struct {
		name            string
		role            Role
		id, method, uri string
		ts              int64
		body            []byte
	}
	for _, m := range []mut{
		{"other endpoint", RoleDevice, "dev-1", "POST", "/agent/v1/inventory", 1000, body},
		{"other method", RoleDevice, "dev-1", "PUT", "/agent/v1/stats", 1000, body},
		{"other device", RoleDevice, "dev-2", "POST", "/agent/v1/stats", 1000, body},
		{"other time", RoleDevice, "dev-1", "POST", "/agent/v1/stats", 1001, body},
		{"other body", RoleDevice, "dev-1", "POST", "/agent/v1/stats", 1000, []byte(`{}`)},
		{"query added", RoleDevice, "dev-1", "POST", "/agent/v1/stats?x=1", 1000, body},
		{"collector role", RoleCollector, "dev-1", "POST", "/agent/v1/stats", 1000, body},
	} {
		if VerifyRequest(k.Public(), m.role, m.id, m.method, m.uri, m.ts, m.body, sig) == nil {
			t.Errorf("%s: accepted", m.name)
		}
	}
}

func TestHTTPRoundTrip(t *testing.T) {
	k := key(t)
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"a":1}`)
	out, _ := http.NewRequest("POST", "https://rmm.example/agent/v1/packs/results", bytes.NewReader(body))
	if err := SignHTTP(k, RoleDevice, "dev-1", out, body, now); err != nil {
		t.Fatal(err)
	}
	// What the server sees.
	in := httptest.NewRequest("POST", "/agent/v1/packs/results", bytes.NewReader(body))
	in.Header = out.Header.Clone()
	h, err := ParseHTTP(in, RoleDevice, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyHTTP(k.Public(), RoleDevice, h, in, body); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// Replayed against another endpoint.
	other := httptest.NewRequest("POST", "/agent/v1/stats", bytes.NewReader(body))
	other.Header = out.Header.Clone()
	if VerifyHTTP(k.Public(), RoleDevice, h, other, body) == nil {
		t.Fatal("signature accepted for another endpoint")
	}
	// Outside the skew window.
	if _, err := ParseHTTP(in, RoleDevice, now.Add(MaxSkew+time.Second)); err == nil {
		t.Fatal("stale timestamp accepted")
	}
	// Collector headers are not device headers.
	if _, err := ParseHTTP(in, RoleCollector, now); err == nil {
		t.Fatal("device request parsed as collector request")
	}
	// Truncated or oversized signature header.
	for _, v := range []string{in.Header.Get(HeaderSignature)[:100], in.Header.Get(HeaderSignature) + "AAAA", strings.Repeat("A", 1<<16)} {
		bad := in.Clone(in.Context())
		bad.Header = in.Header.Clone()
		bad.Header.Set(HeaderSignature, v)
		if _, err := ParseHTTP(bad, RoleDevice, now); err == nil {
			t.Fatalf("signature header of length %d accepted", len(v))
		}
	}
}

// TestHeaderSizeBudget pins the request overhead of a signed request so a
// change of scheme that would outgrow the proxy's header buffers (nginx
// large_client_header_buffers 4 16k, web/nginx.conf) fails here.
func TestHeaderSizeBudget(t *testing.T) {
	k := key(t)
	req, _ := http.NewRequest("GET", "https://rmm.example/agent/v1/releases/0b6e2f3a-1111-4222-8333-944445555666/download", nil)
	if err := SignHTTP(k, RoleDevice, "0b6e2f3a-1111-4222-8333-944445555666", req, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	line := len(HeaderSignature) + 2 + len(req.Header.Get(HeaderSignature))
	if MaxSignatureHeader != 4504 || line > 8<<10 {
		t.Fatalf("X-Signature header line is %d bytes (value %d); nginx default buffer is 8 KiB", line, MaxSignatureHeader)
	}
	total := 0
	for k, vs := range req.Header {
		for _, v := range vs {
			total += len(k) + 2 + len(v) + 2
		}
	}
	if total > 5<<10 {
		t.Fatalf("signature headers total %d bytes", total)
	}
	t.Logf("signed request overhead: X-Signature line %d bytes, all auth headers %d bytes", line, total)
}

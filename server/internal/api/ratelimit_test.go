package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/clientip"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestRateLimiterPrunesExpiredKeys(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l := newRateLimiter(3, time.Minute)
	l.now = clk.now
	for i := range 1000 {
		l.Allow(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if n := l.size(); n != 1000 {
		t.Fatalf("size = %d, want 1000", n)
	}
	clk.t = clk.t.Add(2 * time.Minute)
	l.Allow("fresh")
	if n := l.size(); n != 1 {
		t.Fatalf("after window, size = %d, want 1 (expired keys pruned)", n)
	}
}

func TestRateLimiterCapsKeyLengthAndCount(t *testing.T) {
	l := newRateLimiter(3, time.Minute)
	long := strings.Repeat("a", 60<<10)
	if !l.Allow("1.2.3.4|" + long) {
		t.Fatal("first attempt refused")
	}
	for k := range l.hits {
		if len(k) > maxLimiterKeyLen {
			t.Fatalf("stored key of %d bytes", len(k))
		}
	}
	// Hashing must not merge distinct keys' budgets.
	l.Allow("1.2.3.4|" + long)
	l.Allow("1.2.3.4|" + long)
	if l.Allow("1.2.3.4|" + long) {
		t.Fatal("hashed key not limited")
	}
	if !l.Allow("1.2.3.4|" + long + "b") {
		t.Fatal("different long key shares a budget")
	}

	l = newRateLimiter(3, time.Minute)
	l.maxKeys = 50
	for i := range 200 {
		l.Allow(fmt.Sprint("k", i))
	}
	if n := l.size(); n > 50 {
		t.Fatalf("size = %d, exceeds maxKeys", n)
	}
}

func TestRateLimiterRefusalNotRecorded(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l := newRateLimiter(2, time.Minute)
	l.now = clk.now
	l.Allow("a")
	clk.t = clk.t.Add(30 * time.Second)
	l.Allow("a")
	for range 10 {
		if l.Allow("a") {
			t.Fatal("over budget allowed")
		}
	}
	// The first attempt expires; refused attempts did not extend the lockout.
	clk.t = clk.t.Add(31 * time.Second)
	if !l.Allow("a") {
		t.Fatal("still locked out after the oldest attempt expired")
	}
}

// proxied builds a request arriving from the bundled nginx (172.18.0.2)
// on behalf of client.
func proxied(t *testing.T, method, path, body, client string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "172.18.0.2:41000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Real-IP", client)
	r.Header.Set("X-Forwarded-For", client)
	return r
}

func newLimitTestServer(t *testing.T) *Server {
	t.Helper()
	trusted, err := clientip.ParseTrusted("172.16.0.0/12")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(nil, nil, nil, true)
	s.ClientIP = clientip.New(trusted)
	return s
}

func TestLoginLockoutIsPerClientBehindProxy(t *testing.T) {
	s := newLimitTestServer(t)
	body := `{"email":"x@example.com","password":"p"}`

	// Exhaust the budget of client A (the limiter is consulted before
	// the store, so with no store these attempts are counted directly).
	for range 10 {
		if !s.loginLimiter.Allow("198.51.100.1") {
			t.Fatal("budget exhausted early")
		}
	}
	w := httptest.NewRecorder()
	s.handleLogin(w, proxied(t, "POST", "/api/v1/auth/login", body, "198.51.100.1"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("locked-out client: status %d, want 429", w.Code)
	}

	// Client B, behind the same proxy, has its own bucket.
	if ip := s.clientIP(proxied(t, "POST", "/", "", "198.51.100.2")); ip != "198.51.100.2" {
		t.Fatalf("client B resolved as %q", ip)
	}
	if s.loginLimiter.Blocked("198.51.100.2") {
		t.Fatal("client B blocked by client A's lockout")
	}

	// The proxy's own address never became a shared bucket.
	if _, ok := s.loginLimiter.hits["172.18.0.2"]; ok {
		t.Fatal("proxy address used as a limiter key")
	}
}

func TestLoginSpoofedHeaderFromUntrustedPeerIgnored(t *testing.T) {
	s := newLimitTestServer(t)
	for range 10 {
		s.loginLimiter.Allow("203.0.113.7")
	}
	// An attacker at 203.0.113.7 (not a trusted proxy) cannot escape its
	// lockout by claiming another address.
	r := httptest.NewRequest("POST", "/api/v1/auth/login",
		strings.NewReader(`{"email":"x@example.com","password":"p"}`))
	r.RemoteAddr = "203.0.113.7:5555"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", "198.51.100.99")
	r.Header.Set("X-Real-IP", "198.51.100.99")
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", w.Code)
	}
}

func TestLoginRejectsOverlongEmailBeforeLimiter(t *testing.T) {
	s := newLimitTestServer(t)
	body := fmt.Sprintf(`{"email":"%s@example.com","password":"p"}`, strings.Repeat("a", 60<<10))
	w := httptest.NewRecorder()
	s.handleLogin(w, proxied(t, "POST", "/api/v1/auth/login", body, "198.51.100.1"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", w.Code)
	}
	if n := s.loginLimiter.size(); n != 0 {
		t.Fatalf("limiter holds %d keys after a rejected over-long email", n)
	}
}

func TestLoginLockedAddressRecordsNoEmailState(t *testing.T) {
	s := newLimitTestServer(t)
	for range 10 {
		s.loginLimiter.Allow("198.51.100.1")
	}
	for i := range 50 {
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"email":"u%d@example.com","password":"p"}`, i)
		s.handleLogin(w, proxied(t, "POST", "/api/v1/auth/login", body, "198.51.100.1"))
		if w.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", w.Code)
		}
	}
	if n := s.loginLimiter.size(); n != 1 {
		t.Fatalf("limiter holds %d keys, want only the address bucket", n)
	}
}

func TestEnrollmentBudgetIsPerAddressAndAllowsRollouts(t *testing.T) {
	s := newLimitTestServer(t)
	// A rollout from one site address far exceeds the old 10/min cap.
	for i := range 200 {
		if s.enrollFailLimiter.Blocked("198.51.100.1") || !s.enrollLimiter.Allow("198.51.100.1") {
			t.Fatalf("enrollment %d refused", i)
		}
	}
	// Failed (bad token) attempts lock out only the guessing address.
	for range 10 {
		s.enrollFailLimiter.Allow("203.0.113.9")
	}
	w := httptest.NewRecorder()
	s.handleAgentEnroll(w, proxied(t, "POST", "/agent/v1/enroll",
		`{"token":"t","hostname":"h","pubkey":"x"}`, "203.0.113.9"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("guessing address: status %d, want 429", w.Code)
	}
	if s.enrollFailLimiter.Blocked("198.51.100.1") {
		t.Fatal("rollout address blocked by another address's failures")
	}
}

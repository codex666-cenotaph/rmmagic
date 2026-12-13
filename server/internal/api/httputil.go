package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const maxBodyBytes = 64 << 10 // requests in M1 are small control-plane payloads

// decodeJSON strictly decodes the request body: the content type must be
// JSON, unknown fields and trailing garbage are rejected, size is capped.
//
// Requiring application/json matters for CSRF (RMM-07): an HTML form can
// only send urlencoded, multipart or text/plain bodies, and a cross-origin
// fetch with a JSON content type needs a CORS preflight this server never
// grants.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// isJSONContentType accepts "application/json" with optional parameters
// (e.g. "; charset=utf-8").
func isJSONContentType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "application/json"
}

// jsonUnmarshalStrict mirrors decodeJSON for pre-read bodies (used when
// the raw bytes are needed for signature verification).
func jsonUnmarshalStrict(b []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeStoreError maps store/authz errors without leaking internals.
// Authorization failures on specific resources surface as 404 so the
// API does not reveal the existence of objects outside the caller's
// scope.
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, auth.ErrForbidden):
		writeError(w, http.StatusNotFound, "not found")
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// rateLimiter is a small fixed-window in-memory limiter, good enough
// for single-instance M1 (Redis-backed limiting arrives with the
// horizontal-scaling work).
//
// Memory is bounded: keys longer than maxLimiterKeyLen are stored as a
// hash, expired keys are swept at most once per window, and at most
// maxKeys keys are tracked (further new keys are refused until the
// next sweep frees room, so a flood fails closed instead of exhausting
// memory).
type rateLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	maxKeys   int
	hits      map[string][]time.Time
	lastSweep time.Time
	now       func() time.Time // tests
}

const (
	maxLimiterKeyLen     = 128
	defaultLimiterMaxKey = 100_000
)

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit: limit, window: window, maxKeys: defaultLimiterMaxKey,
		hits: map[string][]time.Time{}, now: time.Now,
	}
}

// limiterKey caps the stored key size: over-long keys are replaced by
// their SHA-256, so an attacker-chosen component (e.g. an email) cannot
// make each entry large.
func limiterKey(key string) string {
	if len(key) <= maxLimiterKeyLen {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// recent returns the timestamps of key still inside the window,
// deleting the key when none remain. Caller holds l.mu.
func (l *rateLimiter) recent(key string, cutoff time.Time) []time.Time {
	ts, ok := l.hits[key]
	if !ok {
		return nil
	}
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.hits, key)
		return nil
	}
	l.hits[key] = kept
	return kept
}

// sweep drops every expired key if the last sweep is at least every
// ago. Caller holds l.mu.
func (l *rateLimiter) sweep(now time.Time, every time.Duration) {
	if now.Sub(l.lastSweep) < every {
		return
	}
	l.lastSweep = now
	cutoff := now.Add(-l.window)
	for k := range l.hits {
		l.recent(k, cutoff)
	}
}

// Blocked reports whether key has used up its budget, without
// recording an attempt.
func (l *rateLimiter) Blocked(key string) bool {
	key = limiterKey(key)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key, now.Add(-l.window))) >= l.limit
}

// Allow records an attempt for key and reports whether it is within
// the budget. A refused attempt is not recorded.
func (l *rateLimiter) Allow(key string) bool {
	key = limiterKey(key)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now, l.window)
	kept := l.recent(key, now.Add(-l.window))
	if len(kept) >= l.limit {
		return false
	}
	if kept == nil && len(l.hits) >= l.maxKeys {
		// Sweep early, but not on every request of a flood.
		l.sweep(now, min(time.Second, l.window))
		if len(l.hits) >= l.maxKeys {
			return false
		}
	}
	l.hits[key] = append(kept, now)
	return true
}

// size is the number of tracked keys (tests).
func (l *rateLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hits)
}

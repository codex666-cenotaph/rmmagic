// Package devicesig defines how agents and BMC collectors prove who they
// are to the server, with the hybrid Ed25519 + ML-DSA-65 key generated on
// the machine at enrollment (shared/hybridsig). Two operations exist:
//
//   - the agent signs the gateway's connection challenge (a fresh 32-byte
//     nonce, bound to the device id) — domain hybridsig.DomainDeviceConnect;
//   - agents and collectors sign each HTTPS request: who sends it, the
//     method, the request URI, a unix timestamp (replay is bounded by
//     MaxSkew) and the SHA-256 of the body — domains DomainDeviceRequest and
//     DomainCollectorRequest, so a collector's request signature can never
//     pass as an agent's and a signed request for one endpoint is never
//     valid for another.
//
// Headers: X-Device-Id / X-Collector-Id, X-Timestamp and X-Signature
// (standard base64 of the 3377-byte signature: 4504 characters).
package devicesig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// MaxSkew is how far a request timestamp may deviate from server time
// before it is rejected.
const MaxSkew = 5 * time.Minute

// Header names.
const (
	HeaderDeviceID    = "X-Device-Id"
	HeaderCollectorID = "X-Collector-Id"
	HeaderTimestamp   = "X-Timestamp"
	HeaderSignature   = "X-Signature"
)

// MaxSignatureHeader is the length of the X-Signature header value. The
// bundled nginx allows 16 KiB per request header line (nginx.conf), Go's
// server 1 MiB for all headers.
var MaxSignatureHeader = base64.StdEncoding.EncodedLen(hybridsig.SignatureSize)

// Role says who signs a request.
type Role int

const (
	RoleDevice Role = iota
	RoleCollector
)

func (r Role) domain() hybridsig.Domain {
	if r == RoleCollector {
		return hybridsig.DomainCollectorRequest
	}
	return hybridsig.DomainDeviceRequest
}

// Fingerprint identifies a public key: SHA-256 of its encoding.
func Fingerprint(pub *hybridsig.PublicKey) []byte { return pub.Fingerprint() }

func field(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
	return append(b, v...)
}

func challengeMessage(deviceID string, nonce []byte) []byte {
	b := field(nil, []byte(deviceID))
	return field(b, nonce)
}

// SignChallenge signs the gateway connection nonce for deviceID.
func SignChallenge(priv *hybridsig.PrivateKey, deviceID string, nonce []byte) ([]byte, error) {
	return priv.Sign(hybridsig.DomainDeviceConnect, challengeMessage(deviceID, nonce))
}

// VerifyChallenge checks a challenge signature.
func VerifyChallenge(pub *hybridsig.PublicKey, deviceID string, nonce, sig []byte) error {
	if len(nonce) < 16 {
		return errors.New("challenge nonce too short")
	}
	return hybridsig.Verify(pub, hybridsig.DomainDeviceConnect, challengeMessage(deviceID, nonce), sig)
}

// RequestMessage is what a request signature covers. Every field is
// length-prefixed, so no two field sets encode alike.
func RequestMessage(id, method, requestURI string, unixTS int64, body []byte) []byte {
	sum := sha256.Sum256(body)
	b := field(nil, []byte(id))
	b = field(b, []byte(method))
	b = field(b, []byte(requestURI))
	b = binary.BigEndian.AppendUint64(b, uint64(unixTS))
	return field(b, sum[:])
}

// SignRequest signs a request. requestURI is the path and query exactly
// as sent (http.Request.URL.RequestURI()).
func SignRequest(priv *hybridsig.PrivateKey, role Role, id, method, requestURI string, unixTS int64, body []byte) ([]byte, error) {
	return priv.Sign(role.domain(), RequestMessage(id, method, requestURI, unixTS, body))
}

// VerifyRequest checks a request signature.
func VerifyRequest(pub *hybridsig.PublicKey, role Role, id, method, requestURI string, unixTS int64, body, sig []byte) error {
	return hybridsig.Verify(pub, role.domain(), RequestMessage(id, method, requestURI, unixTS, body), sig)
}

// SignHTTP sets the identity, timestamp and signature headers on req,
// signing body (nil for a bodyless request) and req's method and request
// URI. req must already have its final URL.
func SignHTTP(priv *hybridsig.PrivateKey, role Role, id string, req *http.Request, body []byte, now time.Time) error {
	ts := now.Unix()
	sig, err := SignRequest(priv, role, id, req.Method, req.URL.RequestURI(), ts, body)
	if err != nil {
		return err
	}
	if role == RoleCollector {
		req.Header.Set(HeaderCollectorID, id)
	} else {
		req.Header.Set(HeaderDeviceID, id)
	}
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
	return nil
}

// Headers of a signed request, parsed but not verified.
type Headers struct {
	ID        string
	Timestamp int64
	Signature []byte
}

// ParseHTTP reads the signature headers of a request for role and checks
// the timestamp window. The caller looks the key up by ID and calls
// VerifyHTTP.
func ParseHTTP(r *http.Request, role Role, now time.Time) (Headers, error) {
	h := Headers{ID: r.Header.Get(HeaderDeviceID)}
	if role == RoleCollector {
		h.ID = r.Header.Get(HeaderCollectorID)
	}
	if h.ID == "" {
		return h, errors.New("missing id")
	}
	ts, err := strconv.ParseInt(r.Header.Get(HeaderTimestamp), 10, 64)
	if err != nil {
		return h, errors.New("bad timestamp")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > MaxSkew || d < -MaxSkew {
		return h, errors.New("timestamp outside skew window")
	}
	h.Timestamp = ts
	raw := r.Header.Get(HeaderSignature)
	if len(raw) != MaxSignatureHeader {
		return h, errors.New("bad signature length")
	}
	if h.Signature, err = base64.StdEncoding.DecodeString(raw); err != nil {
		return h, errors.New("bad signature encoding")
	}
	return h, nil
}

// VerifyHTTP checks the parsed headers against pub over r's method and
// request URI and body.
func VerifyHTTP(pub *hybridsig.PublicKey, role Role, h Headers, r *http.Request, body []byte) error {
	return VerifyRequest(pub, role, h.ID, r.Method, r.URL.RequestURI(), h.Timestamp, body, h.Signature)
}

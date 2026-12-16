package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// newTestKey is a fresh hybrid identity key, as an agent or collector
// generates at enrollment.
func newTestKey(t testing.TB) *hybridsig.PrivateKey {
	t.Helper()
	k, err := hybridsig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// pubText is the enrollment form of a key's public half.
func pubText(k *hybridsig.PrivateKey) string { return hybridsig.EncodePublicKeyText(k.Public()) }

// challengeSig answers the gateway challenge like an agent.
func challengeSig(t testing.TB, k *hybridsig.PrivateKey, deviceID string, nonce []byte) []byte {
	t.Helper()
	sig, err := devicesig.SignChallenge(k, deviceID, nonce)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// signDeviceRequest adds an agent's signature headers to req (final URL).
func signDeviceRequest(t testing.TB, req *http.Request, deviceID string, k *hybridsig.PrivateKey, body []byte) {
	t.Helper()
	if err := devicesig.SignHTTP(k, devicesig.RoleDevice, deviceID, req, body, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// signCollectorRequest adds a collector's signature headers to req.
func signCollectorRequest(t testing.TB, req *http.Request, collectorID string, k *hybridsig.PrivateKey, body []byte) {
	t.Helper()
	if err := devicesig.SignHTTP(k, devicesig.RoleCollector, collectorID, req, body, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// requestSig is a device request signature for explicit fields.
func requestSig(t testing.TB, k *hybridsig.PrivateKey, deviceID, method, uri string, ts int64, body []byte) []byte {
	t.Helper()
	sig, err := devicesig.SignRequest(k, devicesig.RoleDevice, deviceID, method, uri, ts, body)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// releaseSig is the base64 update signature of an agent binary.
func releaseSig(t testing.TB, k *hybridsig.PrivateKey, bin []byte) []byte {
	t.Helper()
	sig, err := k.Sign(hybridsig.DomainAgentUpdate, bin)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// signedHeaders are the signature headers of a request to path (no query)
// for helpers that take a header map.
func signedHeaders(t testing.TB, role devicesig.Role, id string, k *hybridsig.PrivateKey, method, path string, body []byte) map[string]string {
	t.Helper()
	req, err := http.NewRequest(method, "http://rmm.test"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := devicesig.SignHTTP(k, role, id, req, body, time.Now()); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, h := range []string{devicesig.HeaderDeviceID, devicesig.HeaderCollectorID, devicesig.HeaderTimestamp, devicesig.HeaderSignature} {
		if v := req.Header.Get(h); v != "" {
			out[h] = v
		}
	}
	return out
}

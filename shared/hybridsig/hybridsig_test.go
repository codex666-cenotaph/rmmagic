package hybridsig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.json")

func mustKey(t *testing.T) *PrivateKey {
	t.Helper()
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSizes(t *testing.T) {
	k := mustKey(t)
	sig, err := k.Sign(domainTest, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Public().Bytes()) != PublicKeySize || PublicKeySize != 1988 {
		t.Fatalf("public key size %d", len(k.Public().Bytes()))
	}
	if len(k.Bytes()) != PrivateKeySize || PrivateKeySize != 36 {
		t.Fatalf("private key size %d", len(k.Bytes()))
	}
	if len(sig) != SignatureSize || SignatureSize != 3377 {
		t.Fatalf("signature size %d", len(sig))
	}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	k := mustKey(t)
	msg := []byte("run this script")
	sig, err := k.Sign(DomainCommand, msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(k.Public(), DomainCommand, msg, sig); err != nil {
		t.Fatalf("valid signature refused: %v", err)
	}
	// Through the encodings, as the wire sees it.
	pub, err := ParsePublicKey(k.Public().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, DomainCommand, msg, sig); err != nil {
		t.Fatalf("after re-parse: %v", err)
	}
	k2, err := ParsePrivateKey(k.Bytes())
	if err != nil || !k2.Public().Equal(k.Public()) {
		t.Fatalf("private key round trip: %v", err)
	}
}

func TestRejections(t *testing.T) {
	k, other := mustKey(t), mustKey(t)
	msg := []byte("message")
	sig, _ := k.Sign(DomainCommand, msg)
	otherSig, _ := other.Sign(DomainCommand, msg)

	flip := func(i int) []byte {
		b := bytes.Clone(sig)
		b[i] ^= 0x01
		return b
	}
	edStart, mlStart := headerSize, headerSize+ed25519.SignatureSize
	// Mix and match: Ed25519 part of k with ML-DSA part of other.
	mixed := append(bytes.Clone(sig[:mlStart]), otherSig[mlStart:]...)
	mixed2 := append(bytes.Clone(otherSig[:mlStart]), sig[mlStart:]...)

	cases := []struct {
		name string
		pub  *PublicKey
		d    Domain
		msg  []byte
		sig  []byte
	}{
		{"tampered Ed25519 component (first byte)", k.Public(), DomainCommand, msg, flip(edStart)},
		{"tampered Ed25519 component (last byte)", k.Public(), DomainCommand, msg, flip(mlStart - 1)},
		{"tampered ML-DSA component (first byte)", k.Public(), DomainCommand, msg, flip(mlStart)},
		{"tampered ML-DSA component (last byte)", k.Public(), DomainCommand, msg, flip(len(sig) - 1)},
		{"stripped ML-DSA component", k.Public(), DomainCommand, msg, sig[:mlStart]},
		{"stripped Ed25519 component", k.Public(), DomainCommand, msg, append(bytes.Clone(sig[:headerSize]), sig[mlStart:]...)},
		{"ML-DSA component zeroed", k.Public(), DomainCommand, msg, append(bytes.Clone(sig[:mlStart]), make([]byte, len(sig)-mlStart)...)},
		{"Ed25519 component zeroed", k.Public(), DomainCommand, msg, append(append(bytes.Clone(sig[:edStart]), make([]byte, 64)...), sig[mlStart:]...)},
		{"bare Ed25519 signature", k.Public(), DomainCommand, msg, sig[edStart:mlStart]},
		{"components of two keys", k.Public(), DomainCommand, msg, mixed},
		{"components of two keys (other way)", k.Public(), DomainCommand, msg, mixed2},
		{"wrong domain", k.Public(), DomainPackBundle, msg, sig},
		{"wrong message", k.Public(), DomainCommand, []byte("messagf"), sig},
		{"wrong key", other.Public(), DomainCommand, msg, sig},
		{"nil key", nil, DomainCommand, msg, sig},
		{"empty signature", k.Public(), DomainCommand, msg, nil},
		{"oversized signature", k.Public(), DomainCommand, msg, append(bytes.Clone(sig), 0)},
		{"truncated signature", k.Public(), DomainCommand, msg, sig[:len(sig)-1]},
		{"wrong format version", k.Public(), DomainCommand, msg, flip(0)},
		{"public-key kind", k.Public(), DomainCommand, msg, func() []byte { b := bytes.Clone(sig); b[1] = kindPublicKey; return b }()},
		{"unknown scheme", k.Public(), DomainCommand, msg, func() []byte { b := bytes.Clone(sig); b[3] = 0x02; return b }()},
	}
	for _, c := range cases {
		if err := Verify(c.pub, c.d, c.msg, c.sig); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
}

func TestCrossPurpose(t *testing.T) {
	k := mustKey(t)
	msg := []byte("identical bytes for every purpose")
	all := []Domain{DomainDeviceConnect, DomainDeviceRequest, DomainCollectorRequest,
		DomainCommand, DomainDecommission, DomainPackBundle, DomainAgentUpdate}
	for _, signed := range all {
		sig, err := k.Sign(signed, msg)
		if err != nil {
			t.Fatal(err)
		}
		for _, checked := range all {
			err := Verify(k.Public(), checked, msg, sig)
			if (err == nil) != (signed == checked) {
				t.Errorf("signed for %s, verified for %s: err=%v", signed, checked, err)
			}
		}
	}
}

func TestUnknownDomain(t *testing.T) {
	k := mustKey(t)
	if _, err := k.Sign(Domain("rmm/made-up/v2"), []byte("x")); !errors.Is(err, ErrUnknownDomain) {
		t.Fatalf("sign with unknown domain: %v", err)
	}
	sig, _ := k.Sign(DomainCommand, []byte("x"))
	if err := Verify(k.Public(), Domain("rmm/server/command/v2 "), []byte("x"), sig); !errors.Is(err, ErrUnknownDomain) {
		t.Fatalf("verify with unknown domain: %v", err)
	}
}

func TestMalformedKeys(t *testing.T) {
	k := mustKey(t)
	pub := k.Public().Bytes()
	edPub, edPriv, _ := ed25519.GenerateKey(nil)
	for name, b := range map[string][]byte{
		"empty":          nil,
		"short":          pub[:100],
		"oversized":      append(bytes.Clone(pub), 0),
		"private as pub": k.Bytes(),
		"wrong version":  append([]byte{2}, pub[1:]...),
		"unknown scheme": append([]byte{1, 1, 0, 9}, pub[4:]...),
		"huge":           make([]byte, 1<<20),
	} {
		if _, err := ParsePublicKey(b); err == nil {
			t.Errorf("public key %s: accepted", name)
		}
	}
	if _, err := ParsePublicKey(edPub); !errors.Is(err, ErrClassicalKey) {
		t.Errorf("classical public key: %v", err)
	}
	if _, err := ParsePrivateKey(edPriv); !errors.Is(err, ErrClassicalKey) {
		t.Errorf("classical private key: %v", err)
	}
	if _, err := ParsePrivateKey(pub); err == nil {
		t.Error("public key accepted as private key")
	}
	if _, err := NewPrivateKeyFromSeed(make([]byte, 31)); err == nil {
		t.Error("short seed accepted")
	}
}

func TestTextForms(t *testing.T) {
	k := mustKey(t)
	pemText := string(MarshalPrivateKeyPEM(k))
	for name, s := range map[string]string{
		"pem":          pemText,
		"pem one line": strings.ReplaceAll(pemText, "\n", `\n`),
		"base64":       "  " + encodeB64(k.Bytes()) + "\n",
	} {
		got, err := ParsePrivateKeyText(s)
		if err != nil || !got.Public().Equal(k.Public()) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A classical PKCS#8 PEM (what RMM_UPDATE_SIGNING_KEY held before).
	classical := "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIAvMSvHxBdnY2f6u1o3TO7mxsFLAI7w5z0kOPz6aY4Lr\n-----END PRIVATE KEY-----\n"
	if _, err := ParsePrivateKeyText(classical); err == nil || !strings.Contains(err.Error(), "rmmkey generate") {
		t.Errorf("classical PEM: %v", err)
	}
	if _, err := ParsePrivateKeyText(encodeB64(make([]byte, 32))); err == nil {
		t.Error("raw 32-byte seed accepted as text key")
	}
	pub, err := ParsePublicKeyText(EncodePublicKeyText(k.Public()))
	if err != nil || !pub.Equal(k.Public()) {
		t.Fatalf("public text: %v", err)
	}
	if !strings.HasPrefix(k.Public().FingerprintString(), "SHA256:") {
		t.Fatal(k.Public().FingerprintString())
	}
}

// golden pins the derivation (seed -> keys), the encodings and the signed
// message construction. A change here breaks every enrolled device, every
// pinned server key and every released agent: it must be a new scheme id.
type golden struct {
	Seed            string `json:"seed"`
	PublicKeySHA256 string `json:"public_key_sha256"`
	EdPublicKey     string `json:"ed25519_public_key"`
	Fingerprint     string `json:"fingerprint"`
	Domain          string `json:"domain"`
	Message         string `json:"message"`
	Signature       string `json:"signature"`
}

func TestGoldenVectors(t *testing.T) {
	seed, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	k, err := NewPrivateKeyFromSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(k.Public().Bytes())
	got := golden{
		Seed:            hex.EncodeToString(seed),
		PublicKeySHA256: hex.EncodeToString(h[:]),
		EdPublicKey:     hex.EncodeToString(k.Public().Bytes()[headerSize : headerSize+32]),
		Fingerprint:     k.Public().FingerprintString(),
		Domain:          string(DomainCommand),
		Message:         "rmmagic golden vector",
	}
	path := "testdata/golden.json"
	if *update {
		sig, err := k.Sign(DomainCommand, []byte(got.Message))
		if err != nil {
			t.Fatal(err)
		}
		got.Signature = hex.EncodeToString(sig)
		b, _ := json.MarshalIndent(got, "", "  ")
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want golden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if got.PublicKeySHA256 != want.PublicKeySHA256 || got.EdPublicKey != want.EdPublicKey ||
		got.Fingerprint != want.Fingerprint {
		t.Fatalf("derivation changed:\n got %+v\nwant %+v", got, want)
	}
	sig, _ := hex.DecodeString(want.Signature)
	if err := Verify(k.Public(), Domain(want.Domain), []byte(want.Message), sig); err != nil {
		t.Fatalf("committed signature no longer verifies: %v", err)
	}
	// Same seed, same key, through the private key encoding too.
	k2, _ := ParsePrivateKey(k.Bytes())
	if !k2.Public().Equal(k.Public()) {
		t.Fatal("re-derived key differs")
	}
}

func TestDescribe(t *testing.T) {
	k := mustKey(t)
	if n, h := DescribePublicKey(k.Public().Bytes()); !h || n != "Ed25519 + ML-DSA-65" {
		t.Fatal(n, h)
	}
	if n, h := DescribePublicKey(make([]byte, 32)); h || n != "Ed25519" {
		t.Fatal(n, h)
	}
	if n, h := DescribePublicKey([]byte{1, 2}); h || n != "unknown" {
		t.Fatal(n, h)
	}
	sig, _ := k.Sign(DomainCommand, nil)
	if !IsSignature(sig) || IsSignature(sig[:64]) {
		t.Fatal("IsSignature")
	}
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

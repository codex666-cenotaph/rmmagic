// Package credbox seals small secrets (BMC passwords) from the server to
// one BMC collector, end to end: neither a TLS-terminating proxy nor
// anyone who records the traffic can read them, now or with a future
// quantum computer.
//
// It is HPKE (RFC 9180, base mode) from the Go standard library
// (crypto/hpke) with a fixed suite:
//
//	KEM   MLKEM768-X25519, a.k.a. X-Wing (draft-ietf-hpke-pq, 0x647a):
//	      ML-KEM-768 and X25519 combined, secure while either holds
//	KDF   HKDF-SHA256 (0x0001)
//	AEAD  AES-256-GCM (0x0002)
//
// Nothing here is home-grown: the hybrid combiner is the standard
// library's X-Wing.
//
// Sealed form (docs/CRYPTO.md):
//
//	byte 0      format version (1)
//	bytes 1-2   KEM id   (0x647a)
//	bytes 3-4   KDF id   (0x0001)
//	bytes 5-6   AEAD id  (0x0002)
//	bytes 7-    enc (1120 bytes, the KEM ciphertext) | AEAD ciphertext + tag
//
// The HPKE info string names the purpose ("rmm-credbox-v1" and a
// purpose label), and the caller's associated data binds a ciphertext to
// its context (tenant, collector, target), so a sealed password cannot be
// moved to another target or another collector.
package credbox

import (
	"crypto/hpke"
	"encoding/binary"
	"errors"
)

// Scheme names the suite for status pages and the database.
const (
	SchemeName  = "hpke-xwing-sha256-aes256gcm"
	SchemeLabel = "HPKE: X-Wing (ML-KEM-768 + X25519), HKDF-SHA256, AES-256-GCM"
)

const (
	version    = 0x01
	headerSize = 7
	// PrivateKeySize is the X-Wing private key (a seed).
	PrivateKeySize = 32
	// PublicKeySize is the X-Wing public key.
	PublicKeySize = 1216
	encSize       = 1120
	// Overhead is what sealing adds to the plaintext.
	Overhead = headerSize + encSize + 16
	// MaxPlaintext bounds what may be sealed (passwords, not files).
	MaxPlaintext = 4096
)

func suite() (hpke.KEM, hpke.KDF, hpke.AEAD) {
	return hpke.MLKEM768X25519(), hpke.HKDFSHA256(), hpke.AES256GCM()
}

// Purpose labels the HPKE info string.
type Purpose string

// PurposeBMCPassword: a BMC password for a collector.
const PurposeBMCPassword Purpose = "bmc-password"

func info(p Purpose) []byte { return []byte("rmm-credbox-v1:" + string(p)) }

// GenerateKey returns a new key pair (private key, public key).
func GenerateKey() (priv, pub []byte, err error) {
	kem, _, _ := suite()
	k, err := kem.GenerateKey()
	if err != nil {
		return nil, nil, err
	}
	priv, err = k.Bytes()
	if err != nil {
		return nil, nil, err
	}
	return priv, k.PublicKey().Bytes(), nil
}

// PublicKeyOf returns the public key of a private key.
func PublicKeyOf(priv []byte) ([]byte, error) {
	kem, _, _ := suite()
	k, err := kem.NewPrivateKey(priv)
	if err != nil {
		return nil, errors.New("credbox: invalid private key")
	}
	return k.PublicKey().Bytes(), nil
}

// ValidPublicKey reports whether pub is an X-Wing public key.
func ValidPublicKey(pub []byte) bool {
	kem, _, _ := suite()
	if len(pub) != PublicKeySize {
		return false
	}
	_, err := kem.NewPublicKey(pub)
	return err == nil
}

// AD builds associated data from context fields, each length-prefixed so
// no two field lists encode alike.
func AD(fields ...string) []byte {
	var b []byte
	for _, f := range fields {
		b = binary.BigEndian.AppendUint32(b, uint32(len(f)))
		b = append(b, f...)
	}
	return b
}

// Seal encrypts plaintext to pub for purpose p, bound to ad.
func Seal(pub []byte, p Purpose, ad, plaintext []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, errors.New("credbox: plaintext too large")
	}
	kem, kdf, aead := suite()
	pk, err := kem.NewPublicKey(pub)
	if err != nil {
		return nil, errors.New("credbox: invalid public key")
	}
	enc, s, err := hpke.NewSender(pk, kdf, aead, info(p))
	if err != nil {
		return nil, err
	}
	ct, err := s.Seal(ad, plaintext)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, headerSize+len(enc)+len(ct))
	out = append(out, version)
	out = binary.BigEndian.AppendUint16(out, kem.ID())
	out = binary.BigEndian.AppendUint16(out, kdf.ID())
	out = binary.BigEndian.AppendUint16(out, aead.ID())
	out = append(out, enc...)
	return append(out, ct...), nil
}

// ErrOpen is returned for anything that does not open: wrong key, wrong
// purpose or associated data, tampering, another format.
var ErrOpen = errors.New("credbox: cannot open sealed value")

// Open decrypts a value sealed with Seal.
func Open(priv []byte, p Purpose, ad, sealed []byte) ([]byte, error) {
	kem, kdf, aead := suite()
	if len(sealed) < Overhead || len(sealed) > Overhead+MaxPlaintext || sealed[0] != version ||
		binary.BigEndian.Uint16(sealed[1:]) != kem.ID() ||
		binary.BigEndian.Uint16(sealed[3:]) != kdf.ID() ||
		binary.BigEndian.Uint16(sealed[5:]) != aead.ID() {
		return nil, ErrOpen
	}
	k, err := kem.NewPrivateKey(priv)
	if err != nil {
		return nil, ErrOpen
	}
	enc := sealed[headerSize : headerSize+encSize]
	r, err := hpke.NewRecipient(enc, k, kdf, aead, info(p))
	if err != nil {
		return nil, ErrOpen
	}
	pt, err := r.Open(ad, sealed[headerSize+encSize:])
	if err != nil {
		return nil, ErrOpen
	}
	return pt, nil
}

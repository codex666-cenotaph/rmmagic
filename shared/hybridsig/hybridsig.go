// Package hybridsig is the one signature scheme rmmagic uses wherever it
// signs something: a hybrid of Ed25519 (RFC 8032) and ML-DSA-65 (FIPS 204),
// both from the Go standard library. A signature is valid only when BOTH
// component signatures verify, so it stays unforgeable as long as either
// algorithm holds: Ed25519 against today's attackers and a flaw in the
// young ML-DSA implementations, ML-DSA against a future quantum computer.
//
// Why ML-DSA-65: NIST security category 3 (comparable to AES-192), the
// parameter set the IETF composite-signature drafts and most vendors pair
// with a classical 128-bit-level algorithm. ML-DSA-44 (category 2) would
// save ~1 KiB per signature; ML-DSA-87 (category 5) costs ~1.3 KiB more.
// Neither difference matters at our message rates; category 3 keeps a
// margin against cryptanalytic progress on lattices.
//
// # Encodings (docs/CRYPTO.md has the byte tables)
//
// Every encoded object starts with a 4-byte header:
//
//	byte 0     format version (1)
//	byte 1     kind: 1 public key, 2 private key, 3 signature
//	bytes 2-3  scheme id, big endian (1 = Ed25519 + ML-DSA-65)
//
// so a public key never parses as a signature, and a future scheme (say
// Ed448 + ML-DSA-87, or a pure ML-DSA once the classical half is retired)
// is a new scheme id under the same header: no other format break.
//
//	public key   header | Ed25519 public key (32) | ML-DSA-65 public key (1952)   = 1988 bytes
//	private key  header | seed (32)                                              =   36 bytes
//	signature    header | Ed25519 signature (64)  | ML-DSA-65 signature (3309)    = 3377 bytes
//
// The private key is a single 32-byte seed. The component keys are derived
// from it with HKDF-SHA256 (salt "rmm-hybridsig-v1", info "Ed25519" and
// "ML-DSA-65"), the way X-Wing derives its two KEM keys from one seed. The
// server derives its command-signing seed from its master key, so it needs
// no stored key; devices and collectors draw the seed from crypto/rand.
//
// # What is signed
//
// Both components sign the same byte string
//
//	M' = "rmm-hybridsig-v1" 0x00 | scheme id (2) | SHA-256(encoded public key) (32)
//	     | len(domain) (1) | domain | SHA-512(message) (64)
//
// Ed25519 signs M' as is (pure Ed25519); ML-DSA-65 signs M' with the FIPS
// 204 context string "rmm-hybridsig-v1". Consequences:
//
//   - domain separation: the domain names the purpose (device challenge,
//     server command, agent update, ...); a signature made for one domain
//     never verifies for another, even over the same message bytes. Only
//     the domains declared below are accepted.
//   - no stripping: M' names the hybrid scheme and the full hybrid public
//     key, so a component signature lifted out of a hybrid signature is not
//     a signature over anything a single-algorithm verifier of ours would
//     check (and none exists: rmmagic never verifies one component alone).
//   - no mix and match: the hash of the whole public key in M' binds both
//     components to this exact key pair.
//   - messages of any size (an agent binary is up to 256 MiB) are hashed
//     once; M' is always 120 + len(domain) bytes.
package hybridsig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// Scheme identifies a hybrid signature scheme in an encoding header.
type Scheme uint16

// SchemeEd25519MLDSA65 is Ed25519 + ML-DSA-65, the only scheme so far.
const SchemeEd25519MLDSA65 Scheme = 0x0001

// String names the scheme as the dashboard shows it.
func (s Scheme) String() string {
	switch s {
	case SchemeEd25519MLDSA65:
		return "Ed25519 + ML-DSA-65"
	}
	return fmt.Sprintf("unknown scheme 0x%04x", uint16(s))
}

// SchemeName is the short machine name stored in the database.
const SchemeName = "ed25519+ml-dsa-65"

const (
	formatVersion = 0x01

	kindPublicKey  = 0x01
	kindPrivateKey = 0x02
	kindSignature  = 0x03

	headerSize = 4

	// SeedSize is the size of a private key seed.
	SeedSize = 32
	// PublicKeySize, PrivateKeySize and SignatureSize are the encoded
	// sizes for SchemeEd25519MLDSA65.
	PublicKeySize  = headerSize + ed25519.PublicKeySize + mldsa.MLDSA65PublicKeySize
	PrivateKeySize = headerSize + SeedSize
	SignatureSize  = headerSize + ed25519.SignatureSize + mldsa.MLDSA65SignatureSize

	label = "rmm-hybridsig-v1"
)

// Domain names the purpose of a signature. Only the constants below are
// accepted by Sign and Verify, so every purpose is listed in one place and
// two purposes can never share a domain by accident.
type Domain string

const (
	// DomainDeviceConnect: an agent answers the gateway's challenge.
	DomainDeviceConnect Domain = "rmm/device/connect/v2"
	// DomainDeviceRequest: an agent signs an HTTPS request.
	DomainDeviceRequest Domain = "rmm/device/request/v2"
	// DomainCollectorRequest: a BMC collector signs an HTTPS request.
	DomainCollectorRequest Domain = "rmm/collector/request/v2"
	// DomainCommand: the server signs a CommandRequest for one device.
	DomainCommand Domain = "rmm/server/command/v2"
	// DomainDecommission: the server signs a Decommission for one device.
	DomainDecommission Domain = "rmm/server/decommission/v2"
	// DomainPackBundle: the server signs a monitoring-pack bundle.
	DomainPackBundle Domain = "rmm/server/pack-bundle/v2"
	// DomainAgentUpdate: the release key signs an agent binary.
	DomainAgentUpdate Domain = "rmm/release/agent-update/v2"
	// domainTest is for this package's tests only.
	domainTest Domain = "rmm/test/v2"
)

var domains = map[Domain]bool{
	DomainDeviceConnect: true, DomainDeviceRequest: true, DomainCollectorRequest: true,
	DomainCommand: true, DomainDecommission: true, DomainPackBundle: true,
	DomainAgentUpdate: true, domainTest: true,
}

// Errors.
var (
	ErrUnknownDomain = errors.New("hybridsig: unknown signature domain")
	ErrMalformed     = errors.New("hybridsig: malformed encoding")
	ErrScheme        = errors.New("hybridsig: unsupported scheme")
	ErrClassicalKey  = errors.New("hybridsig: classical Ed25519 key; a hybrid (Ed25519 + ML-DSA-65) key is required, re-enroll")
	ErrInvalid       = errors.New("hybridsig: invalid signature")
)

// PublicKey is a hybrid public key. Immutable and safe for concurrent use.
type PublicKey struct {
	enc []byte
	ed  ed25519.PublicKey
	ml  *mldsa.PublicKey
}

// PrivateKey is a hybrid private key. Safe for concurrent use.
type PrivateKey struct {
	seed [SeedSize]byte
	ed   ed25519.PrivateKey
	ml   *mldsa.PrivateKey
	pub  *PublicKey
}

func header(kind byte, s Scheme) []byte {
	return []byte{formatVersion, kind, byte(s >> 8), byte(s)}
}

func checkHeader(b []byte, kind byte, size int) error {
	if len(b) < headerSize || b[0] != formatVersion || b[1] != kind {
		return ErrMalformed
	}
	if Scheme(binary.BigEndian.Uint16(b[2:4])) != SchemeEd25519MLDSA65 {
		return ErrScheme
	}
	if len(b) != size {
		return ErrMalformed
	}
	return nil
}

// GenerateKey returns a new key from a random seed.
func GenerateKey() (*PrivateKey, error) {
	var seed [SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	return NewPrivateKeyFromSeed(seed[:])
}

// NewPrivateKeyFromSeed derives the key pair from a 32-byte seed. The same
// seed always gives the same keys (golden vectors in the tests pin this).
func NewPrivateKeyFromSeed(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("hybridsig: seed must be %d bytes", SeedSize)
	}
	edSeed, err := hkdf.Key(sha256.New, seed, []byte(label), "Ed25519", ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	mlSeed, err := hkdf.Key(sha256.New, seed, []byte(label), "ML-DSA-65", mldsa.PrivateKeySize)
	if err != nil {
		return nil, err
	}
	ml, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), mlSeed)
	if err != nil {
		return nil, err
	}
	k := &PrivateKey{ed: ed25519.NewKeyFromSeed(edSeed), ml: ml}
	copy(k.seed[:], seed)
	edPub := k.ed.Public().(ed25519.PublicKey)
	mlPub := ml.PublicKey()
	enc := make([]byte, 0, PublicKeySize)
	enc = append(enc, header(kindPublicKey, SchemeEd25519MLDSA65)...)
	enc = append(enc, edPub...)
	enc = append(enc, mlPub.Bytes()...)
	k.pub = &PublicKey{enc: enc, ed: edPub, ml: mlPub}
	return k, nil
}

// ParsePrivateKey decodes an encoded private key.
func ParsePrivateKey(b []byte) (*PrivateKey, error) {
	if len(b) == ed25519.PrivateKeySize || len(b) == ed25519.SeedSize {
		return nil, ErrClassicalKey
	}
	if err := checkHeader(b, kindPrivateKey, PrivateKeySize); err != nil {
		return nil, err
	}
	return NewPrivateKeyFromSeed(b[headerSize:])
}

// Bytes encodes the private key (header and seed). Secret.
func (k *PrivateKey) Bytes() []byte {
	return append(header(kindPrivateKey, SchemeEd25519MLDSA65), k.seed[:]...)
}

// Public returns the public key.
func (k *PrivateKey) Public() *PublicKey { return k.pub }

// ParsePublicKey decodes an encoded public key. A raw 32-byte Ed25519 key
// (what devices and collectors enrolled with before) gives ErrClassicalKey.
func ParsePublicKey(b []byte) (*PublicKey, error) {
	if len(b) == ed25519.PublicKeySize {
		return nil, ErrClassicalKey
	}
	if err := checkHeader(b, kindPublicKey, PublicKeySize); err != nil {
		return nil, err
	}
	edPub := ed25519.PublicKey(bytes.Clone(b[headerSize : headerSize+ed25519.PublicKeySize]))
	ml, err := mldsa.NewPublicKey(mldsa.MLDSA65(), b[headerSize+ed25519.PublicKeySize:])
	if err != nil {
		return nil, ErrMalformed
	}
	return &PublicKey{enc: bytes.Clone(b), ed: edPub, ml: ml}, nil
}

// Bytes returns the encoded public key.
func (p *PublicKey) Bytes() []byte { return bytes.Clone(p.enc) }

// Scheme is the key's scheme.
func (p *PublicKey) Scheme() Scheme { return SchemeEd25519MLDSA65 }

// Equal reports whether p and q are the same key (constant time).
func (p *PublicKey) Equal(q *PublicKey) bool {
	if p == nil || q == nil {
		return false
	}
	return subtle.ConstantTimeCompare(p.enc, q.enc) == 1
}

// Fingerprint is the SHA-256 of the encoded public key.
func (p *PublicKey) Fingerprint() []byte {
	h := sha256.Sum256(p.enc)
	return h[:]
}

// FingerprintString is the fingerprint as shown to people, in the style
// of OpenSSH: "SHA256:" and unpadded base64.
func (p *PublicKey) FingerprintString() string {
	return FormatFingerprint(p.Fingerprint())
}

// FormatFingerprint formats a SHA-256 fingerprint like FingerprintString.
func FormatFingerprint(fp []byte) string {
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(fp)
}

func message(p *PublicKey, d Domain, msg []byte) ([]byte, error) {
	if !domains[d] {
		return nil, ErrUnknownDomain
	}
	pkHash := sha256.Sum256(p.enc)
	msgHash := sha512.Sum512(msg)
	m := make([]byte, 0, len(label)+1+2+32+1+len(d)+64)
	m = append(m, label...)
	m = append(m, 0)
	m = binary.BigEndian.AppendUint16(m, uint16(SchemeEd25519MLDSA65))
	m = append(m, pkHash[:]...)
	m = append(m, byte(len(d)))
	m = append(m, d...)
	return append(m, msgHash[:]...), nil
}

// Sign signs msg for domain d. ML-DSA signing is hedged (randomized), as
// FIPS 204 recommends; Ed25519 is deterministic.
func (k *PrivateKey) Sign(d Domain, msg []byte) ([]byte, error) {
	m, err := message(k.pub, d, msg)
	if err != nil {
		return nil, err
	}
	mlSig, err := k.ml.Sign(rand.Reader, m, &mldsa.Options{Context: label})
	if err != nil {
		return nil, err
	}
	sig := make([]byte, 0, SignatureSize)
	sig = append(sig, header(kindSignature, SchemeEd25519MLDSA65)...)
	sig = append(sig, ed25519.Sign(k.ed, m)...)
	return append(sig, mlSig...), nil
}

// Verify checks sig over msg for domain d. It returns nil only when the
// encoding is exactly one SchemeEd25519MLDSA65 signature and BOTH the
// Ed25519 and the ML-DSA-65 component verify.
func Verify(p *PublicKey, d Domain, msg, sig []byte) error {
	if p == nil {
		return ErrInvalid
	}
	m, err := message(p, d, msg)
	if err != nil {
		return err
	}
	if err := checkHeader(sig, kindSignature, SignatureSize); err != nil {
		return ErrInvalid
	}
	edSig := sig[headerSize : headerSize+ed25519.SignatureSize]
	mlSig := sig[headerSize+ed25519.SignatureSize:]
	edErr := ed25519.VerifyWithOptions(p.ed, m, edSig, &ed25519.Options{})
	mlErr := mldsa.Verify(p.ml, m, mlSig, &mldsa.Options{Context: label})
	if edErr != nil || mlErr != nil {
		return ErrInvalid
	}
	return nil
}

// --- text forms ---

// PEMType is the PEM block type of a private key.
const PEMType = "RMM HYBRID PRIVATE KEY"

// MarshalPrivateKeyPEM encodes a private key as a PEM block.
func MarshalPrivateKeyPEM(k *PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: PEMType, Bytes: k.Bytes()})
}

// ParsePrivateKeyText accepts a private key as a PEM block (literal "\n"
// escapes allowed, so it fits on one .env line) or as base64 of the
// encoding. Classical Ed25519 keys (PKCS#8 PEM, base64 DER, raw seed)
// are refused with an error that says what to do.
func ParsePrivateKeyText(s string) (*PrivateKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty key")
	}
	if strings.Contains(s, "-----BEGIN") {
		block, _ := pem.Decode([]byte(strings.ReplaceAll(s, `\n`, "\n")))
		if block == nil {
			return nil, errors.New("invalid PEM")
		}
		if block.Type != PEMType {
			return nil, fmt.Errorf("PEM block %q is not an rmmagic hybrid key (%s); generate one with `rmmkey generate`", block.Type, PEMType)
		}
		return ParsePrivateKey(block.Bytes)
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("not PEM or base64: %w", err)
	}
	if len(raw) != PrivateKeySize {
		return nil, fmt.Errorf("%w (got %d bytes; a classical Ed25519 key cannot be used, generate one with `rmmkey generate`)", ErrMalformed, len(raw))
	}
	return ParsePrivateKey(raw)
}

// EncodePublicKeyText is the base64 form of a public key (embedded in
// agent builds, shown in the API).
func EncodePublicKeyText(p *PublicKey) string { return base64.StdEncoding.EncodeToString(p.enc) }

// ParsePublicKeyText decodes EncodePublicKeyText.
func ParsePublicKeyText(s string) (*PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, ErrMalformed
	}
	return ParsePublicKey(raw)
}

// DescribePublicKey names the scheme of an encoded public key as stored
// (for status pages): the hybrid scheme, "Ed25519" for a classical raw
// key, or "unknown".
func DescribePublicKey(b []byte) (name string, hybrid bool) {
	if len(b) == ed25519.PublicKeySize {
		return "Ed25519", false
	}
	if _, err := ParsePublicKey(b); err == nil {
		return SchemeEd25519MLDSA65.String(), true
	}
	return "unknown", false
}

// IsSignature reports whether b has the shape of a hybrid signature
// (header and length). It does not verify anything.
func IsSignature(b []byte) bool {
	return checkHeader(b, kindSignature, SignatureSize) == nil
}

// Package identity keeps the collector's enrollment state: the server
// URL, the collector and tenant ids, the hybrid Ed25519 + ML-DSA-65 key
// that signs every request (shared/hybridsig) and the X-Wing (ML-KEM-768
// + X25519) key BMC passwords are sealed to (shared/credbox). One JSON
// file, mode 0600, in the state directory (systemd StateDirectory, owned
// by the unprivileged rmmcollector user).
package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

const fileName = "identity.json"

// Identity is the enrolled collector.
type Identity struct {
	ServerURL   string `json:"server_url"`
	CollectorID string `json:"collector_id"`
	// TenantID is part of the associated data BMC passwords are sealed
	// with (hardware.PasswordAD).
	TenantID string `json:"tenant_id"`
	// SignKeyBytes is the hybrid private key encoding (shared/hybridsig;
	// base64 in the file). BoxPriv is the X-Wing private key (a 32-byte
	// seed), BoxPub its public key.
	SignKeyBytes []byte `json:"sign_key"`
	BoxPub       []byte `json:"box_pub"`
	BoxPriv      []byte `json:"box_priv"`

	signKey *hybridsig.PrivateKey
}

// ErrNotEnrolled: no identity file yet.
var ErrNotEnrolled = errors.New("collector is not enrolled; run `rmmcollector enroll` first")

// ErrClassicalIdentity: the identity was written by a collector before the
// switch to post-quantum keys (Ed25519 signing key, NaCl box key).
var ErrClassicalIdentity = errors.New("this identity holds classical keys (Ed25519 / X25519), which the server no longer " +
	"accepts: re-enroll the collector (remove identity.json and run `rmmcollector enroll` with a new token; docs/CRYPTO.md)")

// New generates fresh keys.
func New(serverURL string) (*Identity, error) {
	sk, err := hybridsig.GenerateKey()
	if err != nil {
		return nil, err
	}
	bk, bp, err := credbox.GenerateKey()
	if err != nil {
		return nil, err
	}
	return &Identity{ServerURL: serverURL, SignKeyBytes: sk.Bytes(), BoxPub: bp, BoxPriv: bk, signKey: sk}, nil
}

// SignKey is the request-signing key.
func (id *Identity) SignKey() *hybridsig.PrivateKey { return id.signKey }

// Load reads the identity from dir.
func Load(dir string) (*Identity, error) {
	b, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotEnrolled
	}
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil {
		// The classical identity stored the box keys as [32]byte arrays
		// (JSON number lists), which do not decode into []byte.
		var old struct {
			BoxPub [32]byte `json:"box_pub"`
		}
		if json.Unmarshal(b, &old) == nil {
			return nil, ErrClassicalIdentity
		}
		return nil, fmt.Errorf("parse identity: %w", err)
	}
	if id.CollectorID == "" || id.ServerURL == "" {
		return nil, errors.New("identity file is incomplete; enroll again")
	}
	sk, err := hybridsig.ParsePrivateKey(id.SignKeyBytes)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		return nil, ErrClassicalIdentity
	}
	if err != nil {
		return nil, errors.New("identity file has no valid signing key; enroll again")
	}
	if pub, err := credbox.PublicKeyOf(id.BoxPriv); err != nil || string(pub) != string(id.BoxPub) {
		return nil, ErrClassicalIdentity
	}
	if id.TenantID == "" {
		return nil, errors.New("identity file has no tenant id; enroll again")
	}
	id.signKey = sk
	return &id, nil
}

// Save writes the identity atomically with mode 0600.
func (id *Identity) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, fileName))
}

// OpenPassword opens the password of targetID sealed to this collector's
// box key; it opens only with the associated data of this tenant,
// collector and target.
func (id *Identity) OpenPassword(targetID string, sealed []byte) (string, error) {
	pw, err := credbox.Open(id.BoxPriv, credbox.PurposeBMCPassword,
		hardware.PasswordAD(id.TenantID, id.CollectorID, targetID), sealed)
	if err != nil {
		return "", errors.New("cannot open sealed password (was the collector re-enrolled?)")
	}
	return string(pw), nil
}

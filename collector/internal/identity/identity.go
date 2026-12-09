// Package identity keeps the collector's enrollment state: the server
// URL, the collector id, the Ed25519 key that signs every request and
// the X25519 key BMC passwords are sealed to. One JSON file, mode 0600,
// in the state directory (systemd StateDirectory, owned by the
// unprivileged rmmcollector user).
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/nacl/box"
)

const fileName = "identity.json"

// Identity is the enrolled collector.
type Identity struct {
	ServerURL   string             `json:"server_url"`
	CollectorID string             `json:"collector_id"`
	SignKey     ed25519.PrivateKey `json:"sign_key"`
	BoxPub      [32]byte           `json:"box_pub"`
	BoxPriv     [32]byte           `json:"box_priv"`
}

// ErrNotEnrolled: no identity file yet.
var ErrNotEnrolled = errors.New("collector is not enrolled; run `rmmcollector enroll` first")

// New generates fresh keys.
func New(serverURL string) (*Identity, error) {
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	bp, bk, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Identity{ServerURL: serverURL, SignKey: sk, BoxPub: *bp, BoxPriv: *bk}, nil
}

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
		return nil, fmt.Errorf("parse identity: %w", err)
	}
	if id.CollectorID == "" || len(id.SignKey) != ed25519.PrivateKeySize || id.ServerURL == "" {
		return nil, errors.New("identity file is incomplete; enroll again")
	}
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

// OpenPassword opens a password sealed to this collector's box key.
func (id *Identity) OpenPassword(sealed []byte) (string, error) {
	pw, ok := box.OpenAnonymous(nil, sealed, &id.BoxPub, &id.BoxPriv)
	if !ok {
		return "", errors.New("cannot open sealed password (was the collector re-enrolled?)")
	}
	return string(pw), nil
}

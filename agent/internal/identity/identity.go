// Package identity manages the device's cryptographic identity: a hybrid
// Ed25519 + ML-DSA-65 key pair (shared/hybridsig) generated locally at
// enrollment. The private key never leaves the device.
package identity

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

const fileName = "identity.json"

type Identity struct {
	DeviceID  string `json:"device_id"`
	ServerURL string `json:"server_url"`
	// PrivateKeyB64 is the base64 hybrid private key encoding (header and
	// 32-byte seed, shared/hybridsig). Identities from agents before the
	// switch hold a 64-byte Ed25519 key here: they must re-enroll.
	PrivateKeyB64 string `json:"private_key"`
	Revoked       bool   `json:"revoked,omitempty"`
	// AllowInsecure lets the agent use a plain-HTTP ServerURL on a remote
	// host. Set at enrollment by --allow-insecure; an administrator can
	// also add it by hand. Unencrypted: for isolated test networks only.
	AllowInsecure bool `json:"allow_insecure,omitempty"`
	// CommandKey is the server's hybrid command-signing public key
	// (base64 of the shared/hybridsig encoding), pinned from the first
	// HelloAck that carries one. From then on the agent runs only
	// CommandRequest, Decommission and pack-bundle frames signed with it
	// (shared/cmdsig); before a key is pinned it runs none. To accept a new
	// server key on purpose (the server's master key was replaced), remove
	// this field and restart.
	CommandKey string `json:"command_key,omitempty"`
}

// ErrClassicalIdentity: the identity was enrolled by an agent before the
// switch to hybrid keys. It cannot be converted (the server only has the
// classical public key); the device has to enroll again.
var ErrClassicalIdentity = errors.New("this identity holds a classical Ed25519 key, which the server no longer accepts: " +
	"re-enroll the device (remove identity.json and run `rmmagent enroll` with a new enrollment token; docs/CRYPTO.md)")

func (id *Identity) PrivateKey() (*hybridsig.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(id.PrivateKeyB64)
	if err != nil {
		return nil, fmt.Errorf("corrupt private key in identity file")
	}
	k, err := hybridsig.ParsePrivateKey(b)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		return nil, ErrClassicalIdentity
	}
	if err != nil {
		return nil, fmt.Errorf("corrupt private key in identity file")
	}
	return k, nil
}

// GenerateKey creates a fresh hybrid key pair.
func GenerateKey() (*hybridsig.PrivateKey, error) {
	return hybridsig.GenerateKey()
}

// Save writes the identity with restrictive permissions (key material).
func Save(stateDir string, id *Identity) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(stateDir, fileName+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(stateDir, fileName))
}

func Load(stateDir string) (*Identity, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, fileName))
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil {
		return nil, fmt.Errorf("corrupt identity file: %w", err)
	}
	return &id, nil
}

// Path is the identity file in stateDir.
func Path(stateDir string) string { return filepath.Join(stateDir, fileName) }

func Exists(stateDir string) bool {
	_, err := os.Stat(filepath.Join(stateDir, fileName))
	return err == nil
}

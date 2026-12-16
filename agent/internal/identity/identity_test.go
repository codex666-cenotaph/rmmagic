package identity

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.Public()
	id := &Identity{
		DeviceID:      "11111111-1111-1111-1111-111111111111",
		ServerURL:     "https://rmm.example.com",
		PrivateKeyB64: base64.StdEncoding.EncodeToString(priv.Bytes()),
	}
	if err := Save(dir, id); err != nil {
		t.Fatal(err)
	}
	if !Exists(dir) {
		t.Fatal("identity should exist after save")
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, err := got.PrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Equal(key.Public()) {
		t.Fatal("loaded private key does not match generated public key")
	}
	if got.DeviceID != id.DeviceID || got.ServerURL != id.ServerURL {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "identity.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("identity file must be 0600, got %v", info.Mode().Perm())
		}
	}
}

// An identity written by an agent before the switch to hybrid keys holds
// a 64-byte Ed25519 key: refused with the re-enroll error.
func TestClassicalIdentityRefused(t *testing.T) {
	_, edPriv, _ := ed25519.GenerateKey(nil)
	id := &Identity{PrivateKeyB64: base64.StdEncoding.EncodeToString(edPriv)}
	if _, err := id.PrivateKey(); !errors.Is(err, ErrClassicalIdentity) {
		t.Fatalf("classical identity: %v", err)
	}
	id.PrivateKeyB64 = "AAAA"
	if _, err := id.PrivateKey(); err == nil || errors.Is(err, ErrClassicalIdentity) {
		t.Fatalf("corrupt identity: %v", err)
	}
}

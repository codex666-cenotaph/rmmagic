package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

func sign(t *testing.T, data []byte) (*hybridsig.PublicKey, string, string) {
	t.Helper()
	k, err := hybridsig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	sig, err := k.Sign(hybridsig.DomainAgentUpdate, data)
	if err != nil {
		t.Fatal(err)
	}
	return k.Public(), hex.EncodeToString(sum[:]), base64.StdEncoding.EncodeToString(sig)
}

func TestVerify(t *testing.T) {
	data := []byte("a brand new agent binary")
	pub, shaHex, sigB64 := sign(t, data)
	keys := []*hybridsig.PublicKey{pub}

	if err := Verify(data, shaHex, sigB64, keys); err != nil {
		t.Fatalf("valid release rejected: %v", err)
	}

	// No trusted keys => fail closed.
	if err := Verify(data, shaHex, sigB64, nil); err == nil {
		t.Error("expected failure with no trusted keys")
	}
	// Tampered bytes => sha mismatch.
	if err := Verify([]byte("tampered"), shaHex, sigB64, keys); err == nil {
		t.Error("expected sha256 mismatch")
	}
	// Wrong key => signature mismatch.
	other, _, _ := sign(t, data)
	if err := Verify(data, shaHex, sigB64, []*hybridsig.PublicKey{other}); err == nil {
		t.Error("expected signature mismatch with untrusted key")
	}
	raw, _ := base64.StdEncoding.DecodeString(sigB64)
	// Stripped ML-DSA half, and a classical Ed25519 signature (the old
	// release format) => refused.
	if err := Verify(data, shaHex, base64.StdEncoding.EncodeToString(raw[:68]), keys); err == nil {
		t.Error("signature without its ML-DSA half accepted")
	}
	_, edPriv, _ := ed25519.GenerateKey(nil)
	if err := Verify(data, shaHex, base64.StdEncoding.EncodeToString(ed25519.Sign(edPriv, data)), keys); err == nil {
		t.Error("classical Ed25519 signature accepted")
	}
	// A signature over the same bytes for another purpose (a command) is
	// no update signature.
	k, _ := hybridsig.GenerateKey()
	cmdSig, _ := k.Sign(hybridsig.DomainCommand, data)
	if err := Verify(data, shaHex, base64.StdEncoding.EncodeToString(cmdSig), []*hybridsig.PublicKey{k.Public()}); err == nil {
		t.Error("command-domain signature accepted as update signature")
	}
	// Tampered ML-DSA component.
	bad := bytes.Clone(raw)
	bad[len(bad)-5] ^= 1
	if err := Verify(data, shaHex, base64.StdEncoding.EncodeToString(bad), keys); err == nil {
		t.Error("tampered signature accepted")
	}
	// Bad signature encoding.
	if err := Verify(data, shaHex, "!!!not base64!!!", keys); err == nil {
		t.Error("expected bad signature encoding error")
	}
}

func TestTrustedKeysParsing(t *testing.T) {
	pub1, _, _ := sign(t, []byte("x"))
	pub2, _, _ := sign(t, []byte("y"))
	TrustedKeysB64 = hybridsig.EncodePublicKeyText(pub1) + " , " +
		hybridsig.EncodePublicKeyText(pub2)
	t.Cleanup(func() { TrustedKeysB64 = "" })

	keys, err := TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
	// A classical Ed25519 key in the list is an error, not a trust anchor.
	edPub, _, _ := ed25519.GenerateKey(nil)
	TrustedKeysB64 = base64.StdEncoding.EncodeToString(edPub)
	if _, err := TrustedKeys(); err == nil {
		t.Fatal("classical trusted key accepted")
	}
}

func TestDownload(t *testing.T) {
	body := []byte("binary payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	got, err := Download(context.Background(), srv.Client(), srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatalf("got %q want %q", got, body)
	}

	// A 404 is an error, not silent empty bytes.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer bad.Close()
	if _, err := Download(context.Background(), bad.Client(), bad.URL, nil); err == nil {
		t.Error("expected error on HTTP 404")
	}
}

func TestDownloadForwardsHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	headers := map[string]string{"X-Device-Id": "dev-1", "X-Signature": "sig"}
	if _, err := Download(context.Background(), srv.Client(), srv.URL, headers); err != nil {
		t.Fatal(err)
	}
	if got.Get("X-Device-Id") != "dev-1" || got.Get("X-Signature") != "sig" {
		t.Fatalf("auth headers not forwarded: %v", got)
	}
}

func TestApplyConfirmHealthy(t *testing.T) {
	dir := t.TempDir()
	stateDir := t.TempDir()
	selfPath := filepath.Join(dir, "rmmagent")
	if err := os.WriteFile(selfPath, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Apply(stateDir, selfPath, []byte("NEW"), "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(selfPath); string(got) != "NEW" {
		t.Fatalf("binary not swapped: %q", got)
	}
	if got, _ := os.ReadFile(selfPath + ".prev"); string(got) != "OLD" {
		t.Fatalf("previous binary not preserved: %q", got)
	}
	m, ok := PendingMarker(stateDir)
	if !ok || m.Version != "1.2.3" {
		t.Fatalf("marker not written: %+v ok=%v", m, ok)
	}

	ConfirmHealthy(stateDir)
	if _, ok := PendingMarker(stateDir); ok {
		t.Error("marker should be cleared after ConfirmHealthy")
	}
	if _, err := os.Stat(selfPath + ".prev"); !os.IsNotExist(err) {
		t.Error(".prev should be removed after ConfirmHealthy")
	}
}

func TestApplyRollback(t *testing.T) {
	dir := t.TempDir()
	stateDir := t.TempDir()
	selfPath := filepath.Join(dir, "rmmagent")
	if err := os.WriteFile(selfPath, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Apply(stateDir, selfPath, []byte("NEW"), "2.0.0"); err != nil {
		t.Fatal(err)
	}

	if err := Rollback(stateDir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(selfPath); string(got) != "OLD" {
		t.Fatalf("rollback did not restore previous binary: %q", got)
	}
	if _, ok := PendingMarker(stateDir); ok {
		t.Error("marker should be cleared after rollback")
	}
	// Nothing pending now.
	if err := Rollback(stateDir); err == nil {
		t.Error("expected error rolling back with no pending update")
	}
}

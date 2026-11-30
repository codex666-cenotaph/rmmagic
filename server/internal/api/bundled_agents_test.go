package api

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/storage"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestParseUpdateSigningKey(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	cases := map[string]string{
		"pem":             pemStr,
		"pem one-line":    strings.ReplaceAll(strings.TrimSpace(pemStr), "\n", `\n`),
		"base64 pkcs8":    base64.StdEncoding.EncodeToString(der),
		"base64 seed":     base64.StdEncoding.EncodeToString(priv.Seed()),
		"base64 full key": base64.StdEncoding.EncodeToString(priv),
		"padded":          "  " + base64.StdEncoding.EncodeToString(der) + "\n",
	}
	for name, in := range cases {
		k, err := ParseUpdateSigningKey(in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !k.Public().(ed25519.PublicKey).Equal(pub) {
			t.Errorf("%s: wrong key", name)
		}
	}
	for _, bad := range []string{"", "not base64!!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParseUpdateSigningKey(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

// TestParseUpdateSigningKeyOpenSSL checks keys produced the way deploy.sh
// (base64 DER) and the release workflow (PEM) produce them, and that the
// public key matches what openssl derives for TRUSTED_UPDATE_KEYS.
func TestParseUpdateSigningKeyOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	dir := t.TempDir()
	pemPath := filepath.Join(dir, "k.pem")
	if out, err := exec.Command("openssl", "genpkey", "-algorithm", "ed25519", "-out", pemPath).CombinedOutput(); err != nil {
		t.Fatalf("genpkey: %v %s", err, out)
	}
	der, err := exec.Command("openssl", "pkey", "-in", pemPath, "-outform", "DER").Output()
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := exec.Command("openssl", "pkey", "-in", pemPath, "-pubout", "-outform", "DER").Output()
	if err != nil {
		t.Fatal(err)
	}
	wantPub := base64.StdEncoding.EncodeToString(pubDER[len(pubDER)-32:])
	pemBytes, _ := os.ReadFile(pemPath)
	for name, in := range map[string]string{"pem": string(pemBytes), "der b64": base64.StdEncoding.EncodeToString(der)} {
		k, err := ParseUpdateSigningKey(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey)); got != wantPub {
			t.Fatalf("%s: public key %s, openssl says %s", name, got, wantPub)
		}
	}
}

// writeBundle lays out a fake bundled-agents dir like server/Dockerfile does.
func writeBundle(t *testing.T, version, trusted string) (string, map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	bins := map[string][]byte{
		"rmmagent-linux-amd64":       []byte("linux amd64 agent " + version),
		"rmmagent-windows-amd64.exe": []byte("windows amd64 agent " + version),
	}
	m := BundledManifest{Version: version, Commit: "abc1234", TrustedKeys: trusted}
	for name, b := range bins {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
		goos := "linux"
		if strings.Contains(name, "windows") {
			goos = "windows"
		}
		m.Files = append(m.Files, BundledAgent{File: name, OS: goos, Arch: "amd64"})
	}
	mj, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mj, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, bins
}

func TestBundledAgentsIntegration(t *testing.T) {
	dsn := os.Getenv("RMM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("RMM_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	priv, err := store.Open(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()
	applyMigrations(t, ctx, priv)
	appStore, err := store.Open(ctx, dsn, "rmm_app")
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	srv := NewServer(appStore, box, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	blobs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv.Blobs = blobs

	pub, key, _ := ed25519.GenerateKey(nil)
	keyB64 := base64.StdEncoding.EncodeToString(key.Seed())
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	countReleases := func() int {
		var n int
		_ = appStore.System(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM agent_releases`).Scan(&n)
		})
		return n
	}

	// No key configured → nothing registered, no error.
	dir, bins := writeBundle(t, "1.2.3", pubB64)
	if err := srv.RegisterBundledAgents(ctx, dir, "", "stable"); err != nil || countReleases() != 0 {
		t.Fatalf("no key: err=%v releases=%d", err, countReleases())
	}
	if b := srv.BundledAgentStatus(); b == nil || b.Status != "no_signing_key" || b.Version != "1.2.3" {
		t.Fatalf("no key status: %+v", b)
	}
	// Binaries trust a different key → refuse (agents would reject updates).
	other, _, _ := ed25519.GenerateKey(nil)
	wrongDir, _ := writeBundle(t, "1.2.3", base64.StdEncoding.EncodeToString(other))
	if err := srv.RegisterBundledAgents(ctx, wrongDir, keyB64, "stable"); err != nil || countReleases() != 0 {
		t.Fatalf("untrusted key: err=%v releases=%d", err, countReleases())
	}
	// The refusal is reported (shown on Agent Updates), not only logged.
	if b := srv.BundledAgentStatus(); b == nil || b.Status != "untrusted" || !strings.Contains(b.Message, "TRUSTED_UPDATE_KEYS") {
		t.Fatalf("untrusted status: %+v", b)
	}
	// Missing bundle dir is a no-op.
	if err := srv.RegisterBundledAgents(ctx, filepath.Join(dir, "nope"), keyB64, "stable"); err != nil {
		t.Fatal(err)
	}

	// Matching key → one signed, server-hosted release per binary, and
	// concurrent replicas don't double-register.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- srv.RegisterBundledAgents(ctx, dir, keyB64, "stable")
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := countReleases(); n != len(bins) {
		t.Fatalf("want %d releases, got %d", len(bins), n)
	}
	var rels []store.AgentRelease
	_ = appStore.System(ctx, func(tx pgx.Tx) error {
		var err error
		rels, err = store.ListReleases(ctx, tx, "stable")
		return err
	})
	for _, r := range rels {
		name := "rmmagent-" + r.OS + "-" + r.Arch
		if r.OS == "windows" {
			name += ".exe"
		}
		b := bins[name]
		sum := sha256.Sum256(b)
		sig, _ := base64.StdEncoding.DecodeString(r.Signature)
		if r.Version != "1.2.3" || r.SHA256 != hex.EncodeToString(sum[:]) || r.StorageKey == "" ||
			!ed25519.Verify(pub, b, sig) {
			t.Fatalf("bad release %+v", r)
		}
	}

	// Idempotent on restart.
	if err := srv.RegisterBundledAgents(ctx, dir, keyB64, "stable"); err != nil || countReleases() != len(bins) {
		t.Fatalf("re-run: err=%v releases=%d", err, countReleases())
	}
	if b := srv.BundledAgentStatus(); b == nil || b.Status != "registered" || b.Message != "" {
		t.Fatalf("registered status: %+v", b)
	}

	// And the public installer endpoint now serves it.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/releases/latest/rmmagent-windows-amd64.exe")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != string(bins["rmmagent-windows-amd64.exe"]) ||
		resp.Header.Get("X-Rmm-Agent-Version") != "1.2.3" {
		t.Fatalf("download: %d %q %v", resp.StatusCode, body, resp.Header)
	}
}

func TestCodesignStatusIntegration(t *testing.T) {
	dsn := os.Getenv("RMM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("RMM_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	priv, err := store.Open(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()
	applyMigrations(t, ctx, priv)
	if _, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Alpha", Slug: "alpha", Email: "owner@alpha.test", Password: "alpha-owner-pass-1"}); err != nil {
		t.Fatal(err)
	}
	appStore, err := store.Open(ctx, dsn, "rmm_app")
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	srv := NewServer(appStore, box, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if srv.Blobs, err = storage.NewFS(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	pub, key, _ := ed25519.GenerateKey(nil)
	keyB64 := base64.StdEncoding.EncodeToString(key.Seed())
	bundle := func(version, exe string) string {
		dir := t.TempDir()
		b, err := os.ReadFile("../authenticode/testdata/" + exe)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "rmmagent-windows-amd64.exe"), b, 0o644)
		_ = os.WriteFile(filepath.Join(dir, "rmmagent-linux-amd64"), []byte("linux "+version), 0o644)
		m, _ := json.Marshal(BundledManifest{Version: version, Commit: "c0ffee",
			TrustedKeys: base64.StdEncoding.EncodeToString(pub),
			Files: []BundledAgent{
				{File: "rmmagent-windows-amd64.exe", OS: "windows", Arch: "amd64"},
				{File: "rmmagent-linux-amd64", OS: "linux", Arch: "amd64"},
			}})
		_ = os.WriteFile(filepath.Join(dir, "manifest.json"), m, 0o644)
		return dir
	}
	if err := srv.RegisterBundledAgents(ctx, bundle("2.0.0", "signed.exe"), keyB64, "stable"); err != nil {
		t.Fatal(err)
	}
	if err := srv.RegisterBundledAgents(ctx, bundle("2.1.0-rc1", "unsigned.exe"), keyB64, "beta"); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/api/v1/", srv.Handler())
	ts := httptest.NewServer(mux)
	defer ts.Close()

	if r, err := http.Get(ts.URL + "/api/v1/codesign"); err != nil || r.StatusCode != 401 {
		t.Fatalf("anonymous codesign status: %v %v", r.StatusCode, err)
	}
	c := newClient(t, ts.URL)
	c.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	res := c.get(t, "/api/v1/codesign", 200)
	rels := res["releases"].([]any)
	if len(rels) != 2 {
		t.Fatalf("want stable+beta windows entries, got %v", rels)
	}
	stable := rels[0].(map[string]any)
	if stable["channel"] != "stable" || stable["version"] != "2.0.0" || stable["status"] != "signed" {
		t.Fatalf("stable = %v", stable)
	}
	ac := stable["authenticode"].(map[string]any)
	signer := ac["signer"].(map[string]any)
	want := map[string]string{}
	exp, _ := os.ReadFile("../authenticode/testdata/expected.txt")
	for _, line := range strings.Split(string(exp), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			want[k] = v
		}
	}
	if signer["thumbprint"] != want["signer_thumbprint"] || signer["common_name"] != "Example Signer B.V." ||
		ac["integrity_ok"] != true || ac["timestamp"] == nil || len(ac["chain"].([]any)) != 2 {
		t.Fatalf("authenticode = %v", ac)
	}
	beta := rels[1].(map[string]any)
	if beta["channel"] != "beta" || beta["status"] != "unsigned" || beta["authenticode"] != nil {
		t.Fatalf("beta = %v", beta)
	}
}

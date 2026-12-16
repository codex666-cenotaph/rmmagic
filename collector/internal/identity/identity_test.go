package identity

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

func TestRoundTripAndPassword(t *testing.T) {
	dir := t.TempDir()
	id, err := New("https://rmm.example")
	if err != nil {
		t.Fatal(err)
	}
	id.CollectorID, id.TenantID = "c-1", "tenant-1"
	if err := id.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SignKey().Public().Equal(id.SignKey().Public()) {
		t.Fatal("signing key changed")
	}
	sealed, err := credbox.Seal(id.BoxPub, credbox.PurposeBMCPassword, hardware.PasswordAD("tenant-1", "c-1", "t-9"), []byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	if pw, err := got.OpenPassword("t-9", sealed); err != nil || pw != "pw" {
		t.Fatalf("open: %q %v", pw, err)
	}
	// Bound to the target: the same box for another target does not open.
	if _, err := got.OpenPassword("t-8", sealed); err == nil {
		t.Fatal("password for another target opened")
	}
}

// An identity file written by a collector before the switch (Ed25519
// signing key, NaCl box keys as 32-byte arrays) is refused with the
// re-enroll error.
func TestClassicalIdentityRefused(t *testing.T) {
	dir := t.TempDir()
	old := `{"server_url":"https://rmm.example","collector_id":"c-1",
	"sign_key":"` + "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEyMzQ1Njc4OTo7PD0+Pw==" + `",
	"box_pub":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32],
	"box_priv":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32]}`
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, ErrClassicalIdentity) {
		t.Fatalf("classical identity: %v", err)
	}
}

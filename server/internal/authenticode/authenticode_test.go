package authenticode

import (
	"bufio"
	"errors"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"
)

// expected reads testdata/expected.txt written by testdata/gen.sh (values
// computed by openssl from the fixture certificates).
func expected(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open("testdata/expected.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		out[k] = v
	}
	return out
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSignedWithTimestamp(t *testing.T) {
	want := expected(t)
	info, err := Inspect(read(t, "signed.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Signed || !info.IntegrityOK {
		t.Fatalf("signed=%v integrity=%v (%s)", info.Signed, info.IntegrityOK, info.IntegrityError)
	}
	if info.DigestAlgorithm != "SHA-256" || info.ProgramName != "rmmagic agent" {
		t.Fatalf("digest=%q program=%q", info.DigestAlgorithm, info.ProgramName)
	}
	s := info.Signer
	if s == nil || s.Thumbprint != want["signer_thumbprint"] || s.CommonName != "Example Signer B.V." ||
		s.Organization != "Example Signer B.V." || !s.CodeSigning {
		t.Fatalf("signer = %+v", s)
	}
	if s.Subject != "E=test@example.invalid, CN=Example Signer B.V., O=Example Signer B.V., L=Nieuwegein, S=Utrecht, C=NL" ||
		s.Issuer != "CN=rmmagic Test CodeSigning CA, O=rmmagic test, C=NL" {
		t.Fatalf("subject %q issuer %q", s.Subject, s.Issuer)
	}
	notAfter, _ := time.Parse("Jan 2 15:04:05 2006 MST", strings.Join(strings.Fields(want["signer_not_after"]), " "))
	if !s.NotAfter.Equal(notAfter) {
		t.Fatalf("not after %v, want %v", s.NotAfter, notAfter)
	}
	// Signature carries leaf + intermediate (roots are not embedded).
	if len(info.Chain) != 2 || info.Chain[1].Thumbprint != want["inter_thumbprint"] ||
		info.Chain[1].CommonName != "rmmagic Test CodeSigning CA" {
		t.Fatalf("chain = %+v", info.Chain)
	}
	ts := info.Timestamp
	if ts == nil || ts.Kind != "rfc3161" || !ts.Matches || ts.Authority != "rmmagic Test TSA" ||
		ts.Time.IsZero() || ts.Time.After(time.Now()) {
		t.Fatalf("timestamp = %+v", ts)
	}
}

func TestSignedWithoutTimestamp(t *testing.T) {
	info, err := Inspect(read(t, "signed-notimestamp.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Signed || !info.IntegrityOK || info.Timestamp != nil || info.Signer == nil {
		t.Fatalf("info = %+v", info)
	}
}

func TestUnsigned(t *testing.T) {
	info, err := Inspect(read(t, "unsigned.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Signed || info.Signer != nil {
		t.Fatalf("info = %+v", info)
	}
}

func TestTamperedCodeFailsIntegrity(t *testing.T) {
	b := read(t, "signed.exe")
	b[0x200] ^= 0xff // first byte of .text
	info, err := Inspect(b)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Signed || info.IntegrityOK || !strings.Contains(info.IntegrityError, "modified") {
		t.Fatalf("info = %+v", info)
	}
	// Signer details are still shown for a tampered file.
	if info.Signer == nil {
		t.Fatal("signer missing")
	}
}

func TestTamperedSignatureFailsIntegrity(t *testing.T) {
	b := read(t, "signed-notimestamp.exe")
	b[len(b)-20] ^= 0xff // inside the RSA signature value at the end of the PKCS#7
	info, err := Inspect(b)
	if err == nil && info.IntegrityOK {
		t.Fatal("tampered signature reported as intact")
	}
}

func TestNotPE(t *testing.T) {
	for _, in := range [][]byte{nil, []byte("hello"), []byte("#!/bin/sh\necho hi\n" + strings.Repeat("x", 100))} {
		if _, err := Inspect(in); !errors.Is(err, ErrNotPE) {
			t.Fatalf("%q: err = %v", in, err)
		}
	}
}

// Truncated or corrupted input must never panic.
func TestCorruptInputDoesNotPanic(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, name := range []string{"signed.exe", "signed-notimestamp.exe", "unsigned.exe"} {
		orig := read(t, name)
		for i := 0; i < 3000; i++ {
			b := append([]byte(nil), orig...)
			switch i % 3 {
			case 0:
				b = b[:r.Intn(len(b))]
			default:
				for j := 0; j < 1+r.Intn(8); j++ {
					b[r.Intn(len(b))] = byte(r.Intn(256))
				}
			}
			_, _ = Inspect(b)
		}
	}
}

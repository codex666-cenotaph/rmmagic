package store

import (
	"encoding/base64"
	"regexp"
	"testing"
)

func TestScramVerifier(t *testing.T) {
	v, err := scramVerifier("0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`^SCRAM-SHA-256\$4096:([A-Za-z0-9+/=]+)\$([A-Za-z0-9+/=]+):([A-Za-z0-9+/=]+)$`).FindStringSubmatch(v)
	if m == nil {
		t.Fatalf("verifier %q has the wrong format", v)
	}
	for i, want := range []int{16, 32, 32} {
		b, err := base64.StdEncoding.DecodeString(m[i+1])
		if err != nil || len(b) != want {
			t.Errorf("part %d: %d bytes (err %v), want %d", i, len(b), err, want)
		}
	}
	if w, _ := scramVerifier("0123456789abcdef0123"); w == v {
		t.Error("two verifiers of one password share a salt")
	}
	for _, bad := range []string{"päss-word-0123456789", "pass word 0123456789"} {
		if _, err := scramVerifier(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

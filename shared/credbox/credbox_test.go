package credbox

import (
	"bytes"
	"crypto/hpke"
	"errors"
	"testing"
)

func TestSuiteIsXWing(t *testing.T) {
	kem, kdf, aead := suite()
	if kem.ID() != 0x647a || kdf.ID() != 0x0001 || aead.ID() != 0x0002 {
		t.Fatalf("suite ids %#x %#x %#x", kem.ID(), kdf.ID(), aead.ID())
	}
	if kem.ID() != hpke.MLKEM768X25519().ID() {
		t.Fatal("not X-Wing")
	}
}

func TestSealOpen(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(priv) != PrivateKeySize || len(pub) != PublicKeySize || !ValidPublicKey(pub) {
		t.Fatalf("key sizes %d %d", len(priv), len(pub))
	}
	if got, _ := PublicKeyOf(priv); !bytes.Equal(got, pub) {
		t.Fatal("PublicKeyOf")
	}
	ad := AD("tenant-a", "collector-1", "target-9")
	sealed, err := Seal(pub, PurposeBMCPassword, ad, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed) != Overhead+len("hunter2") {
		t.Fatalf("sealed length %d", len(sealed))
	}
	pt, err := Open(priv, PurposeBMCPassword, ad, sealed)
	if err != nil || string(pt) != "hunter2" {
		t.Fatalf("open: %q %v", pt, err)
	}
	// Each seal is fresh (new encapsulation).
	again, _ := Seal(pub, PurposeBMCPassword, ad, []byte("hunter2"))
	if bytes.Equal(sealed, again) {
		t.Fatal("two seals are identical")
	}

	otherPriv, _, _ := GenerateKey()
	flip := func(i int) []byte { b := bytes.Clone(sealed); b[i] ^= 1; return b }
	for name, c := range map[string]struct {
		priv, ad, sealed []byte
		p                Purpose
	}{
		"wrong target in AD":    {priv, AD("tenant-a", "collector-1", "target-8"), sealed, PurposeBMCPassword},
		"wrong tenant in AD":    {priv, AD("tenant-b", "collector-1", "target-9"), sealed, PurposeBMCPassword},
		"wrong collector in AD": {priv, AD("tenant-a", "collector-2", "target-9"), sealed, PurposeBMCPassword},
		"fields shifted":        {priv, AD("tenant-a", "collector-1target-9"), sealed, PurposeBMCPassword},
		"no AD":                 {priv, nil, sealed, PurposeBMCPassword},
		"wrong purpose":         {priv, ad, sealed, Purpose("other")},
		"wrong key":             {otherPriv, ad, sealed, PurposeBMCPassword},
		"tampered enc":          {priv, ad, flip(headerSize + 10), PurposeBMCPassword},
		"tampered ciphertext":   {priv, ad, flip(len(sealed) - 1), PurposeBMCPassword},
		"wrong version":         {priv, ad, flip(0), PurposeBMCPassword},
		"wrong KEM id":          {priv, ad, flip(2), PurposeBMCPassword},
		"wrong AEAD id":         {priv, ad, flip(6), PurposeBMCPassword},
		"truncated":             {priv, ad, sealed[:Overhead-1], PurposeBMCPassword},
		"oversized":             {priv, ad, append(bytes.Clone(sealed), make([]byte, MaxPlaintext)...), PurposeBMCPassword},
		"empty":                 {priv, ad, nil, PurposeBMCPassword},
		"bad private key":       {[]byte{1, 2, 3}, ad, sealed, PurposeBMCPassword},
	} {
		if _, err := Open(c.priv, c.p, c.ad, c.sealed); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	_, pub, _ := GenerateKey()
	if _, err := Seal(pub[:32], PurposeBMCPassword, nil, []byte("x")); err == nil {
		t.Error("classical X25519-sized key accepted")
	}
	if _, err := Seal(pub, PurposeBMCPassword, nil, make([]byte, MaxPlaintext+1)); err == nil {
		t.Error("oversized plaintext sealed")
	}
	if ValidPublicKey(make([]byte, 32)) || ValidPublicKey(nil) {
		t.Error("ValidPublicKey")
	}
}

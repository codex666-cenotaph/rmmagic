package cmdsig

import (
	"bytes"
	"crypto/ed25519"
	"testing"
)

func TestCommandSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	msg := CommandMessage("dev-a", "cmd-1", 1, []byte(`{"body":"id"}`), 1700000000, 300)
	sig := Sign(priv, msg)
	if !Verify(pub, msg, sig) {
		t.Fatal("valid signature rejected")
	}
	// Every field is bound: changing any one breaks the signature.
	for name, other := range map[string][]byte{
		"device":  CommandMessage("dev-b", "cmd-1", 1, []byte(`{"body":"id"}`), 1700000000, 300),
		"command": CommandMessage("dev-a", "cmd-2", 1, []byte(`{"body":"id"}`), 1700000000, 300),
		"kind":    CommandMessage("dev-a", "cmd-1", 2, []byte(`{"body":"id"}`), 1700000000, 300),
		"spec":    CommandMessage("dev-a", "cmd-1", 1, []byte(`{"body":"rm -rf /"}`), 1700000000, 300),
		"expires": CommandMessage("dev-a", "cmd-1", 1, []byte(`{"body":"id"}`), 1800000000, 300),
		"timeout": CommandMessage("dev-a", "cmd-1", 1, []byte(`{"body":"id"}`), 1700000000, 301),
	} {
		if Verify(pub, other, sig) {
			t.Errorf("signature still valid with a different %s", name)
		}
	}
	// Length prefixes: moving bytes between fields changes the message.
	if bytes.Equal(CommandMessage("ab", "c", 1, nil, 0, 0), CommandMessage("a", "bc", 1, nil, 0, 0)) {
		t.Error("field boundaries are ambiguous")
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if Verify(other, msg, sig) || Verify(nil, msg, sig) || Verify(pub, msg, nil) {
		t.Error("wrong key or empty signature accepted")
	}
}

func TestDecommissionSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	sig := Sign(priv, DecommissionMessage("dev-a", false, 100))
	if !Verify(pub, DecommissionMessage("dev-a", false, 100), sig) {
		t.Fatal("valid signature rejected")
	}
	if Verify(pub, DecommissionMessage("dev-b", false, 100), sig) ||
		Verify(pub, DecommissionMessage("dev-a", true, 100), sig) ||
		Verify(pub, DecommissionMessage("dev-a", false, 101), sig) {
		t.Error("decommission signature not bound to its fields")
	}
}

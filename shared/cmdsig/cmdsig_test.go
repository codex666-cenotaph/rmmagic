package cmdsig

import (
	"bytes"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

func keys(t *testing.T) (*hybridsig.PublicKey, *hybridsig.PrivateKey) {
	t.Helper()
	k, err := hybridsig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.Public(), k
}

func sign(t *testing.T, k *hybridsig.PrivateKey, p Purpose, msg []byte) []byte {
	t.Helper()
	sig, err := Sign(k, p, msg)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func TestCommandSignature(t *testing.T) {
	pub, priv := keys(t)
	msg := CommandMessage("dev-a", "cmd-1", 1, []byte(`{"body":"id"}`), 1700000000, 300)
	sig := sign(t, priv, Command, msg)
	if !Verify(pub, Command, msg, sig) {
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
		if Verify(pub, Command, other, sig) {
			t.Errorf("signature still valid with a different %s", name)
		}
	}
	// Length prefixes: moving bytes between fields changes the message.
	if bytes.Equal(CommandMessage("ab", "c", 1, nil, 0, 0), CommandMessage("a", "bc", 1, nil, 0, 0)) {
		t.Error("field boundaries are ambiguous")
	}
	other, _ := keys(t)
	if Verify(other, Command, msg, sig) || Verify(nil, Command, msg, sig) || Verify(pub, Command, msg, nil) {
		t.Error("wrong key or empty signature accepted")
	}
	// Cross purpose: the same bytes signed as a command are no decommission
	// or bundle.
	if Verify(pub, Decommission, msg, sig) || Verify(pub, PackBundle, msg, sig) {
		t.Error("command signature accepted for another purpose")
	}
}

func TestDecommissionSignature(t *testing.T) {
	pub, priv := keys(t)
	sig := sign(t, priv, Decommission, DecommissionMessage("dev-a", false, 100))
	if !Verify(pub, Decommission, DecommissionMessage("dev-a", false, 100), sig) {
		t.Fatal("valid signature rejected")
	}
	if Verify(pub, Decommission, DecommissionMessage("dev-b", false, 100), sig) ||
		Verify(pub, Decommission, DecommissionMessage("dev-a", true, 100), sig) ||
		Verify(pub, Decommission, DecommissionMessage("dev-a", false, 101), sig) {
		t.Error("decommission signature not bound to its fields")
	}
	if Verify(pub, Command, DecommissionMessage("dev-a", false, 100), sig) {
		t.Error("decommission signature accepted as a command")
	}
}

func TestPackBundleSignature(t *testing.T) {
	pub, priv := keys(t)
	payload := []byte(`{"format":1,"packs":[]}`)
	sig := sign(t, priv, PackBundle, PackBundleMessage("dev-a", 1000, 2000, payload))
	if !Verify(pub, PackBundle, PackBundleMessage("dev-a", 1000, 2000, payload), sig) {
		t.Fatal("valid signature rejected")
	}
	for name, other := range map[string][]byte{
		"device":  PackBundleMessage("dev-b", 1000, 2000, payload),
		"issued":  PackBundleMessage("dev-a", 1001, 2000, payload),
		"expires": PackBundleMessage("dev-a", 1000, 2001, payload),
		"payload": PackBundleMessage("dev-a", 1000, 2000, []byte(`{"format":1,"packs":[{}]}`)),
	} {
		if Verify(pub, PackBundle, other, sig) {
			t.Errorf("signature still valid with a different %s", name)
		}
	}
	if bytes.Equal(PackBundleMessage("a", 0, 0, nil)[:18], CommandMessage("a", "", 0, nil, 0, 0)[:18]) {
		t.Error("bundle and command messages share a prefix")
	}
	if Verify(pub, Command, PackBundleMessage("dev-a", 1000, 2000, payload), sig) {
		t.Error("bundle signature accepted as a command")
	}
}

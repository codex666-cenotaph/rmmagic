package gateway

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

func TestCommandSigning(t *testing.T) {
	box, err := secrets.NewBox(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Box: box}
	pub := ed25519.PublicKey(g.CommandPublicKey())
	if len(pub) != ed25519.PublicKeySize {
		t.Fatalf("public key length %d", len(pub))
	}
	// Stable across gateway instances with the same master key (replicas,
	// restarts): agents pin it.
	if again := (&Gateway{Box: box}).CommandPublicKey(); !pub.Equal(ed25519.PublicKey(again)) {
		t.Fatal("command key is not derived deterministically from the master key")
	}

	dev := uuid.New()
	req := g.signCommand(dev, &rmmpb.CommandRequest{CommandId: "c1", Kind: rmmpb.CommandKind_COMMAND_KIND_SCRIPT,
		Spec: []byte(`{"body":"id"}`), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), TimeoutS: 60})
	msg := cmdsig.CommandMessage(dev.String(), req.CommandId, int32(req.Kind), req.Spec, req.ExpiresAt.AsTime().Unix(), req.TimeoutS)
	if !cmdsig.Verify(pub, msg, req.Signature) {
		t.Fatal("agent-side verification of a signed command failed")
	}
	d := g.decommissionFrame(dev)
	if !cmdsig.Verify(pub, cmdsig.DecommissionMessage(dev.String(), d.Uninstall, d.IssuedAt.AsTime().Unix()), d.Signature) {
		t.Fatal("agent-side verification of a signed decommission failed")
	}

	// Without a master key nothing is signed and no key is advertised.
	plain := &Gateway{}
	if plain.CommandPublicKey() != nil || plain.signCommand(dev, &rmmpb.CommandRequest{}).Signature != nil {
		t.Fatal("gateway without a master key signed or advertised a key")
	}
}

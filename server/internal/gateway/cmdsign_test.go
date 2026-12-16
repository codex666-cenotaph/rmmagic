package gateway

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

func TestCommandSigning(t *testing.T) {
	box, err := secrets.NewBox(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Box: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pub, err := hybridsig.ParsePublicKey(g.CommandPublicKey())
	if err != nil {
		t.Fatalf("advertised key is not a hybrid public key: %v", err)
	}
	// Stable across gateway instances with the same master key (replicas,
	// restarts): agents pin it.
	if again := (&Gateway{Box: box}).CommandPublicKey(); !bytes.Equal(pub.Bytes(), again) {
		t.Fatal("command key is not derived deterministically from the master key")
	}

	dev := uuid.New()
	req := g.signCommand(dev, &rmmpb.CommandRequest{CommandId: "c1", Kind: rmmpb.CommandKind_COMMAND_KIND_SCRIPT,
		Spec: []byte(`{"body":"id"}`), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), TimeoutS: 60})
	msg := cmdsig.CommandMessage(dev.String(), req.CommandId, int32(req.Kind), req.Spec, req.ExpiresAt.AsTime().Unix(), req.TimeoutS)
	if !cmdsig.Verify(pub, cmdsig.Command, msg, req.Signature) {
		t.Fatal("agent-side verification of a signed command failed")
	}
	if len(req.Signature) != hybridsig.SignatureSize {
		t.Fatalf("signature size %d", len(req.Signature))
	}
	d := g.decommissionFrame(dev)
	if !cmdsig.Verify(pub, cmdsig.Decommission, cmdsig.DecommissionMessage(dev.String(), d.Uninstall, d.IssuedAt.AsTime().Unix()), d.Signature) {
		t.Fatal("agent-side verification of a signed decommission failed")
	}

	// Without a master key nothing is signed and no key is advertised.
	plain := &Gateway{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if plain.CommandPublicKey() != nil || plain.signCommand(dev, &rmmpb.CommandRequest{}).Signature != nil {
		t.Fatal("gateway without a master key signed or advertised a key")
	}
}

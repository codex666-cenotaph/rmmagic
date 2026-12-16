package gateway

import (
	"crypto/ed25519"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// commandKeyLabel derives the command-signing key from the master key.
// The master key must stay stable anyway (it seals MFA secrets); if it
// changes, agents that pinned the old public key refuse every command.
const commandKeyLabel = "agent-command-signing-v1"

// commandKey is the Ed25519 key CommandRequest and Decommission frames are
// signed with (shared/cmdsig), or nil when the gateway has no master key:
// frames then go out unsigned, which agents accept only until they have
// pinned a key.
func (g *Gateway) commandKey() ed25519.PrivateKey {
	g.cmdKeyOnce.Do(func() { g.cmdKey = CommandSigningKey(g.Box) })
	return g.cmdKey
}

// CommandSigningKey derives the server's command-signing key from the
// master key (nil without one). The API signs monitoring-pack bundles
// with it, so agents verify them against the key they pinned.
func CommandSigningKey(box *secrets.Box) ed25519.PrivateKey {
	if box == nil {
		return nil
	}
	return ed25519.NewKeyFromSeed(box.Derive(commandKeyLabel))
}

// CommandPublicKey is sent to agents in HelloAck (nil without a key).
func (g *Gateway) CommandPublicKey() []byte {
	if k := g.commandKey(); k != nil {
		return k.Public().(ed25519.PublicKey)
	}
	return nil
}

// signCommand sets req.Signature for deviceID and returns req.
func (g *Gateway) signCommand(deviceID uuid.UUID, req *rmmpb.CommandRequest) *rmmpb.CommandRequest {
	if k := g.commandKey(); k != nil {
		req.Signature = cmdsig.Sign(k, cmdsig.CommandMessage(deviceID.String(), req.CommandId,
			int32(req.Kind), req.Spec, req.GetExpiresAt().AsTime().Unix(), req.TimeoutS))
	}
	return req
}

// decommissionFrame is a signed Decommission for deviceID.
func (g *Gateway) decommissionFrame(deviceID uuid.UUID) *rmmpb.Decommission {
	d := &rmmpb.Decommission{IssuedAt: timestamppb.Now()}
	if k := g.commandKey(); k != nil {
		d.Signature = cmdsig.Sign(k, cmdsig.DecommissionMessage(deviceID.String(), d.Uninstall, d.IssuedAt.AsTime().Unix()))
	}
	return d
}

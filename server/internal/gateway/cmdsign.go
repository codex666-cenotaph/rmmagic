package gateway

import (
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// commandKeyLabel derives the command-signing key seed from the master
// key. The master key must stay stable anyway (it seals MFA secrets); if
// it changes, agents that pinned the old public key refuse every command.
// v2: the hybrid Ed25519 + ML-DSA-65 key (shared/hybridsig); the v1 label
// derived the classical Ed25519 key agents pinned before.
const commandKeyLabel = "agent-command-signing-v2"

// commandKey is the hybrid key CommandRequest, Decommission and pack-bundle
// signatures are made with (shared/cmdsig), or nil when the gateway has no
// master key. The gateway role refuses to start without one (main.go), and
// agents refuse every unsigned frame, so nil only happens in tests.
func (g *Gateway) commandKey() *hybridsig.PrivateKey {
	g.cmdKeyOnce.Do(func() { g.cmdKey = CommandSigningKey(g.Box) })
	return g.cmdKey
}

// CommandSigningKey derives the server's command-signing key from the
// master key (nil without one). The API signs monitoring-pack bundles
// with it, so agents verify them against the key they pinned.
func CommandSigningKey(box *secrets.Box) *hybridsig.PrivateKey {
	if box == nil {
		return nil
	}
	k, err := hybridsig.NewPrivateKeyFromSeed(box.Derive(commandKeyLabel))
	if err != nil {
		return nil
	}
	return k
}

// CommandPublicKey is sent to agents in HelloAck (nil without a key): the
// encoded hybrid public key.
func (g *Gateway) CommandPublicKey() []byte {
	if k := g.commandKey(); k != nil {
		return k.Public().Bytes()
	}
	return nil
}

// signCommand sets req.Signature for deviceID and returns req. Without a
// key (or if signing fails) the frame goes out unsigned and the agent
// refuses it.
func (g *Gateway) signCommand(deviceID uuid.UUID, req *rmmpb.CommandRequest) *rmmpb.CommandRequest {
	k := g.commandKey()
	if k == nil {
		g.Log.Error("no command-signing key: command sent unsigned, the agent will refuse it", "device_id", deviceID)
		return req
	}
	sig, err := cmdsig.Sign(k, cmdsig.Command, cmdsig.CommandMessage(deviceID.String(), req.CommandId,
		int32(req.Kind), req.Spec, req.GetExpiresAt().AsTime().Unix(), req.TimeoutS))
	if err != nil {
		g.Log.Error("sign command failed", "device_id", deviceID, "error", err)
		return req
	}
	req.Signature = sig
	return req
}

// decommissionFrame is a signed Decommission for deviceID.
func (g *Gateway) decommissionFrame(deviceID uuid.UUID) *rmmpb.Decommission {
	d := &rmmpb.Decommission{IssuedAt: timestamppb.Now()}
	if k := g.commandKey(); k != nil {
		sig, err := cmdsig.Sign(k, cmdsig.Decommission, cmdsig.DecommissionMessage(deviceID.String(), d.Uninstall, d.IssuedAt.AsTime().Unix()))
		if err == nil {
			d.Signature = sig
		}
	}
	return d
}

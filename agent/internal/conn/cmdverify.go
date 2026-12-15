package conn

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// pinCommandKey records the server's command-signing key the first time
// a HelloAck carries one (trust on first use, over the authenticated TLS
// connection). A pinned key is never replaced from the wire: a different
// key means commands are refused until an administrator removes
// command_key from identity.json. The pin is re-read from disk on every
// connection, so removing it takes effect at the next reconnect without
// restarting the agent.
func (a *Agent) pinCommandKey(pub []byte) {
	if a.ID == nil {
		return
	}
	a.cmdKeyMu.Lock()
	defer a.cmdKeyMu.Unlock()
	if onDisk, err := identity.Load(a.StateDir); err == nil {
		a.ID.CommandKey = onDisk.CommandKey
	}
	if len(pub) != ed25519.PublicKeySize {
		if a.ID.CommandKey != "" {
			a.Log.Error("server sent no command-signing key, but one is pinned: commands will be refused")
		}
		return
	}
	enc := base64.StdEncoding.EncodeToString(pub)
	switch a.ID.CommandKey {
	case enc:
		return
	case "":
		a.ID.CommandKey = enc
		if err := identity.Save(a.StateDir, a.ID); err != nil {
			a.Log.Error("cannot save the pinned command-signing key; it holds until restart", "error", err)
			return
		}
		a.Log.Info("pinned the server's command-signing key")
	default:
		a.Log.Error("the server's command-signing key differs from the pinned one: commands will be refused. "+
			"If the server's master key was replaced on purpose, remove command_key from "+identity.Path(a.StateDir)+
			" and restart the agent", "pinned", a.ID.CommandKey, "offered", enc)
	}
}

// commandKey is the pinned key, or nil when none is pinned yet.
func (a *Agent) commandKey() ed25519.PublicKey {
	if a.ID == nil {
		return nil
	}
	a.cmdKeyMu.Lock()
	pinned := a.ID.CommandKey
	a.cmdKeyMu.Unlock()
	if pinned == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(pinned)
	if err != nil || len(b) != ed25519.PublicKeySize {
		// A corrupt pin must not fall back to accepting unsigned frames.
		return ed25519.PublicKey{}
	}
	return b
}

var errBadCommandSignature = errors.New("command not signed by the pinned server key")

// verifyCommand checks req's signature. Before a key is pinned (a server
// without a signing key) commands are accepted as they always were.
func (a *Agent) verifyCommand(req *rmmpb.CommandRequest) error {
	k := a.commandKey()
	if k == nil {
		return nil
	}
	msg := cmdsig.CommandMessage(a.ID.DeviceID, req.CommandId, int32(req.Kind), req.Spec,
		req.GetExpiresAt().AsTime().Unix(), req.TimeoutS)
	if !cmdsig.Verify(k, msg, req.Signature) {
		return errBadCommandSignature
	}
	return nil
}

// verifyDecommission checks a Decommission frame's signature and age: a
// decommission marks the identity revoked for good, so a forged or
// replayed one must not stop the agent.
func (a *Agent) verifyDecommission(d *rmmpb.Decommission) error {
	k := a.commandKey()
	if k == nil {
		return nil
	}
	issued := d.GetIssuedAt().AsTime()
	if age := time.Since(issued); age > cmdsig.MaxDecommissionAge || age < -time.Minute {
		return fmt.Errorf("decommission issued at %s is outside the accepted window", issued.UTC().Format(time.RFC3339))
	}
	if !cmdsig.Verify(k, cmdsig.DecommissionMessage(a.ID.DeviceID, d.Uninstall, issued.Unix()), d.Signature) {
		return errors.New("decommission not signed by the pinned server key")
	}
	return nil
}

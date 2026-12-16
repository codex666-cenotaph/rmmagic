package conn

import (
	"errors"
	"fmt"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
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
	offered, err := hybridsig.ParsePublicKey(pub)
	if err != nil {
		if a.ID.CommandKey != "" {
			a.Log.Error("server sent no valid command-signing key, but one is pinned: commands will be refused")
		} else {
			a.Log.Error("server sent no valid hybrid command-signing key: commands, decommissions and pack bundles "+
				"are refused until one is pinned", "error", err)
		}
		return
	}
	enc := hybridsig.EncodePublicKeyText(offered)
	switch a.ID.CommandKey {
	case enc:
		return
	case "":
		a.ID.CommandKey = enc
		if err := identity.Save(a.StateDir, a.ID); err != nil {
			a.Log.Error("cannot save the pinned command-signing key; it holds until restart", "error", err)
			return
		}
		a.Log.Info("pinned the server's command-signing key", "fingerprint", offered.FingerprintString())
	default:
		pinned := "unreadable"
		if p, err := hybridsig.ParsePublicKeyText(a.ID.CommandKey); err == nil {
			pinned = p.FingerprintString()
		}
		a.Log.Error("the server's command-signing key differs from the pinned one: commands will be refused. "+
			"If the server's master key was replaced on purpose, remove command_key from "+identity.Path(a.StateDir)+
			" and restart the agent", "pinned", pinned, "offered", offered.FingerprintString())
	}
}

// commandKey is the pinned key, or nil when none is pinned yet or the pin
// is unreadable. Every caller refuses to act without a key: there is no
// unsigned path.
func (a *Agent) commandKey() *hybridsig.PublicKey {
	if a.ID == nil {
		return nil
	}
	a.cmdKeyMu.Lock()
	pinned := a.ID.CommandKey
	a.cmdKeyMu.Unlock()
	if pinned == "" {
		return nil
	}
	k, err := hybridsig.ParsePublicKeyText(pinned)
	if err != nil {
		// A corrupt (or classical, pre-switch) pin refuses everything.
		return nil
	}
	return k
}

var (
	errBadCommandSignature = errors.New("command not signed by the pinned server key")
	errNoCommandKey        = errors.New("no hybrid command-signing key pinned: commands are refused " +
		"(the server sends its key in HelloAck; a classical pin from an older agent must be removed from identity.json)")
)

// verifyCommand checks req's signature against the pinned key. Without a
// pinned key every command is refused.
func (a *Agent) verifyCommand(req *rmmpb.CommandRequest) error {
	k := a.commandKey()
	if k == nil {
		return errNoCommandKey
	}
	msg := cmdsig.CommandMessage(a.ID.DeviceID, req.CommandId, int32(req.Kind), req.Spec,
		req.GetExpiresAt().AsTime().Unix(), req.TimeoutS)
	if !cmdsig.Verify(k, cmdsig.Command, msg, req.Signature) {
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
		return errNoCommandKey
	}
	issued := d.GetIssuedAt().AsTime()
	if age := time.Since(issued); age > cmdsig.MaxDecommissionAge || age < -time.Minute {
		return fmt.Errorf("decommission issued at %s is outside the accepted window", issued.UTC().Format(time.RFC3339))
	}
	if !cmdsig.Verify(k, cmdsig.Decommission, cmdsig.DecommissionMessage(a.ID.DeviceID, d.Uninstall, issued.Unix()), d.Signature) {
		return errors.New("decommission not signed by the pinned server key")
	}
	return nil
}

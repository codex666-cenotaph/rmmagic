// Package cmdsig signs the frames the server sends an agent that make it
// act: CommandRequest (run a script, install packages, ...),
// Decommission, and the monitoring-pack bundle (scripts the agent runs on
// a schedule). TLS authenticates the connection, but it ends at the
// server's reverse proxy; with these signatures an agent runs only what
// the server itself issued, for this device, even if TLS is intercepted
// or a proxy is compromised.
//
// The server holds a hybrid Ed25519 + ML-DSA-65 key (shared/hybridsig)
// derived from its master key. Agents learn the public key from HelloAck,
// pin the first one they see in identity.json, and from then on refuse
// frames that are unsigned or signed with another key. An agent with no
// pinned key refuses every command, decommission and bundle: there is no
// unsigned path.
//
// Each frame type signs under its own hybridsig domain (DomainCommand,
// DomainDecommission, DomainPackBundle), on top of the distinct message
// prefixes below, so a signature for one frame type never verifies as
// another.
package cmdsig

import (
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// MaxDecommissionAge bounds how old a signed Decommission may be.
const MaxDecommissionAge = 10 * time.Minute

// CommandMessage is the byte string a CommandRequest signature covers.
// Each field is length-prefixed so no two field sets encode the same way.
func CommandMessage(deviceID, commandID string, kind int32, spec []byte, expiresUnix int64, timeoutS uint32) []byte {
	sum := sha256.Sum256(spec)
	b := []byte("rmm-command-v2")
	b = field(b, []byte(deviceID))
	b = field(b, []byte(commandID))
	b = binary.BigEndian.AppendUint32(b, uint32(kind))
	b = field(b, sum[:])
	b = binary.BigEndian.AppendUint64(b, uint64(expiresUnix))
	return binary.BigEndian.AppendUint32(b, timeoutS)
}

// DecommissionMessage is the byte string a Decommission signature covers.
func DecommissionMessage(deviceID string, uninstall bool, issuedUnix int64) []byte {
	b := []byte("rmm-decommission-v2")
	b = field(b, []byte(deviceID))
	u := byte(0)
	if uninstall {
		u = 1
	}
	b = append(b, u)
	return binary.BigEndian.AppendUint64(b, uint64(issuedUnix))
}

// PackBundleMessage is the byte string a monitoring-pack bundle signature
// covers (shared/packbundle): the device it is for, when it was issued
// and until when it is valid (unix milliseconds), and the SHA-256 of the
// exact payload bytes. The agent rebuilds it with its own device id, so a
// bundle signed for another device never verifies; issued-at lets it
// refuse a replayed older bundle, expires-at bounds how long a captured
// one is any use.
func PackBundleMessage(deviceID string, issuedAtMs, expiresAtMs int64, payload []byte) []byte {
	sum := sha256.Sum256(payload)
	b := []byte("rmm-pack-bundle-v2")
	b = field(b, []byte(deviceID))
	b = binary.BigEndian.AppendUint64(b, uint64(issuedAtMs))
	b = binary.BigEndian.AppendUint64(b, uint64(expiresAtMs))
	return field(b, sum[:])
}

func field(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
	return append(b, v...)
}

// Purpose is the kind of frame a signature is for.
type Purpose int

const (
	Command Purpose = iota
	Decommission
	PackBundle
)

func (p Purpose) domain() hybridsig.Domain {
	switch p {
	case Decommission:
		return hybridsig.DomainDecommission
	case PackBundle:
		return hybridsig.DomainPackBundle
	}
	return hybridsig.DomainCommand
}

// Sign signs msg (built with the matching ...Message function) for p.
func Sign(key *hybridsig.PrivateKey, p Purpose, msg []byte) ([]byte, error) {
	return key.Sign(p.domain(), msg)
}

// Verify checks sig over msg for p against pub. False for a nil key, a
// malformed signature, or anything but a valid hybrid signature with both
// components.
func Verify(pub *hybridsig.PublicKey, p Purpose, msg, sig []byte) bool {
	return pub != nil && hybridsig.Verify(pub, p.domain(), msg, sig) == nil
}

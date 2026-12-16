// Package cmdsig signs the frames the server sends an agent that make it
// act: CommandRequest (run a script, install packages, ...),
// Decommission, and the monitoring-pack bundle (scripts the agent runs on
// a schedule). TLS authenticates the connection, but it ends at the
// server's reverse proxy; with these signatures an agent runs only what
// the server itself issued, for this device, even if TLS is intercepted
// or a proxy is compromised.
//
// The server holds an Ed25519 key derived from its master key. Agents
// learn the public key from HelloAck, pin the first one they see in
// identity.json, and from then on refuse frames that are unsigned or
// signed with another key.
package cmdsig

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"time"
)

// MaxDecommissionAge bounds how old a signed Decommission may be.
const MaxDecommissionAge = 10 * time.Minute

// CommandMessage is the byte string a CommandRequest signature covers.
// Each field is length-prefixed so no two field sets encode the same way.
func CommandMessage(deviceID, commandID string, kind int32, spec []byte, expiresUnix int64, timeoutS uint32) []byte {
	sum := sha256.Sum256(spec)
	b := []byte("rmm-command-v1")
	b = field(b, []byte(deviceID))
	b = field(b, []byte(commandID))
	b = binary.BigEndian.AppendUint32(b, uint32(kind))
	b = field(b, sum[:])
	b = binary.BigEndian.AppendUint64(b, uint64(expiresUnix))
	return binary.BigEndian.AppendUint32(b, timeoutS)
}

// DecommissionMessage is the byte string a Decommission signature covers.
func DecommissionMessage(deviceID string, uninstall bool, issuedUnix int64) []byte {
	b := []byte("rmm-decommission-v1")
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
	b := []byte("rmm-pack-bundle-v1")
	b = field(b, []byte(deviceID))
	b = binary.BigEndian.AppendUint64(b, uint64(issuedAtMs))
	b = binary.BigEndian.AppendUint64(b, uint64(expiresAtMs))
	return field(b, sum[:])
}

func field(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
	return append(b, v...)
}

// Sign signs msg; Verify checks it against pub. Verify is false for a
// malformed key or signature.
func Sign(key ed25519.PrivateKey, msg []byte) []byte { return ed25519.Sign(key, msg) }

func Verify(pub ed25519.PublicKey, msg, sig []byte) bool {
	return len(pub) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize &&
		ed25519.Verify(pub, msg, sig)
}

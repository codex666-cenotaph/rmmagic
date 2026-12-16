// Package packbundle is the wire format of the monitoring-pack bundle the
// server delivers to an agent (docs/PACKS.md, "Agent phase"): the packs
// that apply to the device with the detection probes and script monitors
// the agent has to run, and nothing else (no rules, thresholds or
// knowledge, no secrets).
//
// Scripts in a bundle run as root / SYSTEM on a schedule, so a bundle is
// signed by the server with its command-signing key (shared/cmdsig) and
// the agent opens it only with the key it pinned from HelloAck:
//
//   - the signature covers the device id, issued-at, expires-at and the
//     SHA-256 of the exact payload bytes (cmdsig.PackBundleMessage);
//   - Open rebuilds the message with the agent's own device id, so a
//     bundle for another device never verifies;
//   - issued-at must be newer than the last bundle the agent accepted
//     (a replayed older bundle is refused), and an expired bundle is
//     refused, which bounds how long a captured bundle is any use when
//     the agent has lost its state.
//
// The payload is JSON; the envelope carries it as bytes (base64 in JSON)
// so the signature is over exactly what the server produced.
package packbundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// FormatVersion is the payload format. An agent refuses another format
// rather than half-understanding it.
const FormatVersion = 1

const (
	// MaxPayloadBytes bounds a bundle's payload.
	MaxPayloadBytes = 4 << 20
	// Validity is how long a bundle the server issues stays valid. The
	// agent re-fetches every few minutes, so this only matters when the
	// server is unreachable: monitors then stop after Validity.
	Validity = 72 * time.Hour
	// MaxValidity is the longest validity an agent accepts.
	MaxValidity = 7 * 24 * time.Hour
	// MaxClockSkew is how far in the future an issued-at may be (agent
	// clock). Device-signed requests already need clocks within 5 min.
	MaxClockSkew = 10 * time.Minute

	MaxPacks  = 200
	MaxProbes = 20
	// TagProbeMin / TagProbeMax bound the indexes of tag probes (the
	// server numbers them 100 + tag*20 + probe for at most 10 tags).
	TagProbeMin        = 100
	TagProbeMax        = 300
	MaxMonitors        = 50
	MaxScriptBytes     = 64 << 10
	MinIntervalS       = 60
	MaxIntervalS       = 86400
	MaxTimeoutS        = 3600
	ScriptProbeTimeout = 60 * time.Second
)

// Probe types an agent understands. always, os, software, bmc and service
// are judged by the server; the agent evaluates them too (bmc: unknown)
// so it can combine detection the way the server does and run monitors
// only where it is positive. file, registry, process and script are
// reported to the server (AgentSide).
const (
	ProbeAlways   = "always"
	ProbeOS       = "os"
	ProbeSoftware = "software"
	ProbeBMC      = "bmc"
	ProbeService  = "service"
	ProbeFile     = "file"
	ProbeRegistry = "registry"
	ProbeProcess  = "process"
	ProbeScript   = "script"
)

var probeTypes = []string{ProbeAlways, ProbeOS, ProbeSoftware, ProbeBMC, ProbeService,
	ProbeFile, ProbeRegistry, ProbeProcess, ProbeScript}

// Languages a bundle script may use.
var Languages = []string{"bash", "powershell", "python", "batch"}

// AgentSide reports whether a probe type is run by the agent and its
// result reported to the server.
func AgentSide(probeType string) bool {
	switch probeType {
	case ProbeFile, ProbeRegistry, ProbeProcess, ProbeScript:
		return true
	}
	return false
}

// Envelope is what the server sends: the payload bytes and the signature.
type Envelope struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

// Payload is the signed content.
type Payload struct {
	Format      int    `json:"format"`
	DeviceID    string `json:"device_id"`
	IssuedAtMs  int64  `json:"issued_at_ms"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	Packs       []Pack `json:"packs"`
}

// Pack is one pack the agent runs something for.
type Pack struct {
	PackID  string `json:"pack_id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// Digest is the approved digest of the pack (packs.Pack.Digest);
	// results are reported with it and ignored by the server when it is
	// no longer the pack's approved digest.
	Digest string `json:"digest"`
	// Match combines the probes: "any" (default) or "all".
	Match    string    `json:"match,omitempty"`
	Probes   []Probe   `json:"probes"`
	Monitors []Monitor `json:"monitors"`
	// TagProbes are agent-side probes of the pack's automatic-tag
	// conditions (docs/PACKS.md "Automatic tags"): the agent runs and
	// reports them like detection probes but never combines them with
	// the detection or lets them start monitors. Indexes are
	// TagProbeMin..TagProbeMax-1. Agents built before automatic tags
	// ignore the field (unknown JSON fields are skipped).
	TagProbes []Probe `json:"tag_probes,omitempty"`
}

// Probe is one detection probe; Index is its position in the pack's
// detection (results are keyed by it).
type Probe struct {
	Index int      `json:"index"`
	Type  string   `json:"type"`
	OS    []string `json:"os,omitempty"`
	Name  string   `json:"name,omitempty"`
	Path  string   `json:"path,omitempty"`
	Key   string   `json:"key,omitempty"`
	Value string   `json:"value,omitempty"`
	Match string   `json:"match,omitempty"`
	// Script is the variant for the device's OS; nil for a script probe
	// with no variant for it (the probe is then negative).
	Script *Script `json:"script,omitempty"`
}

// Script is a script body in one language.
type Script struct {
	Language string `json:"language"`
	Body     string `json:"body"`
}

// Monitor is a script monitor: the variant for the device's OS.
type Monitor struct {
	MonitorID string `json:"monitor_id"`
	Name      string `json:"name,omitempty"`
	IntervalS int    `json:"interval_s"`
	TimeoutS  int    `json:"timeout_s"`
	Script    Script `json:"script"`
}

// Sign encodes p and signs it with key.
func Sign(key *hybridsig.PrivateKey, p Payload) (Envelope, error) {
	if key == nil {
		return Envelope{}, errors.New("no signing key")
	}
	if p.Packs == nil {
		p.Packs = []Pack{}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return Envelope{}, err
	}
	if len(raw) > MaxPayloadBytes {
		return Envelope{}, fmt.Errorf("bundle payload is larger than %d bytes", MaxPayloadBytes)
	}
	sig, err := cmdsig.Sign(key, cmdsig.PackBundle, cmdsig.PackBundleMessage(p.DeviceID, p.IssuedAtMs, p.ExpiresAtMs, raw))
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{Payload: raw, Signature: sig}, nil
}

// Errors of Open.
var (
	ErrNoKey     = errors.New("no command-signing key pinned: pack bundles are refused")
	ErrSignature = errors.New("pack bundle not signed by the pinned server key for this device")
	ErrReplay    = errors.New("pack bundle is not newer than the one in use (replay?)")
	ErrExpired   = errors.New("pack bundle has expired")
)

// Open verifies an envelope for deviceID against the pinned key and
// returns its payload. lastIssuedMs is the issued-at of the bundle the
// agent accepted last (0 for none): the new one must be strictly newer.
// Content is validated as well, so a signed but malformed bundle (a
// server bug) is refused as a whole.
func Open(env Envelope, pinned *hybridsig.PublicKey, deviceID string, lastIssuedMs int64, now time.Time) (Payload, error) {
	p, err := verify(env, pinned, deviceID, now)
	if err != nil {
		return Payload{}, err
	}
	if p.IssuedAtMs <= lastIssuedMs {
		return Payload{}, ErrReplay
	}
	return p, nil
}

// Reopen verifies a bundle the agent stored itself (after a restart):
// same checks as Open, but the stored bundle is the last one accepted,
// so its issued-at must equal lastIssuedMs rather than exceed it.
func Reopen(env Envelope, pinned *hybridsig.PublicKey, deviceID string, lastIssuedMs int64, now time.Time) (Payload, error) {
	p, err := verify(env, pinned, deviceID, now)
	if err != nil {
		return Payload{}, err
	}
	if p.IssuedAtMs != lastIssuedMs {
		return Payload{}, ErrReplay
	}
	return p, nil
}

func verify(env Envelope, pinned *hybridsig.PublicKey, deviceID string, now time.Time) (Payload, error) {
	if pinned == nil {
		return Payload{}, ErrNoKey
	}
	if len(env.Payload) == 0 || len(env.Payload) > MaxPayloadBytes {
		return Payload{}, errors.New("pack bundle payload missing or too large")
	}
	var p Payload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return Payload{}, fmt.Errorf("pack bundle payload: %w", err)
	}
	// The message is rebuilt with our own device id: a bundle signed for
	// another device fails here even if it names us in the payload.
	if len(env.Signature) != hybridsig.SignatureSize ||
		!cmdsig.Verify(pinned, cmdsig.PackBundle, cmdsig.PackBundleMessage(deviceID, p.IssuedAtMs, p.ExpiresAtMs, env.Payload), env.Signature) {
		return Payload{}, ErrSignature
	}
	if p.DeviceID != deviceID {
		return Payload{}, ErrSignature
	}
	if p.Format != FormatVersion {
		return Payload{}, fmt.Errorf("pack bundle format %d is not supported (want %d)", p.Format, FormatVersion)
	}
	issued, expires := time.UnixMilli(p.IssuedAtMs), time.UnixMilli(p.ExpiresAtMs)
	if issued.After(now.Add(MaxClockSkew)) {
		return Payload{}, fmt.Errorf("pack bundle issued in the future (%s); check the clock", issued.UTC().Format(time.RFC3339))
	}
	if !expires.After(issued) || expires.Sub(issued) > MaxValidity {
		return Payload{}, errors.New("pack bundle validity is out of range")
	}
	if !now.Before(expires) {
		return Payload{}, ErrExpired
	}
	if err := p.Validate(); err != nil {
		return Payload{}, fmt.Errorf("pack bundle content: %w", err)
	}
	return p, nil
}

var (
	packIDRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`)
	localIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	digestRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Validate checks the payload's content against the limits the server's
// pack validation applies.
func (p *Payload) Validate() error {
	if len(p.Packs) > MaxPacks {
		return fmt.Errorf("more than %d packs", MaxPacks)
	}
	seen := map[string]bool{}
	for i := range p.Packs {
		pk := &p.Packs[i]
		if err := pk.validate(); err != nil {
			return fmt.Errorf("pack %q: %w", pk.PackID, err)
		}
		if seen[pk.PackID] {
			return fmt.Errorf("pack %q: duplicate", pk.PackID)
		}
		seen[pk.PackID] = true
	}
	return nil
}

func (pk *Pack) validate() error {
	if len(pk.PackID) > 64 || !packIDRe.MatchString(pk.PackID) {
		return errors.New("invalid pack id")
	}
	if !digestRe.MatchString(pk.Digest) {
		return errors.New("invalid digest")
	}
	if len(pk.Name) > 120 || len(pk.Version) > 64 {
		return errors.New("name or version too long")
	}
	switch pk.Match {
	case "", "any", "all":
	default:
		return errors.New("match must be any or all")
	}
	if len(pk.Probes) == 0 || len(pk.Probes) > MaxProbes {
		return fmt.Errorf("probes: 1-%d required", MaxProbes)
	}
	idx := map[int]bool{}
	for _, pr := range pk.Probes {
		if pr.Index < 0 || pr.Index >= MaxProbes || idx[pr.Index] {
			return fmt.Errorf("probe index %d invalid or duplicate", pr.Index)
		}
		idx[pr.Index] = true
		if err := pr.validate(); err != nil {
			return err
		}
	}
	if len(pk.TagProbes) > TagProbeMax-TagProbeMin {
		return errors.New("too many tag probes")
	}
	for _, pr := range pk.TagProbes {
		if pr.Index < TagProbeMin || pr.Index >= TagProbeMax || idx[pr.Index] {
			return fmt.Errorf("tag probe index %d invalid or duplicate", pr.Index)
		}
		idx[pr.Index] = true
		if !AgentSide(pr.Type) {
			return fmt.Errorf("tag probe %d: type %q is not run by the agent", pr.Index, pr.Type)
		}
		if err := pr.validate(); err != nil {
			return err
		}
	}
	if len(pk.Monitors) > MaxMonitors {
		return fmt.Errorf("more than %d monitors", MaxMonitors)
	}
	mons := map[string]bool{}
	for _, m := range pk.Monitors {
		if len(m.MonitorID) > 64 || !localIDRe.MatchString(m.MonitorID) || mons[m.MonitorID] {
			return fmt.Errorf("monitor %q: invalid or duplicate id", m.MonitorID)
		}
		mons[m.MonitorID] = true
		if len(m.Name) > 120 {
			return fmt.Errorf("monitor %q: name too long", m.MonitorID)
		}
		if m.IntervalS < MinIntervalS || m.IntervalS > MaxIntervalS {
			return fmt.Errorf("monitor %q: interval_s must be %d-%d", m.MonitorID, MinIntervalS, MaxIntervalS)
		}
		if m.TimeoutS < 1 || m.TimeoutS > MaxTimeoutS || m.TimeoutS > m.IntervalS {
			return fmt.Errorf("monitor %q: timeout_s must be 1-min(%d, interval_s)", m.MonitorID, MaxTimeoutS)
		}
		if err := m.Script.validate(); err != nil {
			return fmt.Errorf("monitor %q: %w", m.MonitorID, err)
		}
	}
	return nil
}

func (pr *Probe) validate() error {
	if !slices.Contains(probeTypes, pr.Type) {
		return fmt.Errorf("probe %d: unknown type %q", pr.Index, pr.Type)
	}
	if len(pr.Name) > 256 || len(pr.Path) > 1024 || len(pr.Key) > 1024 || len(pr.Value) > 256 || len(pr.Match) > 256 || len(pr.OS) > 3 {
		return fmt.Errorf("probe %d: field too long", pr.Index)
	}
	if pr.Script != nil {
		if pr.Type != ProbeScript {
			return fmt.Errorf("probe %d: only script probes carry a script", pr.Index)
		}
		if err := pr.Script.validate(); err != nil {
			return fmt.Errorf("probe %d: %w", pr.Index, err)
		}
	}
	return nil
}

func (s *Script) validate() error {
	if !slices.Contains(Languages, s.Language) {
		return fmt.Errorf("unsupported language %q", s.Language)
	}
	if s.Body == "" || len(s.Body) > MaxScriptBytes {
		return fmt.Errorf("script body required (max %d bytes)", MaxScriptBytes)
	}
	return nil
}

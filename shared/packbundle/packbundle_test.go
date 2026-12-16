package packbundle

import (
	"encoding/json"
	"errors"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	"strings"
	"testing"
	"time"
)

const dev = "11111111-1111-1111-1111-111111111111"

func samplePayload(issued time.Time) Payload {
	return Payload{
		Format: FormatVersion, DeviceID: dev,
		IssuedAtMs: issued.UnixMilli(), ExpiresAtMs: issued.Add(Validity).UnixMilli(),
		Packs: []Pack{{
			PackID: "acme.app", Name: "App", Version: "1.0.0", Digest: strings.Repeat("ab", 32),
			Probes: []Probe{{Index: 0, Type: ProbeFile, Path: "/etc/app.conf"}},
			Monitors: []Monitor{{MonitorID: "queue", IntervalS: 60, TimeoutS: 10,
				Script: Script{Language: "bash", Body: "echo '{}'"}}},
		}},
	}
}

func TestSignOpen(t *testing.T) {
	priv := newKey(t)
	pub := priv.Public()
	now := time.Now()
	env, err := Sign(priv, samplePayload(now))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Open(env, pub, dev, 0, now)
	if err != nil {
		t.Fatalf("valid bundle refused: %v", err)
	}
	if len(p.Packs) != 1 || p.Packs[0].Monitors[0].Script.Body != "echo '{}'" {
		t.Fatalf("payload: %+v", p)
	}
	// Reopen accepts exactly the stored one.
	if _, err := Reopen(env, pub, dev, p.IssuedAtMs, now); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := Reopen(env, pub, dev, p.IssuedAtMs+1, now); !errors.Is(err, ErrReplay) {
		t.Fatalf("reopen with a newer last: %v", err)
	}
}

func TestOpenRefuses(t *testing.T) {
	priv, otherPriv := newKey(t), newKey(t)
	pub, otherPub := priv.Public(), otherPriv.Public()
	now := time.Now()
	good, _ := Sign(priv, samplePayload(now))

	tamper := func(f func(*Envelope)) Envelope {
		e := Envelope{Payload: append([]byte(nil), good.Payload...), Signature: append([]byte(nil), good.Signature...)}
		f(&e)
		return e
	}
	forDevice := func(id string) Envelope {
		p := samplePayload(now)
		p.DeviceID = id
		e, _ := Sign(priv, p)
		return e
	}
	// A bundle for another device whose payload claims to be ours is
	// signed over the other id, so it fails verification.
	lying := func() Envelope {
		p := samplePayload(now)
		raw, _ := Sign(priv, p)
		e, _ := Sign(priv, Payload{Format: 1, DeviceID: "other", IssuedAtMs: p.IssuedAtMs, ExpiresAtMs: p.ExpiresAtMs})
		e.Payload = raw.Payload
		return e
	}
	withPayload := func(f func(*Payload)) Envelope {
		p := samplePayload(now)
		f(&p)
		e, _ := Sign(priv, p)
		return e
	}
	otherKey, _ := Sign(otherPriv, samplePayload(now))

	cases := []struct {
		name string
		env  Envelope
		key  *hybridsig.PublicKey
		last int64
		want error
	}{
		{"unpinned key", good, nil, 0, ErrNoKey},
		{"stripped ML-DSA half", tamper(func(e *Envelope) { e.Signature = e.Signature[:68] }), pub, 0, ErrSignature},
		{"oversized signature", tamper(func(e *Envelope) { e.Signature = append(e.Signature, 0) }), pub, 0, ErrSignature},
		{"wrong key", otherKey, pub, 0, ErrSignature},
		{"pinned other key", good, otherPub, 0, ErrSignature},
		{"unsigned", tamper(func(e *Envelope) { e.Signature = nil }), pub, 0, ErrSignature},
		{"tampered payload", tamper(func(e *Envelope) {
			e.Payload = []byte(strings.Replace(string(e.Payload), "echo '{}'", "rm -rf /", 1))
		}), pub, 0, ErrSignature},
		{"tampered signature", tamper(func(e *Envelope) { e.Signature[0] ^= 1 }), pub, 0, ErrSignature},
		{"other device", forDevice("22222222-2222-2222-2222-222222222222"), pub, 0, ErrSignature},
		{"payload names us, signed for another", lying(), pub, 0, ErrSignature},
		{"replay same", good, pub, now.UnixMilli(), ErrReplay},
		{"replay older", good, pub, now.UnixMilli() + 1000, ErrReplay},
		{"expired", withPayload(func(p *Payload) {
			p.IssuedAtMs = now.Add(-2 * time.Hour).UnixMilli()
			p.ExpiresAtMs = now.Add(-time.Hour).UnixMilli()
		}), pub, 0, ErrExpired},
	}
	for _, c := range cases {
		if _, err := Open(c.env, c.key, dev, c.last, now); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}

	// Errors without a sentinel: still refused.
	for name, env := range map[string]Envelope{
		"future": withPayload(func(p *Payload) {
			p.IssuedAtMs = now.Add(time.Hour).UnixMilli()
			p.ExpiresAtMs = now.Add(2 * time.Hour).UnixMilli()
		}),
		"too long valid": withPayload(func(p *Payload) { p.ExpiresAtMs = now.Add(30 * 24 * time.Hour).UnixMilli() }),
		"format":         withPayload(func(p *Payload) { p.Format = 2 }),
		"short interval": withPayload(func(p *Payload) { p.Packs[0].Monitors[0].IntervalS = 5 }),
		"timeout>iv":     withPayload(func(p *Payload) { p.Packs[0].Monitors[0].TimeoutS = 61 }),
		"language":       withPayload(func(p *Payload) { p.Packs[0].Monitors[0].Script.Language = "perl" }),
		"bad digest":     withPayload(func(p *Payload) { p.Packs[0].Digest = "x" }),
		"bad pack id":    withPayload(func(p *Payload) { p.Packs[0].PackID = "../../etc" }),
		"probe type":     withPayload(func(p *Payload) { p.Packs[0].Probes[0].Type = "exec" }),
		"empty":          {},
	} {
		if _, err := Open(env, pub, dev, 0, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTagProbesValidation(t *testing.T) {
	base := func() Payload {
		return Payload{Packs: []Pack{{PackID: "acme.x", Digest: strings.Repeat("a", 64),
			Probes: []Probe{{Index: 0, Type: ProbeAlways}}}}}
	}
	ok := base()
	ok.Packs[0].TagProbes = []Probe{{Index: 100, Type: ProbeFile, Path: "/x"}, {Index: 299, Type: ProbeRegistry, Key: `HKLM\X`}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid tag probes refused: %v", err)
	}
	for name, pr := range map[string]Probe{
		"index in detection range": {Index: 5, Type: ProbeFile, Path: "/x"},
		"index too high":           {Index: 300, Type: ProbeFile, Path: "/x"},
		"server-side type":         {Index: 100, Type: ProbeOS, OS: []string{"linux"}},
		"unknown type":             {Index: 100, Type: "device_role"},
	} {
		p := base()
		p.Packs[0].TagProbes = []Probe{pr}
		if err := p.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Old agents decode the payload without the field: it is optional
	// and omitted when empty, so bundles without tags are unchanged.
	raw, _ := json.Marshal(base())
	if strings.Contains(string(raw), "tag_probes") {
		t.Fatal("tag_probes serialised when empty")
	}
}

func newKey(t *testing.T) *hybridsig.PrivateKey {
	t.Helper()
	k, err := hybridsig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

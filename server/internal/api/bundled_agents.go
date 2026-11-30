package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// BundledManifest describes the agent binaries compiled into the server
// image (written by server/Dockerfile to <dir>/manifest.json).
type BundledManifest struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	// TrustedKeys is the comma-separated base64 Ed25519 public key list the
	// binaries were built to trust (the agent's TrustedKeysB64 ldflag).
	TrustedKeys string         `json:"trusted_keys"`
	Files       []BundledAgent `json:"files"`
}

// BundledAgent is one binary in the bundle.
type BundledAgent struct {
	File string `json:"file"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// ParseUpdateSigningKey accepts the Ed25519 update-signing private key in any
// of the forms an operator is likely to have: a PKCS#8 PEM block (as used by
// the release workflow secret; literal "\n" escapes allowed so it fits on
// one .env line), base64 PKCS#8 DER (what deploy.sh generates), or a base64
// raw 32-byte seed / 64-byte private key.
func ParseUpdateSigningKey(s string) (ed25519.PrivateKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty key")
	}
	if strings.Contains(s, "-----BEGIN") {
		block, _ := pem.Decode([]byte(strings.ReplaceAll(s, `\n`, "\n")))
		if block == nil {
			return nil, errors.New("invalid PEM")
		}
		return pkcs8Ed25519(block.Bytes)
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("not PEM or base64: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return pkcs8Ed25519(raw)
	}
}

func pkcs8Ed25519(der []byte) (ed25519.PrivateKey, error) {
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("parse PKCS#8: %w", err)
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("key is not Ed25519")
	}
	return ek, nil
}

// bundledAgentsLock serialises registration across server replicas that
// start at the same time.
const bundledAgentsLock = "rmmagic.bundled_agents"

// RegisterBundledAgents signs the agent binaries shipped in the server image
// and registers each as a server-hosted release, so a deploy makes the agent
// it was built with downloadable (installers) and available to roll out.
//
// It is idempotent: a release with the same channel/version/os/arch is left
// alone. It never rolls anything out. It refuses to register when the
// signing key is not one the binaries trust, since agents would reject
// every update signed with it.
// BundledStatus reports what happened to this image's bundled agents.
type BundledStatus struct {
	Version string `json:"version"`
	// Status: "registered" (now or on an earlier start), "untrusted" (the
	// binaries don't trust RMM_UPDATE_SIGNING_KEY), "no_signing_key", or
	// "error".
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func (s *Server) setBundled(version, status, msg string) {
	s.bundledMu.Lock()
	defer s.bundledMu.Unlock()
	s.bundled = &BundledStatus{Version: version, Status: status, Message: msg}
}

// BundledAgentStatus returns the last registration outcome, or nil when
// the image bundles no agents.
func (s *Server) BundledAgentStatus() *BundledStatus {
	s.bundledMu.Lock()
	defer s.bundledMu.Unlock()
	if s.bundled == nil {
		return nil
	}
	b := *s.bundled
	return &b
}

func (s *Server) RegisterBundledAgents(ctx context.Context, dir, signingKey, channel string) error {
	err := s.registerBundledAgents(ctx, dir, signingKey, channel)
	if err != nil {
		s.bundledMu.Lock()
		if s.bundled == nil || s.bundled.Status == "registered" {
			s.bundled = &BundledStatus{}
		}
		s.bundled.Status, s.bundled.Message = "error", err.Error()
		s.bundledMu.Unlock()
	}
	return err
}

func (s *Server) registerBundledAgents(ctx context.Context, dir, signingKey, channel string) error {
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		s.Log.Debug("no bundled agents", "dir", dir)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read bundled manifest: %w", err)
	}
	var m BundledManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("parse bundled manifest: %w", err)
	}
	if m.Version == "" || len(m.Files) == 0 {
		return errors.New("bundled manifest has no version or files")
	}
	if !validChannels[channel] {
		return fmt.Errorf("invalid channel %q", channel)
	}
	s.setBundled(m.Version, "registering", "")
	if strings.TrimSpace(signingKey) == "" {
		s.Log.Info("bundled agents not registered: RMM_UPDATE_SIGNING_KEY is not set",
			"version", m.Version)
		s.setBundled(m.Version, "no_signing_key",
			"RMM_UPDATE_SIGNING_KEY is not set on the server, so the agent built into this image can't be signed or offered to devices.")
		return nil
	}
	key, err := ParseUpdateSigningKey(signingKey)
	if err != nil {
		return fmt.Errorf("RMM_UPDATE_SIGNING_KEY: %w", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	trusted := strings.Split(strings.ReplaceAll(m.TrustedKeys, " ", ""), ",")
	if !slices.Contains(trusted, pubB64) {
		s.Log.Warn("bundled agents not registered: they do not trust RMM_UPDATE_SIGNING_KEY "+
			"(rebuild the server image with TRUSTED_UPDATE_KEYS set to this key's public key; deploy.sh --build does this)",
			"version", m.Version, "signing_public_key", pubB64)
		s.setBundled(m.Version, "untrusted",
			"The agent built into this image doesn't trust this server's update key, so it wasn't added as a release and devices keep their current agent. "+
				"The image was built without TRUSTED_UPDATE_KEYS — rebuild with ./deploy.sh --build or deploy/redeploy.sh --build, which set it from RMM_UPDATE_SIGNING_KEY.")
		return nil
	}
	if s.Blobs == nil {
		return errors.New("release storage not configured")
	}

	registered := 0
	for _, f := range m.Files {
		bin, err := os.ReadFile(filepath.Join(dir, filepath.Base(f.File)))
		if err != nil {
			return fmt.Errorf("read %s: %w", f.File, err)
		}
		sum := sha256.Sum256(bin)
		shaHex := hex.EncodeToString(sum[:])
		sig := ed25519.Sign(key, bin)

		// Content-addressed blob: re-uploading the same bytes is harmless,
		// and a failed insert below leaves no dangling catalog row.
		blobKey := "releases/bundled/" + shaHex
		if ok, _ := s.Blobs.Exists(ctx, blobKey); !ok {
			if err := s.Blobs.Put(ctx, blobKey, bytes.NewReader(bin), int64(len(bin))); err != nil {
				return fmt.Errorf("store %s: %w", f.File, err)
			}
		}

		created := false
		err = s.Store.System(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, bundledAgentsLock); err != nil {
				return err
			}
			existing, err := store.FindRelease(ctx, tx, channel, m.Version, f.OS, f.Arch)
			if err == nil {
				if existing.SHA256 != shaHex {
					s.Log.Warn("bundled agent differs from the registered release of the same version; keeping the registered one",
						"version", m.Version, "os", f.OS, "arch", f.Arch)
				}
				return nil
			}
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			id, err := store.CreateRelease(ctx, tx, store.AgentRelease{
				Channel: channel, Version: m.Version, OS: f.OS, Arch: f.Arch,
				SHA256: shaHex, Signature: base64.StdEncoding.EncodeToString(sig),
				SizeBytes: int64(len(bin)),
				Notes:     "Built from source with this server (commit " + m.Commit + ")",
			})
			if err != nil {
				return err
			}
			if err := store.SetReleaseStorageKey(ctx, tx, id, blobKey, int64(len(bin))); err != nil {
				return err
			}
			created = true
			return nil
		})
		if err != nil {
			return fmt.Errorf("register %s: %w", f.File, err)
		}
		if created {
			registered++
			s.Log.Info("registered bundled agent release",
				"version", m.Version, "os", f.OS, "arch", f.Arch, "channel", channel, "sha256", shaHex)
		}
	}
	if registered == 0 {
		s.Log.Info("bundled agents already registered", "version", m.Version, "channel", channel)
	}
	s.setBundled(m.Version, "registered", "")
	return nil
}

// RegisterBundledAgentsWithRetry runs RegisterBundledAgents in the
// background, retrying briefly while object storage or the database are
// still coming up, so it never delays server start.
func (s *Server) RegisterBundledAgentsWithRetry(ctx context.Context, dir, signingKey, channel string) {
	go func() {
		backoff := 2 * time.Second
		for attempt := 1; attempt <= 6; attempt++ {
			err := s.RegisterBundledAgents(ctx, dir, signingKey, channel)
			if err == nil {
				return
			}
			s.Log.Warn("bundled agent registration failed", "attempt", attempt, "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
		}
	}()
}

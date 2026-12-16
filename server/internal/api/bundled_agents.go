package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// BundledManifest describes the agent binaries compiled into the server
// image (written by server/Dockerfile to <dir>/manifest.json).
type BundledManifest struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	// TrustedKeys is the comma-separated list of base64 hybrid Ed25519 +
	// ML-DSA-65 public keys (shared/hybridsig) the binaries were built to
	// trust (the agent's TrustedKeysB64 ldflag).
	TrustedKeys string         `json:"trusted_keys"`
	Files       []BundledAgent `json:"files"`
}

// BundledAgent is one binary in the bundle.
type BundledAgent struct {
	File string `json:"file"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// ParseUpdateSigningKey reads the update-signing private key: a hybrid
// Ed25519 + ML-DSA-65 key (shared/hybridsig) as a PEM block ("RMM HYBRID
// PRIVATE KEY"; literal "\n" escapes allowed so it fits on one .env
// line) or base64 of its encoding, as `rmmkey generate` prints it. A
// classical Ed25519 key (what this variable held before) is refused with
// an error that says how to make a new one.
func ParseUpdateSigningKey(s string) (*hybridsig.PrivateKey, error) {
	return hybridsig.ParsePrivateKeyText(s)
}

// TrustedUpdateKeys parses a manifest's comma-separated trusted keys.
// Entries that are not hybrid public keys are reported as classical (or
// unreadable) and never trusted.
func TrustedUpdateKeys(list string) (keys []*hybridsig.PublicKey, bad int) {
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, err := hybridsig.ParsePublicKeyText(part)
		if err != nil {
			bad++
			continue
		}
		keys = append(keys, k)
	}
	return keys, bad
}

// bundledKeyInfo is what the bundled agents trust and what the server
// signs them with, for the post-quantum status page.
type bundledKeyInfo struct {
	Trusted         []string // fingerprints of the hybrid keys the bundled agents trust
	Classical       int      // trusted-key entries that are not hybrid keys (never trusted)
	Signing         string   // fingerprint of RMM_UPDATE_SIGNING_KEY ("" when unset)
	SigningKeyError string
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
	trustedKeys, classical := TrustedUpdateKeys(m.TrustedKeys)
	info := &bundledKeyInfo{Classical: classical}
	for _, k := range trustedKeys {
		info.Trusted = append(info.Trusted, k.FingerprintString())
	}
	defer func() {
		s.bundledMu.Lock()
		s.bundledKeys = info
		s.bundledMu.Unlock()
	}()
	if strings.TrimSpace(signingKey) == "" {
		s.Log.Info("bundled agents not registered: RMM_UPDATE_SIGNING_KEY is not set",
			"version", m.Version)
		s.setBundled(m.Version, "no_signing_key",
			"RMM_UPDATE_SIGNING_KEY is not set on the server, so the agent built into this image can't be signed or offered to devices.")
		return nil
	}
	key, err := ParseUpdateSigningKey(signingKey)
	if err != nil {
		info.SigningKeyError = err.Error()
		return fmt.Errorf("RMM_UPDATE_SIGNING_KEY: %w", err)
	}
	info.Signing = key.Public().FingerprintString()
	trusted := false
	for _, k := range trustedKeys {
		if k.Equal(key.Public()) {
			trusted = true
		}
	}
	if !trusted {
		s.Log.Warn("bundled agents not registered: they do not trust RMM_UPDATE_SIGNING_KEY "+
			"(rebuild the server image with TRUSTED_UPDATE_KEYS set to this key's public key; deploy.sh --build does this)",
			"version", m.Version, "signing_key_fingerprint", key.Public().FingerprintString())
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
		sig, err := key.Sign(hybridsig.DomainAgentUpdate, bin)
		if err != nil {
			return fmt.Errorf("sign %s: %w", f.File, err)
		}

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

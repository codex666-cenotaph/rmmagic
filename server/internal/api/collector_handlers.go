package api

// Collector-facing endpoints (/collector/v1/*). A collector is not a
// device: it never receives jobs, scripts or shells. It can enroll with
// a collector enrollment token, read the BMC targets assigned to it and
// upload snapshots of those targets — nothing else. Every request after
// enrollment carries an Ed25519 signature (X-Collector-Id, X-Timestamp,
// X-Signature) over the body, or over the request path for GETs.

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/nacl/box"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

const maxSnapshotBytes = 4 << 20

var machineIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{0,64}$`)

func (s *Server) handleCollectorEnroll(w http.ResponseWriter, r *http.Request) {
	var req hardware.EnrollRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := s.clientIP(r)
	if s.enrollFailLimiter.Blocked(ip) || !s.enrollLimiter.Allow(ip) {
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	req.Hostname = strings.TrimSpace(req.Hostname)
	req.MachineID = strings.TrimSpace(req.MachineID)
	if req.Token == "" || req.Hostname == "" || len(req.Hostname) > 253 {
		writeError(w, http.StatusBadRequest, "token and hostname required")
		return
	}
	if !machineIDRe.MatchString(req.MachineID) || len(req.OS) > 64 || len(req.Arch) > 64 || len(req.Version) > 64 {
		writeError(w, http.StatusBadRequest, "invalid machine_id, os, arch or version")
		return
	}
	pubkey, err := base64.StdEncoding.DecodeString(req.Pubkey)
	if err != nil || len(pubkey) != ed25519.PublicKeySize {
		writeError(w, http.StatusBadRequest, "pubkey must be a base64 Ed25519 public key")
		return
	}
	boxPub, err := base64.StdEncoding.DecodeString(req.BoxPubkey)
	if err != nil || len(boxPub) != 32 {
		writeError(w, http.StatusBadRequest, "box_pubkey must be a base64 X25519 public key")
		return
	}

	ctx := r.Context()
	var tok store.AuthEnrollmentToken
	err = s.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		tok, err = store.LookupEnrollmentToken(ctx, tx, auth.HashToken(req.Token))
		return err
	})
	if err != nil || tok.Kind != store.TokenKindCollector || tok.RevokedAt != nil ||
		tok.ExpiresAt.Before(time.Now()) || tok.UseCount >= tok.MaxUses {
		s.enrollFailLimiter.Allow(ip)
		writeError(w, http.StatusUnauthorized, "invalid enrollment token")
		return
	}

	var id uuid.UUID
	var refused string
	err = s.Store.WithTenant(ctx, tok.TenantID, func(tx pgx.Tx) error {
		// A cloud server runs customer workloads; it must not also hold
		// BMC credentials. Refused before the token is used up.
		name, err := store.CloudServerByMachineID(ctx, tx, req.MachineID)
		if err != nil {
			return err
		}
		if name != "" {
			refused = name
			return errRefused
		}
		if err := store.ConsumeEnrollmentToken(ctx, tx, tok.TokenID); err != nil {
			return err
		}
		id, err = store.CreateCollector(ctx, tx, tok.TenantID, store.NewCollector{
			SiteID: tok.SiteID, Name: req.Hostname, Hostname: req.Hostname, MachineID: req.MachineID,
			OS: req.OS, Arch: req.Arch, Version: req.Version, Pubkey: pubkey, BoxPubkey: boxPub, IP: ip,
		})
		if err != nil {
			return err
		}
		return store.InsertAudit(ctx, tx, tok.TenantID, store.AuditEntry{
			ActorType: "collector", ActorID: &id, Action: "collector.enroll",
			TargetType: strPtr("collector"), TargetID: &id, IP: &ip,
			Details: mustJSON(map[string]any{
				"hostname": req.Hostname, "machine_id": req.MachineID, "site_id": tok.SiteID,
			}),
		})
	})
	if errors.Is(err, errRefused) {
		writeError(w, http.StatusConflict, "this machine is the cloud server "+refused+
			"; install the collector on a separate host in the management network")
		return
	}
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid enrollment token")
		return
	}
	writeJSON(w, http.StatusCreated, hardware.EnrollResponse{CollectorID: id.String()})
}

var errRefused = errors.New("refused")

// verifyCollectorSig checks the collector signature headers over msg
// and returns the collector and its tenant.
func (s *Server) verifyCollectorSig(r *http.Request, msg []byte) (collectorID, tenantID uuid.UUID, err error) {
	collectorID, err = uuid.Parse(r.Header.Get(hardware.HeaderCollectorID))
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad collector id")
	}
	ts, err := strconv.ParseInt(r.Header.Get(hardware.HeaderTimestamp), 10, 64)
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad timestamp")
	}
	if d := time.Since(time.Unix(ts, 0)); d > devicesig.MaxSkew || d < -devicesig.MaxSkew {
		return uuid.Nil, uuid.Nil, errors.New("timestamp outside skew window")
	}
	sig, err := base64.StdEncoding.DecodeString(r.Header.Get(hardware.HeaderSignature))
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad signature encoding")
	}
	var c store.AuthCollector
	err = s.Store.System(r.Context(), func(tx pgx.Tx) error {
		var err error
		c, err = store.LookupCollector(r.Context(), tx, collectorID)
		return err
	})
	if err != nil || c.Status != "active" {
		return uuid.Nil, uuid.Nil, errors.New("unknown collector")
	}
	if !devicesig.VerifyRequest(ed25519.PublicKey(c.Pubkey), ts, msg, sig) {
		return uuid.Nil, uuid.Nil, errors.New("bad signature")
	}
	return collectorID, c.TenantID, nil
}

// handleCollectorTargets returns the collector's enabled targets. The
// password goes out only for a pinned certificate, sealed to the
// collector's X25519 key: it is never readable in transit logs or by a
// TLS-terminating proxy, and never sent to a BMC the collector could
// not authenticate.
func (s *Server) handleCollectorTargets(w http.ResponseWriter, r *http.Request) {
	collectorID, tenantID, err := s.verifyCollectorSig(r, []byte(r.URL.Path))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "collector authentication failed")
		return
	}
	if s.Box == nil {
		writeError(w, http.StatusServiceUnavailable, "secrets box not configured")
		return
	}
	ctx := r.Context()
	out := hardware.TargetsResponse{Targets: []hardware.Target{}}
	err = s.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.TouchCollector(ctx, tx, collectorID, s.clientIP(r), r.Header.Get("X-Collector-Version")); err != nil {
			return err
		}
		c, err := store.GetCollector(ctx, tx, collectorID)
		if err != nil {
			return err
		}
		var recipient [32]byte
		copy(recipient[:], c.BoxPubkey)
		targets, err := store.ListCollectorTargets(ctx, tx, collectorID)
		if err != nil {
			return err
		}
		for _, t := range targets {
			ht := hardware.Target{
				ID: t.ID.String(), Name: t.Name, Address: t.Address,
				TLSFingerprint: t.TLSFingerprint, PollIntervalS: t.PollIntervalS,
			}
			if t.TLSFingerprint != "" {
				pw, err := s.Box.Open(t.PasswordSealed, bmcPasswordAD(tenantID, t.ID))
				if err != nil {
					s.Log.Error("unseal BMC password failed", "target_id", t.ID, "error", err)
					continue
				}
				sealed, err := box.SealAnonymous(nil, pw, &recipient, rand.Reader)
				if err != nil {
					return err
				}
				ht.Username = t.Username
				ht.PasswordBox = base64.StdEncoding.EncodeToString(sealed)
			}
			out.Targets = append(out.Targets, ht)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// bmcPasswordAD binds a sealed BMC password to its tenant and target.
func bmcPasswordAD(tenantID, targetID uuid.UUID) []byte {
	return []byte("bmc-password:" + tenantID.String() + ":" + targetID.String())
}

func (s *Server) handleCollectorSnapshots(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSnapshotBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	collectorID, tenantID, err := s.verifyCollectorSig(r, body)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "collector authentication failed")
		return
	}
	var req hardware.SnapshotsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Snapshots) == 0 || len(req.Snapshots) > hardware.MaxSnapshotsPerRequest {
		writeError(w, http.StatusBadRequest, "snapshots must contain 1-50 entries")
		return
	}
	for i := range req.Snapshots {
		if msg := sanitizeSnapshot(&req.Snapshots[i]); msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}

	ctx := r.Context()
	accepted := 0
	err = s.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.TouchCollector(ctx, tx, collectorID, s.clientIP(r), truncate(req.Version, 64)); err != nil {
			return err
		}
		for _, snap := range req.Snapshots {
			targetID, err := uuid.Parse(snap.TargetID)
			if err != nil {
				continue
			}
			t, err := store.GetBMCTarget(ctx, tx, targetID)
			// Only targets assigned to this collector: a collector can
			// never write another collector's (or tenant's) data.
			if errors.Is(err, store.ErrNotFound) || (err == nil && (t.CollectorID == nil || *t.CollectorID != collectorID)) {
				continue
			}
			if err != nil {
				return err
			}
			status := "ok"
			if snap.Error != "" {
				status = "error"
			}
			data, err := json.Marshal(snap)
			if err != nil {
				return err
			}
			if err := store.RecordBMCSnapshot(ctx, tx, tenantID, targetID, collectorID, snap.ObservedFingerprint, store.BMCSnapshot{
				Status: status, Error: snap.Error, SerialNumber: snap.System.SerialNumber,
				SystemUUID: snap.System.UUID, Model: snap.System.Model, Health: snap.System.HealthRollup,
				PowerState: snap.System.PowerState, Data: data, CollectedAt: snap.CollectedAt,
			}); err != nil {
				return err
			}
			if status == "ok" {
				if err := store.MatchBMCDevice(ctx, tx, targetID, snap.System.SerialNumber, snap.System.UUID); err != nil {
					return err
				}
			}
			accepted++
		}
		return nil
	})
	if err != nil {
		s.Log.Error("snapshot upload failed", "collector_id", collectorID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": accepted})
}

var fingerprintRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sanitizeSnapshot bounds what a collector can store: counts, string
// lengths and the timestamp. It returns a message for a request that
// must be refused.
func sanitizeSnapshot(s *hardware.Snapshot) string {
	if len(s.Components) > hardware.MaxComponents || len(s.Events) > hardware.MaxEvents || len(s.Firmware) > hardware.MaxFirmware {
		return "snapshot too large"
	}
	s.ObservedFingerprint = strings.ToLower(s.ObservedFingerprint)
	if s.ObservedFingerprint != "" && !fingerprintRe.MatchString(s.ObservedFingerprint) {
		return "observed_fingerprint must be a hex SHA-256"
	}
	now := time.Now()
	if s.CollectedAt.IsZero() || s.CollectedAt.After(now.Add(time.Minute)) || s.CollectedAt.Before(now.Add(-time.Hour)) {
		s.CollectedAt = now
	}
	s.Error = truncate(s.Error, 500)
	sys := &s.System
	for _, f := range []*string{&sys.Manufacturer, &sys.Model, &sys.SerialNumber, &sys.UUID, &sys.SKU,
		&sys.HostName, &sys.BIOSVersion, &sys.PowerState, &sys.Health, &sys.HealthRollup, &sys.ProcessorModel,
		&s.BMC.Model, &s.BMC.FirmwareVersion} {
		*f = truncate(*f, 200)
	}
	for i := range s.Components {
		c := &s.Components[i]
		c.Kind, c.Name, c.Health, c.State = truncate(c.Kind, 32), truncate(c.Name, 200), truncate(c.Health, 32), truncate(c.State, 32)
		c.Units, c.Detail = truncate(c.Units, 32), truncate(c.Detail, 300)
	}
	for i := range s.Events {
		e := &s.Events[i]
		e.ID, e.Severity, e.Message = truncate(e.ID, 64), truncate(e.Severity, 32), truncate(e.Message, 1000)
	}
	for i := range s.Firmware {
		f := &s.Firmware[i]
		f.Name, f.Version = truncate(f.Name, 200), truncate(f.Version, 100)
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

package api

// Collector-facing endpoints (/collector/v1/*). A collector is not a
// device: it never receives jobs, scripts or shells. It can enroll with
// a collector enrollment token, read the BMC targets assigned to it and
// upload snapshots of those targets — nothing else. Every request after
// enrollment carries a hybrid Ed25519 + ML-DSA-65 signature
// (X-Collector-Id, X-Timestamp, X-Signature; shared/devicesig) over the
// collector id, method, request URI, timestamp and body hash.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/tlsinfo"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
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
	if len(req.Pubkey) > 4096 || len(req.BoxPubkey) > 4096 {
		writeError(w, http.StatusBadRequest, "pubkey or box_pubkey too long")
		return
	}
	pub, err := hybridsig.ParsePublicKeyText(req.Pubkey)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		writeError(w, http.StatusBadRequest, "pubkey is a classical Ed25519 key: this server requires a hybrid "+
			"Ed25519 + ML-DSA-65 key; install the current rmmcollector and enroll again")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "pubkey must be a base64 hybrid Ed25519 + ML-DSA-65 public key")
		return
	}
	pubkey := pub.Bytes()
	boxPub, err := base64.StdEncoding.DecodeString(req.BoxPubkey)
	if err != nil || !credbox.ValidPublicKey(boxPub) {
		writeError(w, http.StatusBadRequest, "box_pubkey must be a base64 X-Wing (ML-KEM-768 + X25519) public key; "+
			"install the current rmmcollector and enroll again")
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
			KeyScheme: store.KeySchemeHybrid, BoxScheme: credbox.SchemeName,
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
	writeJSON(w, http.StatusCreated, hardware.EnrollResponse{CollectorID: id.String(), TenantID: tok.TenantID.String()})
}

var errRefused = errors.New("refused")

// errCollectorMustReenroll: the collector's stored key is classical.
var errCollectorMustReenroll = errors.New("collector identity key is classical Ed25519: re-enroll the collector")

const collectorReenrollMessage = "this collector's identity key is classical Ed25519; the server requires a hybrid " +
	"Ed25519 + ML-DSA-65 key. Re-enroll it with the current rmmcollector (docs/CRYPTO.md)"

func collectorAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, errCollectorMustReenroll) {
		writeError(w, http.StatusUnauthorized, collectorReenrollMessage)
		return
	}
	writeError(w, http.StatusUnauthorized, "collector authentication failed")
}

// verifyCollectorSig checks the collector signature headers over r's
// method, request URI and body, returns the collector and its tenant,
// and records the TLS facts of the request.
func (s *Server) verifyCollectorSig(r *http.Request, body []byte) (collectorID, tenantID uuid.UUID, err error) {
	collectorID, err = uuid.Parse(r.Header.Get(hardware.HeaderCollectorID))
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad collector id")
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
	pub, err := hybridsig.ParsePublicKey(c.Pubkey)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		return uuid.Nil, uuid.Nil, errCollectorMustReenroll
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("stored collector key unreadable")
	}
	h, err := devicesig.ParseHTTP(r, devicesig.RoleCollector, time.Now())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := devicesig.VerifyHTTP(pub, devicesig.RoleCollector, h, r, body); err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad signature")
	}
	return collectorID, c.TenantID, nil
}

// collectorTLS is what is known about the TLS of a collector request:
// what the TLS front saw, and what the collector says it negotiated
// (X-Client-TLS: "<protocol>; <group>", informational).
func (s *Server) collectorTLS(r *http.Request) store.TLSObservation {
	f := tlsinfo.FromRequest(r, s.ClientIP)
	o := store.TLSObservation{Protocol: f.Protocol, Cipher: f.Cipher, Group: f.Group}
	o.ClientProtocol, o.ClientGroup = parseClientTLS(r.Header.Get(hardware.HeaderClientTLS))
	return o
}

// parseClientTLS reads an X-Client-TLS value ("TLSv1.3; X25519MLKEM768").
func parseClientTLS(v string) (protocol, group string) {
	if len(v) > 128 {
		return "", ""
	}
	p, g, _ := strings.Cut(v, ";")
	clean := func(s string) string {
		s = strings.TrimSpace(s)
		for _, r := range s {
			if r < 0x21 || r > 0x7e {
				return ""
			}
		}
		return s
	}
	return clean(p), tlsinfo.NormalizeGroup(clean(g))
}

// handleCollectorTargets returns the collector's enabled targets. The
// password goes out only for a pinned certificate, sealed with HPKE
// X-Wing (ML-KEM-768 + X25519, shared/credbox) to the collector's key and
// bound to tenant, collector and target: it is never readable in transit
// logs, by a TLS-terminating proxy or by someone recording the traffic
// for a future quantum computer, and never sent to a BMC the collector
// could not authenticate.
func (s *Server) handleCollectorTargets(w http.ResponseWriter, r *http.Request) {
	collectorID, tenantID, err := s.verifyCollectorSig(r, nil)
	if err != nil {
		collectorAuthError(w, err)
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
		if err := store.RecordCollectorTLS(ctx, tx, collectorID, s.collectorTLS(r)); err != nil {
			return err
		}
		c, err := store.GetCollector(ctx, tx, collectorID)
		if err != nil {
			return err
		}
		if c.BoxScheme != credbox.SchemeName {
			// Enrolled before the switch: never seal to a classical key.
			return errCollectorMustReenroll
		}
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
				sealed, err := credbox.Seal(c.BoxPubkey, credbox.PurposeBMCPassword,
					hardware.PasswordAD(tenantID.String(), collectorID.String(), t.ID.String()), pw)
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
	if errors.Is(err, errCollectorMustReenroll) {
		collectorAuthError(w, err)
		return
	}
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
		collectorAuthError(w, err)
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
		if err := store.RecordCollectorTLS(ctx, tx, collectorID, s.collectorTLS(r)); err != nil {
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

package api

// Administration of out-of-band hardware monitoring: collectors and the
// BMC targets they poll. Collectors and BMC credentials are tenant-wide
// infrastructure, so every call needs its permission at tenant scope.

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
)

type collectorJSON struct {
	ID         uuid.UUID  `json:"id"`
	SiteID     uuid.UUID  `json:"site_id"`
	SiteName   string     `json:"site_name"`
	Name       string     `json:"name"`
	Hostname   string     `json:"hostname"`
	MachineID  string     `json:"machine_id"`
	OS         string     `json:"os"`
	Arch       string     `json:"arch"`
	Version    string     `json:"version"`
	Status     string     `json:"status"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	LastIP     *string    `json:"last_ip"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	Targets    int        `json:"targets"`
	// KeyScheme / BoxScheme: its identity and credential-sealing keys;
	// MustReenroll when either is classical (refused by the server).
	KeyScheme    string `json:"key_scheme"`
	BoxScheme    string `json:"box_scheme"`
	MustReenroll bool   `json:"must_reenroll"`
}

// collectorOnlineWithin: collectors fetch targets every minute.
const collectorOnlineWithin = 3 * time.Minute

func toCollectorJSON(c store.Collector) collectorJSON {
	return collectorJSON{
		ID: c.ID, SiteID: c.SiteID, SiteName: c.SiteName, Name: c.Name, Hostname: c.Hostname,
		MachineID: c.MachineID, OS: c.OS, Arch: c.Arch, Version: c.Version, Status: c.Status,
		Online:     c.Status == "active" && c.LastSeenAt != nil && time.Since(*c.LastSeenAt) < collectorOnlineWithin,
		LastSeenAt: c.LastSeenAt, LastIP: c.LastIP, CreatedAt: c.CreatedAt, RevokedAt: c.RevokedAt,
		Targets: c.Targets, KeyScheme: c.KeyScheme, BoxScheme: c.BoxScheme,
		MustReenroll: c.Status == "active" && (c.KeyScheme != store.KeySchemeHybrid || c.BoxScheme != credbox.SchemeName),
	}
}

type bmcSnapshotJSON struct {
	Status       string     `json:"status"`
	Error        string     `json:"error"`
	SerialNumber string     `json:"serial_number"`
	SystemUUID   string     `json:"system_uuid"`
	Model        string     `json:"model"`
	Health       string     `json:"health"`
	PowerState   string     `json:"power_state"`
	CollectedAt  time.Time  `json:"collected_at"`
	CollectorID  *uuid.UUID `json:"collector_id"`
}

type bmcTargetJSON struct {
	ID                  uuid.UUID  `json:"id"`
	Name                string     `json:"name"`
	Address             string     `json:"address"`
	Username            string     `json:"username"`
	CollectorID         *uuid.UUID `json:"collector_id"`
	CollectorName       *string    `json:"collector_name"`
	TLSFingerprint      string     `json:"tls_fingerprint"`
	ObservedFingerprint string     `json:"observed_fingerprint"`
	// CertificateStatus: pinned (the pinned certificate is the one
	// seen), unpinned (none pinned yet — no credentials are sent),
	// mismatch (the BMC presents another certificate), unknown.
	CertificateStatus string           `json:"certificate_status"`
	DeviceID          *uuid.UUID       `json:"device_id"`
	DeviceHostname    *string          `json:"device_hostname"`
	DevicePinned      bool             `json:"device_pinned"`
	MatchNote         string           `json:"match_note"`
	Enabled           bool             `json:"enabled"`
	PollIntervalS     int              `json:"poll_interval_s"`
	CreatedAt         time.Time        `json:"created_at"`
	UpdatedAt         time.Time        `json:"updated_at"`
	Snapshot          *bmcSnapshotJSON `json:"snapshot"`
	// Data is the full latest snapshot (single-target reads only).
	Data json.RawMessage `json:"data,omitempty"`
}

func toBMCTargetJSON(t store.BMCTarget) bmcTargetJSON {
	out := bmcTargetJSON{
		ID: t.ID, Name: t.Name, Address: t.Address, Username: t.Username,
		CollectorID: t.CollectorID, CollectorName: t.CollectorName,
		TLSFingerprint: t.TLSFingerprint, ObservedFingerprint: t.ObservedFingerprint,
		DeviceID: t.DeviceID, DeviceHostname: t.DeviceHostname, DevicePinned: t.DevicePinned,
		MatchNote: t.MatchNote, Enabled: t.Enabled, PollIntervalS: t.PollIntervalS,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	switch {
	case t.TLSFingerprint == "":
		out.CertificateStatus = "unpinned"
	case t.ObservedFingerprint == "":
		out.CertificateStatus = "unknown"
	case t.ObservedFingerprint == t.TLSFingerprint:
		out.CertificateStatus = "pinned"
	default:
		out.CertificateStatus = "mismatch"
	}
	if sn := t.Snapshot; sn != nil {
		out.Snapshot = &bmcSnapshotJSON{
			Status: sn.Status, Error: sn.Error, SerialNumber: sn.SerialNumber, SystemUUID: sn.SystemUUID,
			Model: sn.Model, Health: sn.Health, PowerState: sn.PowerState, CollectedAt: sn.CollectedAt,
			CollectorID: sn.CollectorID,
		}
	}
	return out
}

// withTenantPerm runs fn in the caller's tenant after checking perm at
// tenant scope.
func (s *Server) withTenantPerm(ctx context.Context, perm auth.Permission, fn func(tx pgx.Tx) error) error {
	p, _ := auth.PrincipalFrom(ctx)
	return s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireInTx(ctx, tx, perm, auth.TenantScope()); err != nil {
			return err
		}
		return fn(tx)
	})
}

func writeHardwareError(w http.ResponseWriter, err error) {
	var bad errBadRequest
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, bad.msg)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "conflict: the device is linked to another BMC, or the certificate changed")
	default:
		writeStoreError(w, err)
	}
}

// --- collectors ---

func (s *Server) handleListCollectors(w http.ResponseWriter, r *http.Request) {
	out := []collectorJSON{}
	err := s.withTenantPerm(r.Context(), auth.PermDevicesRead, func(tx pgx.Tx) error {
		cs, err := store.ListCollectors(r.Context(), tx)
		for _, c := range cs {
			out = append(out, toCollectorJSON(c))
		}
		return err
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"collectors": out})
}

func (s *Server) handleUpdateCollector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 253 {
		writeError(w, http.StatusBadRequest, "name must be 1-253 characters")
		return
	}
	ctx := r.Context()
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		if err := store.RenameCollector(ctx, tx, id, req.Name); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "collector.update", "collector", id, map[string]any{"name": req.Name})
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeCollector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		if err := store.RevokeCollector(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "collector.revoke", "collector", id, nil)
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteCollector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		if err := store.DeleteCollector(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "collector.delete", "collector", id, nil)
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- BMC targets ---

var hostLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// NormalizeBMCAddress accepts host, host:port, IPv4, [IPv6] or
// [IPv6]:port (HTTPS is implied), and returns it in canonical form.
func NormalizeBMCAddress(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	bad := errBadRequest{"address must be a host name or IP address, optionally with :port (no scheme or path)"}
	if addr == "" || len(addr) > 260 || strings.ContainsAny(addr, "/@?# ") {
		return "", bad
	}
	host, port := addr, ""
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	} else if ip := net.ParseIP(strings.Trim(addr, "[]")); ip != nil {
		host = ip.String()
	}
	host = strings.Trim(host, "[]")
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", bad
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() {
			return "", bad
		}
		host = ip.String()
		if ip.To4() == nil {
			host = "[" + host + "]"
		}
	} else {
		labels := strings.Split(strings.TrimSuffix(host, "."), ".")
		for _, l := range labels {
			if !hostLabelRe.MatchString(l) {
				return "", bad
			}
		}
		host = strings.ToLower(strings.TrimSuffix(host, "."))
	}
	if port != "" && port != "443" {
		return host + ":" + port, nil
	}
	return host, nil
}

// NormalizeFingerprint accepts a SHA-256 in hex, with or without
// colons, in any case.
func NormalizeFingerprint(fp string) (string, error) {
	fp = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(fp), ":", ""))
	fp = strings.TrimPrefix(fp, "sha256")
	if fp != "" && !fingerprintRe.MatchString(fp) {
		return "", errBadRequest{"tls_fingerprint must be a SHA-256 in hex"}
	}
	return fp, nil
}

type bmcTargetRequest struct {
	Name           *string    `json:"name"`
	Address        *string    `json:"address"`
	Username       *string    `json:"username"`
	Password       *string    `json:"password"`
	CollectorID    *uuid.UUID `json:"collector_id"`
	TLSFingerprint *string    `json:"tls_fingerprint"`
	// DeviceID links the BMC to a device by hand (it is then never
	// re-matched); the nil UUID unlinks it and re-enables matching.
	DeviceID      *uuid.UUID `json:"device_id"`
	DevicePinned  *bool      `json:"device_pinned"`
	Enabled       *bool      `json:"enabled"`
	PollIntervalS *int       `json:"poll_interval_s"`
}

// apply merges the request into in (the current state on update) and
// validates the result.
func (req bmcTargetRequest) apply(ctx context.Context, tx pgx.Tx, in *store.BMCTargetInput) error {
	if req.Name != nil {
		in.Name = strings.TrimSpace(*req.Name)
	}
	if in.Name == "" || len(in.Name) > 200 {
		return errBadRequest{"name must be 1-200 characters"}
	}
	if req.Address != nil {
		a, err := NormalizeBMCAddress(*req.Address)
		if err != nil {
			return err
		}
		in.Address = a
	}
	if in.Address == "" {
		return errBadRequest{"address is required"}
	}
	if req.Username != nil {
		in.Username = strings.TrimSpace(*req.Username)
	}
	if in.Username == "" || len(in.Username) > 128 {
		return errBadRequest{"username must be 1-128 characters"}
	}
	if req.CollectorID != nil {
		if *req.CollectorID == uuid.Nil {
			in.CollectorID = nil
		} else {
			c, err := store.GetCollector(ctx, tx, *req.CollectorID)
			if errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"unknown collector"}
			}
			if err != nil {
				return err
			}
			if c.Status != "active" {
				return errBadRequest{"the collector is revoked"}
			}
			in.CollectorID = req.CollectorID
		}
	}
	if req.TLSFingerprint != nil {
		fp, err := NormalizeFingerprint(*req.TLSFingerprint)
		if err != nil {
			return err
		}
		in.TLSFingerprint = fp
	}
	switch {
	case req.DeviceID != nil && *req.DeviceID == uuid.Nil:
		// Unlink and let the next snapshot match by serial again.
		in.DeviceID, in.DevicePinned = nil, false
	case req.DeviceID != nil:
		if _, err := store.GetDevice(ctx, tx, *req.DeviceID); err != nil {
			return errBadRequest{"unknown device"}
		}
		in.DeviceID, in.DevicePinned = req.DeviceID, true
	case req.DevicePinned != nil:
		in.DevicePinned = *req.DevicePinned
	}
	if req.Enabled != nil {
		in.Enabled = *req.Enabled
	}
	if req.PollIntervalS != nil {
		in.PollIntervalS = *req.PollIntervalS
	}
	if in.PollIntervalS == 0 {
		in.PollIntervalS = 60
	}
	if in.PollIntervalS < 30 || in.PollIntervalS > 3600 {
		return errBadRequest{"poll_interval_s must be between 30 and 3600"}
	}
	if req.Password != nil && (*req.Password == "" || len(*req.Password) > 256) {
		return errBadRequest{"password must be 1-256 characters"}
	}
	return nil
}

func (s *Server) handleListBMCTargets(w http.ResponseWriter, r *http.Request) {
	out := []bmcTargetJSON{}
	err := s.withTenantPerm(r.Context(), auth.PermDevicesRead, func(tx pgx.Tx) error {
		ts, err := store.ListBMCTargets(r.Context(), tx)
		for _, t := range ts {
			out = append(out, toBMCTargetJSON(t))
		}
		return err
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

func (s *Server) handleGetBMCTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out bmcTargetJSON
	err := s.withTenantPerm(r.Context(), auth.PermDevicesRead, func(tx pgx.Tx) error {
		t, err := store.GetBMCTarget(r.Context(), tx, id)
		if err != nil {
			return err
		}
		out = toBMCTargetJSON(t)
		if t.Snapshot != nil {
			out.Data, err = store.GetBMCSnapshotData(r.Context(), tx, id)
		}
		return err
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateBMCTarget(w http.ResponseWriter, r *http.Request) {
	var req bmcTargetRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Password == nil {
		writeError(w, http.StatusBadRequest, "password is required")
		return
	}
	if s.Box == nil {
		writeError(w, http.StatusServiceUnavailable, "secrets box not configured")
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id := uuid.New()
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		in := store.BMCTargetInput{Enabled: true}
		if err := req.apply(ctx, tx, &in); err != nil {
			return err
		}
		sealed, err := s.Box.Seal([]byte(*req.Password), bmcPasswordAD(p.TenantID, id))
		if err != nil {
			return err
		}
		in.PasswordSealed = sealed
		var createdBy *uuid.UUID
		if p.UserID != uuid.Nil {
			createdBy = &p.UserID
		}
		if err := store.CreateBMCTargetWithID(ctx, tx, p.TenantID, id, in, createdBy); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "bmc_target.create", "bmc_target", id, map[string]any{
			"name": in.Name, "address": in.Address, "username": in.Username,
			"collector_id": in.CollectorID, "tls_fingerprint": in.TLSFingerprint,
		})
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleUpdateBMCTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req bmcTargetRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		cur, err := store.GetBMCTarget(ctx, tx, id)
		if err != nil {
			return err
		}
		in := store.BMCTargetInput{
			CollectorID: cur.CollectorID, Name: cur.Name, Address: cur.Address, Username: cur.Username,
			TLSFingerprint: cur.TLSFingerprint, DeviceID: cur.DeviceID, DevicePinned: cur.DevicePinned,
			Enabled: cur.Enabled, PollIntervalS: cur.PollIntervalS,
		}
		if err := req.apply(ctx, tx, &in); err != nil {
			return err
		}
		// A new address is another machine: the pinned certificate
		// belongs to the old one unless the request pins a new one.
		if in.Address != cur.Address && req.TLSFingerprint == nil {
			in.TLSFingerprint = ""
		}
		if req.Password != nil {
			if s.Box == nil {
				return errors.New("secrets box not configured")
			}
			if in.PasswordSealed, err = s.Box.Seal([]byte(*req.Password), bmcPasswordAD(p.TenantID, id)); err != nil {
				return err
			}
		}
		if err := store.UpdateBMCTarget(ctx, tx, id, in); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "bmc_target.update", "bmc_target", id, map[string]any{
			"name": in.Name, "address": in.Address, "username": in.Username,
			"collector_id": in.CollectorID, "tls_fingerprint": in.TLSFingerprint,
			"device_id": in.DeviceID, "device_pinned": in.DevicePinned, "enabled": in.Enabled,
			"password_changed": req.Password != nil,
		})
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteBMCTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	err := s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		if err := store.DeleteBMCTarget(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "bmc_target.delete", "bmc_target", id, nil)
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTrustBMCCertificate pins the certificate the collector saw.
// The request repeats the fingerprint the administrator compared (for
// instance with the iLO's own certificate page), so a certificate that
// changed in the meantime is refused instead of pinned unseen.
func (s *Server) handleTrustBMCCertificate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	fp, err := NormalizeFingerprint(req.Fingerprint)
	if err != nil || fp == "" {
		writeError(w, http.StatusBadRequest, "fingerprint must be a SHA-256 in hex")
		return
	}
	ctx := r.Context()
	err = s.withTenantPerm(ctx, auth.PermDevicesManage, func(tx pgx.Tx) error {
		if err := store.PinBMCFingerprint(ctx, tx, id, fp); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "bmc_target.trust_certificate", "bmc_target", id, map[string]any{"fingerprint": fp})
	})
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "the collector has not seen this certificate; refresh and compare again")
		return
	}
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeviceHardware returns the BMC data linked to a device (the
// device's Hardware tab). 404 when the device has no BMC.
func (s *Server) handleDeviceHardware(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out struct {
		Target *bmcTargetJSON `json:"target"`
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id); err != nil {
			return err
		}
		t, err := store.GetDeviceBMCTarget(ctx, tx, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		tj := toBMCTargetJSON(t)
		if t.Snapshot != nil {
			if tj.Data, err = store.GetBMCSnapshotData(ctx, tx, t.ID); err != nil {
				return err
			}
		}
		out.Target = &tj
		return nil
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

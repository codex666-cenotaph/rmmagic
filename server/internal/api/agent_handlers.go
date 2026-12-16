package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// Agent-facing endpoints. These are "public" in the route registry
// because no user session is involved; each performs its own device
// authentication (enrollment token, or the device's hybrid Ed25519 +
// ML-DSA-65 request signature, shared/devicesig).

const (
	maxStatsBatch = 120 // samples per request
	// Stats uploads include the full service-state snapshot, so the
	// control-plane default (64 KiB) is too small.
	maxStatsBytes = 256 << 10
	// Inventory uploads carry the full package list; well above stats
	// payloads but still bounded.
	maxInventoryBytes = 2 << 20
	maxPackages       = 20000
	maxServices       = 2000
)

func (s *Server) handleAgentEnroll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token        string `json:"token"`
		Hostname     string `json:"hostname"`
		OS           string `json:"os"`
		Arch         string `json:"arch"`
		AgentVersion string `json:"agent_version"`
		Pubkey       string `json:"pubkey"` // base64 hybrid public key (shared/hybridsig, 1988 bytes)
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := s.clientIP(r)
	if s.enrollFailLimiter.Blocked(ip) || !s.enrollLimiter.Allow(ip) {
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	req.Hostname = strings.TrimSpace(req.Hostname)
	if req.Token == "" || req.Hostname == "" || len(req.Hostname) > 253 {
		writeError(w, http.StatusBadRequest, "token and hostname required")
		return
	}
	if len(req.Pubkey) > 4096 {
		writeError(w, http.StatusBadRequest, "pubkey too long")
		return
	}
	pub, err := hybridsig.ParsePublicKeyText(req.Pubkey)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		writeError(w, http.StatusBadRequest, "pubkey is a classical Ed25519 key: this server requires a hybrid "+
			"Ed25519 + ML-DSA-65 key; install the current agent and enroll again")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "pubkey must be a base64 hybrid Ed25519 + ML-DSA-65 public key")
		return
	}
	pubkey := pub.Bytes()

	ctx := r.Context()
	var tok store.AuthEnrollmentToken
	err = s.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		tok, err = store.LookupEnrollmentToken(ctx, tx, auth.HashToken(req.Token))
		return err
	})
	// A collector token never enrolls a device: collectors get no
	// remote execution, and their tokens must not mint agents that do.
	if err != nil || tok.Kind != store.TokenKindAgent || tok.RevokedAt != nil ||
		tok.ExpiresAt.Before(time.Now()) || tok.UseCount >= tok.MaxUses {
		s.enrollFailLimiter.Allow(ip)
		writeError(w, http.StatusUnauthorized, "invalid enrollment token")
		return
	}

	var deviceID uuid.UUID
	err = s.Store.WithTenant(ctx, tok.TenantID, func(tx pgx.Tx) error {
		// Re-check usage atomically inside the transaction.
		if err := store.ConsumeEnrollmentToken(ctx, tx, tok.TokenID); err != nil {
			return err
		}
		var err error
		deviceID, err = store.CreateDevice(ctx, tx, tok.TenantID, tok.SiteID,
			req.Hostname, req.OS, req.Arch, req.AgentVersion)
		if err != nil {
			return err
		}
		if err := store.AddDeviceCredential(ctx, tx, tok.TenantID, deviceID,
			pubkey, devicesig.Fingerprint(pub), store.KeySchemeHybrid); err != nil {
			return err
		}
		return store.InsertAudit(ctx, tx, tok.TenantID, store.AuditEntry{
			ActorType: "device", ActorID: &deviceID, Action: "device.enroll",
			TargetType: strPtr("device"), TargetID: &deviceID, IP: &ip,
			Details: mustJSON(map[string]any{
				"hostname": req.Hostname, "os": req.OS, "site_id": tok.SiteID,
			}),
		})
	})
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid enrollment token")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"device_id": deviceID})
}

// authDeviceRequest verifies the device signature headers of an
// agent-originated HTTP request over its method, request URI and body
// (nil for a bodyless GET).
func (s *Server) authDeviceRequest(r *http.Request, body []byte) (deviceID, tenantID uuid.UUID, err error) {
	return s.verifyDeviceSig(r, body)
}

// errMustReenroll: the device's stored key is classical Ed25519. Its
// private key lives on the device, so the only way forward is a new
// enrollment with a current agent (docs/CRYPTO.md, "Re-enrolling").
var errMustReenroll = errors.New("device identity key is classical Ed25519: re-enroll the agent")

// mustReenrollMessage is what a refused device (and its logs) are told.
const mustReenrollMessage = "this device's identity key is classical Ed25519; the server requires a hybrid " +
	"Ed25519 + ML-DSA-65 key. Re-enroll the device with the current agent (docs/CRYPTO.md)"

// deviceAuthError answers a failed device authentication: the re-enroll
// message for a classical key, a generic refusal otherwise.
func deviceAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, errMustReenroll) {
		writeError(w, http.StatusUnauthorized, mustReenrollMessage)
		return
	}
	writeError(w, http.StatusUnauthorized, "device authentication failed")
}

// verifyDeviceSig checks the X-Device-Id/X-Timestamp/X-Signature headers
// (shared/devicesig): a hybrid signature over the device id, method,
// request URI, timestamp and SHA-256 of body.
func (s *Server) verifyDeviceSig(r *http.Request, body []byte) (deviceID, tenantID uuid.UUID, err error) {
	deviceID, err = uuid.Parse(r.Header.Get(devicesig.HeaderDeviceID))
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad device id")
	}
	var dev store.AuthDevice
	err = s.Store.System(r.Context(), func(tx pgx.Tx) error {
		var err error
		dev, err = store.LookupDevice(r.Context(), tx, deviceID)
		return err
	})
	if err != nil || dev.Status != "active" {
		return uuid.Nil, uuid.Nil, errors.New("unknown device")
	}
	pub, err := hybridsig.ParsePublicKey(dev.Pubkey)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		return uuid.Nil, uuid.Nil, errMustReenroll
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("stored device key unreadable")
	}
	h, err := devicesig.ParseHTTP(r, devicesig.RoleDevice, time.Now())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := devicesig.VerifyHTTP(pub, devicesig.RoleDevice, h, r, body); err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad signature")
	}
	return deviceID, dev.TenantID, nil
}

// handleAgentReleaseDownload streams a release binary to an authenticated
// agent. Public route, device-authenticated in-handler: the signature is
// verified over the request path so a bodyless GET is still bound to this
// release. Releases are global, so any active device may fetch any release
// (binaries are signed; the agent verifies sha256 + Ed25519 before swap).
func (s *Server) handleAgentReleaseDownload(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad release id")
		return
	}
	if _, _, err := s.verifyDeviceSig(r, nil); err != nil {
		deviceAuthError(w, err)
		return
	}
	if s.Blobs == nil {
		writeError(w, http.StatusServiceUnavailable, "release storage not configured")
		return
	}

	var rel store.AgentRelease
	err = s.Store.System(r.Context(), func(tx pgx.Tx) error {
		var err error
		rel, err = store.GetRelease(r.Context(), tx, id)
		return err
	})
	if err != nil || rel.StorageKey == "" {
		writeError(w, http.StatusNotFound, "release not found")
		return
	}

	rc, size, err := s.Blobs.Get(r.Context(), rel.StorageKey)
	if err != nil {
		s.Log.Error("release blob read failed", "release_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleAgentStats(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStatsBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		deviceAuthError(w, err)
		return
	}

	var req struct {
		Samples []store.StatsSample `json:"samples"`
		// Optional snapshot of systemd service states, refreshed with
		// every upload so service-down policies evaluate fresh data.
		Services []store.ServiceState `json:"services,omitempty"`
	}
	if err := jsonUnmarshalStrict(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Samples) == 0 || len(req.Samples) > maxStatsBatch {
		writeError(w, http.StatusBadRequest, "samples must contain 1-120 entries")
		return
	}
	if len(req.Services) > maxServices {
		writeError(w, http.StatusBadRequest, "too many services")
		return
	}
	now := time.Now()
	for i := range req.Samples {
		// Clamp obviously bogus timestamps rather than polluting partitions.
		if req.Samples[i].TS.After(now.Add(time.Minute)) || req.Samples[i].TS.Before(now.Add(-24*time.Hour)) {
			writeError(w, http.StatusBadRequest, "sample timestamp out of range")
			return
		}
	}

	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		if err := store.InsertStats(r.Context(), tx, tenantID, deviceID, req.Samples); err != nil {
			return err
		}
		if req.Services != nil {
			return store.UpsertServices(r.Context(), tx, tenantID, deviceID, req.Services)
		}
		return nil
	})
	if err != nil {
		s.Log.Error("stats insert failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

// handleAgentInventory ingests a full inventory upload (hardware,
// installed packages, service states), replacing the previous
// snapshot. Sent by agents on start, every 12h, and on the
// INVENTORY_REFRESH command.
func (s *Server) handleAgentInventory(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInventoryBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		deviceAuthError(w, err)
		return
	}

	var req struct {
		CollectedAt time.Time               `json:"collected_at"`
		HW          *store.Hardware         `json:"hw"`
		Packages    []store.SoftwarePackage `json:"packages"`
		Services    []store.ServiceState    `json:"services,omitempty"`
	}
	if err := jsonUnmarshalStrict(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.HW == nil {
		writeError(w, http.StatusBadRequest, "hw is required")
		return
	}
	if len(req.Packages) > maxPackages || len(req.Services) > maxServices {
		writeError(w, http.StatusBadRequest, "inventory too large")
		return
	}
	collectedAt := req.CollectedAt
	now := time.Now()
	if collectedAt.IsZero() || collectedAt.After(now.Add(time.Minute)) || collectedAt.Before(now.Add(-24*time.Hour)) {
		collectedAt = now
	}

	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		if err := store.UpsertHardware(r.Context(), tx, tenantID, deviceID, *req.HW, collectedAt); err != nil {
			return err
		}
		if err := store.UpsertSoftware(r.Context(), tx, tenantID, deviceID, req.Packages, collectedAt); err != nil {
			return err
		}
		if req.Services != nil {
			return store.UpsertServices(r.Context(), tx, tenantID, deviceID, req.Services)
		}
		return nil
	})
	if err != nil {
		s.Log.Error("inventory upsert failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

func strPtr(s string) *string { return &s }

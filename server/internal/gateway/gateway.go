// Package gateway terminates persistent agent WebSocket connections:
// challenge-response device authentication, heartbeat liveness, and
// command delivery over the rmm.v1 protobuf envelope protocol.
package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/server/internal/clientip"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/osupdate"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/tlsinfo"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

const (
	authTimeout       = 10 * time.Second
	heartbeatInterval = 30 * time.Second
	// Connections silent for 3 intervals are presumed dead.
	readDeadline = 3 * heartbeatInterval
	// Agents cap command output at 1 MiB; the CommandResult envelope adds
	// protobuf framing on top, so the read limit must exceed 1 MiB or a
	// max-output result would overflow and drop the connection.
	maxFrameSize = 2 << 20
)

type Gateway struct {
	Store    *store.Store
	Registry *Registry
	Log      *slog.Logger
	// Box (the master key), when set, lets a CloudManager migration step
	// start its next task as soon as the result arrives; without it the
	// worker advances migrations on its tick.
	Box *secrets.Box

	cmdKeyOnce sync.Once
	cmdKey     *hybridsig.PrivateKey
	// ClientIP resolves the agent's real address behind a trusted
	// reverse proxy (for logging). Nil uses the direct peer.
	ClientIP *clientip.Resolver
	// InsecureAllowed permits non-TLS upgrades (dev only).
}

func New(st *store.Store, log *slog.Logger) *Gateway {
	return &Gateway{Store: st, Registry: NewRegistry(), Log: log}
}

// HandleConnect is mounted at GET /agent/v1/connect.
func (g *Gateway) HandleConnect(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// Agents are not browsers; origin checks don't apply.
		OriginPatterns: []string{"*"},
	})
	if err != nil {
		return
	}
	ws.SetReadLimit(maxFrameSize)

	ac := &agentConn{ws: ws}
	// What the TLS front negotiated with this agent (recorded once the
	// device is known; display only).
	ac.tls = tlsinfo.FromRequest(r, g.ClientIP)
	deviceID, tenantID, err := g.authenticate(r.Context(), ac)
	if errors.Is(err, ErrMustReenroll) {
		g.Log.Warn("agent refused: classical identity key, the device must re-enroll", "remote", g.ClientIP.IP(r))
		// Close reasons are limited to 123 bytes.
		ws.Close(websocket.StatusPolicyViolation, "re-enroll required: classical Ed25519 identity key")
		return
	}
	if err != nil {
		g.Log.Info("agent auth failed", "error", err, "remote", g.ClientIP.IP(r))
		ws.Close(websocket.StatusPolicyViolation, "authentication failed")
		return
	}

	g.Registry.add(deviceID, ac)
	defer g.Registry.remove(deviceID, ac)
	g.Log.Info("agent connected", "device_id", deviceID)

	g.serve(r.Context(), ac, deviceID, tenantID)
	g.Log.Info("agent disconnected", "device_id", deviceID)
}

// ErrMustReenroll: the device's stored identity key is classical Ed25519
// (enrolled before the switch to hybrid keys). It is refused; the device
// must be enrolled again with a current agent.
var ErrMustReenroll = errors.New("device identity key is classical Ed25519: re-enroll")

// authenticate runs the challenge-response handshake and returns the
// verified device identity.
func (g *Gateway) authenticate(ctx context.Context, ac *agentConn) (uuid.UUID, uuid.UUID, error) {
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()

	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := ac.Send(ctx, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload:   &rmmpb.Envelope_AuthChallenge{AuthChallenge: &rmmpb.AuthChallenge{Nonce: nonce}},
	}); err != nil {
		return uuid.Nil, uuid.Nil, err
	}

	env, err := ac.Read(ctx)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	resp := env.GetAuthResponse()
	if resp == nil {
		return uuid.Nil, uuid.Nil, errors.New("expected auth response")
	}
	deviceID, err := uuid.Parse(resp.DeviceId)
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("invalid device id")
	}

	var dev store.AuthDevice
	err = g.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		dev, err = store.LookupDevice(ctx, tx, deviceID)
		return err
	})
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("unknown device")
	}
	if dev.Status != "active" {
		return uuid.Nil, uuid.Nil, errors.New("device not active")
	}
	pub, err := hybridsig.ParsePublicKey(dev.Pubkey)
	if errors.Is(err, hybridsig.ErrClassicalKey) {
		return uuid.Nil, uuid.Nil, ErrMustReenroll
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, errors.New("stored device key unreadable")
	}
	if err := devicesig.VerifyChallenge(pub, resp.DeviceId, nonce, resp.Signature); err != nil {
		return uuid.Nil, uuid.Nil, errors.New("bad signature")
	}
	return deviceID, dev.TenantID, nil
}

// serve runs the post-auth read loop.
func (g *Gateway) serve(ctx context.Context, ac *agentConn, deviceID, tenantID uuid.UUID) {
	lastTouch := time.Time{}
	for {
		readCtx, cancel := context.WithTimeout(ctx, readDeadline)
		env, err := ac.Read(readCtx)
		cancel()
		if err != nil {
			return
		}

		switch p := env.Payload.(type) {
		case *rmmpb.Envelope_Hello:
			if err := g.touch(ctx, tenantID, deviceID, p.Hello.AgentVersion, &lastTouch, true); err != nil {
				g.Log.Error("hello touch failed", "device_id", deviceID, "error", err)
			}
			g.recordTLS(ctx, tenantID, deviceID, ac.tls, p.Hello)
			_ = ac.Send(ctx, &rmmpb.Envelope{
				MessageId: uuid.NewString(),
				InReplyTo: env.MessageId,
				Payload: &rmmpb.Envelope_HelloAck{HelloAck: &rmmpb.HelloAck{
					ServerTime:         timestamppb.Now(),
					HeartbeatIntervalS: uint32(heartbeatInterval / time.Second),
					CommandPubkey:      g.CommandPublicKey(),
				}},
			})
			// Drain any pending/unacknowledged jobs for this device.
			go func() {
				g.drainPendingJobs(ctx, ac, tenantID, deviceID)
				g.resendOffer(ctx, tenantID, deviceID)
			}()
		case *rmmpb.Envelope_Heartbeat:
			if err := g.touch(ctx, tenantID, deviceID, "", &lastTouch, false); err != nil {
				g.Log.Error("heartbeat touch failed", "device_id", deviceID, "error", err)
			}
		case *rmmpb.Envelope_Ack:
			// Acks for non-command messages; no-op for now.
		case *rmmpb.Envelope_CommandResult:
			g.handleCommandResult(ctx, tenantID, p.CommandResult)
		case *rmmpb.Envelope_UpdateStatus:
			g.handleUpdateStatus(ctx, tenantID, deviceID, p.UpdateStatus)
		default:
			g.Log.Warn("unexpected frame from agent", "device_id", deviceID)
		}
	}
}

// drainPendingJobs sends any pending or unacknowledged jobs to a newly
// connected device. Called after HelloAck is sent.
func (g *Gateway) drainPendingJobs(ctx context.Context, ac *agentConn, tenantID, deviceID uuid.UUID) {
	var pending []store.PendingJob
	if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		pending, err = store.ListPendingJobsForDevice(ctx, tx, deviceID)
		return err
	}); err != nil {
		g.Log.Error("list pending jobs failed", "device_id", deviceID, "error", err)
		return
	}
	for _, pj := range pending {
		params, err := g.sendParams(ctx, tenantID, pj.Parameters, pj.TimeoutS)
		if err != nil {
			g.failUnsendable(ctx, tenantID, pj.CommandID, err)
			continue
		}
		pj.Parameters = params
		kind, spec, err := commandForPendingJob(pj)
		if err != nil {
			g.Log.Error("build spec failed", "job_id", pj.JobID, "error", err)
			continue
		}
		if err := ac.Send(ctx, &rmmpb.Envelope{
			MessageId: uuid.NewString(),
			Payload: &rmmpb.Envelope_CommandRequest{CommandRequest: g.signCommand(deviceID, &rmmpb.CommandRequest{
				CommandId: pj.CommandID,
				Kind:      kind,
				Spec:      spec,
				ExpiresAt: timestamppb.New(pj.ExpiresAt),
				TimeoutS:  uint32(pj.TimeoutS),
			})},
		}); err != nil {
			return
		}
		if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			return store.MarkJobSent(ctx, tx, pj.JobID)
		}); err != nil {
			g.Log.Warn("mark job sent failed", "job_id", pj.JobID, "error", err)
		}
	}
}

// handleCommandResult persists the execution result from the agent.
func (g *Gateway) handleCommandResult(ctx context.Context, tenantID uuid.UUID, res *rmmpb.CommandResult) {
	if res == nil || res.CommandId == "" {
		return
	}
	statusStr := commandStatusString(res.Status)
	output := string(res.Output)

	var exitCode *int
	if res.Status == rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED ||
		res.Status == rmmpb.CommandStatus_COMMAND_STATUS_FAILED {
		ec := int(res.ExitCode)
		exitCode = &ec
	}

	startedAt := time.Now()
	if res.StartedAt != nil {
		startedAt = res.StartedAt.AsTime()
	}
	finishedAt := time.Now()
	if res.FinishedAt != nil {
		finishedAt = res.FinishedAt.AsTime()
	}

	var followUps []cloud.Task
	if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.CompleteJob(ctx, tx, res.CommandId, statusStr, output, exitCode, startedAt, finishedAt); err != nil {
			return err
		}
		// If this job came from a health-check schedule, map its result to
		// the device's health state. No-op for ordinary jobs.
		if err := store.RecordJobHealth(ctx, tx, res.CommandId, exitCode, output); err != nil {
			return err
		}
		// OS update scans/installs: record the device's OS status. No-op
		// for other jobs.
		if err := osupdate.ApplyResult(ctx, tx, res.CommandId); err != nil {
			return err
		}
		// CloudManager tasks: apply the outcome (tenant status, server
		// facts, health history, migration steps). No-op for other jobs.
		var err error
		followUps, err = cloud.ApplyResult(ctx, tx, g.Box, tenantID, res.CommandId)
		return err
	}); err != nil {
		g.Log.Error("complete job failed", "command_id", res.CommandId, "error", err)
		return
	}
	for _, t := range followUps {
		if g.DispatchJob(ctx, tenantID, t.DeviceID, t.JobID, t.CommandID) {
			if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
				return store.MarkJobSent(ctx, tx, t.JobID)
			}); err != nil {
				g.Log.Warn("mark job sent failed", "job_id", t.JobID, "error", err)
			}
		}
	}
}

// handleUpdateStatus persists an agent-reported update phase. On a
// successful apply the device's recorded agent_version advances too, so the
// fleet view reflects the new build before the next heartbeat.
func (g *Gateway) handleUpdateStatus(ctx context.Context, tenantID, deviceID uuid.UUID, st *rmmpb.UpdateStatus) {
	if st == nil {
		return
	}
	phase := updatePhaseString(st.Phase)
	if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.SetDeviceUpdatePhase(ctx, tx, deviceID, st.Version, phase, st.Error); err != nil {
			return err
		}
		if st.Phase == rmmpb.UpdatePhase_UPDATE_PHASE_APPLIED {
			return store.TouchDevice(ctx, tx, deviceID, st.Version)
		}
		return nil
	}); err != nil {
		g.Log.Error("update status persist failed", "device_id", deviceID, "error", err)
	}
	g.Log.Info("update status", "device_id", deviceID, "version", st.Version, "phase", phase)
}

func updatePhaseString(p rmmpb.UpdatePhase) string {
	switch p {
	case rmmpb.UpdatePhase_UPDATE_PHASE_DOWNLOADING:
		return "downloading"
	case rmmpb.UpdatePhase_UPDATE_PHASE_VERIFIED:
		return "verified"
	case rmmpb.UpdatePhase_UPDATE_PHASE_APPLIED:
		return "applied"
	case rmmpb.UpdatePhase_UPDATE_PHASE_ROLLED_BACK:
		return "rolled_back"
	case rmmpb.UpdatePhase_UPDATE_PHASE_FAILED:
		return "failed"
	default:
		return "offered"
	}
}

func commandStatusString(s rmmpb.CommandStatus) string {
	switch s {
	case rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED:
		return "succeeded"
	case rmmpb.CommandStatus_COMMAND_STATUS_FAILED:
		return "failed"
	case rmmpb.CommandStatus_COMMAND_STATUS_TIMEOUT:
		return "timed_out"
	case rmmpb.CommandStatus_COMMAND_STATUS_EXPIRED:
		return "expired"
	default:
		return "failed"
	}
}

// scriptSpec is the JSON payload for COMMAND_KIND_SCRIPT.
type scriptSpec struct {
	Language   string            `json:"language"`
	Body       string            `json:"body"`
	Parameters map[string]string `json:"parameters"`
}

func buildScriptSpec(language, body string, params json.RawMessage) ([]byte, error) {
	spec := scriptSpec{Language: language, Body: body, Parameters: map[string]string{}}
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &spec.Parameters); err != nil {
			return nil, err
		}
	}
	return json.Marshal(spec)
}

// commandKindFor maps a job kind string to the protocol CommandKind.
func commandKindFor(kind string) rmmpb.CommandKind {
	switch kind {
	case "package_install":
		return rmmpb.CommandKind_COMMAND_KIND_PACKAGE_INSTALL
	case "package_remove":
		return rmmpb.CommandKind_COMMAND_KIND_PACKAGE_REMOVE
	default:
		return rmmpb.CommandKind_COMMAND_KIND_SCRIPT
	}
}

// commandForPendingJob builds the protocol kind and spec bytes for a
// (re-)dispatched job: script bodies are assembled from the snapshot,
// package jobs forward their stored spec verbatim.
func commandForPendingJob(pj store.PendingJob) (rmmpb.CommandKind, []byte, error) {
	if pj.Kind == "package_install" || pj.Kind == "package_remove" {
		return commandKindFor(pj.Kind), []byte(pj.Spec), nil
	}
	spec, err := buildScriptSpec(pj.Language, pj.ScriptBody, pj.Parameters)
	return rmmpb.CommandKind_COMMAND_KIND_SCRIPT, spec, err
}

// DispatchJob sends a job (script or package) to a connected device.
// Returns true if the device was online and the frame was sent.
func (g *Gateway) DispatchJob(ctx context.Context, tenantID, deviceID, jobID uuid.UUID, commandID string) bool {
	// Offline: the job waits and goes out with drainPendingJobs (send-time
	// secrets are minted only for a frame that is actually sent).
	if g.Registry != nil && !g.Registry.Connected(deviceID) {
		return false
	}
	kind, spec, timeoutS, expiresAt, err := g.jobSpecForCommand(ctx, tenantID, commandID)
	var se sendSecretsError
	if errors.As(err, &se) {
		g.failUnsendable(ctx, tenantID, commandID, se.err)
		return false
	}
	if err != nil {
		g.Log.Error("dispatch job spec failed", "job_id", jobID, "error", err)
		return false
	}
	return g.Registry.Send(ctx, deviceID, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload: &rmmpb.Envelope_CommandRequest{CommandRequest: g.signCommand(deviceID, &rmmpb.CommandRequest{
			CommandId: commandID,
			Kind:      kind,
			Spec:      spec,
			ExpiresAt: timestamppb.New(expiresAt),
			TimeoutS:  uint32(timeoutS),
		})},
	})
}

func (g *Gateway) jobSpecForCommand(ctx context.Context, tenantID uuid.UUID, commandID string) (rmmpb.CommandKind, []byte, int, time.Time, error) {
	var kind rmmpb.CommandKind
	var spec []byte
	var timeoutS int
	var expiresAt time.Time
	err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var jobKind, lang, body string
		var params, pkgSpec json.RawMessage
		err := tx.QueryRow(ctx, `
			SELECT kind, COALESCE(language,''), COALESCE(script_body,''),
			       parameters, COALESCE(spec,'null'::jsonb), timeout_s, expires_at
			FROM jobs WHERE command_id=$1`, commandID).
			Scan(&jobKind, &lang, &body, &params, &pkgSpec, &timeoutS, &expiresAt)
		if err != nil {
			return err
		}
		kind = commandKindFor(jobKind)
		if jobKind == "package_install" || jobKind == "package_remove" {
			spec = []byte(pkgSpec)
			return nil
		}
		if params, err = injectSendSecrets(ctx, tx, g.Box, tenantID, params, timeoutS); err != nil {
			return sendSecretsError{err}
		}
		spec, err = buildScriptSpec(lang, body, params)
		return err
	})
	return kind, spec, timeoutS, expiresAt, err
}

// sendSecretsError: a job's send-time secrets could not be had.
type sendSecretsError struct{ err error }

func (e sendSecretsError) Error() string { return e.err.Error() }

// injectSendSecrets adds secrets that exist only in the frame sent to the
// agent (temporary S3 keys for a backup task) to a job's parameters.
func injectSendSecrets(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	raw json.RawMessage, timeoutS int) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(cloud.STSParam)) {
		return raw, nil
	}
	var p map[string]string
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	p, err := cloud.InjectSendSecrets(ctx, tx, box, tenantID, p, timeoutS)
	if err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

// sendParams is injectSendSecrets in its own transaction.
func (g *Gateway) sendParams(ctx context.Context, tenantID uuid.UUID, raw json.RawMessage, timeoutS int) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(cloud.STSParam)) {
		return raw, nil
	}
	var out json.RawMessage
	err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = injectSendSecrets(ctx, tx, g.Box, tenantID, raw, timeoutS)
		return err
	})
	return out, err
}

// failUnsendable fails a job that can't be sent (its send-time secrets
// could not be had) as if the agent had reported it, so its task is
// applied (a backup is recorded as failed, with the reason).
func (g *Gateway) failUnsendable(ctx context.Context, tenantID uuid.UUID, commandID string, err error) {
	g.Log.Warn("job not sent", "command_id", commandID, "error", err)
	now := timestamppb.Now()
	g.handleCommandResult(ctx, tenantID, &rmmpb.CommandResult{
		CommandId: commandID, Status: rmmpb.CommandStatus_COMMAND_STATUS_FAILED, ExitCode: 1,
		Output:    []byte("ERROR: " + strings.Join(strings.Fields(err.Error()), " ") + "\n"),
		StartedAt: now, FinishedAt: now,
	})
}

// OfferUpdate sends an UpdateOffer for a release to a connected device.
// Returns true if the device was online and the frame was sent.
//
// For server-hosted releases (StorageKey set) the offer carries the
// device-authenticated download *path*; the agent resolves it against its
// own server URL and signs the request. Releases registered with an
// external URL still send that absolute URL (downloaded unauthenticated).
func (g *Gateway) OfferUpdate(ctx context.Context, deviceID uuid.UUID, rel store.AgentRelease) bool {
	sig, err := base64.StdEncoding.DecodeString(rel.Signature)
	if err != nil {
		g.Log.Error("release has bad signature encoding", "release_id", rel.ID, "error", err)
		return false
	}
	url := rel.URL
	if rel.StorageKey != "" {
		url = "/agent/v1/releases/" + rel.ID.String() + "/download"
	}
	return g.Registry.Send(ctx, deviceID, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload: &rmmpb.Envelope_UpdateOffer{UpdateOffer: &rmmpb.UpdateOffer{
			Version:   rel.Version,
			Url:       url,
			Sha256:    rel.SHA256,
			Signature: sig,
		}},
	})
}

// Connected reports whether the device has a live connection here.
func (g *Gateway) Connected(deviceID uuid.UUID) bool { return g.Registry.Connected(deviceID) }

// resendOffer re-sends an update offer the device never started on (it
// was offline, or dropped before acting on it), now that it is back.
func (g *Gateway) resendOffer(ctx context.Context, tenantID, deviceID uuid.UUID) {
	var rel store.AgentRelease
	found := false
	if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		u, err := store.GetDeviceUpdate(ctx, tx, deviceID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if u.Phase != "offered" {
			return nil
		}
		dev, err := store.GetDevice(ctx, tx, deviceID)
		if err != nil {
			return err
		}
		if version.AtLeast(dev.AgentVersion, u.Version) {
			return nil
		}
		rel, err = store.FindRelease(ctx, tx, dev.UpdateChannel, u.Version, dev.OS, dev.Arch)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		found = err == nil
		return err
	}); err != nil {
		g.Log.Error("pending update offer lookup failed", "device_id", deviceID, "error", err)
		return
	}
	if found && (rel.StorageKey != "" || rel.URL != "") && g.OfferUpdate(ctx, deviceID, rel) {
		g.Log.Info("re-sent pending update offer", "device_id", deviceID, "version", rel.Version)
	}
}

// touch updates last_seen_at, throttled so heartbeats don't write the
// DB more than once per interval.
func (g *Gateway) touch(ctx context.Context, tenantID, deviceID uuid.UUID, agentVersion string, last *time.Time, force bool) error {
	if !force && time.Since(*last) < heartbeatInterval/2 {
		return nil
	}
	*last = time.Now()
	return g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.TouchDevice(ctx, tx, deviceID, agentVersion); err != nil {
			return err
		}
		if agentVersion == "" {
			return nil
		}
		return store.MarkDeviceUpdateApplied(ctx, tx, deviceID, agentVersion)
	})
}

// RequestInventoryRefresh asks a connected agent to re-collect and
// upload its inventory immediately. Fire-and-forget: the agent's
// result for the ad-hoc command ID matches no job and is ignored.
// Returns false when the device is not connected to this gateway.
func (g *Gateway) RequestInventoryRefresh(ctx context.Context, deviceID uuid.UUID) bool {
	return g.Registry.Send(ctx, deviceID, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload: &rmmpb.Envelope_CommandRequest{CommandRequest: g.signCommand(deviceID, &rmmpb.CommandRequest{
			CommandId: "invrefresh-" + uuid.NewString(),
			Kind:      rmmpb.CommandKind_COMMAND_KIND_INVENTORY_REFRESH,
			ExpiresAt: timestamppb.New(time.Now().Add(5 * time.Minute)),
			TimeoutS:  120,
		})},
	})
}

// Decommission notifies a live agent and closes its connection.
func (g *Gateway) Decommission(ctx context.Context, deviceID uuid.UUID) {
	g.Registry.Send(ctx, deviceID, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload:   &rmmpb.Envelope_Decommission{Decommission: g.decommissionFrame(deviceID)},
	})
	g.Registry.Kick(deviceID, "decommissioned")
}

// recordTLS stores what the TLS front observed for this connection and
// what the agent reports it negotiated (informational).
func (g *Gateway) recordTLS(ctx context.Context, tenantID, deviceID uuid.UUID, f tlsinfo.Facts, h *rmmpb.Hello) {
	o := store.TLSObservation{Protocol: f.Protocol, Cipher: f.Cipher, Group: f.Group,
		ClientProtocol: boundLabel(h.GetTlsVersion()), ClientGroup: tlsinfo.NormalizeGroup(boundLabel(h.GetTlsGroup()))}
	if err := g.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		return store.RecordDeviceTLS(ctx, tx, deviceID, o)
	}); err != nil {
		g.Log.Warn("record TLS facts failed", "device_id", deviceID, "error", err)
	}
}

// boundLabel keeps a client-supplied label short and printable.
func boundLabel(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return ""
		}
	}
	return s
}

// agentConn wraps a websocket with protobuf framing and a write lock.
type agentConn struct {
	ws  *websocket.Conn
	mu  sync.Mutex
	tls tlsinfo.Facts
}

func (c *agentConn) Send(ctx context.Context, env *rmmpb.Envelope) error {
	b, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ws.Write(ctx, websocket.MessageBinary, b)
}

func (c *agentConn) Read(ctx context.Context) (*rmmpb.Envelope, error) {
	typ, b, err := c.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, errors.New("expected binary frame")
	}
	env := &rmmpb.Envelope{}
	if err := proto.Unmarshal(b, env); err != nil {
		return nil, err
	}
	return env, nil
}

func (c *agentConn) Close(reason string) {
	_ = c.ws.Close(websocket.StatusNormalClosure, reason)
}

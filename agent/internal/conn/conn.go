// Package conn implements the agent's lifecycle against the platform:
// enrollment over HTTPS, the persistent gateway WebSocket (challenge
// auth, heartbeats, command dispatch), and signed stats uploads.
package conn

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/collect"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/packrun"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/update"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
	"github.com/codex666-cenotaph/rmmagic/shared/tlsconf"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// ErrDecommissioned signals the server revoked this device; the agent
// must stop reconnecting.
var ErrDecommissioned = errors.New("device decommissioned by server")

const (
	statsInterval = 60 * time.Second
	backoffMax    = 5 * time.Minute
)

// Enroll performs first-time enrollment and persists the identity. The
// server URL must be https://, or http:// to a loopback host; allowInsecure
// also accepts plain HTTP to a remote host (logged loudly, and recorded in
// the identity so `run` keeps working).
func Enroll(ctx context.Context, serverURL, token, stateDir string, allowInsecure bool) error {
	serverURL, insecure, err := CheckServerURL(serverURL, allowInsecure)
	if err != nil {
		return err
	}
	if insecure {
		slog.Warn(InsecureWarning, "server", serverURL)
	}
	if identity.Exists(stateDir) {
		return fmt.Errorf("identity already exists in %s (remove it to re-enroll)", stateDir)
	}
	priv, err := identity.GenerateKey()
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()

	body, _ := json.Marshal(map[string]string{
		"token":         token,
		"hostname":      hostname,
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"agent_version": version.Version,
		"pubkey":        hybridsig.EncodePublicKeyText(priv.Public()),
	})
	req, err := http.NewRequestWithContext(ctx, "POST",
		serverURL+"/agent/v1/enroll", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := NewHTTPClient(30*time.Second, allowInsecure).Do(req)
	if err != nil {
		return fmt.Errorf("enrollment request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("enrollment rejected (%d): %s", resp.StatusCode, raw)
	}
	var out struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.DeviceID == "" {
		return fmt.Errorf("unexpected enrollment response")
	}

	return identity.Save(stateDir, &identity.Identity{
		DeviceID:      out.DeviceID,
		ServerURL:     serverURL,
		PrivateKeyB64: base64.StdEncoding.EncodeToString(priv.Bytes()),
		AllowInsecure: insecure,
	})
}

// Agent is the running connection manager.
type Agent struct {
	// cmdKeyMu guards ID.CommandKey: re-read and pinned on each connection
	// while commands from the previous one may still be verifying.
	cmdKeyMu sync.Mutex
	ID       *identity.Identity
	Key      *hybridsig.PrivateKey
	Log      *slog.Logger
	HTTP     *http.Client
	Journal  *agentexec.Journal
	// Outbox keeps finished command results until the server has them,
	// across reconnects and restarts. Nil sends results best-effort.
	Outbox   *agentexec.Outbox
	StateDir string
	// Restart replaces the running process so a newly-swapped binary takes
	// over (systemd Restart=always re-launches). Overridable for tests.
	Restart func()

	// Discovery detects installed software (Docker, Kubernetes, ...) and
	// runs the monitors for what it finds. Nil disables the feature.
	Discovery *discovery.Engine
	// DiscoveryInterval is how often detection re-runs; the server may
	// override it in its discovery response.
	DiscoveryInterval time.Duration
	// rediscover is signalled to run a discovery pass now (inventory
	// refresh command).
	rediscover chan struct{}

	// Packs runs the monitoring packs the server delivers (signed
	// bundle: detection probes and script monitors). Nil disables them.
	Packs    *packrun.Runner
	packUp   *packUploader
	packSync chan struct{}

	// statsNow / monitorsNow ask the stats and discovery-monitor loops to
	// send right away (after a reconnect or a resume from sleep).
	statsNow    chan struct{}
	monitorsNow chan struct{}
	refreshMu   sync.Mutex
	lastRefresh time.Time

	// live is the authenticated gateway connection, nil between
	// connections. Results go to whichever connection is live when a
	// command finishes, not the one it arrived on.
	liveMu sync.Mutex
	live   *websocket.Conn

	// allowInsecure permits a plain-HTTP ServerURL on a remote host
	// (identity opt-in or RMM_ALLOW_INSECURE); checked again at every
	// connect.
	allowInsecure bool
}

// NewAgent builds the connection manager for an enrolled identity. It
// refuses an identity whose server URL is plain HTTP to a remote host
// unless the identity or the environment opts in (see CheckServerURL);
// the error wraps ErrInsecureServerURL and says how to fix it.
func NewAgent(id *identity.Identity, log *slog.Logger, journal *agentexec.Journal, stateDir string) (*Agent, error) {
	allowInsecure := id.AllowInsecure || InsecureAllowedByEnv()
	if _, insecure, err := CheckServerURL(id.ServerURL, allowInsecure); err != nil {
		if errors.Is(err, ErrInsecureServerURL) {
			return nil, fmt.Errorf("%w: identity in %s points at %s. This agent version only connects to "+
				"a remote server over TLS. Fix: set \"server_url\" in %s to the server's https:// "+
				"address and restart the agent. Trusted test networks only: opt in instead with "+
				"\"allow_insecure\": true in that file, %s=1 in the service environment, or "+
				"`rmmagent run --allow-insecure`", ErrInsecureServerURL, stateDir, id.ServerURL,
				identity.Path(stateDir), AllowInsecureEnv)
		}
		return nil, err
	} else if insecure {
		log.Warn(InsecureWarning, "server", id.ServerURL)
	}
	key, err := id.PrivateKey()
	if err != nil {
		return nil, err
	}
	outbox, err := agentexec.NewOutbox(stateDir)
	if err != nil {
		log.Warn("command result outbox unreadable; starting empty", "error", err)
	}
	a := &Agent{ID: id, Key: key, Log: log, Journal: journal, Outbox: outbox, StateDir: stateDir,
		allowInsecure:     allowInsecure,
		HTTP:              NewHTTPClient(30*time.Second, allowInsecure),
		Restart:           func() { os.Exit(0) },
		Discovery:         discovery.NewEngine(log, stateDir),
		DiscoveryInterval: DefaultDiscoveryInterval,
		rediscover:        make(chan struct{}, 1),
		packSync:          make(chan struct{}, 1),
		statsNow:          make(chan struct{}, 1),
		monitorsNow:       make(chan struct{}, 1)}
	a.Packs = a.newPackRunner()
	return a, nil
}

// Run maintains the gateway connection and the stats loop until ctx is
// done or the device is decommissioned.
func (a *Agent) Run(ctx context.Context) error {
	a.startUpdateWatchdog(ctx)
	go a.statsLoop(ctx)
	go a.inventoryLoop(ctx)
	if a.Discovery != nil {
		go a.discoveryLoop(ctx)
		go a.monitorLoop(ctx)
	}
	a.startPacks(ctx)
	go a.resumeWatch(ctx)

	backoff := time.Second
	for {
		err := a.connectAndServe(ctx)
		switch {
		case errors.Is(err, ErrDecommissioned):
			return err
		case ctx.Err() != nil:
			return nil
		}
		// Jittered exponential backoff.
		sleep := backoff/2 + time.Duration(rand.Int64N(int64(backoff)))
		a.Log.Info("reconnecting", "in", sleep.Round(time.Second).String(), "error", err)
		select {
		case <-time.After(sleep):
		case <-ctx.Done():
			return nil
		}
		if backoff *= 2; backoff > backoffMax {
			backoff = backoffMax
		}
	}
}

// wsURL is the gateway WebSocket URL. It re-applies the server URL rule,
// so a plain-HTTP remote server is never dialled without the opt-in even
// if the identity changed after NewAgent.
func (a *Agent) wsURL() (string, error) {
	u, _, err := CheckServerURL(a.ID.ServerURL, a.allowInsecure)
	if err != nil {
		return "", err
	}
	scheme, rest, _ := strings.Cut(u, "://")
	if strings.EqualFold(scheme, "https") {
		return "wss://" + rest + "/agent/v1/connect", nil
	}
	return "ws://" + rest + "/agent/v1/connect", nil
}

func (a *Agent) connectAndServe(ctx context.Context) error {
	target, err := a.wsURL()
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	ws, dialResp, err := websocket.Dial(dialCtx, target, &websocket.DialOptions{
		HTTPClient: NewHTTPClient(0, a.allowInsecure),
	})
	cancel()
	if err != nil {
		return err
	}
	// What our TLS stack negotiated (reported in Hello, informational).
	var tlsState *tls.ConnectionState
	if dialResp != nil {
		tlsState = dialResp.TLS
	}
	tlsProto, tlsCipher, tlsGroup := tlsconf.Describe(tlsState)
	defer ws.Close(websocket.StatusNormalClosure, "")
	// Headroom above a 1 MiB script body plus protobuf framing.
	ws.SetReadLimit(2 << 20)

	// Challenge-response authentication.
	env, err := read(ctx, ws)
	if err != nil {
		return err
	}
	ch := env.GetAuthChallenge()
	if ch == nil {
		return errors.New("expected auth challenge")
	}
	chSig, err := devicesig.SignChallenge(a.Key, a.ID.DeviceID, ch.Nonce)
	if err != nil {
		return err
	}
	if err := write(ctx, ws, &rmmpb.Envelope{
		Payload: &rmmpb.Envelope_AuthResponse{AuthResponse: &rmmpb.AuthResponse{
			DeviceId:  a.ID.DeviceID,
			Signature: chSig,
		}},
	}); err != nil {
		return err
	}

	hostname, _ := os.Hostname()
	if err := write(ctx, ws, &rmmpb.Envelope{
		Payload: &rmmpb.Envelope_Hello{Hello: &rmmpb.Hello{
			ProtocolVersion: version.ProtocolVersion,
			AgentVersion:    version.Version,
			Os:              runtime.GOOS,
			Arch:            runtime.GOARCH,
			Hostname:        hostname,
			TlsVersion:      tlsProto,
			TlsCipher:       tlsCipher,
			TlsGroup:        tlsGroup,
		}},
	}); err != nil {
		return err
	}

	env, err = read(ctx, ws)
	if err != nil {
		if strings.Contains(err.Error(), "re-enroll required") {
			a.Log.Error("the server refuses this device's classical identity key: re-enroll it", "detail", identity.ErrClassicalIdentity.Error())
		}
		return fmt.Errorf("no hello ack (auth rejected?): %w", err)
	}
	ack := env.GetHelloAck()
	if ack == nil {
		if d := env.GetDecommission(); d != nil {
			if err := a.verifyDecommission(d); err != nil {
				return fmt.Errorf("decommission refused: %w", err)
			}
			return ErrDecommissioned
		}
		return errors.New("expected hello ack")
	}
	a.pinCommandKey(ack.CommandPubkey)
	// A first pin lets the pack bundle verify: fetch it now.
	a.TriggerPackSync()
	interval := time.Duration(ack.HeartbeatIntervalS) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}
	a.Log.Info("connected", "heartbeat_interval", interval.String(), "tls", tlsProto, "tls_group", tlsGroup)

	// Reaching an authenticated session is the health signal for a freshly
	// applied update: commit to the new binary and drop the .prev fallback.
	if _, pending := update.PendingMarker(a.StateDir); pending {
		a.Log.Info("update health check passed; confirming new binary")
		update.ConfirmHealthy(a.StateDir)
	}

	a.setLive(ws)
	defer a.setLive(nil)
	// Back after being away (or just started): send fresh telemetry now
	// so the server's health tree is current within about a minute.
	a.RefreshNow("connected")
	// Results that finished while no connection was live (or whose send
	// failed) go out first.
	a.flushOutbox(ctx, ws)

	// Heartbeat writer.
	hbCtx, stopHB := context.WithCancel(ctx)
	defer stopHB()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = write(hbCtx, ws, &rmmpb.Envelope{
					Payload: &rmmpb.Envelope_Heartbeat{Heartbeat: &rmmpb.Heartbeat{}},
				})
			case <-hbCtx.Done():
				return
			}
		}
	}()

	// Read loop.
	for {
		env, err := read(ctx, ws)
		if err != nil {
			return err
		}
		switch p := env.Payload.(type) {
		case *rmmpb.Envelope_Decommission:
			if err := a.verifyDecommission(p.Decommission); err != nil {
				a.Log.Error("ignoring decommission that is not signed by the pinned server key", "error", err)
				continue
			}
			a.Log.Warn("decommissioned by server")
			return ErrDecommissioned
		case *rmmpb.Envelope_CommandRequest:
			go a.executeCommand(ctx, p.CommandRequest)
		case *rmmpb.Envelope_UpdateOffer:
			go a.handleUpdateOffer(ctx, ws, p.UpdateOffer)
		}
	}
}

// sign adds the device signature headers to req (shared/devicesig): the
// hybrid signature over the device id, method, request URI, timestamp and
// body hash. req must have its final URL.
func (a *Agent) sign(req *http.Request, body []byte) error {
	return devicesig.SignHTTP(a.Key, devicesig.RoleDevice, a.ID.DeviceID, req, body, time.Now())
}

// statsLoop samples and uploads stats independent of the WS connection
// (HTTPS ingest tolerates gateway hiccups). Each upload carries the
// current service states so service-down policies always evaluate
// fresh data (the worker ignores snapshots older than a few minutes).
func (a *Agent) statsLoop(ctx context.Context) {
	t := time.NewTicker(statsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.statsNow:
		}
		s, err := collect.Collect(ctx)
		if err != nil {
			a.Log.Error("collect failed", "error", err)
			continue
		}
		svcs, _ := collect.CollectServices(ctx)
		if err := a.postStats(ctx, []collect.Sample{s}, svcs); err != nil {
			a.Log.Warn("stats upload failed", "error", err)
		}
	}
}

func (a *Agent) postStats(ctx context.Context, samples []collect.Sample, services []collect.Service) error {
	payload := map[string]any{"samples": samples}
	if len(services) > 0 {
		payload["services"] = services
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST",
		a.ID.ServerURL+"/agent/v1/stats", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := a.sign(req, body); err != nil {
		return err
	}

	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("stats rejected: %d", resp.StatusCode)
	}
	return nil
}

// executeCommand runs a CommandRequest and sends back a CommandResult.
// It is called in its own goroutine so the read loop keeps serving.
func (a *Agent) executeCommand(ctx context.Context, req *rmmpb.CommandRequest) {
	if req == nil || req.CommandId == "" {
		return
	}
	// Run only what the server signed for this device (shared/cmdsig).
	if err := a.verifyCommand(req); err != nil {
		a.Log.Error("refusing command", "command_id", req.CommandId, "error", err)
		a.finishCommand(ctx, &rmmpb.CommandResult{
			CommandId:  req.CommandId,
			Status:     rmmpb.CommandStatus_COMMAND_STATUS_FAILED,
			ExitCode:   -1,
			Output:     []byte("refused by the agent: " + err.Error()),
			StartedAt:  timestamppb.Now(),
			FinishedAt: timestamppb.Now(),
		})
		return
	}
	// Idempotency: skip if already completed. The server only redelivers a
	// command it has no result for, so resend a result still waiting.
	if a.Journal != nil && a.Journal.Contains(req.CommandId) {
		if a.Outbox != nil {
			if data, ok := a.Outbox.Get(req.CommandId); ok {
				a.Log.Info("resending the result of an already-executed command", "command_id", req.CommandId)
				a.sendStored(ctx, req.CommandId, data)
				return
			}
		}
		a.Log.Info("skipping already-executed command", "command_id", req.CommandId)
		return
	}
	// Expired commands must not start; report EXPIRED instead so the
	// server closes out the job.
	if req.ExpiresAt != nil && time.Now().After(req.ExpiresAt.AsTime()) {
		a.Log.Warn("command expired before execution", "command_id", req.CommandId)
		a.finishCommand(ctx, &rmmpb.CommandResult{
			CommandId:  req.CommandId,
			Status:     rmmpb.CommandStatus_COMMAND_STATUS_EXPIRED,
			Output:     []byte("command expired before execution"),
			StartedAt:  timestamppb.Now(),
			FinishedAt: timestamppb.Now(),
		})
		return
	}
	a.Log.Info("executing command", "command_id", req.CommandId, "kind", req.Kind)

	var result agentexec.Result
	pbStatus := rmmpb.CommandStatus_COMMAND_STATUS_FAILED

	if req.Kind == rmmpb.CommandKind_COMMAND_KIND_INVENTORY_REFRESH {
		// Fire-and-forget: collect and upload, then ACK success. A refresh
		// also re-runs software discovery so newly installed software
		// shows up without waiting for the next scheduled pass.
		go func() {
			if err := a.uploadInventory(ctx); err != nil {
				a.Log.Warn("inventory refresh upload failed", "error", err)
			}
		}()
		a.TriggerDiscovery()
		a.finishCommand(ctx, &rmmpb.CommandResult{
			CommandId:  req.CommandId,
			Status:     rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED,
			StartedAt:  timestamppb.Now(),
			FinishedAt: timestamppb.Now(),
		})
		return
	} else if req.Kind == rmmpb.CommandKind_COMMAND_KIND_SCRIPT {
		spec, err := agentexec.ParseSpec(req.Spec)
		if err != nil {
			a.Log.Error("bad command spec", "command_id", req.CommandId, "error", err)
			result = agentexec.Result{Output: []byte("bad spec: " + err.Error())}
		} else {
			result = agentexec.RunScript(ctx, spec, req.TimeoutS)
		}
	} else if req.Kind == rmmpb.CommandKind_COMMAND_KIND_PACKAGE_INSTALL ||
		req.Kind == rmmpb.CommandKind_COMMAND_KIND_PACKAGE_REMOVE {
		spec, err := agentexec.ParsePackageSpec(req.Spec)
		if err != nil {
			a.Log.Error("bad package spec", "command_id", req.CommandId, "error", err)
			result = agentexec.Result{Output: []byte("bad spec: " + err.Error())}
		} else {
			install := req.Kind == rmmpb.CommandKind_COMMAND_KIND_PACKAGE_INSTALL
			result = agentexec.RunPackage(ctx, spec, install, req.TimeoutS)
		}
	} else {
		result = agentexec.Result{Output: []byte("unsupported command kind")}
	}

	switch {
	case result.Err != nil && errors.Is(result.Err, context.DeadlineExceeded):
		pbStatus = rmmpb.CommandStatus_COMMAND_STATUS_TIMEOUT
	case result.Err != nil:
		pbStatus = rmmpb.CommandStatus_COMMAND_STATUS_FAILED
	case result.ExitCode == 0:
		pbStatus = rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED
	default:
		pbStatus = rmmpb.CommandStatus_COMMAND_STATUS_FAILED
	}

	a.finishCommand(ctx, &rmmpb.CommandResult{
		CommandId:  req.CommandId,
		Status:     pbStatus,
		ExitCode:   int32(result.ExitCode),
		Output:     result.Output,
		Truncated:  result.Truncated,
		StartedAt:  timestamppb.New(result.StartedAt),
		FinishedAt: timestamppb.New(result.FinishedAt),
	})
}

// finishCommand stores a result in the outbox, journals the command, and
// sends the result on the live connection. Outbox before journal: a crash
// in between means a duplicate send (the server ignores it), never a lost
// result or a second run.
func (a *Agent) finishCommand(ctx context.Context, res *rmmpb.CommandResult) {
	data, err := proto.Marshal(res)
	if err != nil {
		a.Log.Error("cannot encode command result", "command_id", res.CommandId, "error", err)
		return
	}
	if a.Outbox != nil {
		if err := a.Outbox.Put(res.CommandId, data); err != nil {
			a.Log.Warn("outbox write failed", "command_id", res.CommandId, "error", err)
		}
	}
	if a.Journal != nil {
		if err := a.Journal.Record(res.CommandId); err != nil {
			a.Log.Warn("journal write failed", "command_id", res.CommandId, "error", err)
		}
	}
	a.sendStored(ctx, res.CommandId, data)
}

// sendStored sends a marshaled result on the live connection and marks it
// sent (kept for a redelivery, see agentexec.OutboxKeepSent). Without a
// live connection it waits for the next one (flushOutbox).
func (a *Agent) sendStored(ctx context.Context, commandID string, data []byte) {
	ws := a.liveConn()
	if ws == nil {
		a.Log.Info("no connection; result kept for the next one", "command_id", commandID)
		return
	}
	if err := a.writeResult(ctx, ws, data); err != nil {
		a.Log.Warn("result not delivered; kept for the next connection", "command_id", commandID, "error", err)
		return
	}
	if a.Outbox != nil {
		_ = a.Outbox.MarkSent(commandID)
	}
}

// flushOutbox sends every stored result on a new connection, oldest first.
func (a *Agent) flushOutbox(ctx context.Context, ws *websocket.Conn) {
	if a.Outbox == nil {
		return
	}
	for _, e := range a.Outbox.Pending() {
		if err := a.writeResult(ctx, ws, e.Data); err != nil {
			a.Log.Warn("outbox flush stopped", "error", err)
			return
		}
		_ = a.Outbox.MarkSent(e.CommandID)
		a.Log.Info("delivered a stored command result", "command_id", e.CommandID)
	}
}

func (a *Agent) writeResult(ctx context.Context, ws *websocket.Conn, data []byte) error {
	var res rmmpb.CommandResult
	if err := proto.Unmarshal(data, &res); err != nil {
		return err
	}
	return write(ctx, ws, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload:   &rmmpb.Envelope_CommandResult{CommandResult: &res},
	})
}

func (a *Agent) setLive(ws *websocket.Conn) {
	a.liveMu.Lock()
	a.live = ws
	a.liveMu.Unlock()
}

func (a *Agent) liveConn() *websocket.Conn {
	a.liveMu.Lock()
	defer a.liveMu.Unlock()
	return a.live
}

const inventoryInterval = 12 * time.Hour

// inventoryLoop uploads hardware/package/service inventory on startup
// and every 12 hours thereafter.
func (a *Agent) inventoryLoop(ctx context.Context) {
	// Upload immediately on start, then on schedule.
	if err := a.uploadInventory(ctx); err != nil {
		a.Log.Warn("initial inventory upload failed", "error", err)
	}
	t := time.NewTicker(inventoryInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := a.uploadInventory(ctx); err != nil {
				a.Log.Warn("inventory upload failed", "error", err)
			}
		}
	}
}

func (a *Agent) uploadInventory(ctx context.Context) error {
	hw, err := collect.CollectHardware(ctx)
	if err != nil {
		return fmt.Errorf("collect hw: %w", err)
	}
	pkgs, err := collect.CollectPackages(ctx)
	if err != nil {
		return fmt.Errorf("collect packages: %w", err)
	}
	svcs, err := collect.CollectServices(ctx)
	if err != nil {
		return fmt.Errorf("collect services: %w", err)
	}

	body, err := json.Marshal(map[string]any{
		"collected_at": time.Now().UTC(),
		"hw":           hw,
		"packages":     pkgs,
		"services":     svcs,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "POST",
		a.ID.ServerURL+"/agent/v1/inventory", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := a.sign(req, body); err != nil {
		return err
	}

	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("inventory rejected: %d", resp.StatusCode)
	}
	a.Log.Info("inventory uploaded", "packages", len(pkgs), "services", len(svcs))
	return nil
}

// handleUpdateOffer downloads, verifies, and applies a signed release the
// server offered, reporting each phase back over the channel. The binary is
// only swapped after both the sha256 and a hybrid Ed25519 + ML-DSA-65
// signature from an embedded trusted key verify; the running process then
// restarts into it.
func (a *Agent) handleUpdateOffer(ctx context.Context, ws *websocket.Conn, offer *rmmpb.UpdateOffer) {
	if offer == nil || offer.Version == "" {
		return
	}
	if offer.Version == version.Version {
		a.Log.Info("update offer for current version; ignoring", "version", offer.Version)
		return
	}
	a.Log.Info("update offered", "version", offer.Version)

	keys, err := update.TrustedKeys()
	if err != nil || len(keys) == 0 {
		a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
			"no trusted update keys embedded")
		return
	}
	selfPath, err := os.Executable()
	if err != nil {
		a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
			"cannot resolve executable path: "+err.Error())
		return
	}

	a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_DOWNLOADING, "")
	// Downloads may be large; use a dedicated long-timeout client rather
	// than the short-lived stats/inventory one.
	dlCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	// A relative path means the binary is served by the rmm server behind
	// device auth; resolve it against our server URL and sign the request
	// (method and request URI) with the device key, exactly like stats
	// uploads. Absolute URLs (legacy/external) are fetched unauthenticated.
	downloadURL := offer.Url
	var headers map[string]string
	if strings.HasPrefix(offer.Url, "/") {
		downloadURL = a.ID.ServerURL + offer.Url
		probe, err := http.NewRequest(http.MethodGet, downloadURL, nil)
		if err == nil {
			err = a.sign(probe, nil)
		}
		if err != nil {
			a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
				"cannot sign the download request: "+err.Error())
			return
		}
		headers = map[string]string{}
		for _, h := range []string{devicesig.HeaderDeviceID, devicesig.HeaderTimestamp, devicesig.HeaderSignature} {
			headers[h] = probe.Header.Get(h)
		}
	}
	data, err := update.Download(dlCtx, NewHTTPClient(15*time.Minute, a.allowInsecure), downloadURL, headers)
	if err != nil {
		a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
			"download failed: "+err.Error())
		return
	}

	sig := base64.StdEncoding.EncodeToString(offer.Signature)
	if err := update.Verify(data, offer.Sha256, sig, keys); err != nil {
		a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
			"verification failed: "+err.Error())
		return
	}
	a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_VERIFIED, "")

	if err := update.Apply(a.StateDir, selfPath, data, offer.Version); err != nil {
		a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_FAILED,
			"apply failed: "+err.Error())
		return
	}
	a.sendUpdateStatus(ctx, ws, offer.Version, rmmpb.UpdatePhase_UPDATE_PHASE_APPLIED, "")
	a.Log.Info("update applied; restarting into new binary", "version", offer.Version)
	// Give the APPLIED frame a moment to flush before the process restarts.
	time.Sleep(500 * time.Millisecond)
	a.Restart()
}

func (a *Agent) sendUpdateStatus(ctx context.Context, ws *websocket.Conn, ver string, phase rmmpb.UpdatePhase, errMsg string) {
	_ = write(ctx, ws, &rmmpb.Envelope{
		MessageId: uuid.NewString(),
		Payload: &rmmpb.Envelope_UpdateStatus{UpdateStatus: &rmmpb.UpdateStatus{
			Version: ver,
			Phase:   phase,
			Error:   errMsg,
		}},
	})
}

// startUpdateWatchdog rolls back to the previous binary if a freshly
// applied update fails to reach a healthy (connected) state before its
// deadline. ConfirmHealthy (on connect) cancels this by clearing the
// marker. Only runs when an update is actually pending.
func (a *Agent) startUpdateWatchdog(ctx context.Context) {
	m, pending := update.PendingMarker(a.StateDir)
	if !pending {
		return
	}
	wait := time.Until(m.Deadline)
	if wait < 0 {
		wait = 0
	}
	a.Log.Warn("update pending health confirmation; watchdog armed",
		"version", m.Version, "deadline", m.Deadline)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if _, still := update.PendingMarker(a.StateDir); !still {
			return // confirmed healthy in the meantime
		}
		a.Log.Error("update did not become healthy in time; rolling back", "version", m.Version)
		if err := update.Rollback(a.StateDir); err != nil {
			a.Log.Error("rollback failed", "error", err)
			return
		}
		a.Restart()
	}()
}

func read(ctx context.Context, ws *websocket.Conn) (*rmmpb.Envelope, error) {
	_, b, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	env := &rmmpb.Envelope{}
	if err := proto.Unmarshal(b, env); err != nil {
		return nil, err
	}
	return env, nil
}

func write(ctx context.Context, ws *websocket.Conn, env *rmmpb.Envelope) error {
	b, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	return ws.Write(ctx, websocket.MessageBinary, b)
}

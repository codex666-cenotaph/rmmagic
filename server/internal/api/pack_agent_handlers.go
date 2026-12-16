package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// Monitoring packs, agent phase (docs/PACKS.md "Agent phase"):
//
//	POST /agent/v1/packs         the device's signed pack bundle
//	POST /agent/v1/pack-results  detection probe and script monitor results
//
// Both are device-signed like the other agent endpoints. Agents built
// before this phase never call them; their packs stay unknown.

const (
	maxPackSyncBytes     = 4 << 10
	maxPackResultsBytes  = 4 << 20
	maxResultDetections  = 400
	maxResultMonitors    = 50
	maxScriptStdout      = 64 << 10
	maxScriptStderr      = 8 << 10
	maxResultReason      = 500
	maxResultError       = 2000
	maxResultAge         = 24 * time.Hour
	packSyncPerMinute    = 6
	packResultsPerMinute = 12
	// bundleRecordEvery bounds how often an unchanged bundle's delivery
	// record is rewritten (agents fetch every few minutes).
	bundleRecordEvery = 30 * time.Minute
)

// agentTooOldReason explains a pack that needs the agent on a device
// that never fetched a bundle.
const agentTooOldReason = "The agent has not fetched monitoring packs. Agents older than 0.1.1 do not run " +
	"pack probes or scripts: update the agent. Until then this pack stays unknown on the device."

// devicePackScope returns the enabled assignments that apply to a device.
func devicePackScope(all []store.PackAssignment, d store.Device) []packs.ScopedAssignment {
	scope := store.DeviceScope{DeviceID: d.ID, SiteID: d.SiteID, CustomerID: d.CustomerID, Tags: d.Tags}
	var out []packs.ScopedAssignment
	for _, a := range all {
		if !a.Enabled || !a.AppliesTo(scope) {
			continue
		}
		var ov map[string]packs.Override
		if len(a.Overrides) > 0 && json.Unmarshal(a.Overrides, &ov) != nil {
			continue
		}
		out = append(out, packs.ScopedAssignment{ID: a.ID, PackID: a.PackID,
			ScopeRank: packs.ScopeRank(a.ScopeType), Overrides: ov, ChannelIDs: a.ChannelIDs})
	}
	return out
}

// handleAgentPacks returns the device's monitoring-pack bundle, signed
// with the command-signing key (shared/packbundle): the approved packs
// whose enabled assignments cover the device and that have something for
// the agent to run. An empty bundle tells the agent to drop every pack.
func (s *Server) handleAgentPacks(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPackSyncBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}
	if s.packSyncLimiter != nil && !s.packSyncLimiter.Allow(deviceID.String()) {
		writeError(w, http.StatusTooManyRequests, "too many requests")
		return
	}
	key := gateway.CommandSigningKey(s.Box)
	if key == nil {
		// Without the master key nothing can be signed, and agents run
		// no unsigned bundle.
		writeError(w, http.StatusServiceUnavailable, "pack bundles need the server master key")
		return
	}

	now := time.Now()
	var payload packbundle.Payload
	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		ctx := r.Context()
		d, err := store.GetDevice(ctx, tx, deviceID)
		if err != nil {
			return err
		}
		set, err := store.LoadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		all, err := store.ListPackAssignments(ctx, tx, "")
		if err != nil {
			return err
		}
		settings, err := store.GetPackSettings(ctx, tx)
		if err != nil {
			return err
		}
		in := packs.BundleInput{Effective: packs.Merge(set.Usable, devicePackScope(all, d)), Usable: set.Usable,
			Tags: settings.AutoTagging, State: packs.DeviceState{DeviceID: d.ID, OS: d.OS}}
		if bundleNeedsFacts(in) {
			// Inventory probes in a delivered detection are resolved
			// here; load what the worker would see of the device.
			if ev, err := store.CollectEvalDevice(ctx, tx, 10*time.Minute, d.ID); err == nil {
				in.State = worker.EvalState(now, ev)
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		bpacks := packs.AgentBundle(in)
		bpacks = fitBundle(bpacks, func(id string) {
			s.Log.Warn("pack left out of an oversized bundle", "device_id", deviceID, "pack_id", id)
		})
		content, _ := json.Marshal(bpacks)
		sum := sha256.Sum256(content)
		contentSHA := hex.EncodeToString(sum[:])

		issued := now
		prev, err := store.GetPackBundle(ctx, tx, deviceID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			// Strictly increasing per device even if the server clock
			// steps back: the agent refuses a bundle that is not newer.
			if !issued.After(prev.IssuedAt) {
				issued = prev.IssuedAt.Add(time.Millisecond)
			}
		}
		payload = packbundle.Payload{Format: packbundle.FormatVersion, DeviceID: deviceID.String(),
			IssuedAtMs: issued.UnixMilli(), ExpiresAtMs: issued.Add(packbundle.Validity).UnixMilli(), Packs: bpacks}
		// An unchanged bundle needs no new record for a while: the record
		// only says what results to accept.
		if err == nil && prev.ContentSHA256 == contentSHA && now.Sub(prev.FetchedAt) < bundleRecordEvery {
			return nil
		}
		rec := store.PackBundle{Packs: map[string]store.BundlePack{}, ContentSHA256: contentSHA,
			IssuedAt: time.UnixMilli(payload.IssuedAtMs), FetchedAt: now}
		for _, bp := range bpacks {
			e := store.BundlePack{Digest: bp.Digest, Probes: []int{}, Monitors: []string{}}
			for _, pr := range append(slices.Clone(bp.Probes), bp.TagProbes...) {
				if packbundle.AgentSide(pr.Type) {
					e.Probes = append(e.Probes, pr.Index)
				}
			}
			for _, m := range bp.Monitors {
				e.Monitors = append(e.Monitors, m.MonitorID)
			}
			rec.Packs[bp.PackID] = e
		}
		return store.RecordPackBundle(ctx, tx, tenantID, deviceID, rec)
	})
	if err != nil {
		s.Log.Error("pack bundle failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	env, err := packbundle.Sign(key, payload)
	if err != nil {
		s.Log.Error("pack bundle signing failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, env)
}

// bundleNeedsFacts reports whether a delivered detection uses an
// inventory probe (os_name, chassis, device_role), which the server
// resolves for the agent.
func bundleNeedsFacts(in packs.BundleInput) bool {
	uses := func(p *packs.Pack) bool {
		return slices.ContainsFunc(p.Detection.Probes, func(pr packs.Probe) bool {
			return pr.Type == packs.ProbeOSName || pr.Type == packs.ProbeChassis || pr.Type == packs.ProbeDeviceRole
		})
	}
	for _, ep := range in.Effective.Packs {
		if uses(ep.Pack) {
			return true
		}
	}
	if in.Tags && in.Usable != nil {
		for _, p := range in.Usable.List() {
			if len(p.Tags) > 0 && packs.NeedsAgentForTags(p) && uses(p) {
				return true
			}
		}
	}
	return false
}

// fitBundle drops packs from the end until the payload fits.
func fitBundle(bp []packbundle.Pack, dropped func(string)) []packbundle.Pack {
	for len(bp) > 0 {
		raw, _ := json.Marshal(bp)
		if len(raw)+1024 <= packbundle.MaxPayloadBytes && len(bp) <= packbundle.MaxPacks {
			break
		}
		dropped(bp[len(bp)-1].PackID)
		bp = bp[:len(bp)-1]
	}
	if bp == nil {
		bp = []packbundle.Pack{}
	}
	return bp
}

// packResultsRequest is what the agent posts. Times are the agent's
// clock: only their differences are trusted (see collectedAt).
type packResultsRequest struct {
	SentAt     time.Time `json:"sent_at"`
	Detections []struct {
		PackID string `json:"pack_id"`
		Digest string `json:"digest"`
		Index  int    `json:"index"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"detections"`
	Monitors []struct {
		PackID     string    `json:"pack_id"`
		Digest     string    `json:"digest"`
		MonitorID  string    `json:"monitor_id"`
		StartedAt  time.Time `json:"started_at"`
		FinishedAt time.Time `json:"finished_at"`
		ExitCode   *int      `json:"exit_code"`
		TimedOut   bool      `json:"timed_out"`
		Error      string    `json:"error"`
		Stdout     string    `json:"stdout"`
		Stderr     string    `json:"stderr"`
		Truncated  bool      `json:"truncated"`
	} `json:"monitors"`
}

// handleAgentPackResults ingests detection probe results and script
// monitor runs. Everything is checked against the bundle the device last
// fetched (pack, digest, probe index, monitor id) and against the pack's
// current approved digest; anything else is ignored and counted. Script
// output is parsed here (packs.ParseScriptOutput): a failed run (non-zero
// exit, timeout, oversized or invalid output) is stored with its error,
// which makes the monitor's rules unknown — never healthy.
func (s *Server) handleAgentPackResults(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPackResultsBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	deviceID, tenantID, err := s.authDeviceRequest(r, body)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}
	if s.packResultsLimiter != nil && !s.packResultsLimiter.Allow(deviceID.String()) {
		writeError(w, http.StatusTooManyRequests, "too many requests")
		return
	}
	var req packResultsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Detections) > maxResultDetections || len(req.Monitors) > maxResultMonitors {
		writeError(w, http.StatusBadRequest, "too many results")
		return
	}
	now := time.Now()
	accepted, ignored := 0, 0
	err = s.Store.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		ctx := r.Context()
		bundle, err := store.GetPackBundle(ctx, tx, deviceID)
		if errors.Is(err, store.ErrNotFound) {
			ignored = len(req.Detections) + len(req.Monitors)
			return nil
		}
		if err != nil {
			return err
		}
		set, err := store.LoadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		// current: the pack as delivered and still usable at that digest.
		current := func(packID, digest string) (*packs.Pack, store.BundlePack, bool) {
			bp, ok := bundle.Packs[packID]
			if !ok || bp.Digest != digest {
				return nil, bp, false
			}
			p, ok := set.Usable.Get(packID)
			if !ok || p.Digest() != digest {
				return nil, bp, false
			}
			return p, bp, true
		}

		var dets []store.PackDetection
		seenDet := map[string]bool{}
		for _, d := range req.Detections {
			_, bp, ok := current(d.PackID, d.Digest)
			key := packs.ProbeKey(d.PackID, d.Index)
			if !ok || !slices.Contains(bp.Probes, d.Index) || seenDet[key] ||
				(d.State != packs.DetectPositive && d.State != packs.DetectNegative && d.State != packs.DetectUnknown) {
				ignored++
				continue
			}
			seenDet[key] = true
			dets = append(dets, store.PackDetection{PackID: d.PackID, Digest: d.Digest, ProbeIndex: d.Index,
				State: d.State, Reason: cleanText(d.Reason, maxResultReason), ReportedAt: now})
		}

		var results []store.PackResult
		seenMon := map[string]bool{}
		for _, m := range req.Monitors {
			p, bp, ok := current(m.PackID, m.Digest)
			key := packs.MonitorKey(m.PackID, m.MonitorID)
			if !ok || !slices.Contains(bp.Monitors, m.MonitorID) || seenMon[key] {
				ignored++
				continue
			}
			mon := p.Monitor(m.MonitorID)
			if mon == nil || mon.Source != packs.SourceScript || m.FinishedAt.Before(m.StartedAt) || m.FinishedAt.IsZero() {
				ignored++
				continue
			}
			seenMon[key] = true
			// More than the cap (also after invalid UTF-8 was replaced in
			// transit) is a failed run, never a partial parse.
			truncated := m.Truncated || len(m.Stdout) > maxScriptStdout
			res := store.PackResult{PackID: m.PackID, Digest: m.Digest, MonitorID: m.MonitorID,
				StartedAt: m.StartedAt, FinishedAt: m.FinishedAt, CollectedAt: collectedAt(now, req.SentAt, m.FinishedAt),
				ExitCode: m.ExitCode, TimedOut: m.TimedOut, Truncated: truncated,
				Stdout: cleanText(m.Stdout, maxScriptStdout), Stderr: cleanText(m.Stderr, maxScriptStderr)}
			res.Error, res.Output = judgeScriptRun(mon, m.TimedOut, truncated, m.ExitCode, m.Error, []byte(m.Stdout))
			results = append(results, res)
		}
		accepted = len(dets) + len(results)
		if err := store.UpsertPackDetections(ctx, tx, tenantID, deviceID, dets); err != nil {
			return err
		}
		return store.UpsertPackResults(ctx, tx, tenantID, deviceID, results)
	})
	if err != nil {
		s.Log.Error("pack results ingest failed", "device_id", deviceID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if ignored > 0 {
		s.Log.Info("pack results ignored (not in the delivered bundle or no longer approved)",
			"device_id", deviceID, "ignored", ignored, "accepted", accepted)
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"accepted": accepted, "ignored": ignored})
}

// judgeScriptRun turns one run into the stored error or parsed output.
func judgeScriptRun(m *packs.Monitor, timedOut, truncated bool, exitCode *int, agentErr string, stdout []byte) (string, json.RawMessage) {
	switch {
	case timedOut:
		return fmt.Sprintf("timed out after %ds", m.TimeoutS), nil
	case agentErr != "":
		return "the agent could not run the script: " + cleanText(agentErr, maxResultError), nil
	case exitCode == nil:
		return "no exit code reported", nil
	case *exitCode != 0:
		return fmt.Sprintf("exit code %d", *exitCode), nil
	case truncated:
		return fmt.Sprintf("output is larger than %d bytes", maxScriptStdout), nil
	}
	out, err := packs.ParseScriptOutput(m, bytes.TrimSpace(stdout))
	if err != nil {
		return cleanText(err.Error(), maxResultError), nil
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "output could not be stored", nil
	}
	return "", raw
}

// collectedAt is when a result counts as collected for freshness: server
// receipt minus how long the agent held it (both agent-clock times, so
// the agent's clock offset cancels out), clamped to [0, 24h].
func collectedAt(now, sentAt, finishedAt time.Time) time.Time {
	if sentAt.IsZero() {
		return now
	}
	held := sentAt.Sub(finishedAt)
	return now.Add(-min(max(held, 0), maxResultAge))
}

// cleanText makes agent-supplied text storable: valid UTF-8, no NUL
// (jsonb/text cannot hold it), at most n bytes.
func cleanText(s string, n int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// --- dashboard: per-device agent results ---

type packDetectionJSON struct {
	PackID     string    `json:"pack_id"`
	ProbeIndex int       `json:"probe_index"`
	ProbeType  string    `json:"probe_type"`
	State      string    `json:"state"`
	Reason     string    `json:"reason"`
	ReportedAt time.Time `json:"reported_at"`
	// Current: reported for the pack's approved digest (results of
	// another digest are kept for display only until the next delivery).
	Current bool `json:"current"`
}

type packMonitorResultJSON struct {
	PackID      string          `json:"pack_id"`
	MonitorID   string          `json:"monitor_id"`
	MonitorName string          `json:"monitor_name"`
	IntervalS   *int            `json:"interval_s"`
	StartedAt   time.Time       `json:"started_at"`
	FinishedAt  time.Time       `json:"finished_at"`
	CollectedAt time.Time       `json:"collected_at"`
	ExitCode    *int            `json:"exit_code"`
	TimedOut    bool            `json:"timed_out"`
	Error       string          `json:"error"`
	Output      json.RawMessage `json:"output"`
	OutputBytes int             `json:"output_bytes"`
	Truncated   bool            `json:"truncated"`
	Current     bool            `json:"current"`
	// Stale: older than 3 x interval (the evaluator then ignores it).
	Stale bool `json:"stale"`
}

// handleDevicePackResults shows what the device's agent reported for its
// packs: the bundle it last fetched, detection probe results with their
// reasons and the last run of each script monitor (without the raw
// output, see handleDevicePackResultOutput).
func (s *Server) handleDevicePackResults(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out map[string]any
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermDevicesRead, id); err != nil {
			return err
		}
		set, err := loadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		var bundle any
		b, err := store.GetPackBundle(ctx, tx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			ids := make([]string, 0, len(b.Packs))
			for k := range b.Packs {
				ids = append(ids, k)
			}
			slices.Sort(ids)
			bundle = map[string]any{"fetched_at": b.FetchedAt, "issued_at": b.IssuedAt, "pack_ids": ids}
		}
		dets, results, err := store.ListDevicePackAgentData(ctx, tx, id)
		if err != nil {
			return err
		}
		now := time.Now()
		dj := []packDetectionJSON{}
		for _, d := range dets {
			j := packDetectionJSON{PackID: d.PackID, ProbeIndex: d.ProbeIndex, State: d.State, Reason: d.Reason,
				ReportedAt: d.ReportedAt}
			if pk, ok := set.Usable.Get(d.PackID); ok && pk.Digest() == d.Digest {
				j.Current = true
				if d.ProbeIndex < len(pk.Detection.Probes) {
					j.ProbeType = pk.Detection.Probes[d.ProbeIndex].Type
				}
			}
			dj = append(dj, j)
		}
		mj := []packMonitorResultJSON{}
		for _, r := range results {
			j := packMonitorResultJSON{PackID: r.PackID, MonitorID: r.MonitorID, MonitorName: r.MonitorID,
				StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, CollectedAt: r.CollectedAt, ExitCode: r.ExitCode,
				TimedOut: r.TimedOut, Error: r.Error, Output: r.Output, OutputBytes: r.OutputBytes, Truncated: r.Truncated}
			if pk, ok := set.Usable.Get(r.PackID); ok && pk.Digest() == r.Digest {
				j.Current = true
				if m := pk.Monitor(r.MonitorID); m != nil {
					if m.Name != "" {
						j.MonitorName = m.Name
					}
					iv := m.IntervalS
					j.IntervalS = &iv
					j.Stale = now.Sub(r.CollectedAt) > 3*time.Duration(iv)*time.Second
				}
			}
			mj = append(mj, j)
		}
		out = map[string]any{"bundle": bundle, "detections": dj, "monitors": mj}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDevicePackResultOutput returns the raw stdout/stderr of a script
// monitor's last run. Script output can carry anything the script read,
// so it needs scripts.read on the device (like job output).
func (s *Server) handleDevicePackResultOutput(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	packID, monitorID := r.PathValue("pack_id"), r.PathValue("monitor_id")
	if len(packID) > 64 || len(monitorID) > 64 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	var res store.PackResult
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedDevice(r, tx, auth.PermScriptsRead, id); err != nil {
			return err
		}
		var err error
		res, err = store.GetDevicePackResult(ctx, tx, id, packID, monitorID)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack_id": res.PackID, "monitor_id": res.MonitorID, "finished_at": res.FinishedAt,
		"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr, "truncated": res.Truncated,
	})
}

// packAgentStatus says whether the device's agent runs what a pack needs
// from it: "delivered", "not_delivered" (nothing for this OS, or the
// agent has not fetched since the pack changed) or "not_fetched" (the
// agent never fetched a bundle: too old). nil for packs that need
// nothing from the agent.
func packAgentStatus(p *packs.Pack, bundle *store.PackBundle, os string) (*string, *string) {
	if !packs.NeedsAgent(p) {
		return nil, nil
	}
	str := func(s string) *string { return &s }
	if bundle == nil {
		return str("not_fetched"), str(agentTooOldReason)
	}
	if bp, ok := bundle.Packs[p.ID]; ok && bp.Digest == p.Digest() {
		return str("delivered"), nil
	}
	return str("not_delivered"), str(fmt.Sprintf("Not in the bundle the agent fetched at %s: the pack has no probe or "+
		"script for %s, or it changed since (the agent fetches every few minutes).",
		bundle.FetchedAt.UTC().Format(time.RFC3339), os))
}

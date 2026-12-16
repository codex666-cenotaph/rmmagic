// Package packrun runs the agent side of monitoring packs (docs/PACKS.md,
// "Agent phase"): it verifies and keeps the signed pack bundle the server
// delivers, evaluates each pack's detection probes, and runs the pack's
// script monitors on their own schedule while detection is positive. It
// parses nothing beyond size limits: results (raw stdout, exit code,
// times) go to a Sink, which uploads them; the server judges them.
//
// Scripts run as the agent (root / SYSTEM), so nothing runs that is not
// in a bundle signed with the pinned command key for this device and
// newer than the last one accepted (shared/packbundle). A bundle that
// fails verification is refused and the last valid one keeps running; a
// pack the server stops delivering is dropped at once, and an expired
// bundle stops everything.
package packrun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

const (
	// DetectInterval is how often detection re-runs (also right after a
	// new bundle is applied).
	DetectInterval = 10 * time.Minute
	// scriptProbeCacheFor: script probes start an interpreter, so their
	// result is reused for this long (per pack digest).
	scriptProbeCacheFor = 30 * time.Minute
	// MaxStdout / MaxStderr bound what a run reports (the server refuses
	// larger stdout as a failed run).
	MaxStdout = 64 << 10
	MaxStderr = 8 << 10
)

// DetectionReport is the result of one agent-side probe.
type DetectionReport struct {
	PackID string `json:"pack_id"`
	Digest string `json:"digest"`
	Index  int    `json:"index"`
	State  string `json:"state"` // positive, negative, unknown
	Reason string `json:"reason"`
}

// MonitorReport is one script monitor run, unparsed.
type MonitorReport struct {
	PackID     string    `json:"pack_id"`
	Digest     string    `json:"digest"`
	MonitorID  string    `json:"monitor_id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	ExitCode   *int      `json:"exit_code"`
	TimedOut   bool      `json:"timed_out"`
	Error      string    `json:"error,omitempty"`
	Stdout     string    `json:"stdout"`
	Stderr     string    `json:"stderr,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
}

// Sink receives results (the uploader). Calls must not block long.
type Sink interface {
	Detections(packID string, reports []DetectionReport)
	Monitor(MonitorReport)
}

// Runner holds the current bundle and runs it. Configure the exported
// fields, then call Load (optional) and Run.
type Runner struct {
	Log      *slog.Logger
	StateDir string // where the verified bundle is kept; "" = not persisted
	DeviceID string
	// PinnedKey returns the pinned command key, nil when none is pinned
	// (bundles are then refused).
	PinnedKey func() *hybridsig.PublicKey
	// Software returns what software discovery found installed, for
	// software probes; nil or ran=false makes them unknown.
	Software func() (installed map[string]bool, ran bool)
	Env      discovery.Env
	// Exec runs a script (agentexec.Run; replaced in tests).
	Exec func(ctx context.Context, o agentexec.Options) agentexec.Result
	Sink Sink
	// MaxConcurrent bounds scripts running at once (default 2 on
	// Windows, where each run starts PowerShell, else 4).
	MaxConcurrent int
	Now           func() time.Time
	GOOS          string

	// unit is the length of one interval_s/timeout_s second (tests
	// shrink it); detectEvery the detection period.
	unit        time.Duration
	detectEvery time.Duration

	mu          sync.Mutex
	payload     *packbundle.Payload
	lastIssued  int64
	packs       map[string]*packState
	lastRun     map[string]time.Time
	scriptProbe map[string]cachedProbe
	expiredLog  bool
	running     bool
	runCtx      context.Context
	wake        chan struct{}
	resumeCh    chan struct{} // closed and replaced by Resume (broadcast)
	sem         chan struct{}
	initOnce    sync.Once
}

type packState struct {
	pack    packbundle.Pack
	outcome discovery.Outcome
	probes  map[int]discovery.ProbeResult
	// cancel stops the pack's monitors; nil while they do not run.
	cancel context.CancelFunc
}

type cachedProbe struct {
	res discovery.ProbeResult
	at  time.Time
}

func (r *Runner) init() {
	r.initOnce.Do(func() {
		if r.Now == nil {
			r.Now = time.Now
		}
		if r.Exec == nil {
			r.Exec = agentexec.Run
		}
		if r.GOOS == "" {
			r.GOOS = runtime.GOOS
		}
		if r.MaxConcurrent <= 0 {
			r.MaxConcurrent = 4
			if r.GOOS == "windows" {
				r.MaxConcurrent = 2
			}
		}
		if r.unit == 0 {
			r.unit = time.Second
		}
		if r.detectEvery == 0 {
			r.detectEvery = DetectInterval
		}
		if r.Log == nil {
			r.Log = slog.Default()
		}
		r.packs = map[string]*packState{}
		r.lastRun = map[string]time.Time{}
		r.scriptProbe = map[string]cachedProbe{}
		r.wake = make(chan struct{}, 1)
		r.resumeCh = make(chan struct{})
		r.sem = make(chan struct{}, r.MaxConcurrent)
	})
}

func (r *Runner) key() *hybridsig.PublicKey {
	if r.PinnedKey == nil {
		return nil
	}
	return r.PinnedKey()
}

// Accept verifies a bundle from the server and, if it is valid, stores
// it and makes it the running one. On error nothing changes: the last
// valid bundle keeps running.
func (r *Runner) Accept(env packbundle.Envelope) error {
	r.init()
	r.mu.Lock()
	last := r.lastIssued
	r.mu.Unlock()
	p, err := packbundle.Open(env, r.key(), r.DeviceID, last, r.Now())
	if err != nil {
		return err
	}
	if err := r.save(env, p.IssuedAtMs); err != nil {
		// Still run it: a restart then falls back to the previous stored
		// bundle, which expires on its own.
		r.Log.Error("monitoring packs: cannot store the bundle", "error", err)
	}
	r.apply(&p)
	return nil
}

// Load restores the stored bundle after a restart. It is verified again
// against the pinned key; an invalid or expired one is not run (the
// server's next bundle replaces it).
func (r *Runner) Load() error {
	r.init()
	st, err := r.load()
	if err != nil || st == nil {
		return err
	}
	r.mu.Lock()
	r.lastIssued = max(r.lastIssued, st.LastIssuedMs)
	r.mu.Unlock()
	p, err := packbundle.Reopen(st.Envelope, r.key(), r.DeviceID, st.LastIssuedMs, r.Now())
	if err != nil {
		return fmt.Errorf("stored pack bundle not used: %w", err)
	}
	r.apply(&p)
	return nil
}

// apply makes p the running bundle (nil = none): packs it no longer
// contains, or contains at another digest, stop at once.
func (r *Runner) apply(p *packbundle.Payload) {
	r.mu.Lock()
	r.payload = p
	if p != nil {
		r.lastIssued = max(r.lastIssued, p.IssuedAtMs)
		r.expiredLog = false
	}
	keep := map[string]packbundle.Pack{}
	if p != nil {
		for _, pk := range p.Packs {
			keep[pk.PackID] = pk
		}
	}
	for id, ps := range r.packs {
		if np, ok := keep[id]; ok && np.Digest == ps.pack.Digest && samePack(np, ps.pack) {
			continue
		}
		if ps.cancel != nil {
			ps.cancel()
		}
		delete(r.packs, id)
		r.Log.Info("monitoring pack dropped", "pack_id", id, "digest", ps.pack.Digest)
	}
	for id, pk := range keep {
		if _, ok := r.packs[id]; !ok {
			r.packs[id] = &packState{pack: pk, outcome: discovery.Unknown}
			r.Log.Info("monitoring pack received", "pack_id", id, "version", pk.Version, "digest", pk.Digest,
				"monitors", len(pk.Monitors))
		}
	}
	r.mu.Unlock()
	r.Wake()
}

// samePack: the server may change what it delivers of a pack without a
// digest change (another enabled rule set changes the monitors in use).
func samePack(a, b packbundle.Pack) bool {
	if len(a.Monitors) != len(b.Monitors) || len(a.Probes) != len(b.Probes) || len(a.TagProbes) != len(b.TagProbes) {
		return false
	}
	for i := range a.Monitors {
		if a.Monitors[i] != b.Monitors[i] {
			return false
		}
	}
	return true
}

// Wake makes Run re-evaluate detection now.
func (r *Runner) Wake() {
	r.init()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Resume is called when the agent is back after being away (reconnect,
// resume from sleep): detection runs now, and every monitor whose
// interval has passed by the wall clock runs once soon (a short delay
// plus jitter); monitors that are not due keep their schedule. Missed
// runs are not caught up.
func (r *Runner) Resume() {
	r.init()
	r.mu.Lock()
	close(r.resumeCh)
	r.resumeCh = make(chan struct{})
	r.mu.Unlock()
	r.Wake()
}

func (r *Runner) resumeSignal() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resumeCh
}

// resumeDelay is a monitor's next delay after a Resume: soon (2 s plus
// jitter of up to 30 s) when its interval has passed since its last
// start by the wall clock (timers, on the monotonic clock, do not count
// suspended time), else the rest of the interval.
func (r *Runner) resumeDelay(key string, interval time.Duration) time.Duration {
	soon := 2*r.unit + jitter(min(interval, 30*r.unit))
	r.mu.Lock()
	last, ok := r.lastRun[key]
	r.mu.Unlock()
	if !ok {
		return soon
	}
	elapsed := r.Now().Round(0).Sub(last.Round(0))
	if elapsed >= interval {
		return soon
	}
	return interval - elapsed
}

// Run evaluates detection every DetectInterval (and on Wake) and starts
// or stops each pack's monitors accordingly, until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	r.init()
	r.mu.Lock()
	r.runCtx, r.running = ctx, true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		for _, ps := range r.packs {
			if ps.cancel != nil {
				ps.cancel()
				ps.cancel = nil
			}
		}
		r.running = false
		r.mu.Unlock()
	}()
	for {
		r.Detect(ctx)
		t := time.NewTimer(r.detectEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-r.wake:
			t.Stop()
		}
	}
}

// Detect evaluates every pack's detection once, reports the agent-side
// probe results and starts / stops monitors. Returns the outcomes.
func (r *Runner) Detect(ctx context.Context) map[string]discovery.Outcome {
	r.init()
	r.mu.Lock()
	if r.payload != nil && !r.Now().Before(time.UnixMilli(r.payload.ExpiresAtMs)) {
		if !r.expiredLog {
			r.Log.Warn("monitoring pack bundle expired (no fresh bundle from the server); pack monitors stopped")
			r.expiredLog = true
		}
		r.mu.Unlock()
		r.apply(nil)
		r.mu.Lock()
	}
	todo := make([]packbundle.Pack, 0, len(r.packs))
	for _, ps := range r.packs {
		todo = append(todo, ps.pack)
	}
	r.mu.Unlock()
	sort.Slice(todo, func(i, j int) bool { return todo[i].PackID < todo[j].PackID })

	checker := discovery.NewChecker(r.Env)
	out := map[string]discovery.Outcome{}
	for _, pk := range todo {
		if ctx.Err() != nil {
			return out
		}
		results := map[int]discovery.ProbeResult{}
		var reports []DetectionReport
		for _, pr := range pk.Probes {
			res := r.probe(ctx, checker, pk, pr)
			results[pr.Index] = res
			if packbundle.AgentSide(pr.Type) {
				reports = append(reports, DetectionReport{PackID: pk.PackID, Digest: pk.Digest, Index: pr.Index,
					State: res.Outcome.String(), Reason: res.Detail})
			}
		}
		outcome := Combine(pk.Match, pk.Probes, results)
		out[pk.PackID] = outcome
		// Tag probes are reported for the server's automatic tags only:
		// never combined with the detection, never starting monitors.
		for _, pr := range pk.TagProbes {
			if !packbundle.AgentSide(pr.Type) {
				continue
			}
			res := r.probe(ctx, checker, pk, pr)
			results[pr.Index] = res
			reports = append(reports, DetectionReport{PackID: pk.PackID, Digest: pk.Digest, Index: pr.Index,
				State: res.Outcome.String(), Reason: res.Detail})
		}
		if r.Sink != nil && len(reports) > 0 {
			r.Sink.Detections(pk.PackID, reports)
		}
		r.setOutcome(pk, outcome, results)
	}
	return out
}

// Combine is the server's three-valued detection logic: "any" is positive
// if one probe is, else unknown if one is, else negative; "all" is
// negative if one probe is, else unknown if one is, else positive.
func Combine(match string, probes []packbundle.Probe, results map[int]discovery.ProbeResult) discovery.Outcome {
	all := match == "all"
	sawUnknown := false
	for _, pr := range probes {
		switch o := results[pr.Index].Outcome; {
		case o == discovery.Positive && !all:
			return discovery.Positive
		case o == discovery.Negative && all:
			return discovery.Negative
		case o == discovery.Unknown:
			sawUnknown = true
		}
	}
	switch {
	case sawUnknown:
		return discovery.Unknown
	case all:
		return discovery.Positive
	}
	return discovery.Negative
}

// setOutcome stores a pack's detection and starts its monitors when it
// is positive, stops them otherwise. Ignored if the pack was replaced
// meanwhile.
func (r *Runner) setOutcome(pk packbundle.Pack, outcome discovery.Outcome, probes map[int]discovery.ProbeResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.packs[pk.PackID]
	if !ok || ps.pack.Digest != pk.Digest {
		return
	}
	if ps.outcome != outcome {
		r.Log.Info("monitoring pack detection", "pack_id", pk.PackID, "detection", outcome.String())
	}
	ps.outcome, ps.probes = outcome, probes
	switch {
	case outcome == discovery.Positive && ps.cancel == nil && r.running && len(ps.pack.Monitors) > 0:
		mctx, cancel := context.WithCancel(r.runCtx)
		ps.cancel = cancel
		for _, m := range ps.pack.Monitors {
			go r.monitorLoop(mctx, ps.pack, m)
		}
	case outcome != discovery.Positive && ps.cancel != nil:
		ps.cancel()
		ps.cancel = nil
		r.Log.Info("monitoring pack monitors stopped (detection not positive)", "pack_id", pk.PackID)
	}
}

// probe evaluates one probe on this host.
func (r *Runner) probe(ctx context.Context, c *discovery.Checker, pk packbundle.Pack, pr packbundle.Probe) discovery.ProbeResult {
	pos := func(s string) discovery.ProbeResult {
		return discovery.ProbeResult{Outcome: discovery.Positive, Detail: s}
	}
	neg := func(s string) discovery.ProbeResult {
		return discovery.ProbeResult{Outcome: discovery.Negative, Detail: s}
	}
	unk := func(s string) discovery.ProbeResult {
		return discovery.ProbeResult{Outcome: discovery.Unknown, Detail: s}
	}
	switch pr.Type {
	case packbundle.ProbeAlways:
		return pos("always")
	case packbundle.ProbeOS:
		if slices.Contains(pr.OS, r.GOOS) {
			return pos("os " + r.GOOS)
		}
		return neg("os " + r.GOOS)
	case packbundle.ProbeBMC:
		return unk("BMC is judged by the server")
	case packbundle.ProbeSoftware:
		if r.Software == nil {
			return unk("software discovery unavailable")
		}
		inst, ran := r.Software()
		switch {
		case inst[pr.Name]:
			return pos("software " + pr.Name + " installed")
		case !ran:
			return unk("software discovery has not run yet")
		}
		return neg("software " + pr.Name + " not installed")
	case packbundle.ProbeScript:
		return r.scriptProbeResult(ctx, pk, pr)
	}
	var dp discovery.Probe
	switch pr.Type {
	case packbundle.ProbeFile:
		dp = discovery.Probe{Type: discovery.ProbeFile, Target: pr.Path}
	case packbundle.ProbeProcess:
		dp = discovery.Probe{Type: discovery.ProbeProcess, Target: pr.Name}
	case packbundle.ProbeService:
		dp = discovery.Probe{Type: discovery.ProbeService, Target: pr.Name}
	case packbundle.ProbeRegistry:
		dp = discovery.Probe{Type: discovery.ProbeRegistry, Target: pr.Key, Value: pr.Value, Match: pr.Match}
	default:
		return unk("unknown probe type " + pr.Type)
	}
	if err := dp.Validate(); err != nil {
		return unk(err.Error())
	}
	return c.Check(ctx, dp)
}

// scriptProbeResult runs a script probe (exit 0 = positive), reusing a
// recent result for the same pack digest.
func (r *Runner) scriptProbeResult(ctx context.Context, pk packbundle.Pack, pr packbundle.Probe) discovery.ProbeResult {
	if pr.Script == nil {
		return discovery.ProbeResult{Outcome: discovery.Negative, Detail: "no detection script for " + r.GOOS}
	}
	key := fmt.Sprintf("%s@%s#%d", pk.PackID, pk.Digest, pr.Index)
	r.mu.Lock()
	c, ok := r.scriptProbe[key]
	r.mu.Unlock()
	if ok && r.Now().Sub(c.at) < scriptProbeCacheFor {
		return c.res
	}
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return discovery.ProbeResult{Outcome: discovery.Unknown, Detail: "cancelled"}
	}
	res := r.Exec(ctx, agentexec.Options{Spec: agentexec.ScriptSpec{Language: pr.Script.Language, Body: pr.Script.Body},
		Timeout: packbundle.ScriptProbeTimeout, OutputCap: 4 << 10, Separate: true})
	<-r.sem
	var out discovery.ProbeResult
	switch {
	case errors.Is(res.Err, context.DeadlineExceeded):
		out = discovery.ProbeResult{Outcome: discovery.Unknown, Detail: "detection script timed out"}
	case res.Err != nil:
		out = discovery.ProbeResult{Outcome: discovery.Unknown, Detail: "detection script could not run: " + res.Err.Error()}
	case res.ExitCode == 0:
		out = discovery.ProbeResult{Outcome: discovery.Positive, Detail: "detection script exited 0"}
	default:
		out = discovery.ProbeResult{Outcome: discovery.Negative, Detail: fmt.Sprintf("detection script exited %d", res.ExitCode)}
	}
	if ctx.Err() == nil {
		r.mu.Lock()
		r.scriptProbe[key] = cachedProbe{res: out, at: r.Now()}
		r.mu.Unlock()
	}
	return out
}

// monitorLoop runs one script monitor until ctx is cancelled (pack
// dropped, detection no longer positive, agent stopping). Runs never
// overlap (one goroutine per monitor, sequential), never start sooner
// than interval_s after the previous start (also across a stop/start),
// and wait for a slot of the shared concurrency limit.
func (r *Runner) monitorLoop(ctx context.Context, pk packbundle.Pack, m packbundle.Monitor) {
	key := pk.PackID + "@" + pk.Digest + "/" + m.MonitorID
	interval := time.Duration(m.IntervalS) * r.unit
	delay := 5*r.unit + jitter(min(interval, 60*r.unit))
	r.mu.Lock()
	if last, ok := r.lastRun[key]; ok {
		if d := last.Add(interval).Sub(r.Now()); d > delay {
			delay = d
		}
	}
	r.mu.Unlock()
	for {
		t := time.NewTimer(delay)
		resumed := r.resumeSignal()
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-resumed:
			t.Stop()
			delay = r.resumeDelay(key, interval)
			continue
		}
		select {
		case r.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		started := r.Now()
		r.mu.Lock()
		r.lastRun[key] = started
		r.mu.Unlock()
		res := r.Exec(ctx, agentexec.Options{
			Spec:    agentexec.ScriptSpec{Language: m.Script.Language, Body: m.Script.Body},
			Timeout: time.Duration(m.TimeoutS) * r.unit, OutputCap: MaxStdout, Separate: true})
		<-r.sem
		if ctx.Err() != nil {
			return // stopped while running: the result is not wanted
		}
		if r.Sink != nil {
			r.Sink.Monitor(report(pk, m, started, res))
		}
		// Counted from the end of the run: at least interval_s apart.
		delay = interval + jitter(interval/10)
	}
}

func report(pk packbundle.Pack, m packbundle.Monitor, started time.Time, res agentexec.Result) MonitorReport {
	rep := MonitorReport{PackID: pk.PackID, Digest: pk.Digest, MonitorID: m.MonitorID,
		StartedAt: started.UTC(), FinishedAt: res.FinishedAt.UTC(), Stdout: string(res.Output), Truncated: res.Truncated}
	if res.StartedAt.IsZero() {
		rep.FinishedAt = time.Now().UTC()
	} else {
		rep.StartedAt = res.StartedAt.UTC()
	}
	stderr := res.Stderr
	if len(stderr) > MaxStderr {
		stderr = stderr[:MaxStderr]
	}
	rep.Stderr = string(stderr)
	switch {
	case errors.Is(res.Err, context.DeadlineExceeded):
		rep.TimedOut = true
	case res.Err != nil:
		rep.Error = res.Err.Error()
	default:
		code := res.ExitCode
		rep.ExitCode = &code
	}
	return rep
}

func jitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(max)))
}

// PackStatus describes one delivered pack (CLI diagnostics).
type PackStatus struct {
	PackID    string                `json:"pack_id"`
	Name      string                `json:"name"`
	Version   string                `json:"version"`
	Digest    string                `json:"digest"`
	Detection string                `json:"detection"`
	Probes    []ProbeStatus         `json:"probes"`
	Monitors  []MonitorStatusReport `json:"monitors"`
}

// ProbeStatus is one probe's last result.
type ProbeStatus struct {
	Index  int    `json:"index"`
	Type   string `json:"type"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	// Tag: a probe of an automatic-tag condition (not part of detection).
	Tag bool `json:"tag,omitempty"`
}

// MonitorStatusReport is one monitor's schedule.
type MonitorStatusReport struct {
	MonitorID string     `json:"monitor_id"`
	IntervalS int        `json:"interval_s"`
	TimeoutS  int        `json:"timeout_s"`
	Language  string     `json:"language"`
	Running   bool       `json:"scheduled"`
	LastRun   *time.Time `json:"last_run,omitempty"`
}

// Status returns the delivered packs and their last detection.
func (r *Runner) Status() (issued, expires *time.Time, packs []PackStatus) {
	r.init()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.payload != nil {
		i, e := time.UnixMilli(r.payload.IssuedAtMs).UTC(), time.UnixMilli(r.payload.ExpiresAtMs).UTC()
		issued, expires = &i, &e
	}
	for _, ps := range r.packs {
		st := PackStatus{PackID: ps.pack.PackID, Name: ps.pack.Name, Version: ps.pack.Version, Digest: ps.pack.Digest,
			Detection: ps.outcome.String()}
		for _, pr := range append(slices.Clone(ps.pack.Probes), ps.pack.TagProbes...) {
			res, ok := ps.probes[pr.Index]
			state := res.Outcome.String()
			if !ok {
				state = "pending"
			}
			st.Probes = append(st.Probes, ProbeStatus{Index: pr.Index, Type: pr.Type, State: state, Reason: res.Detail,
				Tag: pr.Index >= packbundle.TagProbeMin})
		}
		for _, m := range ps.pack.Monitors {
			ms := MonitorStatusReport{MonitorID: m.MonitorID, IntervalS: m.IntervalS, TimeoutS: m.TimeoutS,
				Language: m.Script.Language, Running: ps.cancel != nil}
			if t, ok := r.lastRun[ps.pack.PackID+"@"+ps.pack.Digest+"/"+m.MonitorID]; ok {
				ms.LastRun = &t
			}
			st.Monitors = append(st.Monitors, ms)
		}
		packs = append(packs, st)
	}
	sort.Slice(packs, func(i, j int) bool { return packs[i].PackID < packs[j].PackID })
	return issued, expires, packs
}

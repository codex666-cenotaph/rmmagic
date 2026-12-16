package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const (
	// statsWindow is the lookback for threshold evaluation (CPU is
	// averaged over it, memory/disk use the latest sample in it).
	statsWindow = 10 * time.Minute
	// servicesFreshFor bounds how old a service-state snapshot may be
	// and still be evaluated.
	servicesFreshFor = 5 * time.Minute
	// monitorsFreshFor bounds how old a discovered-software monitor
	// snapshot may be and still be evaluated (agents send every minute).
	monitorsFreshFor = 5 * time.Minute
	// packDetectionsFreshFor bounds how old an agent-side detection probe
	// result may be (agents re-run detection every 10 minutes).
	packDetectionsFreshFor = time.Hour
	// deliveryBatch is the max notifications sent per tenant per tick.
	deliveryBatch = 50
)

// evaluateAlerts runs one monitoring-pack pass for a tenant
// (docs/PACKS.md, "Worker algorithm"): per device, merge the assignments
// that apply, evaluate the effective packs, fire / escalate / resolve
// alerts, and store the health tree and rule states — all in one
// transaction so alert state and its outbox entries commit together.
func (w *Worker) evaluateAlerts(ctx context.Context, tenantID uuid.UUID) error {
	now := time.Now()
	return w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if n, err := store.ResolveAlertsForDecommissioned(ctx, tx); err != nil {
			return err
		} else if n > 0 {
			w.Log.Info("resolved alerts on decommissioned devices", "tenant_id", tenantID, "count", n)
		}
		if err := store.DeletePackStateForInactive(ctx, tx); err != nil {
			return err
		}

		set, err := store.LoadPackSet(ctx, tx)
		if err != nil {
			return err
		}
		for id, msg := range set.Invalid {
			w.Log.Error("imported pack does not parse; skipping", "tenant_id", tenantID, "pack_id", id, "error", msg)
		}
		assignments, err := store.ListPackAssignments(ctx, tx, "")
		if err != nil {
			return err
		}
		devices, err := store.CollectEvalDevices(ctx, tx, statsWindow)
		if err != nil {
			return err
		}
		firingByDevice, err := store.ListFiringAlerts(ctx, tx)
		if err != nil {
			return err
		}
		ruleStates, err := store.ListRuleStates(ctx, tx)
		if err != nil {
			return err
		}
		agentDets, agentResults, err := store.ListPackAgentData(ctx, tx)
		if err != nil {
			return err
		}
		settings, err := store.GetPackSettings(ctx, tx)
		if err != nil {
			return err
		}
		var grants map[uuid.UUID][]store.TagGrant
		var suppressed map[uuid.UUID]map[string]bool
		if settings.AutoTagging {
			if grants, err = store.ListTagGrants(ctx, tx); err != nil {
				return err
			}
			if suppressed, err = store.ListTagSuppressions(ctx, tx); err != nil {
				return err
			}
		}
		healthStates, err := store.ListPackHealthStates(ctx, tx)
		if err != nil {
			return err
		}

		digests := usableDigests(set.Usable)
		// Value history is sampled at most every packs.SampleEvery per
		// tenant (the store also refuses samples closer than that).
		sample, sampled := w.valueSampleDue(tenantID, now), false
		for _, dev := range devices {
			st := evalState(now, dev)
			st.Detections, st.ScriptResults = agentState(now, digests, agentDets[dev.DeviceID], agentResults[dev.DeviceID])
			if settings.AutoTagging {
				// Tags first: a tag applied now already selects the
				// device's tag-scoped assignments in this pass.
				tags, err := w.autoTag(ctx, tx, tenantID, now, set.Usable, dev, st, grants[dev.DeviceID], suppressed[dev.DeviceID])
				if err != nil {
					return err
				}
				dev.Tags = tags
			}
			eff := packs.Merge(set.Usable, scopedAssignments(w.Log, assignments, dev))
			res := packs.Evaluate(now, eff, st)
			if err := w.applyFindings(ctx, tx, tenantID, dev, eff, res, firingByDevice[dev.DeviceID]); err != nil {
				return err
			}
			view := deviceView(now, dev, eff, res, healthStates[dev.DeviceID])
			if err := storeDeviceHealth(ctx, tx, tenantID, dev.DeviceID, now, view, ruleStates[dev.DeviceID]); err != nil {
				return err
			}
			if err := storeAway(ctx, tx, tenantID, dev.DeviceID, now, view, healthStates[dev.DeviceID]); err != nil {
				return err
			}
			if err := w.storeHistory(ctx, tx, tenantID, dev.DeviceID, now, view.Rules, ruleStates[dev.DeviceID]); err != nil {
				return err
			}
			if sample {
				samples := packs.HistorySamples(now, eff, st, res.Detections)
				if err := store.UpsertValueSamples(ctx, tx, tenantID, dev.DeviceID, now, samples); err != nil {
					return err
				}
				sampled = sampled || len(samples) > 0
			}
		}
		if sampled {
			w.lastValueSample.Store(tenantID, now)
		}
		return nil
	})
}

// applyFindings opens alerts for new findings, updates the severity of
// open ones that changed level, and resolves open alerts whose condition
// was assessed and no longer holds.
func (w *Worker) applyFindings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, dev store.EvalDevice,
	eff packs.Effective, res packs.Result, firing []store.FiringAlert) error {
	firingByKey := map[string]store.FiringAlert{}
	for _, a := range firing {
		firingByKey[a.DedupKey] = a
	}
	open := map[string]bool{}
	for _, f := range res.Findings {
		if open[f.DedupKey] {
			continue // one alert per condition
		}
		open[f.DedupKey] = true
		details, _ := json.Marshal(f.Details)
		if a, ok := firingByKey[f.DedupKey]; ok {
			if a.Severity == string(f.Severity) {
				continue
			}
			// A threshold rule moved between warning and critical: the
			// alert stays the same condition, so it is updated in place
			// and its channels hear about the change.
			if err := store.UpdateAlertSeverity(ctx, tx, a.ID, string(f.Severity), f.Message, details); err != nil {
				return err
			}
			if err := store.EnqueueDeliveries(ctx, tx, tenantID, a.ID, a.ChannelIDs, eventSeverityChanged); err != nil {
				return err
			}
			w.Log.Info("alert severity changed", "tenant_id", tenantID, "alert_id", a.ID,
				"from", a.Severity, "to", f.Severity, "message", f.Message)
			continue
		}
		assignmentID := f.AssignmentID
		alertID, inserted, err := store.OpenAlert(ctx, tx, tenantID, dev.DeviceID, store.NewAlert{
			RuleType: store.RuleTypePack, PackID: f.PackID, RuleID: f.RuleID, Instance: f.Instance,
			AssignmentID: &assignmentID, DedupKey: f.DedupKey, Severity: string(f.Severity),
			Message: f.Message, Details: details, ChannelIDs: f.ChannelIDs,
		})
		if err != nil {
			return err
		}
		if inserted {
			if err := store.EnqueueDeliveries(ctx, tx, tenantID, alertID, f.ChannelIDs, eventFired); err != nil {
				return err
			}
			w.Log.Info("alert fired", "tenant_id", tenantID, "device_id", dev.DeviceID,
				"rule", packs.RuleKey(f.PackID, f.RuleID), "message", f.Message)
		}
	}

	for _, a := range firing {
		if open[a.DedupKey] {
			continue
		}
		// System monitors (the cluster floating IP) open and resolve
		// their own alerts; no pack configures them.
		if a.RuleType != store.RuleTypePack {
			continue
		}
		switch {
		case !eff.Configured(a.PackID, a.RuleID):
			// The pack was unassigned, the rule disabled or the pack
			// deleted: the condition can no longer be tracked, so close
			// the alert without claiming it cleared.
			if err := store.ResolveAlert(ctx, tx, a.ID); err != nil {
				return err
			}
			w.Log.Info("alert resolved (rule removed)", "tenant_id", tenantID, "alert_id", a.ID)
		case packs.Resolvable(res.Evaluated, a.PackID, a.RuleID, a.DedupKey):
			if err := store.ResolveAlert(ctx, tx, a.ID); err != nil {
				return err
			}
			if err := store.EnqueueDeliveries(ctx, tx, tenantID, a.ID, a.ChannelIDs, eventResolved); err != nil {
				return err
			}
			w.Log.Info("alert resolved", "tenant_id", tenantID, "alert_id", a.ID,
				"rule", packs.RuleKey(a.PackID, a.RuleID))
		}
		// Rule configured but not assessed (stale data): leave open.
	}
	return nil
}

// healthView is what is stored and shown for a device: the evaluated
// result, or for an away device its last known tree (packs.KeepTree).
type healthView struct {
	Tree       packs.Node
	Rules      []packs.RuleResult
	Detections json.RawMessage
	// AwaySince is set while the device is away (the time it was last
	// seen before it went); BackAt while it is back but its fresh data
	// has not arrived yet; TreeAsOf is when the shown tree was computed.
	AwaySince *time.Time
	BackAt    *time.Time
	TreeAsOf  time.Time
}

// backRefreshFor bounds how long a device that reconnected keeps its
// kept tree while waiting for fresh stats (agents send them right after
// connecting; older ones within a minute).
const backRefreshFor = 3 * time.Minute

// deviceView decides what to store for a device. An away device
// (packs.Away: silent and not running the offline rule) keeps its last
// known tree with the Agent pack's node evaluated live, so its other
// rules neither turn unknown nor record a change while it is away. When
// it reconnects, the kept tree stays until stats newer than its
// departure arrive (at most backRefreshFor), so the return does not
// record a spurious "unknown" either.
func deviceView(now time.Time, dev store.EvalDevice, eff packs.Effective, res packs.Result, prev store.PackHealthState) healthView {
	dets, _ := json.Marshal(res.Detections)
	view := healthView{Tree: res.Tree, Rules: res.Rules, Detections: dets, TreeAsOf: now}
	switch {
	case packs.Away(now, dev.LastSeenAt, eff):
		since := *dev.LastSeenAt
		if prev.AwaySince != nil && prev.BackAt == nil {
			since = *prev.AwaySince
		}
		view.AwaySince = &since
	case prev.AwaySince != nil && !eff.Configured(packs.CoreAgent, packs.RuleOffline):
		back := now
		if prev.BackAt != nil {
			back = *prev.BackAt
		}
		fresh := dev.StatsAt != nil && dev.StatsAt.After(*prev.AwaySince)
		if fresh || now.Sub(back) >= backRefreshFor {
			return view
		}
		since := *prev.AwaySince
		view.AwaySince, view.BackAt = &since, &back
	default:
		return view
	}
	if len(prev.Tree) == 0 {
		return view // never evaluated: nothing to keep
	}
	var old packs.Node
	if json.Unmarshal(prev.Tree, &old) != nil {
		return view
	}
	view.Tree, view.Rules = packs.KeepTree(old, res, eff)
	if len(prev.Detections) > 0 {
		view.Detections = prev.Detections
	}
	// The kept tree reflects data no newer than the moment the device
	// was last seen, even when it was computed a little later.
	view.TreeAsOf = prev.EvaluatedAt
	if view.AwaySince.Before(view.TreeAsOf) {
		view.TreeAsOf = *view.AwaySince
	}
	if prev.AwaySince != nil && prev.TreeAsOf != nil {
		view.TreeAsOf = *prev.TreeAsOf
	}
	return view
}

// storeAway records the away state and the device's offline periods: a
// period opens at the time the device was last seen and closes at the
// pass that sees it back.
func storeAway(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, now time.Time, view healthView, prev store.PackHealthState) error {
	asOf := view.TreeAsOf
	if err := store.SetPackHealthAway(ctx, tx, deviceID, view.AwaySince, view.BackAt, &asOf); err != nil {
		return err
	}
	wasAway := prev.AwaySince != nil && prev.BackAt == nil
	isAway := view.AwaySince != nil && view.BackAt == nil
	switch {
	case isAway && !wasAway:
		return store.OpenAwayPeriod(ctx, tx, tenantID, deviceID, *view.AwaySince)
	case !isAway && wasAway:
		end := now
		if view.BackAt != nil {
			end = *view.BackAt
		}
		return store.CloseAwayPeriod(ctx, tx, deviceID, end)
	}
	return nil
}

// storeDeviceHealth writes the device's health tree (every pass, so
// evaluated_at is current) and syncs its rule states.
func storeDeviceHealth(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, now time.Time,
	view healthView, existing map[store.RuleStateKey]store.RuleState) error {
	tree, err := json.Marshal(view.Tree)
	if err != nil {
		return err
	}
	if err := store.UpsertDevicePackHealth(ctx, tx, tenantID, deviceID, string(view.Tree.State), tree, view.Detections, now); err != nil {
		return err
	}
	rows := make([]store.RuleState, 0, len(view.Rules))
	for _, r := range view.Rules {
		row := store.RuleState{PackID: r.PackID, RuleID: r.RuleID, Instance: r.Instance, State: string(r.State),
			Message: r.Message, Evaluated: r.Evaluated}
		if r.Value != nil {
			row.Value, _ = json.Marshal(r.Value)
		}
		if r.AssignmentID != uuid.Nil {
			id := r.AssignmentID
			row.AssignmentID = &id
		}
		rows = append(rows, row)
	}
	return store.SyncDeviceRuleStates(ctx, tx, tenantID, deviceID, existing, rows)
}

// storeHistory records the device's rule state changes for reports
// (docs/PACKS.md "History"): existing holds the states stored before this
// pass. Only results of assigned, detected packs exist, so nothing else
// is recorded.
func (w *Worker) storeHistory(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, now time.Time,
	results []packs.RuleResult, existing map[store.RuleStateKey]store.RuleState) error {
	old := make(map[packs.ResultKey]string, len(existing))
	for k, r := range existing {
		old[packs.ResultKey{PackID: k.PackID, RuleID: k.RuleID, Instance: k.Instance}] = r.State
	}
	trans, dropped := packs.RuleTransitions(old, results)
	if dropped > 0 {
		w.Log.Warn("pack history: too many state changes in one pass; some not recorded",
			"tenant_id", tenantID, "device_id", deviceID, "dropped", dropped)
	}
	return store.InsertRuleTransitions(ctx, tx, tenantID, deviceID, now, trans)
}

// valueSampleDue reports whether this pass samples value history for the
// tenant: at most every packs.SampleEvery after a pass that recorded
// samples (the pass marks it when its transaction ran through).
func (w *Worker) valueSampleDue(tenantID uuid.UUID, now time.Time) bool {
	last, ok := w.lastValueSample.Load(tenantID)
	return !ok || now.Sub(last.(time.Time)) >= packs.SampleEvery-10*time.Second
}

// scopedAssignments keeps the enabled assignments whose scope covers the
// device and decodes their overrides. Assignments whose overrides do not
// decode are skipped (they were validated at write time; this guards old
// rows).
func scopedAssignments(log interface{ Error(string, ...any) }, all []store.PackAssignment, dev store.EvalDevice) []packs.ScopedAssignment {
	scope := store.DeviceScope{DeviceID: dev.DeviceID, SiteID: dev.SiteID, CustomerID: dev.CustomerID, Tags: dev.Tags}
	var out []packs.ScopedAssignment
	for _, a := range all {
		if !a.Enabled || !a.AppliesTo(scope) {
			continue
		}
		var ov map[string]packs.Override
		if len(a.Overrides) > 0 {
			if err := json.Unmarshal(a.Overrides, &ov); err != nil {
				log.Error("pack assignment has invalid overrides; skipping", "assignment_id", a.ID, "error", err)
				continue
			}
		}
		out = append(out, packs.ScopedAssignment{
			ID: a.ID, PackID: a.PackID, ScopeRank: packs.ScopeRank(a.ScopeType),
			Overrides: ov, ChannelIDs: a.ChannelIDs,
		})
	}
	return out
}

// Notification delivery events.
const (
	eventFired           = "fired"
	eventResolved        = "resolved"
	eventSeverityChanged = "severity_changed"
)

// EvalState is evalState for other packages (the pack bundle resolves
// inventory probes from it).
func EvalState(now time.Time, dev store.EvalDevice) packs.DeviceState { return evalState(now, dev) }

// evalState converts the store row into the evaluator's input,
// decoding the jsonb blobs.
func evalState(now time.Time, dev store.EvalDevice) packs.DeviceState {
	st := packs.DeviceState{
		DeviceID:       dev.DeviceID,
		Hostname:       dev.Hostname,
		OS:             dev.OS,
		LastSeenAt:     dev.LastSeenAt,
		HasRecentStats: dev.HasRecentStats,
		AvgCPUPct:      dev.AvgCPUPct,
		MemUsedPct:     dev.MemUsedPct,
	}
	if len(dev.Disks) > 0 {
		var disks []struct {
			Mount string `json:"mount"`
			Used  int64  `json:"used"`
			Total int64  `json:"total"`
		}
		if err := json.Unmarshal(dev.Disks, &disks); err == nil {
			for _, d := range disks {
				st.Disks = append(st.Disks, packs.DiskUsage{Mount: d.Mount, Used: d.Used, Total: d.Total})
			}
		}
	}
	if dev.ServicesUpdatedAt != nil && now.Sub(*dev.ServicesUpdatedAt) <= servicesFreshFor && len(dev.Services) > 0 {
		var services []store.ServiceState
		if err := json.Unmarshal(dev.Services, &services); err == nil {
			st.Services = map[string]string{}
			for _, s := range services {
				st.Services[s.Name] = s.State
			}
			st.ServicesFresh = true
		}
	}
	st.Software = softwareState(now, dev)
	st.Hardware = hardwareState(dev)
	st.Facts = deviceFacts(dev.Facts)
	return st
}

// agentState converts what the device's agent reported for its packs
// into the evaluator's input. Only results for a pack's current usable
// digest count: after an approval is revoked or the pack changes, results
// of the old digest are never evaluated again. Detection results older
// than packDetectionsFreshFor and unknown ones are left out (unknown);
// script results keep their collection time, the evaluator judges their
// freshness (3 x interval). A stored error makes the monitor's rules
// unknown; output that no longer decodes counts as an error.
func agentState(now time.Time, digests map[string]string, dets []store.PackDetection, results []store.PackResult) (map[string]bool, map[string]packs.ScriptResult) {
	if len(dets) == 0 && len(results) == 0 {
		return nil, nil
	}
	current := func(packID, digest string) bool {
		d, ok := digests[packID]
		return ok && d == digest
	}
	var detections map[string]bool
	for _, d := range dets {
		if !current(d.PackID, d.Digest) || now.Sub(d.ReportedAt) > packDetectionsFreshFor || d.State == packs.DetectUnknown {
			continue
		}
		if detections == nil {
			detections = map[string]bool{}
		}
		detections[packs.ProbeKey(d.PackID, d.ProbeIndex)] = d.State == packs.DetectPositive
	}
	var scripts map[string]packs.ScriptResult
	for _, r := range results {
		if !current(r.PackID, r.Digest) {
			continue
		}
		sr := packs.ScriptResult{CollectedAt: r.CollectedAt, Error: r.Error}
		if sr.Error == "" {
			if len(r.Output) == 0 || json.Unmarshal(r.Output, &sr.Output) != nil {
				sr.Error = "stored output is unreadable"
			}
		}
		if scripts == nil {
			scripts = map[string]packs.ScriptResult{}
		}
		scripts[packs.MonitorKey(r.PackID, r.MonitorID)] = sr
	}
	return detections, scripts
}

// usableDigests maps the id of every usable pack that needs the agent to
// its digest (computed once per pass).
func usableDigests(reg *packs.Registry) map[string]string {
	out := map[string]string{}
	for _, p := range reg.List() {
		if packs.NeedsAgent(p) || packs.NeedsAgentForTags(p) {
			out[p.ID] = p.Digest()
		}
	}
	return out
}

// hardwareState decodes the device's BMC snapshot. Staleness is judged
// by the evaluator (the rule sets the limit), so the age is passed on.
// An undecodable document is treated as no component data.
func hardwareState(dev store.EvalDevice) *packs.HardwareState {
	h := dev.Hardware
	if h == nil {
		return nil
	}
	st := &packs.HardwareState{TargetName: h.TargetName, Error: h.Error, CollectedAt: h.CollectedAt}
	if h.Status == "error" && st.Error == "" {
		st.Error = "poll failed"
	}
	if len(h.Data) > 0 {
		_ = json.Unmarshal(h.Data, &st.Data)
	}
	return st
}

// softwareState converts discovery results and fresh monitor snapshots
// into the evaluator's input. Undecodable or stale snapshots are left
// nil, i.e. "not evaluated".
func softwareState(now time.Time, dev store.EvalDevice) packs.SoftwareState {
	var sw packs.SoftwareState
	if dev.DiscoveryRanAt != nil {
		sw.Evaluated, sw.Installed = map[string]bool{}, map[string]bool{}
		for _, r := range dev.DiscoveryRules {
			sw.Evaluated[r] = true
		}
		for _, n := range dev.InstalledSoftware {
			sw.Installed[n] = true
		}
	}
	fresh := func(name string) (store.MonitorSnapshot, bool) {
		m, ok := dev.Monitors[name]
		// Only trust a snapshot while discovery still says the software
		// is installed; uninstall deletes the row, this guards a race.
		if !ok || now.Sub(m.CollectedAt) > monitorsFreshFor {
			return m, false
		}
		if sw.Evaluated != nil && sw.Evaluated[name] && !sw.Installed[name] {
			return m, false
		}
		return m, true
	}
	if m, ok := fresh("docker"); ok {
		var d packs.DockerData
		if len(m.Data) == 0 || json.Unmarshal(m.Data, &d) == nil {
			sw.Docker = &packs.MonitorState[packs.DockerData]{Error: m.Error, Data: d}
		}
	}
	if m, ok := fresh("kubernetes"); ok {
		var d packs.KubeData
		if len(m.Data) == 0 || json.Unmarshal(m.Data, &d) == nil {
			sw.Kubernetes = &packs.MonitorState[packs.KubeData]{Error: m.Error, Data: d}
		}
	}
	return sw
}

// deliverNotifications drains the tenant's due outbox entries: claim in
// a transaction (SKIP LOCKED, retry pre-scheduled), send after commit,
// then record the outcome. Crashing between claim and send means a
// retry at the pre-scheduled time — at-least-once, never lost.
func (w *Worker) deliverNotifications(ctx context.Context, tenantID uuid.UUID) error {
	if w.Notify == nil {
		return nil
	}

	type job struct {
		delivery store.Delivery
		alert    store.Alert
		channel  store.NotificationChannel
	}
	var jobs []job
	err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		claimed, err := store.ClaimDueDeliveries(ctx, tx, deliveryBatch)
		if err != nil {
			return err
		}
		var reg *packs.Registry
		if len(claimed) > 0 {
			set, err := store.LoadPackSet(ctx, tx)
			if err != nil {
				return err
			}
			reg = set.All
		}
		for _, d := range claimed {
			a, err := store.GetAlert(ctx, tx, d.AlertID)
			if err != nil {
				return fmt.Errorf("load alert %s: %w", d.AlertID, err)
			}
			store.NameAlert(reg, &a)
			ch, err := store.GetChannelWithSecret(ctx, tx, d.ChannelID)
			if err != nil {
				return fmt.Errorf("load channel %s: %w", d.ChannelID, err)
			}
			jobs = append(jobs, job{delivery: d, alert: a, channel: ch})
		}
		return nil
	})
	if err != nil {
		return err
	}

	for _, j := range jobs {
		sendErr := w.sendNotification(ctx, j.alert, j.channel, j.delivery.Event)
		err := w.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			if sendErr == nil {
				return store.MarkDeliverySent(ctx, tx, j.delivery.ID)
			}
			return store.MarkDeliveryError(ctx, tx, j.delivery.ID, j.delivery.Attempts, sendErr.Error())
		})
		if err != nil {
			w.Log.Error("record delivery outcome failed", "delivery_id", j.delivery.ID, "error", err)
		}
		if sendErr != nil {
			w.Log.Warn("notification delivery failed", "delivery_id", j.delivery.ID,
				"channel", j.channel.Name, "attempt", j.delivery.Attempts, "error", sendErr)
		}
	}
	return nil
}

func (w *Worker) sendNotification(ctx context.Context, a store.Alert, ch store.NotificationChannel, event string) error {
	switch ch.Type {
	case "email":
		var cfg struct {
			Recipients []string `json:"recipients"`
		}
		if err := json.Unmarshal(ch.Config, &cfg); err != nil || len(cfg.Recipients) == 0 {
			return fmt.Errorf("channel %s has no recipients", ch.ID)
		}
		subject, body := emailContent(a, event)
		return w.Notify.SendEmail(cfg.Recipients, subject, body)

	case "webhook":
		var cfg struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(ch.Config, &cfg); err != nil || cfg.URL == "" {
			return fmt.Errorf("channel %s has no url", ch.ID)
		}
		if w.Box == nil {
			return fmt.Errorf("webhook delivery needs the secrets box")
		}
		secret, err := w.Box.Open(ch.SecretEnc, ch.ID[:])
		if err != nil {
			return fmt.Errorf("unseal channel secret: %w", err)
		}
		payload, err := webhookPayload(a, event)
		if err != nil {
			return err
		}
		return w.Notify.SendWebhook(ctx, cfg.URL, secret, payload)
	}
	return fmt.Errorf("unknown channel type %q", ch.Type)
}

// ruleLabel is the "Rule:" line of an email: "<pack name> / <rule name>",
// falling back to ids, or the rule type outside packs.
func ruleLabel(a store.Alert) string {
	if a.PackID == nil {
		return a.RuleType
	}
	pack, rule := *a.PackID, ""
	if a.RuleID != nil {
		rule = *a.RuleID
	}
	if a.PackName != nil {
		pack = *a.PackName
	}
	if a.RuleName != nil {
		rule = *a.RuleName
	}
	return pack + " / " + rule
}

func emailContent(a store.Alert, event string) (subject, body string) {
	verb := "ALERT"
	switch {
	case event == eventResolved:
		verb = "RESOLVED"
	case event == eventSeverityChanged && a.Severity == "critical":
		verb = "ESCALATED"
	case event == eventSeverityChanged:
		verb = "DE-ESCALATED"
	}
	subject = fmt.Sprintf("[rmmagic] %s: %s", verb, a.Message)

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", a.Message)
	fmt.Fprintf(&b, "Status:    %s\n", event)
	fmt.Fprintf(&b, "Severity:  %s\n", a.Severity)
	fmt.Fprintf(&b, "Device:    %s\n", a.Hostname)
	fmt.Fprintf(&b, "Rule:      %s\n", ruleLabel(a))
	if a.Instance != "" {
		fmt.Fprintf(&b, "Instance:  %s\n", a.Instance)
	}
	fmt.Fprintf(&b, "Fired at:  %s\n", a.FiredAt.UTC().Format(time.RFC3339))
	if a.ResolvedAt != nil {
		fmt.Fprintf(&b, "Resolved:  %s\n", a.ResolvedAt.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "Alert ID:  %s\n", a.ID)
	return subject, b.String()
}

func webhookPayload(a store.Alert, event string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"event": "alert." + event,
		"alert": map[string]any{
			"id":            a.ID,
			"device_id":     a.DeviceID,
			"hostname":      a.Hostname,
			"assignment_id": a.AssignmentID,
			"rule_type":     a.RuleType,
			"pack_id":       a.PackID,
			"rule_id":       a.RuleID,
			"instance":      a.Instance,
			"pack_name":     a.PackName,
			"rule_name":     a.RuleName,
			"severity":      a.Severity,
			"message":       a.Message,
			"details":       a.Details,
			"status":        a.Status,
			"fired_at":      a.FiredAt,
			"resolved_at":   a.ResolvedAt,
		},
		"sent_at": time.Now().UTC(),
	})
}

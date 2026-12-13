package cloud

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// KV is one "CM:key=value" result line.
type KV struct{ Key, Value string }

// ParseOutput extracts the CM:key=value lines from task output, in order.
func ParseOutput(out string) []KV {
	var kvs []KV
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "CM:") {
			continue
		}
		k, v, ok := strings.Cut(line[3:], "=")
		if !ok || k == "" {
			continue
		}
		kvs = append(kvs, KV{Key: k, Value: v})
	}
	return kvs
}

func firstValue(kvs []KV, key string) (string, bool) {
	for _, kv := range kvs {
		if kv.Key == key {
			return kv.Value, true
		}
	}
	return "", false
}

func allValues(kvs []KV, key string) []string {
	out := []string{}
	for _, kv := range kvs {
		if kv.Key == key {
			out = append(out, kv.Value)
		}
	}
	return out
}

func intPtr(s string, ok bool) *int {
	if !ok {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return nil
	}
	return &n
}

func kbToGB(s string, ok bool) *float64 {
	if !ok {
		return nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return nil
	}
	gb := float64(int(n/1024/1024*10+0.5)) / 10
	return &gb
}

func strPtr(s string, ok bool) *string {
	if !ok {
		return nil
	}
	s = strings.TrimSpace(s)
	return &s
}

// errorSummary picks the most useful failure line(s) from task output.
func errorSummary(status, out string) string {
	switch status {
	case "expired":
		return "the task expired before the server's agent picked it up (is the server online?)"
	case "timed_out":
		return "the task timed out on the server"
	}
	var errs []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "ERROR:") {
			errs = append(errs, strings.TrimSpace(strings.TrimPrefix(line, "ERROR:")))
		}
	}
	msg := strings.Join(errs, "; ")
	if msg == "" {
		msg = tail(strings.TrimSpace(out), 500)
	}
	if msg == "" {
		msg = "task " + status
	}
	return tail(msg, 1000)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// maxLogBytes bounds the provision log kept on the tenant record (the
// full output stays in job_outputs).
const maxLogBytes = 64 << 10

// ApplyResult applies a finished cloud task's outcome. It is a no-op for
// jobs that are not cloud tasks, not yet finished, or already applied, so
// it is safe to call from both the gateway result path and the worker's
// sweep, and on duplicate deliveries.
//
// A migration step's result advances its migration right away when box
// (the master key) is available; the follow-up tasks are returned for the
// caller to deliver once the transaction commits. Without box the worker
// picks the migration up on its next tick.
func ApplyResult(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, commandID string) ([]Task, error) {
	t, err := store.GetCloudTaskByCommand(ctx, tx, commandID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t.AppliedAt != nil {
		return nil, nil
	}
	switch t.Status {
	case "succeeded", "failed", "timed_out", "expired":
	default:
		return nil, nil
	}
	out := ""
	if t.Output != nil {
		out = *t.Output
	}
	ok := t.Status == "succeeded" && (t.ExitCode == nil || *t.ExitCode == 0)
	kvs := ParseOutput(out)

	var result any
	var migID *uuid.UUID
	switch t.Action {
	case ActionProbe:
		result, err = applyProbe(ctx, tx, t, ok, kvs, out)
	case ActionBrowse:
		result = browseResult(t, ok, kvs, out)
	case ActionHealth:
		err = applyHealth(ctx, tx, tenantID, t, ok, kvs)
	case ActionCleanup:
		result = map[string]any{"ok": ok, "removed": allValues(kvs, "removed"),
			"revoked": allValues(kvs, "revoked"), "error": errIf(!ok, t.Status, out)}
	case ActionProvision, ActionUpgrade, ActionStart, ActionStop, ActionDeprovision:
		err = applyLifecycle(ctx, tx, t, ok, kvs, out)
	case ActionManifest:
		result = map[string]any{"ok": ok, "error": errIf(!ok, t.Status, out)}
	case ActionDiscover:
		result, err = applyDiscover(ctx, tx, box, tenantID, t, ok, kvs, out)
	case ActionBackup:
		result, err = applyBackup(ctx, tx, t, ok, kvs, out)
	case ActionRestore:
		result, err = applyBackup(ctx, tx, t, ok, kvs, out)
		if err == nil {
			err = applyLifecycle(ctx, tx, t, ok, kvs, out)
		}
	case ActionBackupCheck:
		result, err = applyBackupCheck(ctx, tx, tenantID, t, ok, kvs, out)
	case ActionSnapshotList:
		result = snapshotListResult(t, ok, kvs, out)
	case ActionSnapshotFind:
		result = snapshotFindResult(t, ok, kvs, out)
	case ActionFileRestore:
		result, err = applyFileRestore(ctx, tx, t, ok, kvs, out)
	case ActionProxySync:
		result, err = applyProxySync(ctx, tx, t, ok, kvs, out)
	case ActionReconfigure:
		result = map[string]any{"ok": ok, "error": errIf(!ok, t.Status, out)}
	case ActionProxyRemove:
		result, err = applyProxyRemove(ctx, tx, t, ok, out)
	case ActionFirewallSync:
		result, err = applyFirewallSync(ctx, tx, t, ok, kvs, out)
	default:
		if isMigrationAction(t.Action) {
			result, migID, err = applyMigration(ctx, tx, tenantID, t, ok, kvs, out)
		}
	}
	if err != nil {
		return nil, err
	}
	switch t.Action {
	case ActionProvision, ActionUpgrade, ActionRestore, ActionMigrateFinalize, ActionReconfigure:
		if err := recordAccess(ctx, tx, t, ok); err != nil {
			return nil, err
		}
		if err := refreshLinkFirewall(ctx, tx, t, ok); err != nil {
			return nil, err
		}
	}
	switch t.Action {
	case ActionProvision, ActionUpgrade, ActionRestore, ActionMigrateFinalize, ActionManifest:
		if err := recordImages(ctx, tx, t, ok, kvs); err != nil {
			return nil, err
		}
		// A successful deploy's template definition becomes the tenant's.
		if t.Action != ActionManifest {
			if err := recordSpec(ctx, tx, t, ok); err != nil {
				return nil, err
			}
		}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if err := store.MarkCloudTaskApplied(ctx, tx, t.JobID, raw); err != nil {
		return nil, err
	}
	if migID == nil || box == nil {
		return nil, nil
	}
	// Advancing is best effort here: in a savepoint, so a failure can never
	// undo the job's completion. The worker retries idle migrations.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	tasks, err := AdvanceMigration(ctx, sp, box, tenantID, *migID)
	if err != nil {
		_ = sp.Rollback(ctx)
		return nil, nil
	}
	return tasks, sp.Commit(ctx)
}

func errIf(cond bool, status, out string) any {
	if !cond {
		return nil
	}
	return errorSummary(status, out)
}

func applyProbe(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	facts := store.CloudServerFacts{Probed: true}
	if ok {
		v, has := firstValue(kvs, "cpu_cores")
		facts.CPUCores = intPtr(v, has)
		v, has = firstValue(kvs, "ram_kb")
		facts.RAMGB = kbToGB(v, has)
		v, has = firstValue(kvs, "disk_total_kb")
		facts.DiskGB = kbToGB(v, has)
		v, has = firstValue(kvs, "disk_used_kb")
		facts.DiskUsedGB = kbToGB(v, has)
		v, has = firstValue(kvs, "os")
		facts.OSInfo = strPtr(v, has)
		v, has = firstValue(kvs, "kernel")
		facts.Kernel = strPtr(v, has)
		v, has = firstValue(kvs, "docker_version")
		facts.DockerVersion = strPtr(v, has)
		v, has = firstValue(kvs, "docker_containers")
		facts.DockerContainers = intPtr(v, has)
	} else {
		msg := errorSummary(t.Status, out)
		facts.LastError = &msg
	}
	if err := store.UpdateCloudServerFacts(ctx, tx, t.ServerID, facts); err != nil {
		return nil, err
	}
	compose, _ := firstValue(kvs, "compose")
	dv, _ := firstValue(kvs, "docker_version")
	return map[string]any{
		"ok":             ok,
		"docker":         dv != "" && dv != "unavailable",
		"docker_version": dv,
		"compose":        compose == "1",
		"error":          errIf(!ok, t.Status, out),
	}, nil
}

func browseResult(t store.CloudTask, ok bool, kvs []KV, out string) any {
	var p struct {
		Path string `json:"PATH"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	exists, _ := firstValue(kvs, "exists")
	parent := ""
	if p.Path != "/" && p.Path != "" {
		i := strings.LastIndex(strings.TrimRight(p.Path, "/"), "/")
		parent = p.Path[:i]
		if parent == "" {
			parent = "/"
		}
	}
	return map[string]any{
		"ok":     ok,
		"path":   p.Path,
		"parent": parent,
		"exists": exists == "1",
		"dirs":   allValues(kvs, "dir"),
		"error":  errIf(!ok, t.Status, out),
	}
}

// applyHealth records one health row per tenant that the sweep covered.
// A failed or expired sweep records nothing (no data is not "down").
func applyHealth(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, t store.CloudTask, ok bool, kvs []KV) error {
	if !ok {
		return nil
	}
	if v, has := firstValue(kvs, "vrrp_state"); has && v != "" {
		if err := store.SetCloudProxyVRRPState(ctx, tx, t.ServerID, &v); err != nil {
			return err
		}
	}
	if err := recordVIPHeld(ctx, tx, t.ServerID, kvs); err != nil {
		return err
	}
	var p struct {
		Checks string `json:"CHECKS"`
		Stacks string `json:"STACKS"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	// Port keys checked per tenant, from the task's own parameters.
	keys := map[string][]string{}
	var order []string
	for _, line := range strings.Split(p.Stacks, "\n") {
		if f := strings.Fields(line); len(f) >= 1 {
			if _, seen := keys[f[0]]; !seen {
				keys[f[0]] = []string{}
				order = append(order, f[0])
			}
		}
	}
	for _, line := range strings.Split(p.Checks, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if _, seen := keys[f[0]]; !seen {
			order = append(order, f[0])
		}
		keys[f[0]] = append(keys[f[0]], f[1])
	}
	for _, idStr := range order {
		id, err := uuid.Parse(idStr)
		if err != nil {
			continue
		}
		h := store.CloudTenantHealth{Checks: map[string]store.HTTPCheck{}}
		allUp := true
		for _, key := range keys[idStr] {
			c := store.HTTPCheck{}
			if v, has := firstValue(kvs, idStr+".http."+key); has {
				c.OK, c.MS = parseHTTPCheck(v)
			}
			allUp = allUp && c.OK
			h.Checks[key] = c
		}
		containers := map[string]string{}
		for _, line := range allValues(kvs, idStr+".ct") {
			svc, state, _ := strings.Cut(line, "=")
			containers[svc] = state
			allUp = allUp && state == "running"
		}
		h.Healthy = allUp && (len(h.Checks) > 0 || len(containers) > 0)
		raw, _ := json.Marshal(containers)
		h.Containers = raw
		// Tenant may have been deleted since the sweep was queued.
		if _, err := store.GetCloudTenant(ctx, tx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return err
		}
		if err := store.InsertCloudTenantHealth(ctx, tx, tenantID, id, h); err != nil {
			return err
		}
	}
	facts := store.CloudServerFacts{}
	v, has := firstValue(kvs, "docker_containers")
	facts.DockerContainers = intPtr(v, has)
	v, has = firstValue(kvs, "disk_total_kb")
	facts.DiskGB = kbToGB(v, has)
	v, has = firstValue(kvs, "disk_used_kb")
	facts.DiskUsedGB = kbToGB(v, has)
	return store.UpdateCloudServerFacts(ctx, tx, t.ServerID, facts)
}

// parseHTTPCheck reads curl's "%{http_code} %{time_total}".
func parseHTTPCheck(v string) (bool, *float64) {
	f := strings.Fields(v)
	if len(f) < 2 {
		return false, nil
	}
	code, _ := strconv.Atoi(f[0])
	if code == 0 {
		return false, nil
	}
	secs, err := strconv.ParseFloat(f[1], 64)
	if err != nil {
		return code == 200, nil
	}
	ms := float64(int(secs*10000+0.5)) / 10
	return code == 200, &ms
}

func applyLifecycle(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) error {
	if t.CloudTenantID == nil {
		return nil // tenant record force-deleted meanwhile
	}
	var status string
	var lastErr *string
	switch t.Action {
	case ActionProvision, ActionUpgrade:
		status = "running"
		if v, _ := firstValue(kvs, "stopped"); v == "1" {
			status = "stopped"
		}
		if pi, _ := firstValue(kvs, "post_install"); ok && pi == "failed" {
			msg := "stack is up, but the template's post-install hook failed — see the provisioning log"
			lastErr = &msg
		}
	case ActionStart:
		status = "running"
	case ActionStop:
		status = "stopped"
	case ActionRestore:
		status = "running"
		if v, _ := firstValue(kvs, "stopped"); v == "1" {
			status = "stopped"
		}
		if pi, _ := firstValue(kvs, "post_install"); ok && pi == "failed" {
			msg := "restored, but the template's post-install hook failed — see the provisioning log"
			lastErr = &msg
		}
	case ActionDeprovision:
		status = "deprovisioned"
	}
	if !ok {
		status = "error"
		msg := errorSummary(t.Status, out)
		lastErr = &msg
	}
	var log *string
	if t.Action == ActionProvision || t.Action == ActionUpgrade || t.Action == ActionDeprovision || t.Action == ActionRestore || !ok {
		l := tail(stripResultLines(out), maxLogBytes)
		if l == "" {
			l = errorSummary(t.Status, out)
		}
		log = &l
	}
	return store.FinishCloudTenantTask(ctx, tx, *t.CloudTenantID, t.JobID, status, lastErr, log)
}

func stripResultLines(out string) string {
	var b strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "CM:") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// applyBackup records a backup or restore run.
func applyBackup(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	b, err := store.GetCloudBackupByJob(ctx, tx, t.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A backup that reports no snapshot didn't finish, whatever its exit
	// code says (e.g. its script was cut short).
	if snap, _ := firstValue(kvs, "snapshot"); ok && t.Action == ActionBackup && strings.TrimSpace(snap) == "" {
		ok = false
		out += "\nERROR: the backup ended without saving a snapshot"
	}
	r := store.CloudBackupResult{OK: ok}
	if !ok {
		msg := errorSummary(t.Status, out)
		if why, has := firstValue(kvs, "restic_error"); has && why != "" {
			msg += " (" + why + ")"
		}
		r.Error = &msg
	}
	var remaining []string
	snapTimes := map[string]time.Time{}
	for _, line := range allValues(kvs, "snap") {
		id, ts, _ := strings.Cut(line, "|")
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		remaining = append(remaining, id)
		if tm, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(ts)); err == nil {
			snapTimes[id] = tm
		}
	}
	if t.Action == ActionBackup {
		if v, has := firstValue(kvs, "snapshot"); has && strings.TrimSpace(v) != "" {
			v = strings.TrimSpace(v)
			r.SnapshotID = &v
			if tm, found := snapTimes[v]; found {
				r.SnapshotTime = &tm
			} else {
				now := time.Now()
				r.SnapshotTime = &now
			}
		}
		r.AddedBytes = int64Ptr(firstValue(kvs, "added_bytes"))
		r.TotalBytes = int64Ptr(firstValue(kvs, "total_bytes"))
	}
	if err := store.FinishCloudBackup(ctx, tx, b.ID, r); err != nil {
		return nil, err
	}
	// Retention ran: anything not listed any more was pruned. Only when
	// the listing came back (a failed listing must not wipe history).
	if ok && len(remaining) > 0 && b.CloudTenantID != nil && b.DestinationID != nil {
		if err := store.MarkPrunedSnapshots(ctx, tx, *b.CloudTenantID, *b.DestinationID, remaining); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": ok, "snapshot_id": r.SnapshotID, "error": r.Error}, nil
}

// applyBackupCheck records whether a server reaches a destination.
func applyBackupCheck(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	var p struct {
		Dest string `json:"BACKUP_DEST_ID"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	reach, _ := firstValue(kvs, "reachable")
	good := ok && reach == "1"
	var msg *string
	if !good {
		v, _ := firstValue(kvs, "restic_error")
		if v == "" {
			v = errorSummary(t.Status, out)
		}
		msg = &v
	}
	if destID, err := uuid.Parse(p.Dest); err == nil {
		if _, err := store.GetBackupDestination(ctx, tx, destID); err == nil {
			if err := store.UpsertBackupReachability(ctx, tx, tenantID, destID, t.ServerID, good, msg); err != nil {
				return nil, err
			}
		}
	}
	return map[string]any{"ok": good, "error": msg}, nil
}

func int64Ptr(s string, ok bool) *int64 {
	if !ok {
		return nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

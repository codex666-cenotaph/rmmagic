package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	path_ "path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Tenant migration: move (or copy) a tenant stack to another server with
// minimal downtime. Every step is a cloud task; the server runs this state
// machine as results come in (ApplyResult) and from the worker (for
// queued migrations and as a safety net).
//
//	queued ─▶ prepare(target) ─▶ sync(source, live)×N ─▶ [ready] ─▶ final(source: freeze + delta)
//	        ─▶ finalize(target: deploy + start) ─▶ [remove_source] ─▶ done
//
// Failures and cancels take the recovery path: rollback (start the source
// again if a move had frozen it) ─▶ revoke (drop the transfer key, purge
// the partial copy) ─▶ done. The source stack is never touched before the
// freeze, and a move's tenant record switches servers only once the
// target stack is up.
//
// The transfer is rsync over SSH from source to target with a one-off
// ed25519 key the target only accepts for "rsync --server" into the
// tenant's target folder. The key is revoked in finalize (success) or
// revoke (failure); its sealed private half is dropped when the migration
// ends.

// Migration stages (cloud_migrations.stage).
const (
	StageQueued       = "queued"
	StagePrepare      = "prepare"
	StageSync         = "sync"
	StageReady        = "ready"
	StageFinal        = "final"
	StageFinalize     = "finalize"
	StageRollback     = "rollback"
	StageRevoke       = "revoke"
	StageRemoveSource = "remove_source"
	StageDone         = "done"
)

const (
	// Live passes repeat while one takes longer than liveRepeatAbove, up to
	// maxLivePasses, so the frozen delta stays small.
	maxLivePasses   = 3
	liveRepeatAbove = 60 // seconds
	migrationLogMax = 64 << 10
	cancelledMarker = "cancelled"
)

// Migration kinds.
const (
	KindMove      = "move"
	KindCopy      = "copy"
	KindPreflight = "preflight" // test of the transfer path, the tenant is untouched
)

// ErrNoMasterKey: the migration engine needs the master key to open the
// transfer key and tenant secrets.
var ErrNoMasterKey = errors.New("master key not available to this process")

func migrationKeyAD(tenantID, migID uuid.UUID) []byte {
	return []byte("cloud-migration-key:" + tenantID.String() + ":" + migID.String())
}

// SealMigrationKey seals a migration's transfer private key.
func SealMigrationKey(box *secrets.Box, tenantID, migID uuid.UUID, priv string) ([]byte, error) {
	return box.Seal([]byte(priv), migrationKeyAD(tenantID, migID))
}

// StageTaskActions maps the stages that run a task to their action.
var stageAction = map[string]string{
	StagePrepare:      ActionMigratePrepare,
	StageSync:         ActionMigrateSync,
	StageFinal:        ActionMigrateFinal,
	StageFinalize:     ActionMigrateFinalize,
	StageRollback:     ActionMigrateRollback,
	StageRevoke:       ActionMigrateRevoke,
	StageRemoveSource: ActionMigrateRemoveSource,
}

func isMigrationAction(a string) bool { return strings.HasPrefix(a, "migrate_") }

func logLine(m *store.CloudMigration, format string, args ...any) {
	line := time.Now().UTC().Format("2006-01-02 15:04:05") + "  " + fmt.Sprintf(format, args...) + "\n"
	m.Log += line
	if len(m.Log) > migrationLogMax {
		m.Log = m.Log[len(m.Log)-migrationLogMax:]
	}
}

// AdvanceMigration starts the next task of an idle migration (no task in
// flight). It is a no-op for finished migrations, ones with a task in
// flight, queued ones that must wait for a free slot, and ones waiting
// for a manual cutover. Returns the tasks created, for delivery.
func AdvanceMigration(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID, id uuid.UUID) ([]Task, error) {
	m, err := store.GetCloudMigrationForUpdate(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if !m.Active() || m.ActiveJobID != nil {
		return nil, nil
	}
	set, err := store.GetCloudSettings(ctx, tx)
	if err != nil {
		return nil, err
	}

	if m.Status == "queued" {
		if m.CancelRequested {
			m.FailedStage = strPtr(cancelledMarker, true)
			logLine(&m, "cancelled before it started")
			return nil, finishMigration(ctx, tx, &m)
		}
		// Tests are short and only move a test payload: no slot needed.
		for _, sid := range []uuid.UUID{m.SourceServerID, m.TargetServerID} {
			if m.Kind == KindPreflight {
				break
			}
			n, err := store.CountRunningMigrationsOn(ctx, tx, sid)
			if err != nil {
				return nil, err
			}
			if n >= set.MigrationParallel {
				return nil, nil // wait for a slot
			}
		}
		now := time.Now()
		m.Status, m.Stage, m.StartedAt = "running", StagePrepare, &now
		logLine(&m, "started: %s %s from %s to %s", m.Kind, m.TenantName, m.SourceServerName, m.TargetServerName)
	}

	// A cancel is honoured until the source is frozen.
	if m.CancelRequested && m.FailedStage == nil {
		switch m.Stage {
		case StagePrepare, StageSync, StageReady:
			m.FailedStage = strPtr(cancelledMarker, true)
			m.Stage = StageRevoke
			logLine(&m, "cancel requested: cleaning up the target")
		}
	}
	if m.Stage == StageReady {
		if !m.CutoverRequested {
			if m.Status == "running" && m.StartedAt != nil {
				return nil, nil // waits for the operator
			}
			return nil, store.SaveCloudMigration(ctx, tx, m)
		}
		m.Stage = StageSync
	}
	if m.Stage == StageDone {
		return nil, finishMigration(ctx, tx, &m)
	}
	if box == nil {
		return nil, ErrNoMasterKey
	}

	task, err := startStage(ctx, tx, box, tenantID, &m, set)
	if err != nil {
		var se stageError
		if !errors.As(err, &se) {
			return nil, err
		}
		// The stage can't even be queued (server decommissioned, tenant
		// gone): record it and take the recovery path on the next advance.
		failStage(&m, se.Error())
		if err := store.SaveCloudMigration(ctx, tx, m); err != nil {
			return nil, err
		}
		return AdvanceMigration(ctx, tx, box, tenantID, id)
	}
	m.ActiveJobID = &task.JobID
	if err := store.SaveCloudMigration(ctx, tx, m); err != nil {
		return nil, err
	}
	return []Task{task}, nil
}

// stageError is a problem that fails the migration rather than the call.
type stageError struct{ msg string }

func (e stageError) Error() string { return e.msg }

func startStage(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	m *store.CloudMigration, set store.CloudSettings) (Task, error) {
	action, ok := stageAction[m.Stage]
	if !ok {
		return Task{}, fmt.Errorf("migration %s: no task for stage %q", m.ID, m.Stage)
	}
	src, err := store.GetCloudServer(ctx, tx, m.SourceServerID)
	if err != nil {
		return Task{}, err
	}
	dst, err := store.GetCloudServer(ctx, tx, m.TargetServerID)
	if err != nil {
		return Task{}, err
	}
	var srv store.CloudServer
	var params map[string]string
	taskTenant := m.CloudTenantID

	switch m.Stage {
	case StagePrepare:
		srv = dst
		params = map[string]string{
			"NAME": m.TargetName, "DATA_PATH": m.TargetPath, "MIGRATION_ID": m.ID.String(),
			"AUTH_KEY": m.SSHPublicKey,
		}
		if from := MigrationKeyFrom(src, dst); from != "" {
			params["SOURCE_FROM"] = from
		}
		// Pre-pull the images the tenant runs (pinned), not its template's.
		if m.CloudTenantID != nil {
			if src, err := store.GetCloudTenant(ctx, tx, *m.CloudTenantID); err == nil {
				if spec, _, err := TenantSpec(ctx, tx, src, false); err == nil {
					params["IMAGES"] = strings.Join(ImageRefs(spec, TenantImages(spec, src.Images)), " ")
				}
			}
		}
		// The target tests the key against its own sshd before any copying.
		key, err := box.Open(m.SSHKeySealed, migrationKeyAD(tenantID, m.ID))
		if err != nil {
			return Task{}, stageError{"the transfer key can't be decrypted (master key changed?)"}
		}
		params["SECRET_SSH_KEY"] = string(key)
		if m.Kind == KindPreflight {
			name, folder := preflightFolder(*m)
			params["NAME"], params["DATA_PATH"] = name, folder
			params["PREFLIGHT"] = "1"
			params["CHECK_PATH"] = m.TargetPath
		}
		// A move takes the tenant's backup policy along: check its
		// destination from the target now (a test checks it too).
		if (m.Kind == KindMove || m.Kind == KindPreflight) && m.BackupPolicyID != nil && m.CloudTenantID != nil {
			bp, err := backupCheckParams(ctx, tx, box, tenantID, *m.BackupPolicyID, *m.CloudTenantID)
			if err != nil {
				// No check possible: the policy is detached at cutover.
				logLine(m, "backup destination can't be checked: %v", err)
				bp = nil
			}
			for k, v := range bp {
				params[k] = v
			}
		}
	case StageSync, StageFinal:
		srv = src
		if m.SSHPort == nil || m.TargetHostKey == nil || len(m.SSHKeySealed) == 0 {
			return Task{}, stageError{"the target's SSH details are missing"}
		}
		key, err := box.Open(m.SSHKeySealed, migrationKeyAD(tenantID, m.ID))
		if err != nil {
			return Task{}, stageError{"the transfer key can't be decrypted (master key changed?)"}
		}
		wasRunning := "0"
		if m.SourceStatus == "running" {
			wasRunning = "1"
		}
		params = map[string]string{
			"NAME": m.TenantName, "DATA_PATH": m.SourcePath, "KIND": m.Kind,
			"TARGET_HOSTS": strings.Join(transferCandidates(*m), " "), "TARGET_PORT": strconv.Itoa(*m.SSHPort),
			"TARGET_PATH": m.TargetPath, "HOST_KEY": *m.TargetHostKey,
			"WAS_RUNNING": wasRunning, "SECRET_SSH_KEY": string(key),
		}
		if m.Kind == KindPreflight {
			_, folder := preflightFolder(*m)
			params["MODE"], params["TARGET_PATH"] = "test", folder
		}
		// The template's front services stop first when the stack freezes.
		if m.CloudTenantID != nil {
			if src, err := store.GetCloudTenant(ctx, tx, *m.CloudTenantID); err == nil {
				if spec, _, err := TenantSpec(ctx, tx, src, false); err == nil {
					params["FREEZE_FIRST"] = strings.Join(spec.FreezeFirst, " ")
				}
			}
		}
	case StageFinalize:
		srv = dst
		// The tenant the target stack belongs to: the moved record, or the
		// copy's new record.
		ownerID := m.TargetTenantID
		if ownerID == nil {
			return Task{}, stageError{"the tenant record is gone"}
		}
		t, err := store.GetCloudTenant(ctx, tx, *ownerID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return Task{}, stageError{"the tenant record is gone"}
			}
			return Task{}, err
		}
		if _, err := OpenSecrets(box, tenantID, t.ID, t.SecretsSealed); err != nil {
			return Task{}, stageError{"the tenant's credentials can't be decrypted (master key changed?)"}
		}
		t.Name, t.DataPath, t.Ports = m.TargetName, m.TargetPath, m.TargetPorts
		var derr error
		if params, _, derr = DeployParams(ctx, tx, box, tenantID, Deploy{Tenant: t, Server: dst}); derr != nil {
			var de DeployError
			if errors.As(derr, &de) {
				return Task{}, stageError{de.Msg}
			}
			return Task{}, derr
		}
		params["MIGRATION_ID"] = m.ID.String()
		if !m.StartTarget {
			params["STOP_AFTER"] = "1"
		}
		taskTenant = ownerID
	case StageRollback:
		srv = src
		params = map[string]string{"NAME": m.TenantName, "DATA_PATH": m.SourcePath}
	case StageRevoke:
		srv = dst
		params = map[string]string{"NAME": m.TargetName, "DATA_PATH": m.TargetPath,
			"MIGRATION_ID": m.ID.String(), "PURGE": "1"}
		if m.Kind == KindPreflight {
			name, folder := preflightFolder(*m)
			params["NAME"], params["DATA_PATH"] = name, folder
			if m.FailedStage == nil { // the test copy went through: verify it
				params["VERIFY_SHA"] = checkValue(*m, "copy")
				params["NEED_KB"] = checkValue(*m, "size")
				params["CHECK_PATH"] = m.TargetPath
			}
		}
		// A transfer failed: collect the target sshd's view of it.
		if m.FailedStage != nil && (*m.FailedStage == StageSync || *m.FailedStage == StageFinal) && m.StartedAt != nil {
			params["SSHD_LOG_SINCE"] = strconv.FormatInt(m.StartedAt.Add(-time.Minute).Unix(), 10)
		}
		taskTenant = nil
	case StageRemoveSource:
		srv = src
		params = map[string]string{"NAME": m.TenantName, "DATA_PATH": m.SourcePath}
		taskTenant = nil
	}
	t, err := CreateTask(ctx, tx, tenantID, srv, taskTenant, action, params, m.CreatedBy, 0)
	if errors.Is(err, ErrServerUnavailable) || errors.Is(err, ErrUnsupportedOS) {
		return t, stageError{fmt.Sprintf("%s: %v", srv.Name, err)}
	}
	if err == nil {
		logLine(m, "%s queued on %s", stageLabel(m.Stage), srv.Name)
	}
	return t, err
}

// Check is one item of a migration's checklist, reported by its steps
// ("CM:check=id|status|label|detail", "CM:check_value=id|value").
type Check struct {
	ID     string `json:"id"`
	Status string `json:"status"` // ok | warn | fail
	Label  string `json:"label"`
	Detail string `json:"detail"`
	// Data later steps need (test payload checksum, tenant size).
	Value string `json:"value,omitempty"`
}

func decodeChecks(raw json.RawMessage) []Check {
	var cs []Check
	_ = json.Unmarshal(raw, &cs)
	return cs
}

// mergeChecks adds a step's checks, replacing earlier ones with the same ID.
func mergeChecks(m *store.CloudMigration, kvs []KV) {
	cs := decodeChecks(m.Checks)
	find := func(id string) int {
		for i, c := range cs {
			if c.ID == id {
				return i
			}
		}
		return -1
	}
	for _, line := range allValues(kvs, "check") {
		f := strings.SplitN(line, "|", 4)
		if len(f) < 4 || f[0] == "" {
			continue
		}
		switch f[1] {
		case "ok", "warn", "fail":
		default:
			continue
		}
		c := Check{ID: f[0], Status: f[1], Label: f[2], Detail: strings.TrimSpace(f[3])}
		if i := find(c.ID); i >= 0 {
			c.Value = cs[i].Value
			cs[i] = c
		} else {
			cs = append(cs, c)
		}
	}
	for _, line := range allValues(kvs, "check_value") {
		id, v, ok := strings.Cut(line, "|")
		if i := find(id); ok && i >= 0 {
			cs[i].Value = strings.TrimSpace(v)
		}
	}
	if raw, err := json.Marshal(cs); err == nil {
		m.Checks = raw
	}
}

// SetChecks replaces a migration's checklist (server-side checks made
// before any step runs).
func SetChecks(m *store.CloudMigration, cs []Check) {
	if raw, err := json.Marshal(cs); err == nil {
		m.Checks = raw
	}
}

func checkValue(m store.CloudMigration, id string) string {
	for _, c := range decodeChecks(m.Checks) {
		if c.ID == id {
			return c.Value
		}
	}
	return ""
}

func failedChecks(m store.CloudMigration) []Check {
	var out []Check
	for _, c := range decodeChecks(m.Checks) {
		if c.Status == "fail" {
			out = append(out, c)
		}
	}
	return out
}

// preflightFolder is a pre-flight's scratch folder next to where the
// tenant would go (Clean up removes it if the test is abandoned).
func preflightFolder(m store.CloudMigration) (name, path string) {
	name = "rmmagic-preflight-" + m.ID.String()[:8]
	return name, path_.Dir(m.TargetPath) + "/" + name
}

// transferCandidates: the transfer host, then the addresses the target
// reported, without duplicates.
func transferCandidates(m store.CloudMigration) []string {
	out := []string{m.TransferHost}
	for _, a := range m.TargetAddresses {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func stageLabel(stage string) string {
	switch stage {
	case StagePrepare:
		return "prepare target"
	case StageSync:
		return "live copy"
	case StageFinal:
		return "freeze + final delta"
	case StageFinalize:
		return "start on target"
	case StageRollback:
		return "restart source"
	case StageRevoke:
		return "clean up target"
	case StageRemoveSource:
		return "remove source stack"
	}
	return stage
}

// failStage switches a migration onto the recovery path.
func failStage(m *store.CloudMigration, msg string) {
	if m.FailedStage == nil {
		st := m.Stage
		m.FailedStage = &st
		m.Error = &msg
	}
	logLine(m, "FAILED at %s: %s", stageLabel(m.Stage), msg)
	switch m.Stage {
	case StageFinal, StageFinalize:
		// The source may be frozen: start it again first (no-op for a
		// tenant that wasn't running), then purge the target.
		if m.SourceStatus == "running" {
			m.Stage = StageRollback
			return
		}
		m.Stage = StageRevoke
	case StageRollback:
		m.Stage = StageRevoke
	case StageRevoke, StageRemoveSource:
		m.Stage = StageDone
	default:
		m.Stage = StageRevoke
	}
}

// applyMigration records a migration task's outcome and moves the state
// machine to its next stage (the task for it is started by
// AdvanceMigration).
func applyMigration(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, t store.CloudTask, ok bool, kvs []KV, out string) (any, *uuid.UUID, error) {
	m, err := store.GetCloudMigrationByJob(ctx, tx, t.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, nil // superseded
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := applyMigrationStep(ctx, tx, tenantID, &m, t, ok, kvs, out)
	if err != nil {
		return nil, nil, err
	}
	return res, &m.ID, store.SaveCloudMigration(ctx, tx, m)
}

func applyMigrationStep(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, mp *store.CloudMigration,
	t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	m := *mp
	defer func() { *mp = m }()
	mergeChecks(&m, kvs)
	m.ActiveJobID = nil

	if !ok {
		msg := errorSummary(t.Status, out)
		// A step that died without naming a failed check (timeout, expiry,
		// a missing tool) still shows up in the checklist.
		if len(failedChecks(m)) == 0 && m.FailedStage == nil {
			mergeChecks(&m, []KV{{Key: "check", Value: "step_" + m.Stage + "|fail|" + stageLabel(m.Stage) + "|" + msg}})
		}
		switch m.Stage {
		case StageRollback:
			m.Warnings = append(m.Warnings, "the source stack could not be restarted: "+msg)
		case StageRevoke:
			m.Warnings = append(m.Warnings, "cleaning up the target failed: "+msg)
		case StageRemoveSource:
			m.Warnings = append(m.Warnings, "removing the old stack from the source failed: "+msg)
		}
		failStage(&m, msg)
		return map[string]any{"ok": false, "error": msg}, nil
	}

	logLine(&m, "%s: done", stageLabel(m.Stage))
	// The source reports which target address worked; later passes try it
	// first.
	if h, has := firstValue(kvs, "transfer_host"); has && (m.Stage == StageSync || m.Stage == StageFinal) {
		h = strings.TrimSpace(h)
		if h != m.TransferHost && slices.Contains(transferCandidates(m), h) {
			logLine(&m, "transfer address: %s (%s did not work)", h, m.TransferHost)
			m.TransferHost = h
		}
	}
	switch m.Stage {
	case StagePrepare:
		port, _ := firstValue(kvs, "ssh_port")
		hk, _ := firstValue(kvs, "host_key")
		n, err := strconv.Atoi(strings.TrimSpace(port))
		if err != nil || n < 1 || n > 65535 || !validHostKey(hk) {
			failStage(&m, "the target did not report a usable SSH port and host key")
			break
		}
		m.SSHPort, m.TargetHostKey = &n, &hk
		m.TargetAddresses = []string{}
		if v, has := firstValue(kvs, "addresses"); has {
			for _, a := range strings.Fields(v) {
				if net.ParseIP(a) != nil && len(m.TargetAddresses) < 16 {
					m.TargetAddresses = append(m.TargetAddresses, a)
				}
			}
		}
		if v, has := firstValue(kvs, "backup_ok"); has {
			reach := v == "1"
			m.BackupReachable = &reach
			if !reach {
				why, _ := firstValue(kvs, "restic_error")
				m.Warnings = append(m.Warnings, "the backup destination is not reachable from "+
					m.TargetServerName+" ("+why+"); the tenant's backup policy will be detached when it moves")
			}
			if err := recordReachability(ctx, tx, tenantID, m.BackupPolicyID, m.TargetServerID, reach, kvs); err != nil {
				return nil, err
			}
		}
		m.Stage = StageSync
	case StageSync:
		if m.Kind == KindPreflight {
			m.Stage = StageRevoke // verify, check disk space, clean up
			break
		}
		m.LivePasses++
		secs := intPtr(firstValue(kvs, "pass_seconds"))
		m.LastPassSeconds = secs
		if b, err := strconv.ParseInt(strings.TrimSpace(firstOr(kvs, "bytes", "0")), 10, 64); err == nil {
			m.TransferredBytes += b
		}
		more := m.LivePasses < maxLivePasses && secs != nil && *secs > liveRepeatAbove
		switch {
		case m.CancelRequested:
			// handled by AdvanceMigration
		case more:
			// another live pass shrinks the delta to freeze for
		case m.AutoCutover || m.CutoverRequested:
			m.Stage = StageFinal
		default:
			m.Stage = StageReady
			logLine(&m, "ready: waiting for the cutover to be started")
		}
	case StageFinal:
		m.FrozenAt = epochOr(kvs, "frozen_at", time.Now())
		if b, err := strconv.ParseInt(strings.TrimSpace(firstOr(kvs, "bytes", "0")), 10, 64); err == nil {
			m.TransferredBytes += b
		}
		if m.Kind == "copy" {
			m.UnfrozenAt = epochOr(kvs, "unfrozen_at", time.Now())
		}
		m.Stage = StageFinalize
	case StageFinalize:
		stopped, _ := firstValue(kvs, "stopped")
		status := "running"
		if stopped == "1" {
			status = "stopped"
		}
		if pi, _ := firstValue(kvs, "post_install"); pi == "failed" {
			m.Warnings = append(m.Warnings, "the stack is up on the target, but configuring Nextcloud/Euro-Office failed — see the tenant's provisioning log")
		}
		if err := cutover(ctx, tx, &m, status, out); err != nil {
			return nil, err
		}
		if m.Kind == "move" && m.RemoveSource {
			m.Stage = StageRemoveSource
		} else {
			m.Stage = StageDone
		}
	case StageRollback:
		m.Stage = StageRevoke
	case StageRevoke, StageRemoveSource:
		if lines := allValues(kvs, "sshd_log"); m.Stage == StageRevoke && len(lines) > 0 && m.Error != nil {
			msg := *m.Error + " — the target's sshd logged: " + strings.Join(lines, " | ")
			m.Error = &msg
			logLine(&m, "target sshd log: %s", strings.Join(lines, " | "))
		}
		m.Stage = StageDone
	}
	return map[string]any{"ok": true}, nil
}

// cutover makes the target the tenant's home: a move relocates the
// record (ports, path, server) and decides about the backup policy; a
// copy's record goes live.
func cutover(ctx context.Context, tx pgx.Tx, m *store.CloudMigration, status, out string) error {
	if m.Kind == "move" && m.SourceStatus == "running" {
		now := time.Now()
		m.UnfrozenAt = &now
	}
	logText := "\n--- " + strings.ToUpper(m.Kind) + " to " + m.TargetServerName + " " +
		time.Now().UTC().Format(time.RFC3339) + " ---\n" + tail(stripResultLines(out), maxLogBytes/2)
	if m.TargetTenantID == nil {
		return nil
	}
	if m.Kind == "copy" {
		if err := store.SetCloudTenantStatus(ctx, tx, *m.TargetTenantID, status, nil); err != nil {
			return err
		}
		return store.AppendCloudTenantLog(ctx, tx, *m.TargetTenantID, logText, maxLogBytes)
	}
	policy := m.BackupPolicyID
	if policy != nil && (m.BackupReachable == nil || !*m.BackupReachable) {
		logLine(m, "backup policy detached: destination not reachable from %s", m.TargetServerName)
		policy = nil
	} else if policy != nil {
		logLine(m, "backup policy moved with the tenant")
	}
	if err := store.RelocateCloudTenant(ctx, tx, *m.TargetTenantID, m.TargetServerID,
		m.TargetPorts, m.TargetPath, status, policy); err != nil {
		return err
	}
	logLine(m, "cut over: %s now runs on %s", m.TenantName, m.TargetServerName)
	return store.AppendCloudTenantLog(ctx, tx, *m.TargetTenantID, logText, maxLogBytes)
}

// finishMigration closes a migration: final status, tenant state and the
// transfer key dropped.
func finishMigration(ctx context.Context, tx pgx.Tx, m *store.CloudMigration) error {
	now := time.Now()
	m.FinishedAt = &now
	m.SSHKeySealed = nil
	m.Stage = StageDone
	if m.Kind == KindPreflight && m.FailedStage == nil {
		if fails := failedChecks(*m); len(fails) > 0 {
			labels := make([]string, len(fails))
			for i, c := range fails {
				labels[i] = c.Label
			}
			msg := "failed checks: " + strings.Join(labels, ", ")
			m.Error = &msg
			st := StageRevoke
			m.FailedStage = &st
		}
	}
	switch {
	case m.FailedStage == nil:
		m.Status = "succeeded"
		logLine(m, "finished")
	case *m.FailedStage == cancelledMarker:
		m.Status = "cancelled"
	default:
		m.Status = "failed"
	}
	if m.Status != "succeeded" {
		if m.Kind == KindMove && m.CloudTenantID != nil {
			var lastErr *string
			if m.Status == "failed" && m.Error != nil {
				msg := "move to " + m.TargetServerName + " failed: " + *m.Error
				lastErr = &msg
			}
			status := m.SourceStatus
			if m.Status == "failed" && hasWarning(m, "could not be restarted") {
				status = "error"
			}
			if err := store.SetCloudTenantStatus(ctx, tx, *m.CloudTenantID, status, lastErr); err != nil {
				return err
			}
		}
		if m.Kind == KindCopy && m.TargetTenantID != nil {
			id := *m.TargetTenantID
			m.TargetTenantID = nil
			if err := store.SaveCloudMigration(ctx, tx, *m); err != nil {
				return err
			}
			if err := store.DeleteCloudTenant(ctx, tx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		logLine(m, "%s", m.Status)
	}
	return store.SaveCloudMigration(ctx, tx, *m)
}

func hasWarning(m *store.CloudMigration, sub string) bool {
	for _, w := range m.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func firstOr(kvs []KV, key, def string) string {
	if v, ok := firstValue(kvs, key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

func epochOr(kvs []KV, key string, def time.Time) *time.Time {
	if v, ok := firstValue(kvs, key); ok {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
			t := time.Unix(n, 0)
			// Clock skew guard: an agent clock far off is ignored.
			if d := time.Since(t); d > -time.Hour && d < 7*24*time.Hour {
				return &t
			}
		}
	}
	return &def
}

// backupCheckParams are the destination parameters prepare uses to check
// a tenant's backup destination from the target.
func backupCheckParams(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID, policyID, cloudTenantID uuid.UUID) (map[string]string, error) {
	pol, err := store.GetBackupPolicy(ctx, tx, policyID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d, err := store.GetBackupDestination(ctx, tx, pol.DestinationID)
	if err != nil {
		return nil, err
	}
	sec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return nil, err
	}
	t, err := store.GetCloudTenant(ctx, tx, cloudTenantID)
	if err != nil {
		return nil, err
	}
	return DestParams(d, sec, RepoName(t))
}

func recordReachability(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, policyID *uuid.UUID, serverID uuid.UUID, ok bool, kvs []KV) error {
	if policyID == nil {
		return nil
	}
	pol, err := store.GetBackupPolicy(ctx, tx, *policyID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var msg *string
	if !ok {
		v, _ := firstValue(kvs, "restic_error")
		if v == "" {
			v = "unreachable"
		}
		msg = &v
	}
	return store.UpsertBackupReachability(ctx, tx, tenantID, pol.DestinationID, serverID, ok, msg)
}

// Stuck-step detection. Jobs stay "sent" until their result arrives, so a
// step whose server went offline, or whose agent died mid-run, would hold
// the migration until the job expires (up to a day; a week for clean-up
// steps). Such a step can be aborted by hand.
const (
	// agentOfflineAfter matches the API's online window.
	agentOfflineAfter = 90 * time.Second
	// overdueGrace is added to a step's timeout before it counts as lost.
	overdueGrace = 5 * time.Minute
	// idleStall: a running migration with no task for this long is not
	// advancing (e.g. its next step keeps failing to be queued).
	idleStall = 3 * time.Minute
)

// cancelGrace is how long a cancelled move's running step gets to end by
// itself before it can be aborted.
const cancelGrace = 2 * time.Minute

func beforeFreeze(stage string) bool {
	switch stage {
	case StageQueued, StagePrepare, StageSync, StageReady:
		return true
	}
	return false
}

// StuckReason explains why the migration's current step may be aborted,
// or returns "" while it is making (or may still make) progress.
func StuckReason(m store.CloudMigration, job *store.JobProgress, now time.Time) string {
	if !m.Active() || m.Status == "queued" || m.Stage == StageReady {
		return ""
	}
	if m.ActiveJobID == nil || job == nil {
		if now.Sub(m.UpdatedAt) > idleStall {
			return "the migration has not advanced for a few minutes"
		}
		return ""
	}
	switch job.Status {
	case "pending", "sent":
	default:
		return "" // finished; its result is being applied
	}
	if job.DeviceStatus != "active" {
		return "the server's device is decommissioned"
	}
	if job.DeviceLastSeen == nil || now.Sub(*job.DeviceLastSeen) > agentOfflineAfter {
		return "the server's agent is offline"
	}
	since := job.CreatedAt
	if job.SentAt != nil {
		since = *job.SentAt
	}
	// Cancelled before the freeze: the tenant still runs on the source, so
	// giving up on a step that doesn't stop (e.g. a hung copy with a day's
	// time limit) is safe once it had a moment to notice.
	if m.CancelRequested && m.FailedStage == nil && beforeFreeze(m.Stage) && now.Sub(m.UpdatedAt) > cancelGrace {
		return "cancelled, but the running step hasn't stopped"
	}
	if now.Sub(since) > time.Duration(job.TimeoutS)*time.Second+overdueGrace {
		return "the step has run past its time limit without reporting back"
	}
	return ""
}

// AbortMigrationStep gives up on a stuck step: its job is completed as
// failed (a late real result is then ignored) and the migration takes the
// recovery path from there (restart the source if it was frozen, clean up
// the target). Aborting a recovery step skips it with a warning, so
// repeated aborts always end the migration.
func AbortMigrationStep(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID, id uuid.UUID, who string) ([]Task, error) {
	m, err := store.GetCloudMigrationForUpdate(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	msg := "aborted by " + who + " (the step was stuck)"
	if m.ActiveJobID == nil {
		failStage(&m, msg)
		if err := store.SaveCloudMigration(ctx, tx, m); err != nil {
			return nil, err
		}
		if box == nil {
			return nil, nil
		}
		return AdvanceMigration(ctx, tx, box, tenantID, id)
	}
	t, err := store.GetCloudTask(ctx, tx, *m.ActiveJobID)
	if err != nil {
		return nil, err
	}
	exit := 1
	now := time.Now()
	if err := store.CompleteJob(ctx, tx, t.CommandID, "failed", "ERROR: "+msg+"\n", &exit, now, now); err != nil {
		return nil, err
	}
	return ApplyResult(ctx, tx, box, tenantID, t.CommandID)
}

// MigrationKeyFrom is the from= restriction of a move's one-off transfer
// key: within a cluster, the source's private and public addresses (when
// they are IPs), so the key works from the source only, not from any host
// that can reach the target's sshd while the move runs. "" between
// clusters or outside one, where the source's address as the target sees
// it (NAT) isn't known; the key is still forced to rsync into the one
// folder and revoked when the move ends.
func MigrationKeyFrom(src, dst store.CloudServer) string {
	if src.ClusterID == nil || dst.ClusterID == nil || *src.ClusterID != *dst.ClusterID {
		return ""
	}
	var out []string
	for _, a := range []string{src.PrivateAddress, src.PublicHost} {
		if ip := net.ParseIP(strings.TrimSpace(a)); ip != nil && !slices.Contains(out, ip.String()) {
			out = append(out, ip.String())
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, ",")
}

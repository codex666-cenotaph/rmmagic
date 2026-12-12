package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// CloudManager tenant migration: move a tenant to another server (the
// record follows it) or copy it there as a new tenant. Both run the
// staged copy → freeze → delta → start chain in internal/cloud/migrate.go;
// these handlers create, list, cancel and cut over migrations.

type cloudMigrationJSON struct {
	ID               uuid.UUID      `json:"id"`
	Kind             string         `json:"kind"`
	CloudTenantID    *uuid.UUID     `json:"cloud_tenant_id"`
	TargetTenantID   *uuid.UUID     `json:"target_tenant_id"`
	TenantName       string         `json:"tenant_name"`
	TargetName       string         `json:"target_name"`
	SourceServerID   uuid.UUID      `json:"source_server_id"`
	SourceServerName string         `json:"source_server_name"`
	TargetServerID   uuid.UUID      `json:"target_server_id"`
	TargetServerName string         `json:"target_server_name"`
	TargetPath       string         `json:"target_path"`
	TargetPorts      map[string]int `json:"target_ports"`
	TransferHost     string         `json:"transfer_host"`
	TargetAddresses  []string       `json:"target_addresses"`
	AutoCutover      bool           `json:"auto_cutover"`
	RemoveSource     bool           `json:"remove_source"`
	StartTarget      bool           `json:"start_target"`
	BackupPolicyID   *uuid.UUID     `json:"backup_policy_id"`
	BackupReachable  *bool          `json:"backup_reachable"`
	Status           string         `json:"status"`
	Stage            string         `json:"stage"`
	FailedStage      *string        `json:"failed_stage"`
	LivePasses       int            `json:"live_passes"`
	LastPassSeconds  *int           `json:"last_pass_seconds"`
	TransferredBytes int64          `json:"transferred_bytes"`
	CancelRequested  bool           `json:"cancel_requested"`
	FrozenAt         *time.Time     `json:"frozen_at"`
	UnfrozenAt       *time.Time     `json:"unfrozen_at"`
	// Seconds the tenant was (or has so far been) unavailable.
	DowntimeSeconds *float64        `json:"downtime_seconds"`
	Error           *string         `json:"error"`
	Warnings        []string        `json:"warnings"`
	Log             string          `json:"log,omitempty"`
	ActiveTaskID    *uuid.UUID      `json:"active_task_id"`
	ActiveTaskState *string         `json:"active_task_status"`
	Checks          json.RawMessage `json:"checks"`
	// Why the current step may be aborted ("" = it is progressing).
	StuckReason string     `json:"stuck_reason"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

func toCloudMigrationJSON(m store.CloudMigration, withLog bool) cloudMigrationJSON {
	j := cloudMigrationJSON{
		ID: m.ID, Kind: m.Kind, CloudTenantID: m.CloudTenantID, TargetTenantID: m.TargetTenantID,
		TenantName: m.TenantName, TargetName: m.TargetName,
		SourceServerID: m.SourceServerID, SourceServerName: m.SourceServerName,
		TargetServerID: m.TargetServerID, TargetServerName: m.TargetServerName,
		TargetPath:   m.TargetPath,
		TargetPorts:  m.TargetPorts,
		TransferHost: m.TransferHost, TargetAddresses: m.TargetAddresses, AutoCutover: m.AutoCutover, RemoveSource: m.RemoveSource,
		StartTarget: m.StartTarget, BackupPolicyID: m.BackupPolicyID, BackupReachable: m.BackupReachable,
		Status: m.Status, Stage: m.Stage, FailedStage: m.FailedStage, LivePasses: m.LivePasses,
		LastPassSeconds: m.LastPassSeconds, TransferredBytes: m.TransferredBytes,
		CancelRequested: m.CancelRequested, FrozenAt: m.FrozenAt, UnfrozenAt: m.UnfrozenAt,
		Error: m.Error, Warnings: m.Warnings, ActiveTaskID: m.ActiveJobID, ActiveTaskState: m.ActiveJobState,
		CreatedAt: m.CreatedAt, StartedAt: m.StartedAt, FinishedAt: m.FinishedAt,
		Checks: m.Checks,
	}
	if len(j.Checks) == 0 {
		j.Checks = json.RawMessage("[]")
	}
	if m.FrozenAt != nil && m.SourceStatus == "running" {
		end := time.Now()
		switch {
		case m.UnfrozenAt != nil:
			end = *m.UnfrozenAt
		case m.FinishedAt != nil:
			end = *m.FinishedAt
		}
		d := max(end.Sub(*m.FrozenAt).Seconds(), 0)
		j.DowntimeSeconds = &d
	}
	if withLog {
		j.Log = m.Log
	}
	return j
}

// withStuck fills stuck_reason for an active migration.
func withStuck(ctx context.Context, tx pgx.Tx, m store.CloudMigration, j cloudMigrationJSON) (cloudMigrationJSON, error) {
	if !m.Active() {
		return j, nil
	}
	var jp *store.JobProgress
	if m.ActiveJobID != nil {
		p, err := store.GetJobProgress(ctx, tx, *m.ActiveJobID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return j, err
		}
		if err == nil {
			jp = &p
		}
	}
	j.StuckReason = cloud.StuckReason(m, jp, time.Now())
	return j, nil
}

type createMigrationReq struct {
	TenantIDs      []uuid.UUID          `json:"tenant_ids"`
	TargetServerID uuid.UUID            `json:"target_server_id"`
	Mode           string               `json:"mode"` // move | copy
	AutoCutover    *bool                `json:"auto_cutover"`
	RemoveSource   bool                 `json:"remove_source"`
	StartCopy      bool                 `json:"start_copy"`
	TargetNames    map[uuid.UUID]string `json:"target_names"`
	NameSuffix     string               `json:"name_suffix"`
	TransferHost   string               `json:"transfer_host"`
}

func (s *Server) handleCreateCloudMigrations(w http.ResponseWriter, r *http.Request) {
	s.createCloudMigrations(w, r, false)
}

// handlePreflightCloudMigrations runs the same request as a test: per
// tenant, the target is prepared (sshd, key, folder, Docker, backup
// destination), the source logs in with the transfer key and copies a test
// payload, the target verifies it and checks disk space, and everything is
// cleaned up. The tenants are not touched; results are the migrations'
// checks.
func (s *Server) handlePreflightCloudMigrations(w http.ResponseWriter, r *http.Request) {
	s.createCloudMigrations(w, r, true)
}

func (s *Server) createCloudMigrations(w http.ResponseWriter, r *http.Request, preflight bool) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req createMigrationReq
	if !decodeJSON(w, r, &req) {
		return
	}
	switch {
	case req.Mode != "move" && req.Mode != "copy":
		writeError(w, http.StatusBadRequest, "mode must be move or copy")
		return
	case len(req.TenantIDs) == 0 || len(req.TenantIDs) > 100:
		writeError(w, http.StatusBadRequest, "select 1-100 tenants")
		return
	case req.TargetServerID == uuid.Nil:
		writeError(w, http.StatusBadRequest, "target_server_id is required")
		return
	}
	req.TransferHost = strings.TrimSpace(req.TransferHost)
	if req.TransferHost != "" && !cloud.HostRe.MatchString(req.TransferHost) {
		writeError(w, http.StatusBadRequest, "transfer_host must be a hostname or IPv4 address")
		return
	}
	if req.NameSuffix == "" {
		req.NameSuffix = "-copy"
	}
	auto := true
	if req.AutoCutover != nil {
		auto = *req.AutoCutover
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range req.TenantIDs {
		if seen[id] {
			writeError(w, http.StatusBadRequest, "duplicate tenant in selection")
			return
		}
		seen[id] = true
	}

	ids := []uuid.UUID{}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		dst, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, req.TargetServerID)
		if err != nil {
			return err
		}
		if dst.DeviceStatus != "active" {
			return errCloudConflict{"the target server is decommissioned"}
		}
		if err := refuseProxyServer(ctx, tx, dst); err != nil {
			return err
		}
		if err := store.LockCloudServer(ctx, tx, dst.ID); err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		root := cloud.DataRootFor(dst, set)
		host := req.TransferHost
		if host == "" {
			// Within a cluster the servers reach each other on their
			// private addresses.
			host = cloud.UpstreamAddress(dst)
		}
		for _, tid := range req.TenantIDs {
			t, src, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, tid, true)
			if err != nil {
				return err
			}
			if src.ID == dst.ID && req.Mode == "move" {
				return errCloudConflict{t.DisplayName + " already runs on " + dst.Name}
			}
			if preflight {
				// nothing below applies: the tenant is left alone
			} else if t.Status != "running" && t.Status != "stopped" {
				return errCloudConflict{t.DisplayName + " is " + t.Status + "; only running or stopped tenants can be moved or copied"}
			}
			if preflight {
				// skip the in-flight checks
			} else if taskActive(t) {
				return errCloudConflict{"another task is still running for " + t.DisplayName}
			}
			if preflight {
				// tests may run beside anything
			} else if _, err := store.ActiveMigrationOf(ctx, tx, t.ID); err == nil {
				return errCloudConflict{t.DisplayName + " is already being moved or copied"}
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if !preflight {
				if busy, err := store.HasRunningCloudBackup(ctx, tx, t.ID); err != nil {
					return err
				} else if busy {
					return errCloudConflict{"a backup or restore of " + t.DisplayName + " is running"}
				}
			}
			targetName := t.Name
			if req.Mode == "copy" {
				targetName = strings.TrimSpace(req.TargetNames[t.ID])
				if targetName == "" {
					targetName = t.Name + req.NameSuffix
				}
				if !cloud.SlugRe.MatchString(targetName) {
					return errBadRequest{"copy name " + targetName + " must be 2-41 lowercase letters, digits or dashes"}
				}
			}
			// The ports of what the tenant runs, free on the target (a
			// test reserves none).
			targetPorts := map[string]int{}
			if !preflight {
				spec, _, err := cloud.TenantSpec(ctx, tx, t, false)
				if err != nil {
					return err
				}
				reqs := make([]store.PortRequest, len(spec.Ports))
				for i, port := range spec.Ports {
					reqs[i] = store.PortRequest{Key: port.Key, Base: port.Base}
				}
				if targetPorts, err = store.PickCloudPorts(ctx, tx, dst.ID, nil, reqs); err != nil {
					return err
				}
			}
			priv, pub, err := cloud.NewSSHKey()
			if err != nil {
				return err
			}
			migID := uuid.New()
			sealedKey, err := cloud.SealMigrationKey(s.Box, p.TenantID, migID, priv)
			if err != nil {
				return err
			}
			m := store.CloudMigration{
				ID: migID, Kind: req.Mode, CloudTenantID: &t.ID, TenantName: t.Name, TargetName: targetName,
				SourceServerID: src.ID, TargetServerID: dst.ID, SourcePath: t.DataPath,
				TargetPath:   root + "/" + targetName,
				TargetPorts:  targetPorts,
				TransferHost: host, SSHKeySealed: sealedKey, SSHPublicKey: pub,
				SourceStatus: t.Status, AutoCutover: auto, CreatedBy: userIDPtr(p),
			}
			switch {
			case preflight:
				m.Kind = cloud.KindPreflight
				m.StartTarget = false
				cloud.SetChecks(&m, preflightServerChecks(ctx, tx, req.Mode, t, src, dst, targetName))
				if req.Mode == "move" {
					m.BackupPolicyID = t.BackupPolicyID // checked from the target
				}
			case req.Mode == "move":
				m.RemoveSource = req.RemoveSource
				m.StartTarget = t.Status == "running"
				m.BackupPolicyID = t.BackupPolicyID
				m.TargetTenantID = &t.ID
				if err := store.SetCloudTenantStatus(ctx, tx, t.ID, "migrating", nil); err != nil {
					return err
				}
			case req.Mode == "copy":
				// The copy is a new tenant record from the start: it holds the
				// ports and name, and shares the source's credentials (its
				// database carries them).
				m.StartTarget = req.StartCopy
				sec, err := cloud.OpenSecrets(s.Box, p.TenantID, t.ID, t.SecretsSealed)
				if err != nil {
					return err
				}
				copyID := uuid.New()
				sealed, err := cloud.SealSecrets(s.Box, p.TenantID, copyID, sec)
				if err != nil {
					return err
				}
				if err := store.CreateCloudTenant(ctx, tx, p.TenantID, store.NewCloudTenant{
					ID: copyID, ServerID: dst.ID, CustomerID: t.CustomerID, Name: targetName, DisplayName: t.DisplayName + " (copy)",
					AdminEmail:    t.AdminEmail,
					SecretsSealed: sealed, DataPath: m.TargetPath, MaxUsers: t.MaxUsers, StorageGB: t.StorageGB,
					Status: "migrating",
					// A copy runs exactly what its source runs: same template,
					// spec, inputs and pinned images.
					TemplateID: t.TemplateID, TemplateVersion: t.TemplateVersion, Spec: t.Spec,
					Variables: t.Variables, Images: t.Images,
				}); err != nil {
					if isUniqueViolation(err) {
						return errCloudConflict{"a tenant named " + targetName + " already exists"}
					}
					return err
				}
				if err := store.SetCloudTenantPorts(ctx, tx, copyID, dst.ID, targetPorts); err != nil {
					return err
				}
				m.TargetTenantID = &copyID
			}
			if _, err := store.InsertCloudMigration(ctx, tx, p.TenantID, m); err != nil {
				return err
			}
			ids = append(ids, migID)
			action := "cloud.tenant." + req.Mode
			if preflight {
				action = "cloud.tenant.preflight"
			}
			if err := recordAudit(ctx, tx, action, "cloud_tenant", t.ID, map[string]any{
				"name": t.Name, "from": src.Name, "to": dst.Name, "migration_id": migID, "target_name": targetName,
			}); err != nil {
				return err
			}
		}
		// Start what the concurrency limit allows right away.
		for _, id := range ids {
			more, err := cloud.AdvanceMigration(ctx, tx, s.Box, p.TenantID, id)
			if err != nil {
				return err
			}
			tasks = append(tasks, more...)
		}
		return nil
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusAccepted, map[string]any{"migration_ids": ids})
}

// migrationVisible: the caller can see both ends of the migration.
func migrationVisible(r *http.Request, tx pgx.Tx, perm auth.Permission, m store.CloudMigration) error {
	for _, id := range []uuid.UUID{m.SourceServerID, m.TargetServerID} {
		if _, err := getAuthorizedCloudServer(r.Context(), tx, perm, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleListCloudMigrations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var tenantFilter *uuid.UUID
	if v := r.URL.Query().Get("tenant_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid tenant_id")
			return
		}
		tenantFilter = &id
	}
	recent := 7 * 24 * time.Hour
	if tenantFilter != nil {
		recent = 365 * 24 * time.Hour
	}
	out := []cloudMigrationJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		list, err := store.ListCloudMigrations(ctx, tx, tenantFilter, recent, 100, false)
		if err != nil {
			return err
		}
		for _, m := range list {
			if migrationVisible(r, tx, auth.PermCloudRead, m) == nil {
				j, err := withStuck(ctx, tx, m, toCloudMigrationJSON(m, false))
				if err != nil {
					return err
				}
				out = append(out, j)
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"migrations": out})
}

func (s *Server) handleGetCloudMigration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudMigrationJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		m, err := store.GetCloudMigration(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := migrationVisible(r, tx, auth.PermCloudRead, m); err != nil {
			return err
		}
		out, err = withStuck(ctx, tx, m, toCloudMigrationJSON(m, true))
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// migrationControl is the shared body of cancel and cutover.
func (s *Server) migrationControl(w http.ResponseWriter, r *http.Request, action string,
	apply func(m *store.CloudMigration) error) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		m, err := store.GetCloudMigrationForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := migrationVisible(r, tx, auth.PermCloudManage, m); err != nil {
			return err
		}
		if !m.Active() {
			return errCloudConflict{"the migration has already ended"}
		}
		if err := apply(&m); err != nil {
			return err
		}
		if err := store.SaveCloudMigration(ctx, tx, m); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.migration."+action, "cloud_migration", m.ID,
			map[string]any{"tenant": m.TenantName, "stage": m.Stage}); err != nil {
			return err
		}
		if m.ActiveJobID == nil {
			tasks, err = cloud.AdvanceMigration(ctx, tx, s.Box, p.TenantID, m.ID)
			if errors.Is(err, cloud.ErrNoMasterKey) {
				return nil
			}
			return err
		}
		return nil
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

func (s *Server) handleCancelCloudMigration(w http.ResponseWriter, r *http.Request) {
	s.migrationControl(w, r, "cancel", func(m *store.CloudMigration) error {
		switch m.Stage {
		case cloud.StageQueued, cloud.StagePrepare, cloud.StageSync, cloud.StageReady:
		default:
			return errCloudConflict{"the tenant is already frozen for the cutover; the migration can no longer be cancelled"}
		}
		if m.FailedStage != nil {
			return errCloudConflict{"the migration is already cleaning up"}
		}
		m.CancelRequested = true
		return nil
	})
}

func (s *Server) handleCutoverCloudMigration(w http.ResponseWriter, r *http.Request) {
	s.migrationControl(w, r, "cutover", func(m *store.CloudMigration) error {
		if m.CancelRequested || m.FailedStage != nil {
			return errCloudConflict{"the migration is being cancelled"}
		}
		switch m.Stage {
		case cloud.StageReady, cloud.StageSync, cloud.StagePrepare, cloud.StageQueued:
			// Before ready, this just turns on the automatic cutover.
			m.CutoverRequested = true
			return nil
		}
		return errCloudConflict{"the cutover is already under way"}
	})
}

// handleAbortCloudMigration gives up on a stuck step (server offline,
// agent gone, or overdue): the migration takes its recovery path from
// there. Refused while the step is still progressing.
func (s *Server) handleAbortCloudMigration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		m, err := store.GetCloudMigration(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := migrationVisible(r, tx, auth.PermCloudManage, m); err != nil {
			return err
		}
		if !m.Active() {
			return errCloudConflict{"the migration has already ended"}
		}
		j, err := withStuck(ctx, tx, m, cloudMigrationJSON{})
		if err != nil {
			return err
		}
		if j.StuckReason == "" {
			return errCloudConflict{"the current step is still in progress; cancel it (before the freeze) or wait for it"}
		}
		who := "a user"
		if me, err := store.GetUser(ctx, tx, p.UserID); err == nil {
			who = me.Email
		}
		tasks, err = cloud.AbortMigrationStep(ctx, tx, s.Box, p.TenantID, id, who)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.migration.abort", "cloud_migration", id,
			map[string]any{"tenant": m.TenantName, "stage": m.Stage, "reason": j.StuckReason})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

// preflightServerChecks are the checks the control plane can make itself:
// both agents online, and for a copy, its tenant ID still free.
func preflightServerChecks(ctx context.Context, tx pgx.Tx, mode string, t store.CloudTenant,
	src, dst store.CloudServer, targetName string) []cloud.Check {
	var cs []cloud.Check
	for _, x := range []struct {
		id, role string
		srv      store.CloudServer
	}{{"source_online", "Source", src}, {"target_online", "Target", dst}} {
		c := cloud.Check{ID: x.id, Label: x.role + " server", Status: "ok", Detail: x.srv.Name + "'s agent is online"}
		if x.srv.DeviceLastSeen == nil || time.Since(*x.srv.DeviceLastSeen) > onlineWindow {
			c.Status, c.Detail = "warn", x.srv.Name+"'s agent is offline; the test waits until it reconnects"
		}
		cs = append(cs, c)
	}
	if mode == "copy" {
		c := cloud.Check{ID: "copy_name", Label: "Copy's tenant ID", Status: "ok", Detail: targetName + " is available"}
		if all, err := store.ListCloudTenants(ctx, tx, nil); err == nil {
			for _, o := range all {
				if o.Name == targetName {
					c.Status, c.Detail = "fail", "a tenant named "+targetName+" already exists"
				}
			}
		}
		cs = append(cs, c)
	}
	if t.Status != "running" && t.Status != "stopped" {
		cs = append(cs, cloud.Check{ID: "tenant_state", Label: "Tenant state", Status: "fail",
			Detail: t.DisplayName + " is " + t.Status + "; only running or stopped tenants can be moved or copied"})
	}
	return cs
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// CloudManager backups. Destinations and policies are tenant-wide
// configuration (part of Cloud Settings): reading needs cloud.read,
// changing them a tenant-wide cloud.manage. Running and restoring backups
// is authorized at the tenant's server, like other tenant actions.

func requireTenantWideManage(p *auth.Principal) error {
	if !p.HasTenantWide(auth.PermCloudManage) {
		return errForbiddenCloud
	}
	return nil
}

// errForbiddenCloud is a 403 (configuration the caller may see but not change).
var errForbiddenCloud = errors.New("changing backup configuration needs tenant-wide cloud.manage")

func (s *Server) writeBackupTxError(w http.ResponseWriter, err error) bool {
	if errors.Is(err, errForbiddenCloud) {
		writeError(w, http.StatusForbidden, err.Error())
		return true
	}
	if errors.Is(err, cloud.ErrNoBackupPolicy) || errors.Is(err, cloud.ErrNotRestorable) {
		writeError(w, http.StatusConflict, err.Error())
		return true
	}
	var ie cloud.InputError
	if errors.As(err, &ie) {
		writeError(w, http.StatusBadRequest, ie.Msg)
		return true
	}
	return s.writeCloudTxError(w, err)
}

// --- destinations ---

type backupDestJSON struct {
	ID        uuid.UUID        `json:"id"`
	Name      string           `json:"name"`
	Kind      string           `json:"kind"`
	Config    cloud.DestConfig `json:"config"`
	Location  string           `json:"location"`
	HasSSHKey bool             `json:"has_ssh_key"`
	HasS3Keys bool             `json:"has_s3_keys"`
	// STSURL: where temporary keys are requested (s3 with sts credentials).
	STSURL       string                     `json:"sts_url,omitempty"`
	PolicyCount  int                        `json:"policy_count"`
	Reachability []store.BackupReachability `json:"reachability"`
	CreatedAt    time.Time                  `json:"created_at"`
	UpdatedAt    time.Time                  `json:"updated_at"`
}

func (s *Server) toBackupDestJSON(tenantID uuid.UUID, d store.BackupDestination, policies int,
	reach []store.BackupReachability) backupDestJSON {
	var c cloud.DestConfig
	_ = json.Unmarshal(d.Config, &c)
	j := backupDestJSON{ID: d.ID, Name: d.Name, Kind: d.Kind, Config: c, Location: c.Describe(d.Kind),
		PolicyCount: policies, Reachability: []store.BackupReachability{}, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	if sec, err := cloud.OpenDestSecrets(s.Box, tenantID, d.ID, d.SecretsSealed); err == nil {
		j.HasSSHKey = sec.SSHKey != ""
		j.HasS3Keys = sec.S3AccessKey != "" && sec.S3SecretKey != ""
	}
	if d.Kind == cloud.DestS3 && c.Credentials == cloud.CredsSTS {
		j.STSURL = c.STSURL()
	}
	for _, r := range reach {
		if r.DestinationID == d.ID {
			j.Reachability = append(j.Reachability, r)
		}
	}
	return j
}

func (s *Server) handleListBackupDestinations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []backupDestJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		list, err := store.ListBackupDestinations(ctx, tx)
		if err != nil {
			return err
		}
		pols, err := store.ListBackupPolicies(ctx, tx)
		if err != nil {
			return err
		}
		counts := map[uuid.UUID]int{}
		for _, pl := range pols {
			counts[pl.DestinationID]++
		}
		reach, err := store.ListBackupReachability(ctx, tx)
		if err != nil {
			return err
		}
		for _, d := range list {
			out = append(out, s.toBackupDestJSON(p.TenantID, d, counts[d.ID], reach))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"destinations": out})
}

type backupDestReq struct {
	Name          string           `json:"name"`
	Kind          string           `json:"kind"`
	Config        cloud.DestConfig `json:"config"`
	RepoPassword  string           `json:"repo_password"`
	SSHPrivateKey string           `json:"ssh_private_key"`
	S3AccessKey   string           `json:"s3_access_key"`
	S3SecretKey   string           `json:"s3_secret_key"`
}

// build validates the request and merges it with the existing secrets
// (empty secret fields keep what is stored).
func (req *backupDestReq) build(old *cloud.DestSecrets) (cloud.DestSecrets, string) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 128 {
		return cloud.DestSecrets{}, "name is required (max 128 characters)"
	}
	if msg := cloud.ValidateDest(req.Kind, &req.Config); msg != "" {
		return cloud.DestSecrets{}, msg
	}
	sec := cloud.DestSecrets{}
	if old != nil {
		sec = *old
	}
	if req.RepoPassword != "" {
		if old != nil && old.RepoPassword != req.RepoPassword {
			return sec, "the repository password can't be changed: existing backups are encrypted with it"
		}
		if len(req.RepoPassword) < 12 || len(req.RepoPassword) > 256 {
			return sec, "repository password must be 12-256 characters"
		}
		sec.RepoPassword = req.RepoPassword
	}
	if sec.RepoPassword == "" {
		pw, err := cloud.RandomPassword(40)
		if err != nil {
			return sec, "internal error"
		}
		sec.RepoPassword = pw
	}
	switch req.Kind {
	case cloud.DestSFTP:
		if k := strings.TrimSpace(req.SSHPrivateKey); k != "" {
			pub, err := cloud.PublicKeyOf(k)
			if err != nil {
				return sec, err.Error()
			}
			sec.SSHKey = k + "\n"
			req.Config.PublicKey = pub
		}
		if sec.SSHKey == "" {
			priv, pub, err := cloud.NewSSHKey()
			if err != nil {
				return sec, "internal error"
			}
			sec.SSHKey = priv
			req.Config.PublicKey = pub
		} else if req.Config.PublicKey == "" {
			req.Config.PublicKey, _ = cloud.PublicKeyOf(sec.SSHKey)
		}
		sec.S3AccessKey, sec.S3SecretKey = "", ""
	case cloud.DestS3:
		if req.S3AccessKey != "" {
			sec.S3AccessKey = strings.TrimSpace(req.S3AccessKey)
		}
		if req.S3SecretKey != "" {
			sec.S3SecretKey = strings.TrimSpace(req.S3SecretKey)
		}
		if sec.S3AccessKey == "" || sec.S3SecretKey == "" {
			return sec, "S3 access key and secret key are required"
		}
		sec.SSHKey = ""
	default:
		sec.SSHKey, sec.S3AccessKey, sec.S3SecretKey = "", "", ""
	}
	return sec, ""
}

// checkSTS: a destination that hands out temporary keys is only saved
// once the RMM server got one from its STS endpoint.
func checkSTS(kind string, c cloud.DestConfig, sec cloud.DestSecrets) string {
	if kind != cloud.DestS3 || c.Credentials != cloud.CredsSTS {
		return ""
	}
	if err := cloud.TestSTS(c, sec); err != nil {
		return err.Error() + " (the RMM server itself requests temporary keys: it must reach " + c.STSURL() + ")"
	}
	return ""
}

func (s *Server) handleCreateBackupDestination(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req backupDestReq
	if !decodeJSON(w, r, &req) {
		return
	}
	sec, msg := req.build(nil)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := checkSTS(req.Kind, req.Config, sec); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	id := uuid.New()
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		sealed, err := cloud.SealDestSecrets(s.Box, p.TenantID, id, sec)
		if err != nil {
			return err
		}
		cfg, _ := json.Marshal(req.Config)
		if err := store.CreateBackupDestination(ctx, tx, p.TenantID, store.BackupDestination{
			ID: id, Name: req.Name, Kind: req.Kind, Config: cfg, SecretsSealed: sealed}); err != nil {
			if isUniqueViolation(err) {
				return errCloudConflict{"a destination with that name exists"}
			}
			return err
		}
		return recordAudit(ctx, tx, "cloud.backup_destination.create", "cloud_backup_destination", id,
			map[string]any{"name": req.Name, "kind": req.Kind, "location": req.Config.Describe(req.Kind),
				"credentials": req.Config.Credentials})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "public_key": req.Config.PublicKey})
}

func (s *Server) handleUpdateBackupDestination(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req backupDestReq
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		d, err := store.GetBackupDestination(ctx, tx, id)
		if err != nil {
			return err
		}
		old, err := cloud.OpenDestSecrets(s.Box, p.TenantID, id, d.SecretsSealed)
		if err != nil {
			return err
		}
		var oldCfg cloud.DestConfig
		_ = json.Unmarshal(d.Config, &oldCfg)
		if req.Kind == cloud.DestSFTP && req.SSHPrivateKey == "" {
			req.Config.PublicKey = oldCfg.PublicKey
		}
		sec, msg := req.build(&old)
		if msg != "" {
			return errBadRequest{msg}
		}
		if msg := checkSTS(req.Kind, req.Config, sec); msg != "" {
			return errBadRequest{msg}
		}
		sealed, err := cloud.SealDestSecrets(s.Box, p.TenantID, id, sec)
		if err != nil {
			return err
		}
		cfg, _ := json.Marshal(req.Config)
		d.Name, d.Kind, d.Config, d.SecretsSealed = req.Name, req.Kind, cfg, sealed
		if err := store.UpdateBackupDestination(ctx, tx, d); err != nil {
			if isUniqueViolation(err) {
				return errCloudConflict{"a destination with that name exists"}
			}
			return err
		}
		return recordAudit(ctx, tx, "cloud.backup_destination.update", "cloud_backup_destination", id,
			map[string]any{"name": req.Name, "kind": req.Kind, "location": req.Config.Describe(req.Kind),
				"credentials": req.Config.Credentials})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteBackupDestination(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		d, err := store.GetBackupDestination(ctx, tx, id)
		if err != nil {
			return err
		}
		n, err := store.CountPoliciesUsingDestination(ctx, tx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errCloudConflict{"policies still use this destination; change or delete them first"}
		}
		if err := store.DeleteBackupDestination(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.backup_destination.delete", "cloud_backup_destination", id,
			map[string]any{"name": d.Name})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleBackupDestinationSecret reveals the restic repository password,
// needed to read the backups outside the RMM (disaster recovery).
func (s *Server) handleBackupDestinationSecret(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var pw string
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		d, err := store.GetBackupDestination(ctx, tx, id)
		if err != nil {
			return err
		}
		sec, err := cloud.OpenDestSecrets(s.Box, p.TenantID, id, d.SecretsSealed)
		if err != nil {
			return err
		}
		pw = sec.RepoPassword
		return recordAudit(ctx, tx, "cloud.backup_destination.reveal_password", "cloud_backup_destination", id,
			map[string]any{"name": d.Name})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repo_password": pw})
}

func (s *Server) handleTestBackupDestination(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		ServerID uuid.UUID `json:"server_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var task cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, req.ServerID)
		if err != nil {
			return err
		}
		d, err := store.GetBackupDestination(ctx, tx, id)
		if err != nil {
			return err
		}
		task, err = cloud.StartBackupCheck(ctx, tx, s.Box, p.TenantID, d, cs, userIDPtr(p))
		return err
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID})
}

// --- policies ---

func (s *Server) handleListBackupPolicies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var out []store.BackupPolicy
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		out, err = store.ListBackupPolicies(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": out})
}

func validatePolicy(pl *store.BackupPolicy) string {
	pl.Name = strings.TrimSpace(pl.Name)
	switch {
	case pl.Name == "" || len(pl.Name) > 128:
		return "name is required (max 128 characters)"
	case pl.DestinationID == uuid.Nil:
		return "destination_id is required"
	case pl.IntervalHours < 1 || pl.IntervalHours > 720:
		return "interval_hours must be 1-720"
	case pl.RunAtHour != nil && (*pl.RunAtHour < 0 || *pl.RunAtHour > 23):
		return "run_at_hour must be 0-23"
	}
	for _, k := range []int{pl.KeepLast, pl.KeepDaily, pl.KeepWeekly, pl.KeepMonthly} {
		if k < 0 || k > 1000 {
			return "keep values must be 0-1000"
		}
	}
	if pl.KeepLast+pl.KeepDaily+pl.KeepWeekly+pl.KeepMonthly == 0 {
		return "keep at least one snapshot"
	}
	if pl.IntervalHours < 24 {
		pl.RunAtHour = nil
	}
	return ""
}

func (s *Server) savePolicy(w http.ResponseWriter, r *http.Request, id *uuid.UUID) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req store.BackupPolicy
	if !decodeJSON(w, r, &req) {
		return
	}
	if msg := validatePolicy(&req); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	create := id == nil
	if create {
		req.ID = uuid.New()
	} else {
		req.ID = *id
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		if _, err := store.GetBackupDestination(ctx, tx, req.DestinationID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"unknown destination"}
			}
			return err
		}
		var err error
		if create {
			err = store.CreateBackupPolicy(ctx, tx, p.TenantID, req)
		} else {
			err = store.UpdateBackupPolicy(ctx, tx, req)
		}
		if isUniqueViolation(err) {
			return errCloudConflict{"a policy with that name exists"}
		}
		if err != nil {
			return err
		}
		action := "cloud.backup_policy.update"
		if create {
			action = "cloud.backup_policy.create"
		}
		return recordAudit(ctx, tx, action, "cloud_backup_policy", req.ID, map[string]any{
			"name": req.Name, "interval_hours": req.IntervalHours, "destination_id": req.DestinationID})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"id": req.ID})
}

func (s *Server) handleCreateBackupPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	s.savePolicy(w, r, nil)
}

func (s *Server) handleUpdateBackupPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	s.savePolicy(w, r, &id)
}

func (s *Server) handleDeleteBackupPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := requireTenantWideManage(p); err != nil {
			return err
		}
		pl, err := store.GetBackupPolicy(ctx, tx, id)
		if err != nil {
			return err
		}
		if pl.TenantCount > 0 {
			return errCloudConflict{"tenants still use this policy; assign them another one first"}
		}
		if err := store.DeleteBackupPolicy(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.backup_policy.delete", "cloud_backup_policy", id, map[string]any{"name": pl.Name})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- per tenant ---

func (s *Server) handleSetCloudTenantBackupPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		PolicyID *uuid.UUID `json:"policy_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		if t.Status == "migrating" {
			return errCloudConflict{"the tenant is being moved; its policy follows when the move completes"}
		}
		name := ""
		if req.PolicyID != nil {
			pl, err := store.GetBackupPolicy(ctx, tx, *req.PolicyID)
			if errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"unknown policy"}
			}
			if err != nil {
				return err
			}
			name = pl.Name
		}
		if err := store.SetCloudTenantBackupPolicy(ctx, tx, id, req.PolicyID); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.backup_policy", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "policy": name})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListCloudTenantBackups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out []store.CloudBackup
	var sched cloud.BackupScheduleInfo
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudRead, id, false)
		if err != nil {
			return err
		}
		if out, err = store.ListCloudBackups(ctx, tx, id, 200); err != nil {
			return err
		}
		sched, err = cloud.ScheduleInfo(ctx, tx, t, cs, time.Now())
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": out, "schedule": sched})
}

func (s *Server) handleRunCloudTenantBackup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var task cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		if t.Status != "running" && t.Status != "stopped" {
			return errCloudConflict{"only running or stopped tenants can be backed up (this one is " + t.Status + ")"}
		}
		if busy, err := store.HasRunningCloudBackup(ctx, tx, id); err != nil {
			return err
		} else if busy {
			return errCloudConflict{"a backup or restore is already running"}
		}
		task, err = cloud.StartBackup(ctx, tx, s.Box, p.TenantID, id, userIDPtr(p), "manual")
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.backup", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "job_id": task.JobID})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID})
}

func (s *Server) handleRestoreCloudTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		BackupID uuid.UUID `json:"backup_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var task cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		if taskActive(t) {
			return errCloudConflict{"another task is still running for this tenant"}
		}
		if err := notMigrating(ctx, tx, t); err != nil {
			return err
		}
		if t.Status != "running" && t.Status != "stopped" && t.Status != "error" {
			return errCloudConflict{"the tenant is " + t.Status + "; restore needs a running, stopped or failed tenant"}
		}
		if busy, err := store.HasRunningCloudBackup(ctx, tx, id); err != nil {
			return err
		} else if busy {
			return errCloudConflict{"a backup or restore is already running"}
		}
		b, err := store.GetCloudBackup(ctx, tx, req.BackupID)
		if err != nil {
			return err
		}
		if b.CloudTenantID == nil || *b.CloudTenantID != id || b.Kind != "backup" || b.Status != "succeeded" || b.Pruned {
			return errCloudConflict{"that backup can't be restored (not a completed snapshot of this tenant, or pruned)"}
		}
		task, err = cloud.StartRestore(ctx, tx, s.Box, p.TenantID, t, b, userIDPtr(p))
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.restore", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "snapshot": b.SnapshotID, "job_id": task.JobID})
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID})
}

// --- single files and folders from a snapshot ---

// snapshotTask runs one of the snapshot browser's tasks on a tenant's
// snapshot: start builds it once the tenant and the backup record are
// loaded (and the backup is known to belong to the tenant).
func (s *Server) snapshotTask(w http.ResponseWriter, r *http.Request, body any,
	start func(ctx context.Context, tx pgx.Tx, t store.CloudTenant, cs store.CloudServer, b store.CloudBackup) (cloud.Task, error)) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	backupID, ok := pathUUID(w, r, "backupId")
	if !ok {
		return
	}
	if !decodeJSON(w, r, body) {
		return
	}
	var task cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		// Listing shows a customer's file names: cloud.manage, like restoring.
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, false)
		if err != nil {
			return err
		}
		b, err := store.GetCloudBackup(ctx, tx, backupID)
		if err != nil {
			return err
		}
		if b.CloudTenantID == nil || *b.CloudTenantID != id {
			return store.ErrNotFound
		}
		task, err = start(ctx, tx, t, cs, b)
		return err
	})
	if s.writeBackupTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID})
}

// Browsing and searching a snapshot shows a customer's personal files:
// every folder opened and every search is in the audit log (who, which
// tenant and snapshot, which folder or search term).
func snapshotAudit(ctx context.Context, tx pgx.Tx, action string, t store.CloudTenant, b store.CloudBackup,
	task cloud.Task, details map[string]any) error {
	details["name"] = t.Name
	details["snapshot"] = b.SnapshotID
	details["snapshot_time"] = b.SnapshotTime
	details["job_id"] = task.JobID
	return recordAudit(ctx, tx, action, "cloud_tenant", t.ID, details)
}

// handleListSnapshotFolder lists one folder of a snapshot. Without a
// path it opens the template's browser root.
func (s *Server) handleListSnapshotFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path *string `json:"path"`
	}
	p, _ := auth.PrincipalFrom(r.Context())
	s.snapshotTask(w, r, &req, func(ctx context.Context, tx pgx.Tx, t store.CloudTenant, _ store.CloudServer, b store.CloudBackup) (cloud.Task, error) {
		task, err := cloud.StartSnapshotList(ctx, tx, s.Box, p.TenantID, t, b, req.Path, userIDPtr(p))
		if err != nil {
			return task, err
		}
		var folder string
		if req.Path != nil {
			folder = strings.Trim(*req.Path, "/")
		} else if spec, err := cloud.FileRestoreSpec(ctx, tx, t); err == nil {
			folder = spec.FileRoot // or the tenant folder, if the snapshot lacks it
		}
		return task, snapshotAudit(ctx, tx, "cloud.tenant.snapshot_browse", t, b, task, map[string]any{"path": folder})
	})
}

func (s *Server) handleFindInSnapshot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	p, _ := auth.PrincipalFrom(r.Context())
	s.snapshotTask(w, r, &req, func(ctx context.Context, tx pgx.Tx, t store.CloudTenant, _ store.CloudServer, b store.CloudBackup) (cloud.Task, error) {
		task, err := cloud.StartSnapshotFind(ctx, tx, s.Box, p.TenantID, t, b, req.Query, userIDPtr(p))
		if err != nil {
			return task, err
		}
		return task, snapshotAudit(ctx, tx, "cloud.tenant.snapshot_search", t, b, task,
			map[string]any{"query": strings.TrimSpace(req.Query)})
	})
}

// handleRestoreFiles restores selected files and folders from a snapshot
// into the live tenant, beside the originals or over them.
func (s *Server) handleRestoreFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
		Mode  string   `json:"mode"`
		// Stamp names the "Restored <stamp>" folder, in the user's local
		// time (2026-12-04 10.15); UTC when left out.
		Stamp string `json:"stamp"`
	}
	p, _ := auth.PrincipalFrom(r.Context())
	s.snapshotTask(w, r, &req, func(ctx context.Context, tx pgx.Tx, t store.CloudTenant, cs store.CloudServer, b store.CloudBackup) (cloud.Task, error) {
		// The tenant row is locked so a restore can't race another one.
		if _, err := store.GetCloudTenantForUpdate(ctx, tx, t.ID); err != nil {
			return cloud.Task{}, err
		}
		if t.Status != "running" && t.Status != "stopped" {
			return cloud.Task{}, errCloudConflict{"the tenant is " + t.Status + "; files can be restored into a running or stopped tenant"}
		}
		if err := notMigrating(ctx, tx, t); err != nil {
			return cloud.Task{}, err
		}
		if busy, err := store.HasRunningCloudBackup(ctx, tx, t.ID); err != nil {
			return cloud.Task{}, err
		} else if busy {
			return cloud.Task{}, errCloudConflict{"a backup or restore is already running"}
		}
		task, err := cloud.StartFileRestore(ctx, tx, s.Box, p.TenantID, t, b, req.Paths, req.Mode, req.Stamp, userIDPtr(p))
		if err != nil {
			return task, err
		}
		paths := req.Paths
		if len(paths) > 20 {
			paths = append(paths[:20:20], fmt.Sprintf("... and %d more", len(req.Paths)-20))
		}
		return task, recordAudit(ctx, tx, "cloud.tenant.file_restore", "cloud_tenant", t.ID,
			map[string]any{"name": t.Name, "server": cs.Name, "snapshot": b.SnapshotID, "mode": req.Mode,
				"paths": paths, "job_id": task.JobID})
	})
}

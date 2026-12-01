package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// CloudManager API. Cloud servers are RMM devices, so every server and
// tenant is authorized at its device's site scope with cloud.read /
// cloud.manage, exactly like device endpoints. All host-side work is
// queued as cloud tasks (agent jobs); handlers return immediately and the
// UI polls task / tenant state.

// errCloudConflict carries a 409 message out of a transaction.
type errCloudConflict struct{ msg string }

func (e errCloudConflict) Error() string { return e.msg }

func writeCloudError(w http.ResponseWriter, err error) {
	var c errCloudConflict
	switch {
	case errors.As(err, &c):
		writeError(w, http.StatusConflict, c.msg)
	case errors.Is(err, cloud.ErrServerUnavailable), errors.Is(err, cloud.ErrUnsupportedOS):
		writeError(w, http.StatusConflict, err.Error())
	case isUniqueViolation(err):
		writeError(w, http.StatusConflict, "name or port already in use")
	default:
		writeStoreError(w, err)
	}
}

// --- JSON shapes ---

type cloudServerJSON struct {
	ID                uuid.UUID  `json:"id"`
	DeviceID          uuid.UUID  `json:"device_id"`
	Name              string     `json:"name"`
	Hostname          string     `json:"hostname"`
	PublicHost        string     `json:"public_host"`
	DataRoot          *string    `json:"data_root"`
	EffectiveDataRoot string     `json:"effective_data_root"`
	Notes             string     `json:"notes"`
	Tags              []string   `json:"tags"`
	CPUCores          *int       `json:"cpu_cores"`
	RAMGB             *float64   `json:"ram_gb"`
	DiskGB            *float64   `json:"disk_gb"`
	DiskUsedGB        *float64   `json:"disk_used_gb"`
	OSInfo            *string    `json:"os_info"`
	Kernel            *string    `json:"kernel"`
	DockerVersion     *string    `json:"docker_version"`
	DockerContainers  *int       `json:"docker_containers"`
	ProbedAt          *time.Time `json:"probed_at"`
	LastError         *string    `json:"last_error"`
	// online / offline (device heartbeat) or decommissioned
	Status       string     `json:"status"`
	LastSeen     *time.Time `json:"last_seen"`
	SiteName     string     `json:"site_name"`
	CustomerName string     `json:"customer_name"`
	TenantCount  int        `json:"tenant_count"`
	CreatedAt    time.Time  `json:"created_at"`
}

func toCloudServerJSON(cs store.CloudServer, set store.CloudSettings, tenants int) cloudServerJSON {
	status := "offline"
	switch {
	case cs.DeviceStatus != "active":
		status = "decommissioned"
	case cs.DeviceLastSeen != nil && time.Since(*cs.DeviceLastSeen) < onlineWindow:
		status = "online"
	}
	tags := cs.Tags
	if tags == nil {
		tags = []string{}
	}
	return cloudServerJSON{
		ID: cs.ID, DeviceID: cs.DeviceID, Name: cs.Name, Hostname: cs.Hostname,
		PublicHost: cs.PublicHost, DataRoot: cs.DataRoot, EffectiveDataRoot: cloud.DataRootFor(cs, set),
		Notes: cs.Notes, Tags: tags, CPUCores: cs.CPUCores, RAMGB: cs.RAMGB, DiskGB: cs.DiskGB,
		DiskUsedGB: cs.DiskUsedGB, OSInfo: cs.OSInfo, Kernel: cs.Kernel,
		DockerVersion: cs.DockerVersion, DockerContainers: cs.DockerContainers,
		ProbedAt: cs.ProbedAt, LastError: cs.LastError, Status: status, LastSeen: cs.DeviceLastSeen,
		SiteName: cs.SiteName, CustomerName: cs.CustomerName, TenantCount: tenants, CreatedAt: cs.CreatedAt,
	}
}

type cloudTenantJSON struct {
	ID               uuid.UUID                `json:"id"`
	ServerID         uuid.UUID                `json:"server_id"`
	ServerName       string                   `json:"server_name"`
	Name             string                   `json:"name"`
	DisplayName      string                   `json:"display_name"`
	AdminEmail       string                   `json:"admin_email"`
	NextcloudPort    int                      `json:"nextcloud_port"`
	OnlyofficePort   int                      `json:"onlyoffice_port"`
	DBPort           int                      `json:"db_port"`
	NextcloudURL     string                   `json:"nextcloud_url"`
	OnlyofficeURL    string                   `json:"onlyoffice_url"`
	DataPath         string                   `json:"data_path"`
	Status           string                   `json:"status"`
	ProvisionLog     string                   `json:"provision_log"`
	LastError        *string                  `json:"last_error"`
	MaxUsers         int                      `json:"max_users"`
	StorageGB        int                      `json:"storage_gb"`
	ActiveTaskID     *uuid.UUID               `json:"active_task_id"`
	ActiveTaskStatus *string                  `json:"active_task_status"`
	Health           *store.CloudTenantHealth `json:"health"`
	BackupPolicyID   *uuid.UUID               `json:"backup_policy_id"`
	// Pinned images (refs + digests) and when the manifest was last written.
	Images     store.TenantImages `json:"images"`
	ManifestAt *time.Time         `json:"manifest_at"`
	LastBackup *store.CloudBackup `json:"last_backup"`
	// Active move/copy touching this tenant, if any.
	MigrationID    *uuid.UUID `json:"migration_id"`
	MigrationStage *string    `json:"migration_stage"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func toCloudTenantJSON(t store.CloudTenant, publicHost string, h *store.CloudTenantHealth) cloudTenantJSON {
	return cloudTenantJSON{
		ID: t.ID, ServerID: t.ServerID, ServerName: t.ServerName, Name: t.Name,
		DisplayName: t.DisplayName, AdminEmail: t.AdminEmail,
		NextcloudPort: t.NextcloudPort, OnlyofficePort: t.OnlyofficePort, DBPort: t.DBPort,
		NextcloudURL:  fmt.Sprintf("http://%s:%d", publicHost, t.NextcloudPort),
		OnlyofficeURL: fmt.Sprintf("http://%s:%d", publicHost, t.OnlyofficePort),
		DataPath:      t.DataPath, Status: t.Status, ProvisionLog: t.ProvisionLog, LastError: t.LastError,
		MaxUsers: t.MaxUsers, StorageGB: t.StorageGB,
		ActiveTaskID: t.ActiveJobID, ActiveTaskStatus: t.ActiveJobState, Health: h,
		BackupPolicyID: t.BackupPolicyID, Images: t.Images, ManifestAt: t.ManifestAt,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

// tenantExtras fills the backup and migration summary of tenant rows.
type tenantExtras struct {
	backups    map[uuid.UUID]store.CloudBackup
	migrations map[uuid.UUID]store.CloudMigration
}

func loadTenantExtras(ctx context.Context, tx pgx.Tx) (tenantExtras, error) {
	var x tenantExtras
	var err error
	if x.backups, err = store.LatestCloudBackups(ctx, tx); err != nil {
		return x, err
	}
	migs, err := store.ListCloudMigrations(ctx, tx, nil, 0, 500, false)
	if err != nil {
		return x, err
	}
	x.migrations = map[uuid.UUID]store.CloudMigration{}
	for _, m := range migs {
		if !m.Active() {
			continue
		}
		for _, id := range []*uuid.UUID{m.CloudTenantID, m.TargetTenantID} {
			if id != nil {
				x.migrations[*id] = m
			}
		}
	}
	return x, nil
}

func (x tenantExtras) apply(j *cloudTenantJSON) {
	if b, ok := x.backups[j.ID]; ok {
		j.LastBackup = &b
	}
	if m, ok := x.migrations[j.ID]; ok {
		id, st := m.ID, m.Stage
		j.MigrationID, j.MigrationStage = &id, &st
	}
}

type cloudTaskJSON struct {
	ID            uuid.UUID       `json:"id"`
	ServerID      uuid.UUID       `json:"server_id"`
	CloudTenantID *uuid.UUID      `json:"cloud_tenant_id"`
	Action        string          `json:"action"`
	Status        string          `json:"status"`
	Applied       bool            `json:"applied"`
	Result        json.RawMessage `json:"result"`
	Output        *string         `json:"output,omitempty"`
	ExitCode      *int            `json:"exit_code"`
	CreatedAt     time.Time       `json:"created_at"`
	StartedAt     *time.Time      `json:"started_at"`
	FinishedAt    *time.Time      `json:"finished_at"`
}

func toCloudTaskJSON(t store.CloudTask, withOutput bool) cloudTaskJSON {
	out := cloudTaskJSON{
		ID: t.JobID, ServerID: t.ServerID, CloudTenantID: t.CloudTenantID, Action: t.Action,
		Status: t.Status, Applied: t.AppliedAt != nil, Result: t.Result, ExitCode: t.ExitCode,
		CreatedAt: t.CreatedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt,
	}
	if len(out.Result) == 0 {
		out.Result = json.RawMessage("null")
	}
	if t.Action == cloud.ActionDiscover {
		var r cloud.DiscoverResult
		if json.Unmarshal(out.Result, &r) == nil {
			for i := range r.Stacks {
				r.Stacks[i].Sealed = ""
			}
			if raw, err := json.Marshal(r); err == nil {
				out.Result = raw
			}
		}
	}
	if withOutput {
		out.Output = t.Output
	}
	return out
}

// --- authorization helpers ---

// cloudServerVisible reports whether the principal holds perm at the
// server's site (directly or via its customer/tenant).
func cloudServerVisible(ctx context.Context, tx pgx.Tx, perm auth.Permission, cs store.CloudServer) bool {
	return requireInTx(ctx, tx, perm, auth.Scope{Type: auth.ScopeSite, ID: cs.SiteID}) == nil
}

func getAuthorizedCloudServer(ctx context.Context, tx pgx.Tx, perm auth.Permission, id uuid.UUID) (store.CloudServer, error) {
	cs, err := store.GetCloudServer(ctx, tx, id)
	if err != nil {
		return cs, err
	}
	if err := requireInTx(ctx, tx, perm, auth.Scope{Type: auth.ScopeSite, ID: cs.SiteID}); err != nil {
		return cs, err
	}
	return cs, nil
}

func getAuthorizedCloudTenant(ctx context.Context, tx pgx.Tx, perm auth.Permission, id uuid.UUID, lock bool) (store.CloudTenant, store.CloudServer, error) {
	var t store.CloudTenant
	var err error
	if lock {
		t, err = store.GetCloudTenantForUpdate(ctx, tx, id)
	} else {
		t, err = store.GetCloudTenant(ctx, tx, id)
	}
	if err != nil {
		return t, store.CloudServer{}, err
	}
	cs, err := getAuthorizedCloudServer(ctx, tx, perm, t.ServerID)
	return t, cs, err
}

func (s *Server) deliverCloudTasks(ctx context.Context, tenantID uuid.UUID, tasks []cloud.Task) {
	jobs := make([]createdJob, len(tasks))
	for i, t := range tasks {
		jobs[i] = createdJob{JobID: t.JobID, DeviceID: t.DeviceID, CommandID: t.CommandID}
	}
	s.deliverJobs(ctx, tenantID, jobs)
}

func userIDPtr(p *auth.Principal) *uuid.UUID {
	id := p.UserID
	return &id
}

// --- summary ---

func (s *Server) handleCloudSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	type serverMetric struct {
		ServerID         uuid.UUID `json:"server_id"`
		ServerName       string    `json:"server_name"`
		Status           string    `json:"status"`
		CPUPct           *float32  `json:"cpu_percent"`
		RAMPct           *float64  `json:"ram_percent"`
		DiskPct          *float64  `json:"disk_percent"`
		DockerContainers *int      `json:"docker_containers"`
		TenantCount      int       `json:"tenant_count"`
		// History is the agent's stats over the last hour, oldest first,
		// for the dashboard's load charts.
		History []serverLoadPoint `json:"history"`
	}
	servers := map[string]int{"total": 0, "online": 0, "offline": 0, "decommissioned": 0}
	tenants := map[string]int{"total": 0, "running": 0, "stopped": 0, "provisioning": 0, "error": 0, "healthy": 0, "unhealthy": 0}
	metrics := []serverMetric{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		list, err := store.ListCloudServers(ctx, tx)
		if err != nil {
			return err
		}
		allTenants, err := store.ListCloudTenants(ctx, tx, nil)
		if err != nil {
			return err
		}
		latest, err := store.LatestCloudTenantHealth(ctx, tx)
		if err != nil {
			return err
		}
		visible := map[uuid.UUID]bool{}
		perServer := map[uuid.UUID]int{}
		for _, t := range allTenants {
			perServer[t.ServerID]++
		}
		now := time.Now()
		since := now.Add(-time.Hour)
		liveSince := now.Add(-10 * time.Minute)
		for _, cs := range list {
			if !cloudServerVisible(ctx, tx, auth.PermCloudRead, cs) {
				continue
			}
			visible[cs.ID] = true
			js := toCloudServerJSON(cs, set, perServer[cs.ID])
			servers["total"]++
			servers[js.Status]++
			m := serverMetric{ServerID: cs.ID, ServerName: cs.Name, Status: js.Status,
				DockerContainers: cs.DockerContainers, TenantCount: perServer[cs.ID],
				History: []serverLoadPoint{}}
			// Live load comes from the RMM agent's own stats stream.
			stats, err := store.ListStats(ctx, tx, cs.DeviceID, since, now, 1000)
			if err != nil {
				return err
			}
			for _, st := range stats {
				m.History = append(m.History, toServerLoadPoint(st))
			}
			if n := len(stats); n > 0 && !stats[n-1].TS.Before(liveSince) {
				last := stats[n-1]
				cpu := last.CPUPct
				m.CPUPct = &cpu
				if last.MemTotal > 0 {
					v := float64(last.MemUsed) / float64(last.MemTotal) * 100
					m.RAMPct = &v
				}
			}
			if cs.DiskGB != nil && cs.DiskUsedGB != nil && *cs.DiskGB > 0 {
				v := *cs.DiskUsedGB / *cs.DiskGB * 100
				m.DiskPct = &v
			}
			metrics = append(metrics, m)
		}
		for _, t := range allTenants {
			if !visible[t.ServerID] {
				continue
			}
			tenants["total"]++
			switch t.Status {
			case "running":
				tenants["running"]++
				if h, ok := latest[t.ID]; ok {
					if h.NextcloudReachable {
						tenants["healthy"]++
					} else {
						tenants["unhealthy"]++
					}
				}
			case "stopped":
				tenants["stopped"]++
			case "provisioning", "pending", "starting", "stopping", "deprovisioning", "migrating", "restoring":
				tenants["provisioning"]++
			case "error":
				tenants["error"]++
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"servers": servers, "tenants": tenants, "server_metrics": metrics,
	})
}

// serverLoadPoint is one agent stats sample reduced to percentages.
// Disk is the fullest mount; nil when the sample has no usable value.
type serverLoadPoint struct {
	TS   time.Time `json:"ts"`
	CPU  float32   `json:"cpu"`
	Mem  *float64  `json:"mem"`
	Disk *float64  `json:"disk"`
}

func toServerLoadPoint(st store.StatsSample) serverLoadPoint {
	pt := serverLoadPoint{TS: st.TS, CPU: st.CPUPct}
	if st.MemTotal > 0 {
		v := float64(st.MemUsed) / float64(st.MemTotal) * 100
		pt.Mem = &v
	}
	var disks []struct {
		Used  float64 `json:"used"`
		Total float64 `json:"total"`
	}
	if len(st.Disks) > 0 && json.Unmarshal(st.Disks, &disks) == nil {
		for _, d := range disks {
			if d.Total <= 0 {
				continue
			}
			if v := d.Used / d.Total * 100; pt.Disk == nil || v > *pt.Disk {
				pt.Disk = &v
			}
		}
	}
	return pt
}

// --- servers ---

func (s *Server) handleListCloudServers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []cloudServerJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		list, err := store.ListCloudServers(ctx, tx)
		if err != nil {
			return err
		}
		tenants, err := store.ListCloudTenants(ctx, tx, nil)
		if err != nil {
			return err
		}
		counts := map[uuid.UUID]int{}
		for _, t := range tenants {
			counts[t.ServerID]++
		}
		for _, cs := range list {
			if cloudServerVisible(ctx, tx, auth.PermCloudRead, cs) {
				out = append(out, toCloudServerJSON(cs, set, counts[cs.ID]))
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

func (s *Server) handleGetCloudServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudServerJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudRead, id)
		if err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		n, err := store.CountCloudTenants(ctx, tx, id)
		if err != nil {
			return err
		}
		out = toCloudServerJSON(cs, set, n)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type cloudServerReq struct {
	DeviceID   uuid.UUID `json:"device_id"`
	Name       string    `json:"name"`
	PublicHost string    `json:"public_host"`
	DataRoot   *string   `json:"data_root"`
	Notes      string    `json:"notes"`
	Tags       []string  `json:"tags"`
}

// validate normalizes and checks a server request; returns a message on error.
func (req *cloudServerReq) validate() string {
	req.Name = strings.TrimSpace(req.Name)
	req.PublicHost = strings.TrimSpace(req.PublicHost)
	if req.Name == "" || len(req.Name) > 128 {
		return "name is required (max 128 characters)"
	}
	if !cloud.HostRe.MatchString(req.PublicHost) {
		return "public_host must be a hostname or IPv4 address"
	}
	if req.DataRoot != nil {
		v := strings.TrimSpace(*req.DataRoot)
		if v == "" {
			req.DataRoot = nil
		} else {
			if !cloud.ValidDataRoot(v) {
				return "data_root must be an absolute path like /srv/cloud (letters, digits, . _ - /)"
			}
			v = cloud.CleanPath(v)
			req.DataRoot = &v
		}
	}
	if len(req.Notes) > 4000 {
		return "notes too long"
	}
	clean := []string{}
	for _, t := range req.Tags {
		t = strings.TrimSpace(t)
		if t != "" && len(t) <= 64 {
			clean = append(clean, t)
		}
	}
	req.Tags = clean
	return ""
}

func (req cloudServerReq) input() store.CloudServerInput {
	return store.CloudServerInput{Name: req.Name, PublicHost: req.PublicHost, DataRoot: req.DataRoot,
		Notes: req.Notes, Tags: req.Tags}
}

func (s *Server) handleCreateCloudServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req cloudServerReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.DeviceID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "device_id is required")
		return
	}
	var id uuid.UUID
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		dev, err := getAuthorizedDevice(r, tx, auth.PermCloudManage, req.DeviceID)
		if err != nil {
			return err
		}
		if dev.Status != "active" {
			return errCloudConflict{"the device is decommissioned"}
		}
		if dev.OS != "linux" {
			return errCloudConflict{"cloud servers must run Linux (this device runs " + dev.OS + ")"}
		}
		if req.Name == "" {
			req.Name = dev.Hostname
		}
		if req.PublicHost == "" {
			req.PublicHost = dev.Hostname
		}
		if msg := req.validate(); msg != "" {
			return errBadRequest{msg}
		}
		id, err = store.CreateCloudServer(ctx, tx, p.TenantID, dev.ID, req.input())
		if err != nil {
			return err
		}
		cs, err := store.GetCloudServer(ctx, tx, id)
		if err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		// Discover hardware/Docker right away.
		t, err := cloud.CreateTask(ctx, tx, p.TenantID, cs, nil, cloud.ActionProbe,
			map[string]string{"DATA_ROOT": cloud.DataRootFor(cs, set)}, userIDPtr(p), 0)
		if err != nil {
			return err
		}
		tasks = append(tasks, t)
		// ... and any tenant stacks already on its disk (a host added back
		// after a decommission): offered for import on the server page.
		t, err = cloud.CreateTask(ctx, tx, p.TenantID, cs, nil, cloud.ActionDiscover,
			map[string]string{"DATA_ROOT": cloud.DataRootFor(cs, set)}, userIDPtr(p), 0)
		if err != nil {
			return err
		}
		tasks = append(tasks, t)
		return recordAudit(ctx, tx, "cloud.server.create", "cloud_server", id,
			map[string]any{"name": req.Name, "device_id": dev.ID, "hostname": dev.Hostname})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// errBadRequest carries a 400 message out of a transaction.
type errBadRequest struct{ msg string }

func (e errBadRequest) Error() string { return e.msg }

// writeCloudTxError writes the response for a failed transaction and
// reports whether it did.
func (s *Server) writeCloudTxError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var br errBadRequest
	if errors.As(err, &br) {
		writeError(w, http.StatusBadRequest, br.msg)
		return true
	}
	writeCloudError(w, err)
	return true
}

func (s *Server) handleUpdateCloudServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req cloudServerReq
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, id)
		if err != nil {
			return err
		}
		if req.Name == "" {
			req.Name = cs.Name
		}
		if req.PublicHost == "" {
			req.PublicHost = cs.PublicHost
		}
		if msg := req.validate(); msg != "" {
			return errBadRequest{msg}
		}
		if err := store.UpdateCloudServer(ctx, tx, id, req.input()); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.server.update", "cloud_server", id,
			map[string]any{"name": req.Name, "public_host": req.PublicHost, "data_root": req.DataRoot})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteCloudServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, id)
		if err != nil {
			return err
		}
		n, err := store.CountCloudTenants(ctx, tx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errCloudConflict{fmt.Sprintf("server still has %d tenant(s); remove and delete them first", n)}
		}
		if err := store.DeleteCloudServer(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.server.delete", "cloud_server", id,
			map[string]any{"name": cs.Name, "device_id": cs.DeviceID})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// serverTask is the shared body of the probe/cleanup/browse endpoints.
func (s *Server) serverTask(w http.ResponseWriter, r *http.Request, action string,
	params func(ctx context.Context, tx pgx.Tx, cs store.CloudServer, set store.CloudSettings) (map[string]string, error)) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var task cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, id)
		if err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		pm, err := params(ctx, tx, cs, set)
		if err != nil {
			return err
		}
		task, err = cloud.CreateTask(ctx, tx, p.TenantID, cs, nil, action, pm, userIDPtr(p), 0)
		if err != nil {
			return err
		}
		if action == cloud.ActionBrowse {
			return nil // read-only, not audit-worthy
		}
		return recordAudit(ctx, tx, "cloud.server."+action, "cloud_server", id,
			map[string]any{"name": cs.Name, "job_id": task.JobID})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID})
}

func (s *Server) handleCloudServerProbe(w http.ResponseWriter, r *http.Request) {
	s.serverTask(w, r, cloud.ActionProbe, func(_ context.Context, _ pgx.Tx, cs store.CloudServer, set store.CloudSettings) (map[string]string, error) {
		return map[string]string{"DATA_ROOT": cloud.DataRootFor(cs, set)}, nil
	})
}

func (s *Server) handleCloudServerCleanup(w http.ResponseWriter, r *http.Request) {
	s.serverTask(w, r, cloud.ActionCleanup, func(ctx context.Context, tx pgx.Tx, cs store.CloudServer, set store.CloudSettings) (map[string]string, error) {
		// Keep every stack that still has a tenant record (anything not
		// deprovisioned may hold data).
		tenants, err := store.ListCloudTenants(ctx, tx, &cs.ID)
		if err != nil {
			return nil, err
		}
		var keep []string
		for _, t := range tenants {
			if t.Status != "deprovisioned" {
				keep = append(keep, t.Name)
			}
		}
		// Migrations in flight: their target folders (a moving tenant has no
		// record on the target until cutover) and their transfer keys stay.
		migs, err := store.ListCloudMigrations(ctx, tx, nil, 0, 1000, true)
		if err != nil {
			return nil, err
		}
		var active []string
		for _, m := range migs {
			if !m.Active() {
				continue
			}
			active = append(active, m.ID.String())
			if m.TargetServerID == cs.ID {
				keep = append(keep, m.TargetName)
			}
		}
		return map[string]string{"DATA_ROOT": cloud.DataRootFor(cs, set), "KEEP": strings.Join(keep, " "),
			"ACTIVE_MIGRATIONS": strings.Join(active, " ")}, nil
	})
}

// handleCloudServerDiscover finds tenant stacks (with manifests) under
// the server's data root, to import or reattach them.
func (s *Server) handleCloudServerDiscover(w http.ResponseWriter, r *http.Request) {
	s.serverTask(w, r, cloud.ActionDiscover, func(_ context.Context, _ pgx.Tx, cs store.CloudServer, set store.CloudSettings) (map[string]string, error) {
		return map[string]string{"DATA_ROOT": cloud.DataRootFor(cs, set)}, nil
	})
}

// handleCloudServerImport imports (or reattaches) stacks a discover task
// found on this server.
func (s *Server) handleCloudServerImport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		TaskID  uuid.UUID `json:"task_id"`
		Folders []string  `json:"folders"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Folders) == 0 || len(req.Folders) > 200 {
		writeError(w, http.StatusBadRequest, "select 1-200 stacks")
		return
	}
	var results map[string]string
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, id)
		if err != nil {
			return err
		}
		task, err := store.GetCloudTask(ctx, tx, req.TaskID)
		if err != nil {
			return err
		}
		if task.ServerID != cs.ID || task.Action != cloud.ActionDiscover || task.AppliedAt == nil {
			return errBadRequest{"task_id must be a finished discovery of this server"}
		}
		if time.Since(task.CreatedAt) > 24*time.Hour {
			return errCloudConflict{"that discovery is more than a day old; run it again"}
		}
		results, err = cloud.ImportStacks(ctx, tx, s.Box, p.TenantID, task, req.Folders)
		if err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.server.import", "cloud_server", cs.ID,
			map[string]any{"name": cs.Name, "results": results})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleCloudServerBrowse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Path == "" {
		req.Path = "/"
	}
	if !cloud.BrowseRe.MatchString(req.Path) || len(req.Path) > 1024 {
		writeError(w, http.StatusBadRequest, "path must be absolute")
		return
	}
	path := cloud.CleanPath(req.Path)
	s.serverTask(w, r, cloud.ActionBrowse, func(context.Context, pgx.Tx, store.CloudServer, store.CloudSettings) (map[string]string, error) {
		return map[string]string{"PATH": path}, nil
	})
}

func (s *Server) handleListCloudServerTasks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	includeHealth := r.URL.Query().Get("include_health") == "true"
	out := []cloudTaskJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudRead, id); err != nil {
			return err
		}
		tasks, err := store.ListCloudTasks(ctx, tx, id, includeHealth, 50)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			out = append(out, toCloudTaskJSON(t, false))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

func (s *Server) handleGetCloudTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudTaskJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, err := store.GetCloudTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudRead, t.ServerID); err != nil {
			return err
		}
		out = toCloudTaskJSON(t, true)
		// A discovery shows the stacks as they stand now (imported since?).
		if t.Action == cloud.ActionDiscover && t.AppliedAt != nil {
			if r, err := cloud.RefreshDiscoverResult(ctx, tx, t); err == nil {
				if raw, err := json.Marshal(r); err == nil {
					out.Result = raw
				}
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// --- tenants ---

func (s *Server) handleListCloudTenants(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var serverFilter *uuid.UUID
	if v := r.URL.Query().Get("server_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid server_id")
			return
		}
		serverFilter = &id
	}
	out := []cloudTenantJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		servers, err := store.ListCloudServers(ctx, tx)
		if err != nil {
			return err
		}
		hosts := map[uuid.UUID]string{}
		for _, cs := range servers {
			if cloudServerVisible(ctx, tx, auth.PermCloudRead, cs) {
				hosts[cs.ID] = cs.PublicHost
			}
		}
		tenants, err := store.ListCloudTenants(ctx, tx, serverFilter)
		if err != nil {
			return err
		}
		latest, err := store.LatestCloudTenantHealth(ctx, tx)
		if err != nil {
			return err
		}
		extras, err := loadTenantExtras(ctx, tx)
		if err != nil {
			return err
		}
		for _, t := range tenants {
			host, ok := hosts[t.ServerID]
			if !ok {
				continue
			}
			var h *store.CloudTenantHealth
			if v, ok := latest[t.ID]; ok {
				h = &v
			}
			j := toCloudTenantJSON(t, host, h)
			j.ProvisionLog = "" // detail endpoint only
			extras.apply(&j)
			out = append(out, j)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": out})
}

func (s *Server) handleGetCloudTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudTenantJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudRead, id, false)
		if err != nil {
			return err
		}
		latest, err := store.LatestCloudTenantHealth(ctx, tx)
		if err != nil {
			return err
		}
		var h *store.CloudTenantHealth
		if v, ok := latest[t.ID]; ok {
			h = &v
		}
		out = toCloudTenantJSON(t, cs.PublicHost, h)
		extras, err := loadTenantExtras(ctx, tx)
		if err != nil {
			return err
		}
		extras.apply(&out)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type createCloudTenantReq struct {
	Name          string    `json:"name"`
	DisplayName   string    `json:"display_name"`
	AdminEmail    string    `json:"admin_email"`
	AdminPassword string    `json:"admin_password"`
	ServerID      uuid.UUID `json:"server_id"`
	MaxUsers      int       `json:"max_users"`
	StorageGB     int       `json:"storage_gb"`
}

func (req *createCloudTenantReq) validate() string {
	req.Name = strings.TrimSpace(req.Name)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.AdminEmail = strings.TrimSpace(req.AdminEmail)
	if !cloud.SlugRe.MatchString(req.Name) {
		return "tenant ID must be 2-41 lowercase letters, digits or dashes, starting with a letter or digit"
	}
	if req.DisplayName == "" || len(req.DisplayName) > 256 {
		return "display name is required"
	}
	if !cloud.EmailRe.MatchString(req.AdminEmail) || len(req.AdminEmail) > 256 {
		return "a valid admin email is required"
	}
	if len(req.AdminPassword) < 10 || len(req.AdminPassword) > 128 {
		return "admin password must be 10-128 characters"
	}
	for _, c := range req.AdminPassword {
		if c < 0x20 || c == 0x7f {
			return "admin password must not contain control characters"
		}
	}
	if req.ServerID == uuid.Nil {
		return "server_id is required"
	}
	if req.MaxUsers == 0 {
		req.MaxUsers = 50
	}
	if req.StorageGB == 0 {
		req.StorageGB = 100
	}
	if req.MaxUsers < 1 || req.MaxUsers > 100000 || req.StorageGB < 1 || req.StorageGB > 1000000 {
		return "max_users and storage_gb must be positive"
	}
	return ""
}

func (s *Server) handleCreateCloudTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req createCloudTenantReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if msg := req.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	dbPass, err := cloud.RandomPassword(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	jwt, err := cloud.RandomPassword(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	sec := cloud.Secrets{DBPassword: dbPass, AdminPassword: req.AdminPassword, JWTSecret: jwt}
	ctID := uuid.New()
	var task cloud.Task
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, req.ServerID)
		if err != nil {
			return err
		}
		if err := store.LockCloudServer(ctx, tx, cs.ID); err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		nc, oo, db, err := store.NextCloudPorts(ctx, tx, cs.ID, set)
		if err != nil {
			return err
		}
		sealed, err := cloud.SealSecrets(s.Box, p.TenantID, ctID, sec)
		if err != nil {
			return err
		}
		nt := store.NewCloudTenant{
			ID: ctID, ServerID: cs.ID, Name: req.Name, DisplayName: req.DisplayName,
			AdminEmail: req.AdminEmail, NextcloudPort: nc, OnlyofficePort: oo, DBPort: db,
			SecretsSealed: sealed, DataPath: cloud.DataRootFor(cs, set) + "/" + req.Name,
			MaxUsers: req.MaxUsers, StorageGB: req.StorageGB,
			// New tenants get the default backup policy, if one is set.
			BackupPolicyID: set.DefaultBackupPolicyID,
			// ... and the current images, pinned from now on.
			Images: cloud.SettingsImages(set),
		}
		if err := store.CreateCloudTenant(ctx, tx, p.TenantID, nt); err != nil {
			return err
		}
		t, err := store.GetCloudTenant(ctx, tx, ctID)
		if err != nil {
			return err
		}
		task, err = cloud.CreateTask(ctx, tx, p.TenantID, cs, &ctID, cloud.ActionProvision,
			cloud.ProvisionParams(t, cs, set, sec), userIDPtr(p), 0)
		if err != nil {
			return err
		}
		if err := store.SetCloudTenantTask(ctx, tx, ctID, task.JobID, "provisioning"); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.create", "cloud_tenant", ctID,
			map[string]any{"name": req.Name, "server": cs.Name, "job_id": task.JobID,
				"nextcloud_port": nc, "onlyoffice_port": oo})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusCreated, map[string]any{"id": ctID, "task_id": task.JobID})
}

// notMigrating refuses changes to a tenant that is being moved or copied
// (either end).
func notMigrating(ctx context.Context, tx pgx.Tx, t store.CloudTenant) error {
	if t.Status == "migrating" {
		return errCloudConflict{"the tenant is being moved or copied; wait for it to finish or cancel it"}
	}
	if _, err := store.ActiveMigrationOf(ctx, tx, t.ID); err == nil {
		return errCloudConflict{"the tenant is being copied; wait for it to finish or cancel it"}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func taskActive(t store.CloudTenant) bool {
	if t.ActiveJobID == nil || t.ActiveJobState == nil {
		return false
	}
	switch *t.ActiveJobState {
	case "pending", "sent", "running":
		return true
	}
	return false
}

func (s *Server) handleCloudTenantAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var action, transitional string
	switch req.Action {
	case "start":
		action, transitional = cloud.ActionStart, "starting"
	case "stop":
		action, transitional = cloud.ActionStop, "stopping"
	case "redeploy":
		action, transitional = cloud.ActionProvision, "provisioning"
	case "deprovision":
		action, transitional = cloud.ActionDeprovision, "deprovisioning"
	case "upgrade":
		action, transitional = cloud.ActionUpgrade, "provisioning"
	default:
		writeError(w, http.StatusBadRequest, "action must be start, stop, redeploy, upgrade or deprovision")
		return
	}
	var warning string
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
		if t.Status == "deprovisioned" && req.Action != "redeploy" {
			return errCloudConflict{"tenant is deprovisioned; redeploy it or delete the record"}
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		params := map[string]string{"NAME": t.Name, "DATA_PATH": t.DataPath}
		if action == cloud.ActionProvision {
			sec, err := cloud.OpenSecrets(s.Box, p.TenantID, t.ID, t.SecretsSealed)
			if err != nil {
				return err
			}
			params = cloud.ProvisionParams(t, cs, set, sec)
		}
		if action == cloud.ActionUpgrade {
			if t.Status == "deprovisioned" {
				return errCloudConflict{"the tenant is deprovisioned"}
			}
			to := cloud.SettingsImages(set)
			if warning, err = cloud.CheckUpgrade(t.Images, to); err != nil {
				return errCloudConflict{err.Error()}
			}
			sec, err := cloud.OpenSecrets(s.Box, p.TenantID, t.ID, t.SecretsSealed)
			if err != nil {
				return err
			}
			// The settings' references, unpinned: pull what the tags point
			// at now; the deploy records the new digests.
			t.Images = to
			params = cloud.ProvisionParams(t, cs, set, sec)
			if t.Status == "stopped" {
				params["STOP_AFTER"] = "1"
			}
		}
		task, err = cloud.CreateTask(ctx, tx, p.TenantID, cs, &t.ID, action, params, userIDPtr(p), 0)
		if err != nil {
			return err
		}
		if err := store.SetCloudTenantTask(ctx, tx, t.ID, task.JobID, transitional); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant."+req.Action, "cloud_tenant", t.ID,
			map[string]any{"name": t.Name, "server": cs.Name, "job_id": task.JobID})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, []cloud.Task{task})
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.JobID, "warning": warning})
}

// handleDeleteCloudTenant drops a tenant record. Without force the stack
// must have been deprovisioned (or never started); force=true drops the
// record anyway and leaves any stack to the server cleanup action.
func (s *Server) handleDeleteCloudTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	force, _ := strconv.ParseBool(r.URL.Query().Get("force"))
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, true)
		if err != nil {
			return err
		}
		if taskActive(t) && !force {
			return errCloudConflict{"a task is still running for this tenant"}
		}
		if err := notMigrating(ctx, tx, t); err != nil {
			return err
		}
		if !force && t.Status != "deprovisioned" {
			return errCloudConflict{"remove (deprovision) the tenant's stack before deleting the record, or force-delete"}
		}
		if err := store.DeleteCloudTenant(ctx, tx, id); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.tenant.delete", "cloud_tenant", id,
			map[string]any{"name": t.Name, "server": cs.Name, "force": force, "status": t.Status})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCloudTenantHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	hours := 6
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 72 {
			writeError(w, http.StatusBadRequest, "hours must be 1-72")
			return
		}
		hours = n
	}
	var out []store.CloudTenantHealth
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, _, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudRead, id, false); err != nil {
			return err
		}
		var err error
		out, err = store.ListCloudTenantHealth(ctx, tx, id, time.Now().Add(-time.Duration(hours)*time.Hour))
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": out})
}

// --- settings ---

func (s *Server) handleGetCloudSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var set store.CloudSettings
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		set, err = store.GetCloudSettings(ctx, tx)
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": set, "defaults": store.DefaultCloudSettings()})
}

func (s *Server) handleUpdateCloudSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req store.CloudSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	req.UpdatedAt = nil
	req.TenantDataRoot = cloud.CleanPath(strings.TrimSpace(req.TenantDataRoot))
	switch {
	case !cloud.ValidDataRoot(req.TenantDataRoot):
		writeError(w, http.StatusBadRequest, "tenant_data_root must be an absolute path like /opt/cloudmanager/tenants")
		return
	case !cloud.ImageRe.MatchString(req.NextcloudImage), !cloud.ImageRe.MatchString(req.OnlyofficeImage),
		!cloud.ImageRe.MatchString(req.DBImage):
		writeError(w, http.StatusBadRequest, "images must be plain image references like nextcloud:28-apache")
		return
	case !validPortBase(req.NextcloudPortBase), !validPortBase(req.OnlyofficePortBase), !validPortBase(req.DBPortBase):
		writeError(w, http.StatusBadRequest, "port bases must be between 1024 and 65000")
		return
	case req.HealthIntervalS < 60 || req.HealthIntervalS > 86400:
		writeError(w, http.StatusBadRequest, "health_interval_s must be between 60 and 86400")
		return
	}
	if req.MigrationParallel == 0 {
		req.MigrationParallel = store.DefaultCloudSettings().MigrationParallel
	}
	if req.MigrationParallel < 1 || req.MigrationParallel > 10 {
		writeError(w, http.StatusBadRequest, "migration_parallel must be between 1 and 10")
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		// Settings are tenant-wide: changing them needs a tenant-wide grant.
		if !p.HasTenantWide(auth.PermCloudManage) {
			return auth.ErrForbidden
		}
		if req.DefaultBackupPolicyID != nil {
			if _, err := store.GetBackupPolicy(ctx, tx, *req.DefaultBackupPolicyID); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return errBadRequest{"unknown default backup policy"}
				}
				return err
			}
		}
		if err := store.SaveCloudSettings(ctx, tx, p.TenantID, req); err != nil {
			return err
		}
		return recordAudit(ctx, tx, "cloud.settings.update", "tenant", p.TenantID,
			map[string]any{"tenant_data_root": req.TenantDataRoot, "nextcloud_image": req.NextcloudImage,
				"onlyoffice_image": req.OnlyofficeImage, "db_image": req.DBImage})
	})
	if errors.Is(err, auth.ErrForbidden) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func validPortBase(n int) bool { return n >= 1024 && n <= 65000 }

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	var de cloud.DeployError
	switch {
	case errors.As(err, &c):
		writeError(w, http.StatusConflict, c.msg)
	case errors.As(err, &de):
		writeError(w, http.StatusConflict, de.Msg)
	case errors.Is(err, store.ErrNoFreePort):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrTemplateInUse):
		writeError(w, http.StatusConflict, "the template is used by tenants; move or delete them first")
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
	Status   string     `json:"status"`
	LastSeen *time.Time `json:"last_seen"`
	// Cluster the server belongs to and the address its proxy reaches
	// the server at ("" = public_host).
	ClusterID      *uuid.UUID `json:"cluster_id"`
	ClusterName    *string    `json:"cluster_name"`
	PrivateAddress string     `json:"private_address"`
	// Host firewall: off (none installed), in_sync, pending or error.
	FirewallStatus    string     `json:"firewall_status"`
	FirewallError     *string    `json:"firewall_error"`
	FirewallAppliedAt *time.Time `json:"firewall_applied_at"`
	SiteName          string     `json:"site_name"`
	CustomerName      string     `json:"customer_name"`
	TenantCount       int        `json:"tenant_count"`
	CreatedAt         time.Time  `json:"created_at"`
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
		ClusterID: cs.ClusterID, ClusterName: cs.ClusterName, PrivateAddress: cs.PrivateAddress,
		FirewallStatus: firewallStatus(cs), FirewallError: cs.FirewallError, FirewallAppliedAt: cs.FirewallAppliedAt,
	}
}

func firewallStatus(cs store.CloudServer) string {
	applied, sent := "", ""
	if cs.FirewallAppliedHash != nil {
		applied = *cs.FirewallAppliedHash
	}
	if cs.FirewallSyncHash != nil {
		sent = *cs.FirewallSyncHash
	}
	switch {
	case cs.FirewallError != nil && sent != applied:
		return "error"
	case cs.FirewallSyncHash != nil && sent != applied:
		return "pending"
	case applied == "":
		return "off"
	}
	return "in_sync"
}

type cloudTenantJSON struct {
	ID         uuid.UUID `json:"id"`
	ServerID   uuid.UUID `json:"server_id"`
	ServerName string    `json:"server_name"`
	// RMM customer the tenant belongs to (null: unassigned).
	CustomerID   *uuid.UUID `json:"customer_id"`
	CustomerName *string    `json:"customer_name"`
	Name         string     `json:"name"`
	DisplayName  string     `json:"display_name"`
	AdminEmail   string     `json:"admin_email"`
	// Environment template the tenant is deployed from.
	TemplateID   *uuid.UUID `json:"template_id"`
	TemplateName *string    `json:"template_name"`
	// Template version of the last successful deploy; outdated when the
	// template changed since (an upgrade moves the tenant to it).
	TemplateVersion        *int               `json:"template_version"`
	TemplateCurrentVersion *int               `json:"template_current_version"`
	TemplateOutdated       bool               `json:"template_outdated"`
	Variables              map[string]string  `json:"variables"`
	Ports                  []cloud.TenantPort `json:"ports"`
	// Main URL: the template's first public port.
	URL              *string                  `json:"url"`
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
	// Pinned images by variable key (ref + digest) and when the manifest
	// was last written.
	Images     map[string]store.PinnedImage `json:"images"`
	ManifestAt *time.Time                   `json:"manifest_at"`
	LastBackup *store.CloudBackup           `json:"last_backup"`
	// Active move/copy touching this tenant, if any.
	MigrationID    *uuid.UUID `json:"migration_id"`
	MigrationStage *string    `json:"migration_stage"`
	// What the tenant's template offers other tenants of the customer
	// (capability names), and what it can use with the linked tenant.
	Provides  []string              `json:"provides"`
	Links     []cloudTenantLinkJSON `json:"links"`
	CreatedAt time.Time             `json:"created_at"`
	UpdatedAt time.Time             `json:"updated_at"`
}

// cloudTenantLinkJSON is one use of a tenant's template and the tenant
// linked to it (target null: not linked).
type cloudTenantLinkJSON struct {
	Key        string     `json:"key"`
	Label      string     `json:"label"`
	Provides   string     `json:"provides"`
	Required   bool       `json:"required"`
	Help       string     `json:"help,omitempty"`
	TargetID   *uuid.UUID `json:"target_id"`
	TargetName *string    `json:"target_name"`
}

func toCloudTenantJSON(t store.CloudTenant, srv store.CloudServer, access *cloud.AccessIndex,
	specs map[uuid.UUID]*cloud.TemplateSpec, h *store.CloudTenantHealth) cloudTenantJSON {
	spec := cloud.EffectiveSpec(t, specs)
	images := t.Images
	if spec != nil {
		images = cloud.TenantImages(*spec, t.Images)
	}
	out := cloudTenantJSON{
		ID: t.ID, ServerID: t.ServerID, ServerName: t.ServerName, Name: t.Name,
		CustomerID: t.CustomerID, CustomerName: t.CustomerName,
		DisplayName: t.DisplayName, AdminEmail: t.AdminEmail,
		TemplateID: t.TemplateID, TemplateName: t.TemplateName,
		TemplateVersion: t.TemplateVersion, TemplateCurrentVersion: t.TemplateCurrentVersion,
		TemplateOutdated: t.TemplateVersion != nil && t.TemplateCurrentVersion != nil &&
			*t.TemplateVersion != *t.TemplateCurrentVersion,
		Variables: t.Variables, Ports: cloud.TenantPorts(spec, t.Ports, access.URLs(t, srv, spec)),
		DataPath: t.DataPath, Status: t.Status, ProvisionLog: t.ProvisionLog, LastError: t.LastError,
		MaxUsers: t.MaxUsers, StorageGB: t.StorageGB,
		ActiveTaskID: t.ActiveJobID, ActiveTaskStatus: t.ActiveJobState, Health: h,
		BackupPolicyID: t.BackupPolicyID, Images: images, ManifestAt: t.ManifestAt,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	for _, p := range out.Ports {
		if p.URL != "" {
			u := p.URL
			out.URL = &u
			break
		}
	}
	out.Provides, out.Links = []string{}, []cloudTenantLinkJSON{}
	if spec != nil {
		for _, pr := range spec.Provides {
			out.Provides = append(out.Provides, pr.Name)
		}
		for _, u := range spec.Uses {
			out.Links = append(out.Links, cloudTenantLinkJSON{Key: u.Key, Label: u.Label,
				Provides: u.Provides, Required: u.Required, Help: u.Help})
		}
	}
	return out
}

// tenantExtras fills the backup and migration summary of tenant rows.
type tenantExtras struct {
	backups    map[uuid.UUID]store.CloudBackup
	migrations map[uuid.UUID]store.CloudMigration
	links      map[uuid.UUID][]store.CloudTenantLink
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
	links, err := store.ListCloudTenantLinks(ctx, tx, nil)
	if err != nil {
		return x, err
	}
	x.links = map[uuid.UUID][]store.CloudTenantLink{}
	for _, l := range links {
		x.links[l.CloudTenantID] = append(x.links[l.CloudTenantID], l)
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
	for _, l := range x.links[j.ID] {
		for i := range j.Links {
			if j.Links[i].Key == l.Key {
				id, name := l.TargetID, l.TargetName
				j.Links[i].TargetID, j.Links[i].TargetName = &id, &name
			}
		}
	}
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
					if h.Healthy {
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
	// Optional: absent keeps the current value; "" removes the server
	// from its cluster / clears the private address.
	ClusterID      *string `json:"cluster_id"`
	PrivateAddress *string `json:"private_address"`

	clusterID      *uuid.UUID
	privateAddress string
}

// resolve fills the cluster and private address from the request, or
// from cur (the server as it is) where the request leaves them out.
func (req *cloudServerReq) resolve(ctx context.Context, tx pgx.Tx, cur *store.CloudServer) error {
	if cur != nil {
		req.clusterID, req.privateAddress = cur.ClusterID, cur.PrivateAddress
	}
	if req.PrivateAddress != nil {
		v := strings.TrimSpace(*req.PrivateAddress)
		if v != "" && !cloud.HostRe.MatchString(v) && net.ParseIP(v) == nil {
			return errBadRequest{"private_address must be a hostname or IP address"}
		}
		req.privateAddress = v
	}
	if req.ClusterID != nil {
		v := strings.TrimSpace(*req.ClusterID)
		if v == "" {
			req.clusterID = nil
		} else {
			id, err := uuid.Parse(v)
			if err != nil {
				return errBadRequest{"invalid cluster_id"}
			}
			if _, err := store.GetCloudCluster(ctx, tx, id); errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"cluster not found"}
			} else if err != nil {
				return err
			}
			req.clusterID = &id
		}
	}
	return nil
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
		Notes: req.Notes, Tags: req.Tags, ClusterID: req.clusterID, PrivateAddress: req.privateAddress}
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
		// A hardware collector holds BMC credentials; customer workloads
		// must not run next to it.
		if name, err := store.CollectorOnDevice(ctx, tx, dev.ID); err != nil {
			return err
		} else if name != "" {
			return errCloudConflict{"the hardware collector " + name + " runs on this machine; cloud servers and collectors must be separate hosts"}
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
		if err := req.resolve(ctx, tx, nil); err != nil {
			return err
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
	var tasks []cloud.Task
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
		if err := req.resolve(ctx, tx, &cs); err != nil {
			return err
		}
		if err := store.UpdateCloudServer(ctx, tx, id, req.input()); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.server.update", "cloud_server", id,
			map[string]any{"name": req.Name, "public_host": req.PublicHost, "data_root": req.DataRoot,
				"cluster_id": req.clusterID, "private_address": req.privateAddress}); err != nil {
			return err
		}
		// Joining or leaving a cluster changes what its proxy serves.
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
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
		tasks, err := store.ListCloudTasks(ctx, tx, id, includeHealth, 200)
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
		hosts := map[uuid.UUID]store.CloudServer{}
		for _, cs := range servers {
			if cloudServerVisible(ctx, tx, auth.PermCloudRead, cs) {
				hosts[cs.ID] = cs
			}
		}
		access, err := cloud.LoadAccessIndex(ctx, tx)
		if err != nil {
			return err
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
		specs, err := cloud.TemplateSpecs(ctx, tx)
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
			j := toCloudTenantJSON(t, host, access, specs, h)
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
		specs, err := cloud.TemplateSpecs(ctx, tx)
		if err != nil {
			return err
		}
		access, err := cloud.LoadAccessIndex(ctx, tx)
		if err != nil {
			return err
		}
		out = toCloudTenantJSON(t, cs, access, specs, h)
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
	// CustomerID assigns the tenant to an RMM customer (optional).
	CustomerID  *uuid.UUID `json:"customer_id"`
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	AdminEmail  string     `json:"admin_email"`
	// TemplateID picks the environment template; empty = the built-in
	// Nextcloud + Euro-Office template.
	TemplateID *uuid.UUID `json:"template_id"`
	// Values for the template's input variables, by key.
	Variables map[string]string `json:"variables"`
	// AdminPassword is shorthand for variables.ADMIN_PASSWORD (the
	// pre-template API).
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
	if !cloud.EmailRe.MatchString(req.AdminEmail) || len(req.AdminEmail) > 256 || strings.ContainsAny(req.AdminEmail, `'\`) {
		return "a valid admin email is required"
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
	if len(req.Variables) > 100 {
		return "too many variables"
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
	ctID := uuid.New()
	var task cloud.Task
	var proxyTasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, req.ServerID)
		if err != nil {
			return err
		}
		if err := refuseProxyServer(ctx, tx, cs); err != nil {
			return err
		}
		if err := checkCloudCustomer(ctx, tx, req.CustomerID); err != nil {
			return err
		}
		if err := cloud.EnsureBuiltinTemplates(ctx, tx, p.TenantID); err != nil {
			return err
		}
		var st store.CloudTemplate
		if req.TemplateID != nil {
			st, err = store.GetCloudTemplate(ctx, tx, *req.TemplateID)
			if errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"unknown template"}
			}
		} else {
			st, err = store.GetCloudTemplateByBuiltin(ctx, tx, cloud.BuiltinNextcloud)
			if errors.Is(err, store.ErrNotFound) {
				return errBadRequest{"template_id is required"}
			}
		}
		if err != nil {
			return err
		}
		tpl, err := cloud.FromStore(st)
		if err != nil {
			return err
		}
		inputs := map[string]string{}
		for k, v := range req.Variables {
			inputs[k] = v
		}
		if req.AdminPassword != "" {
			if v, ok := tpl.Var("ADMIN_PASSWORD"); ok && v.Kind == cloud.VarInput {
				if _, set := inputs["ADMIN_PASSWORD"]; !set {
					inputs["ADMIN_PASSWORD"] = req.AdminPassword
				}
			}
		}
		vals, sec, err := tpl.ResolveInputs(inputs)
		if err != nil {
			return errBadRequest{err.Error()}
		}
		sealed, err := cloud.SealSecrets(s.Box, p.TenantID, ctID, cloud.Secrets(sec))
		if err != nil {
			return err
		}
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		// A cluster's backup policy wins over the global default.
		policy := set.DefaultBackupPolicyID
		cl, err := tenantCluster(ctx, tx, cs)
		if err != nil {
			return err
		}
		if cl != nil && cl.DefaultBackupPolicyID != nil {
			policy = cl.DefaultBackupPolicyID
		}
		nt := store.NewCloudTenant{
			ID: ctID, ServerID: cs.ID, CustomerID: req.CustomerID, TemplateID: &st.ID, Name: req.Name, DisplayName: req.DisplayName,
			AdminEmail: req.AdminEmail, Variables: vals,
			SecretsSealed: sealed, DataPath: cloud.DataRootFor(cs, set) + "/" + req.Name,
			MaxUsers: req.MaxUsers, StorageGB: req.StorageGB,
			// New tenants get the default backup policy, if one is set.
			BackupPolicyID: policy,
			// ... and the template's current images, pinned from now on.
			Images: cloud.SpecImages(tpl.TemplateSpec),
		}
		if err := store.CreateCloudTenant(ctx, tx, p.TenantID, nt); err != nil {
			return err
		}
		t, err := store.GetCloudTenantForUpdate(ctx, tx, ctID)
		if err != nil {
			return err
		}
		params, _, err := cloud.PrepareProvision(ctx, tx, s.Box, p.TenantID, t, cs, false)
		if err != nil {
			return err
		}
		task, err = cloud.CreateTask(ctx, tx, p.TenantID, cs, &ctID, cloud.ActionProvision, params, userIDPtr(p), 0)
		if err != nil {
			return err
		}
		if err := store.SetCloudTenantTask(ctx, tx, ctID, task.JobID, "provisioning"); err != nil {
			return err
		}
		ports := map[string]string{}
		for _, k := range strings.Fields(params["PORT_KEYS"]) {
			ports[k] = params["VAR_"+k]
		}
		if err := recordAudit(ctx, tx, "cloud.tenant.create", "cloud_tenant", ctID,
			map[string]any{"name": req.Name, "server": cs.Name, "job_id": task.JobID,
				"template": st.Slug, "template_version": st.Version, "ports": ports}); err != nil {
			return err
		}
		// In a cluster: its proxy starts serving the new host names.
		if cl != nil {
			proxyTasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, &cl.ID, false, userIDPtr(p))
		}
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, append([]cloud.Task{task}, proxyTasks...))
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
		params := map[string]string{"NAME": t.Name, "DATA_PATH": t.DataPath}
		if action == cloud.ActionProvision || action == cloud.ActionUpgrade {
			if action == cloud.ActionUpgrade && t.Status == "deprovisioned" {
				return errCloudConflict{"the tenant is deprovisioned"}
			}
			if err := cloud.EnsureBuiltinTemplates(ctx, tx, p.TenantID); err != nil {
				return err
			}
			if t.TemplateID == nil { // attached just now
				if t, err = store.GetCloudTenantForUpdate(ctx, tx, t.ID); err != nil {
					return err
				}
			}
			// Redeploy: what the tenant runs (its spec and pinned images).
			// Upgrade: its template's current version and images, unpinned
			// (pull what the tags point at now; the deploy records digests).
			if params, warning, err = cloud.PrepareProvision(ctx, tx, s.Box, p.TenantID, t, cs,
				action == cloud.ActionUpgrade); err != nil {
				return err
			}
			if action == cloud.ActionUpgrade && t.Status == "stopped" {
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
		detail := map[string]any{"name": t.Name, "server": cs.Name, "job_id": task.JobID}
		if t.TemplateName != nil {
			detail["template"] = *t.TemplateName
		}
		if v := params["TEMPLATE_VERSION"]; v != "" {
			detail["template_version"] = v
		}
		return recordAudit(ctx, tx, "cloud.tenant."+req.Action, "cloud_tenant", t.ID, detail)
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
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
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
			map[string]any{"tenant_data_root": req.TenantDataRoot, "health_interval_s": req.HealthIntervalS,
				"migration_parallel": req.MigrationParallel})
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

// refuseProxyServer keeps tenants off cluster proxy servers: a proxy faces
// the internet (DMZ), so tenant data and the backend network stay on
// other servers. Tenants already on a proxy keep running.
func refuseProxyServer(ctx context.Context, tx pgx.Tx, cs store.CloudServer) error {
	if _, err := store.GetCloudProxyOf(ctx, tx, cs.ID); err == nil {
		return errCloudConflict{cs.Name + " is a cluster proxy; proxies face the internet and don't host tenants (pick another server)"}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

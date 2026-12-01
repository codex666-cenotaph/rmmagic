package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Discovering and importing tenant stacks from a server's disk, by their
// manifests: after a host was decommissioned and added back, or to adopt
// stacks whose records were lost.

// Manifest is rmmagic-tenant.json (format 1).
type Manifest struct {
	Format           int    `json:"format"`
	TenantID         string `json:"tenant_id"`
	Name             string `json:"name"`
	DisplayName      string `json:"display_name"`
	AdminEmail       string `json:"admin_email"`
	NextcloudImage   string `json:"nextcloud_image"`
	NextcloudDigest  string `json:"nextcloud_digest"`
	OnlyofficeImage  string `json:"onlyoffice_image"`
	OnlyofficeDigest string `json:"onlyoffice_digest"`
	DBImage          string `json:"db_image"`
	DBDigest         string `json:"db_digest"`
	NextcloudPort    int    `json:"nextcloud_port"`
	OnlyofficePort   int    `json:"onlyoffice_port"`
	DBPort           int    `json:"db_port"`
	MaxUsers         int    `json:"max_users"`
	StorageGB        int    `json:"storage_gb"`
	BackupPolicyID   string `json:"backup_policy_id"`
	UpdatedAt        string `json:"updated_at"`
}

func (m Manifest) images() store.TenantImages {
	d := func(s string) *string {
		if digestRe.MatchString(s) {
			return &s
		}
		return nil
	}
	return store.TenantImages{
		Nextcloud: m.NextcloudImage, Onlyoffice: m.OnlyofficeImage, DB: m.DBImage,
		NextcloudDigest: d(m.NextcloudDigest), OnlyofficeDigest: d(m.OnlyofficeDigest), DBDigest: d(m.DBDigest),
	}
}

// Discovered stack statuses.
const (
	StackKnown      = "known"      // already this server's tenant
	StackReattach   = "reattach"   // its record sits on a decommissioned server: move it here
	StackElsewhere  = "elsewhere"  // the tenant runs on another active server: a stale copy
	StackImportable = "importable" // no record: can be imported
	StackConflict   = "conflict"   // name or ports taken by another tenant
	StackInvalid    = "invalid"    // unreadable manifest or missing secrets
)

// DiscoveredStack is one stack a discover task found.
type DiscoveredStack struct {
	Folder           string     `json:"folder"`
	Running          bool       `json:"running"`
	Manifest         Manifest   `json:"manifest"`
	Status           string     `json:"status"`
	Detail           string     `json:"detail"`
	ExistingTenantID *uuid.UUID `json:"existing_tenant_id,omitempty"`
	// Secrets read from the stack, sealed (base64); stripped from API output.
	Sealed string `json:"sealed,omitempty"`
}

// DiscoverResult is a discover task's stored result.
type DiscoverResult struct {
	OK       bool              `json:"ok"`
	Error    any               `json:"error"`
	DataRoot string            `json:"data_root"`
	Stacks   []DiscoveredStack `json:"stacks"`
	Legacy   []string          `json:"legacy"` // stacks without a manifest
}

func discoverAD(tenantID, jobID uuid.UUID, folder string) []byte {
	return []byte("cloud-discover:" + tenantID.String() + ":" + jobID.String() + ":" + folder)
}

func applyDiscover(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTask,
	ok bool, kvs []KV, out string) (any, error) {
	res, err := discoverResult(ctx, tx, box, tenantID, t, ok, kvs, out)
	if err != nil {
		return nil, err
	}
	// The secrets must not stay in the stored output.
	if t.Output != nil {
		if err := store.ReplaceJobOutput(ctx, tx, t.JobID, stripLines(*t.Output, "CM:stack_secret=")); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func discoverResult(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTask,
	ok bool, kvs []KV, out string) (DiscoverResult, error) {
	var p struct {
		Root string `json:"DATA_ROOT"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	res := DiscoverResult{OK: ok, DataRoot: p.Root, Stacks: []DiscoveredStack{}, Legacy: allValues(kvs, "stack_legacy")}
	if !ok {
		res.Error = errorSummary(t.Status, out)
		return res, nil
	}
	srv, err := store.GetCloudServer(ctx, tx, t.ServerID)
	if err != nil {
		return res, err
	}
	sec := map[string][3]string{}
	for _, line := range allValues(kvs, "stack_secret") {
		f := strings.Split(line, "|")
		if len(f) != 4 {
			continue
		}
		var v [3]string
		for i := 0; i < 3; i++ {
			b, _ := base64.StdEncoding.DecodeString(f[i+1])
			v[i] = string(b)
		}
		sec[f[0]] = v
	}
	for _, line := range allValues(kvs, "stack") {
		f := strings.SplitN(line, "|", 3)
		if len(f) != 3 {
			continue
		}
		st := DiscoveredStack{Folder: f[0], Running: f[1] == "1"}
		raw, err := base64.StdEncoding.DecodeString(f[2])
		if err != nil || json.Unmarshal(raw, &st.Manifest) != nil {
			st.Status, st.Detail = StackInvalid, "the manifest can't be read"
			res.Stacks = append(res.Stacks, st)
			continue
		}
		classifyStack(ctx, tx, srv, p.Root, &st)
		if s, has := sec[st.Folder]; has && st.Status != StackInvalid {
			if s[0] == "" {
				st.Status, st.Detail = StackInvalid, "the stack's secrets (secrets/db_password) are missing"
			} else if box == nil {
				st.Status, st.Detail = StackInvalid, "the master key is not available to seal the stack's secrets"
			} else {
				plain, _ := json.Marshal(Secrets{DBPassword: s[0], AdminPassword: s[1], JWTSecret: s[2]})
				sealed, err := box.Seal(plain, discoverAD(tenantID, t.JobID, st.Folder))
				if err != nil {
					return res, err
				}
				st.Sealed = base64.StdEncoding.EncodeToString(sealed)
			}
		}
		res.Stacks = append(res.Stacks, st)
	}
	return res, nil
}

func stripLines(out, prefix string) string {
	var b strings.Builder
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			continue
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// classifyStack decides what importing a stack would mean, from the
// records as they are now.
func classifyStack(ctx context.Context, tx pgx.Tx, srv store.CloudServer, root string, st *DiscoveredStack) {
	m := st.Manifest
	id, idOK := ensureUUID(m.TenantID)
	switch {
	case m.Format != 1:
		st.Status, st.Detail = StackInvalid, fmt.Sprintf("unknown manifest format %d", m.Format)
		return
	case !SlugRe.MatchString(m.Name) || m.Name != st.Folder || !idOK:
		st.Status, st.Detail = StackInvalid, "the manifest's name or tenant ID is invalid (or doesn't match its folder)"
		return
	case !ImageRe.MatchString(m.NextcloudImage) || !ImageRe.MatchString(m.OnlyofficeImage) || !ImageRe.MatchString(m.DBImage):
		st.Status, st.Detail = StackInvalid, "the manifest's image references are invalid"
		return
	}
	if existing, err := store.GetCloudTenant(ctx, tx, id); err == nil {
		st.ExistingTenantID = &existing.ID
		if existing.ServerID == srv.ID {
			st.Status, st.Detail = StackKnown, "already managed on this server"
			if existing.DataPath != root+"/"+st.Folder {
				st.Detail = "its record on this server points at " + existing.DataPath
			}
			return
		}
		other, err := store.GetCloudServer(ctx, tx, existing.ServerID)
		if err == nil && other.DeviceStatus != "active" {
			st.Status, st.Detail = StackReattach, "its record is on "+other.Name+" (decommissioned): reattach it to this server"
		} else {
			name := "another server"
			if err == nil {
				name = other.Name
			}
			st.Status, st.Detail = StackElsewhere, m.Name+" runs on "+name+"; this is a stale copy (Clean up on this server removes it)"
			return
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		st.Status, st.Detail = StackInvalid, "lookup failed"
		return
	} else {
		st.Status, st.Detail = StackImportable, "no record: can be imported"
	}
	// Name and ports must be free for anyone else.
	all, err := store.ListCloudTenants(ctx, tx, nil)
	if err != nil {
		st.Status, st.Detail = StackInvalid, "lookup failed"
		return
	}
	for _, o := range all {
		if st.ExistingTenantID != nil && o.ID == *st.ExistingTenantID {
			continue
		}
		if o.Name == m.Name {
			st.Status, st.Detail = StackConflict, "another tenant is named "+m.Name
			return
		}
		if o.ServerID == srv.ID && (o.NextcloudPort == m.NextcloudPort || o.OnlyofficePort == m.OnlyofficePort || o.DBPort == m.DBPort) {
			st.Status, st.Detail = StackConflict, fmt.Sprintf("its ports are used by %s on this server", o.Name)
			return
		}
	}
}

// ImportStacks imports or reattaches discovered stacks (by folder) on the
// discover task's server. Each folder is classified again against the
// current records. Returns per-folder outcomes.
func ImportStacks(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, task store.CloudTask,
	folders []string) (map[string]string, error) {
	var res DiscoverResult
	if err := json.Unmarshal(task.Result, &res); err != nil || !res.OK {
		return nil, errors.New("that discovery has no usable result")
	}
	srv, err := store.GetCloudServer(ctx, tx, task.ServerID)
	if err != nil {
		return nil, err
	}
	if err := store.LockCloudServer(ctx, tx, srv.ID); err != nil {
		return nil, err
	}
	out := map[string]string{}
	byFolder := map[string]DiscoveredStack{}
	for _, s := range res.Stacks {
		byFolder[s.Folder] = s
	}
	for _, f := range folders {
		st, has := byFolder[f]
		if !has {
			out[f] = "not found in that discovery"
			continue
		}
		classifyStack(ctx, tx, srv, res.DataRoot, &st)
		if st.Status != StackImportable && st.Status != StackReattach {
			out[f] = st.Detail
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(st.Sealed)
		if err != nil || st.Sealed == "" {
			out[f] = "the stack's secrets were not captured"
			continue
		}
		plain, err := box.Open(raw, discoverAD(tenantID, task.JobID, f))
		if err != nil {
			return nil, err
		}
		var sec Secrets
		if err := json.Unmarshal(plain, &sec); err != nil {
			return nil, err
		}
		m := st.Manifest
		id, _ := ensureUUID(m.TenantID)
		status := "stopped"
		if st.Running {
			status = "running"
		}
		path := res.DataRoot + "/" + f
		var policy *uuid.UUID
		if pid, ok := ensureUUID(m.BackupPolicyID); ok {
			if _, err := store.GetBackupPolicy(ctx, tx, pid); err == nil {
				policy = &pid
			}
		}
		sealed, err := SealSecrets(box, tenantID, id, sec)
		if err != nil {
			return nil, err
		}
		if st.Status == StackReattach {
			if err := store.RelocateCloudTenant(ctx, tx, id, srv.ID, m.NextcloudPort, m.OnlyofficePort, m.DBPort,
				path, status, policy); err != nil {
				return nil, err
			}
			if err := store.SetCloudTenantSecrets(ctx, tx, id, sealed); err != nil {
				return nil, err
			}
			out[f] = "reattached"
		} else {
			display := strings.TrimSpace(m.DisplayName)
			if display == "" || len(display) > 256 {
				display = m.Name
			}
			email := m.AdminEmail
			if !EmailRe.MatchString(email) {
				email = "admin@example.invalid"
			}
			maxUsers, storageGB := m.MaxUsers, m.StorageGB
			if maxUsers < 1 {
				maxUsers = 50
			}
			if storageGB < 1 {
				storageGB = 100
			}
			if err := store.CreateCloudTenant(ctx, tx, tenantID, store.NewCloudTenant{
				ID: id, ServerID: srv.ID, Name: m.Name, DisplayName: display, AdminEmail: email,
				NextcloudPort: m.NextcloudPort, OnlyofficePort: m.OnlyofficePort, DBPort: m.DBPort,
				SecretsSealed: sealed, DataPath: path, MaxUsers: maxUsers, StorageGB: storageGB,
				BackupPolicyID: policy, Status: status, Images: m.images(),
			}); err != nil {
				return nil, err
			}
			out[f] = "imported"
		}
		if err := store.SetCloudTenantImages(ctx, tx, id, m.images(), true); err != nil {
			return nil, err
		}
		if err := store.MarkCloudTenantManifest(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RefreshDiscoverResult re-classifies a stored discovery against the
// records as they are now (after imports, moves, deletes), without its
// sealed secrets: what the API shows.
func RefreshDiscoverResult(ctx context.Context, tx pgx.Tx, t store.CloudTask) (DiscoverResult, error) {
	var r DiscoverResult
	if err := json.Unmarshal(t.Result, &r); err != nil {
		return r, err
	}
	srv, err := store.GetCloudServer(ctx, tx, t.ServerID)
	if err != nil {
		return r, err
	}
	for i := range r.Stacks {
		st := &r.Stacks[i]
		if st.Status != StackInvalid { // unusable stays unusable
			st.ExistingTenantID = nil
			classifyStack(ctx, tx, srv, r.DataRoot, st)
			if (st.Status == StackImportable || st.Status == StackReattach) && st.Sealed == "" {
				st.Status, st.Detail = StackInvalid, "the stack's secrets were not captured"
			}
		}
		st.Sealed = ""
	}
	return r, nil
}

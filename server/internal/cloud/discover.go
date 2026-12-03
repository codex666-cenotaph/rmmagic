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

// Manifest is rmmagic-tenant.json. Format 2 (templates) has flat keys
// "image.<KEY>", "digest.<KEY>", "port.<KEY>", "var.<KEY>"; format 1
// (before templates) recorded the Nextcloud stack's fixed images/ports.
type Manifest struct {
	Format          int                          `json:"format"`
	TenantID        string                       `json:"tenant_id"`
	Name            string                       `json:"name"`
	DisplayName     string                       `json:"display_name"`
	AdminEmail      string                       `json:"admin_email"`
	TemplateSlug    string                       `json:"template_slug,omitempty"`
	TemplateVersion int                          `json:"template_version,omitempty"`
	Images          map[string]store.PinnedImage `json:"images"`
	Ports           map[string]int               `json:"ports"`
	Variables       map[string]string            `json:"variables"`
	MaxUsers        int                          `json:"max_users"`
	StorageGB       int                          `json:"storage_gb"`
	BackupPolicyID  string                       `json:"backup_policy_id"`
	UpdatedAt       string                       `json:"updated_at"`
}

// ParseManifest reads either manifest format into a Manifest.
func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	var flat map[string]json.RawMessage
	if err := json.Unmarshal(raw, &flat); err != nil {
		return m, err
	}
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(flat[k], &v)
		return v
	}
	num := func(k string) int {
		var v int
		_ = json.Unmarshal(flat[k], &v)
		return v
	}
	m = Manifest{
		Format: num("format"), TenantID: str("tenant_id"), Name: str("name"),
		DisplayName: str("display_name"), AdminEmail: str("admin_email"),
		TemplateSlug: str("template_slug"), TemplateVersion: num("template_version"),
		MaxUsers: num("max_users"), StorageGB: num("storage_gb"),
		BackupPolicyID: str("backup_policy_id"), UpdatedAt: str("updated_at"),
		Images: map[string]store.PinnedImage{}, Ports: map[string]int{}, Variables: map[string]string{},
	}
	image := func(key, ref, digest string) {
		if ref == "" {
			return
		}
		im := store.PinnedImage{Ref: ref}
		if digestRe.MatchString(digest) {
			im.Digest = &digest
		}
		m.Images[key] = im
	}
	switch m.Format {
	case 1:
		image("NC_IMAGE", str("nextcloud_image"), str("nextcloud_digest"))
		image("OO_IMAGE", str("onlyoffice_image"), str("onlyoffice_digest"))
		image("DB_IMAGE", str("db_image"), str("db_digest"))
		m.Ports["NC_PORT"] = num("nextcloud_port")
		m.Ports["OO_PORT"] = num("onlyoffice_port")
		m.Ports["DB_PORT"] = num("db_port")
		m.TemplateSlug = BuiltinNextcloud
	case 2:
		for k := range flat {
			kind, key, ok := strings.Cut(k, ".")
			if !ok || !KeyRe.MatchString(key) {
				continue
			}
			switch kind {
			case "image":
				image(key, str(k), str("digest."+key))
			case "port":
				m.Ports[key] = num(k)
			case "var":
				m.Variables[key] = str(k)
			}
		}
	}
	return m, nil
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
	Folder   string   `json:"folder"`
	Running  bool     `json:"running"`
	Manifest Manifest `json:"manifest"`
	// The template definition stored with the stack (format 2), or nil:
	// the built-in Nextcloud template (format 1).
	Spec             *TemplateSpec `json:"spec,omitempty"`
	Status           string        `json:"status"`
	Detail           string        `json:"detail"`
	ExistingTenantID *uuid.UUID    `json:"existing_tenant_id,omitempty"`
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
	sec := map[string]Secrets{}
	for _, line := range allValues(kvs, "stack_secret") {
		f := strings.Split(line, "|")
		if len(f) != 3 || !KeyRe.MatchString(f[1]) {
			continue
		}
		b, _ := base64.StdEncoding.DecodeString(f[2])
		if sec[f[0]] == nil {
			sec[f[0]] = Secrets{}
		}
		sec[f[0]][f[1]] = string(b)
	}
	for _, line := range allValues(kvs, "stack") {
		f := strings.SplitN(line, "|", 4)
		if len(f) < 3 {
			continue
		}
		st := DiscoveredStack{Folder: f[0], Running: f[1] == "1"}
		raw, err := base64.StdEncoding.DecodeString(f[2])
		if err == nil {
			st.Manifest, err = ParseManifest(raw)
		}
		if err != nil {
			st.Status, st.Detail = StackInvalid, "the manifest can't be read"
			res.Stacks = append(res.Stacks, st)
			continue
		}
		if len(f) == 4 && f[3] != "" {
			if raw, err := base64.StdEncoding.DecodeString(f[3]); err == nil {
				if spec, ok := DecodeSpec(raw); ok && spec.Validate() == nil {
					st.Spec = &spec
				}
			}
		}
		classifyStack(ctx, tx, srv, p.Root, &st)
		if st.Status != StackInvalid {
			s := legacySecrets(sec[st.Folder])
			if msg := missingSecrets(stackSpec(st), s); msg != "" {
				st.Status, st.Detail = StackInvalid, msg
			} else if box == nil {
				st.Status, st.Detail = StackInvalid, "the master key is not available to seal the stack's secrets"
			} else {
				plain, _ := json.Marshal(s)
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

// stackSpec is the template a discovered stack runs: its stored
// definition, else (format 1) the built-in Nextcloud template.
func stackSpec(st DiscoveredStack) TemplateSpec {
	if st.Spec != nil {
		return *st.Spec
	}
	b, _ := BuiltinByKey(BuiltinNextcloud)
	return b.TemplateSpec
}

// missingSecrets names generated secrets a stack's spec needs that its
// folder doesn't have: importing it would mean new ones that don't match
// its data.
func missingSecrets(spec TemplateSpec, s Secrets) string {
	var missing []string
	for _, v := range spec.Variables {
		if v.Secret() && (v.Kind == VarGenerated || v.Required) && s[v.Key] == "" {
			missing = append(missing, "secrets/"+strings.ToLower(v.Key))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "the stack's secrets (" + strings.Join(missing, ", ") + ") are missing"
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
	case m.Format != 1 && m.Format != 2:
		st.Status, st.Detail = StackInvalid, fmt.Sprintf("unknown manifest format %d", m.Format)
		return
	case m.Format == 2 && st.Spec == nil:
		st.Status, st.Detail = StackInvalid, "the stack's template definition ("+"rmmagic-template.json) is missing or invalid"
		return
	case !SlugRe.MatchString(m.Name) || m.Name != st.Folder || !idOK:
		st.Status, st.Detail = StackInvalid, "the manifest's name or tenant ID is invalid (or doesn't match its folder)"
		return
	}
	for _, im := range m.Images {
		if !ImageRe.MatchString(im.Ref) {
			st.Status, st.Detail = StackInvalid, "the manifest's image references are invalid"
			return
		}
	}
	for _, p := range stackSpec(*st).Ports {
		if n := m.Ports[p.Key]; n < 1 || n > 65535 {
			st.Status, st.Detail = StackInvalid, "the manifest has no port for "+p.Key
			return
		}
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
	mine := map[int]bool{}
	for _, n := range m.Ports {
		mine[n] = true
	}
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
		if o.ServerID == srv.ID {
			for _, n := range o.Ports {
				if mine[n] {
					st.Status, st.Detail = StackConflict, fmt.Sprintf("its ports are used by %s on this server", o.Name)
					return
				}
			}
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
			if err := store.RelocateCloudTenant(ctx, tx, id, srv.ID, m.Ports, path, status, policy); err != nil {
				return nil, err
			}
			if err := store.SetCloudTenantSecrets(ctx, tx, id, sealed); err != nil {
				return nil, err
			}
			out[f] = "reattached"
		} else {
			spec := stackSpec(st)
			templateID, err := templateForImport(ctx, tx, tenantID, m.TemplateSlug, st.Spec)
			if err != nil {
				return nil, err
			}
			specJSON, err := json.Marshal(spec)
			if err != nil {
				return nil, err
			}
			var version *int
			if m.TemplateVersion > 0 {
				v := m.TemplateVersion
				version = &v
			}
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
			vars := map[string]string{}
			for _, v := range spec.Variables {
				if v.Kind == VarInput && !v.Secret() {
					if val, ok := m.Variables[v.Key]; ok {
						vars[v.Key] = val
					}
				}
			}
			if err := store.CreateCloudTenant(ctx, tx, tenantID, store.NewCloudTenant{
				ID: id, ServerID: srv.ID, TemplateID: templateID, TemplateVersion: version, Spec: specJSON,
				Name: m.Name, DisplayName: display, AdminEmail: email, Variables: vars, Images: m.Images,
				SecretsSealed: sealed, DataPath: path, MaxUsers: maxUsers, StorageGB: storageGB,
				BackupPolicyID: policy, Status: status,
			}); err != nil {
				return nil, err
			}
			if err := store.SetCloudTenantPorts(ctx, tx, id, srv.ID, m.Ports); err != nil {
				return nil, err
			}
			out[f] = "imported"
		}
		if err := store.SetCloudTenantImages(ctx, tx, id, m.Images); err != nil {
			return nil, err
		}
		if err := store.MarkCloudTenantManifest(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// templateForImport finds the library template an imported stack belongs
// to by slug; a stack whose template is not in the library (any more)
// gets one created from its stored definition, so it can be redeployed
// and upgraded like any tenant.
func templateForImport(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, slug string, spec *TemplateSpec) (*uuid.UUID, error) {
	if err := EnsureBuiltinTemplates(ctx, tx, tenantID); err != nil {
		return nil, err
	}
	if spec == nil { // format 1: the built-in Nextcloud template
		st, err := store.GetCloudTemplateByBuiltin(ctx, tx, BuiltinNextcloud)
		if err == nil {
			return &st.ID, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		b, _ := BuiltinByKey(BuiltinNextcloud)
		spec = &b.TemplateSpec
		slug = b.Slug
	}
	list, err := store.ListCloudTemplates(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, t := range list {
		if t.Slug == slug {
			return &t.ID, nil
		}
	}
	if !SlugRe.MatchString(slug) {
		slug = "imported"
	}
	t := Template{Slug: uniqueSlug(ctx, tx, slug), Name: "Imported: " + slug,
		Description: "Recreated from a stack found on a server's disk.", TemplateSpec: spec.clone()}
	in, err := ToStore(t, nil)
	if err != nil {
		return nil, err
	}
	id, err := store.CreateCloudTemplate(ctx, tx, tenantID, in)
	return &id, err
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

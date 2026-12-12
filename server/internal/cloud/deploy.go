package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// --- store conversion ---

// FromStore turns a stored template into its definition.
func FromStore(st store.CloudTemplate) (Template, error) {
	t := Template{Slug: st.Slug, Name: st.Name, Description: st.Description,
		TemplateSpec: TemplateSpec{Compose: st.Compose, PreStart: st.PreStart, PostInstall: st.PostInstall,
			PreBackup: st.PreBackup, PostBackup: st.PostBackup, BackupExcludes: st.BackupExcludes,
			FreezeFirst: st.FreezeFirst, DataDirs: st.DataDirs,
			PostFileRestore: st.PostFileRestore, FileRoot: st.FileRoot}}
	if err := json.Unmarshal(st.Variables, &t.Variables); err != nil {
		return t, fmt.Errorf("template %s variables: %w", st.Slug, err)
	}
	if err := json.Unmarshal(st.Ports, &t.Ports); err != nil {
		return t, fmt.Errorf("template %s ports: %w", st.Slug, err)
	}
	if len(st.Provides) > 0 {
		if err := json.Unmarshal(st.Provides, &t.Provides); err != nil {
			return t, fmt.Errorf("template %s provides: %w", st.Slug, err)
		}
	}
	if len(st.Uses) > 0 {
		if err := json.Unmarshal(st.Uses, &t.Uses); err != nil {
			return t, fmt.Errorf("template %s uses: %w", st.Slug, err)
		}
	}
	if t.Provides == nil {
		t.Provides = []TemplateProvide{}
	}
	if t.Uses == nil {
		t.Uses = []TemplateUse{}
	}
	if t.Variables == nil {
		t.Variables = []TemplateVar{}
	}
	if t.Ports == nil {
		t.Ports = []TemplatePort{}
	}
	t.TemplateSpec = t.TemplateSpec.clone()
	return t, nil
}

// ToStore turns a validated definition into a store input.
func ToStore(t Template, builtinKey *string) (store.CloudTemplateInput, error) {
	vars, err := json.Marshal(t.Variables)
	if err != nil {
		return store.CloudTemplateInput{}, err
	}
	ports, err := json.Marshal(t.Ports)
	if err != nil {
		return store.CloudTemplateInput{}, err
	}
	provides, err := json.Marshal(nonNil(t.Provides))
	if err != nil {
		return store.CloudTemplateInput{}, err
	}
	uses, err := json.Marshal(nonNil(t.Uses))
	if err != nil {
		return store.CloudTemplateInput{}, err
	}
	return store.CloudTemplateInput{
		Slug: t.Slug, Name: t.Name, Description: t.Description, BuiltinKey: builtinKey,
		Compose: t.Compose, PreStart: t.PreStart, PostInstall: t.PostInstall, PreBackup: t.PreBackup,
		PostBackup: t.PostBackup, BackupExcludes: t.BackupExcludes, FreezeFirst: t.FreezeFirst,
		Variables: vars, Ports: ports, DataDirs: t.DataDirs,
		PostFileRestore: t.PostFileRestore, FileRoot: t.FileRoot,
		Provides: provides, Uses: uses,
	}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// --- built-in seeding ---

// EnsureBuiltinTemplates seeds the built-in templates into an RMM
// tenant's library (once per built-in: a deleted one stays deleted) and
// attaches tenants created before templates existed to the built-in
// Nextcloud + Euro-Office template. Cheap when there is nothing to do;
// called by the worker and by the template/tenant handlers.
func EnsureBuiltinTemplates(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	for _, b := range builtins {
		// Built-ins seeded before file restores existed get the hook and
		// browser root once (a later edit by the MSP is kept).
		if b.PostFileRestore != "" || b.FileRoot != "" {
			if claimed, err := store.ClaimCloudTemplateSeed(ctx, tx, tenantID, b.Key+"#file-restore"); err != nil {
				return err
			} else if claimed {
				if err := store.FillCloudTemplateFileRestore(ctx, tx, b.Key, b.PostFileRestore, b.FileRoot); err != nil {
					return err
				}
			}
		}
		// Built-ins seeded with a post-install hook that predates cluster
		// access (URL_*, PUBLIC_DOMAINS, ...) get the current one once, if
		// the MSP didn't change it.
		if old := supersededHooks(b.Key, "post-install"); len(old) > 0 {
			if claimed, err := store.ClaimCloudTemplateSeed(ctx, tx, tenantID, b.Key+"#cluster-access"); err != nil {
				return err
			} else if claimed {
				for _, h := range old {
					if err := store.ReplaceCloudTemplatePostInstall(ctx, tx, b.Key, h, b.PostInstall); err != nil {
						return err
					}
				}
			}
		}
		// Built-ins seeded with a compose file that publishes tenant ports
		// on every address get the one that honours BIND_ADDR once, if the
		// MSP didn't change it (a new template version: tenants pick it up
		// on their next upgrade).
		if old := supersededCompose(b.Key); len(old) > 0 {
			if claimed, err := store.ClaimCloudTemplateSeed(ctx, tx, tenantID, b.Key+"#bind-addr"); err != nil {
				return err
			} else if claimed {
				for _, c := range old {
					if err := store.ReplaceCloudTemplateCompose(ctx, tx, b.Key, c, b.Compose); err != nil {
						return err
					}
				}
			}
		}
		// Built-ins seeded before links between tenants existed get their
		// provides/uses and the hook that applies them (e.g. Nextcloud's
		// single sign-on) once, if the MSP didn't change the hook.
		if len(b.Provides) > 0 || len(b.Uses) > 0 {
			if claimed, err := store.ClaimCloudTemplateSeed(ctx, tx, tenantID, b.Key+"#links"); err != nil {
				return err
			} else if claimed {
				for _, h := range supersededHooks(b.Key, "post-install") {
					if err := store.ReplaceCloudTemplatePostInstall(ctx, tx, b.Key, h, b.PostInstall); err != nil {
						return err
					}
				}
				provides, _ := json.Marshal(b.Provides)
				uses, _ := json.Marshal(b.Uses)
				if err := store.SetCloudTemplateLinksIfUnset(ctx, tx, b.Key, b.PostInstall, provides, uses); err != nil {
					return err
				}
			}
		}
		claimed, err := store.ClaimCloudTemplateSeed(ctx, tx, tenantID, b.Key)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		t := cloneTemplate(b.Template)
		if b.Key == BuiltinNextcloud {
			if err := applyLegacySettings(ctx, tx, &t); err != nil {
				return err
			}
		}
		if free, err := store.CloudTemplateSlugFree(ctx, tx, t.Slug); err != nil {
			return err
		} else if !free {
			continue // an MSP template already uses the slug: leave it be
		}
		key := b.Key
		in, err := ToStore(t, &key)
		if err != nil {
			return err
		}
		if _, err := store.CreateCloudTemplate(ctx, tx, tenantID, in); err != nil {
			return err
		}
	}
	legacy, err := store.HasLegacyCloudTenants(ctx, tx)
	if err != nil || !legacy {
		return err
	}
	tpl, err := store.GetCloudTemplateByBuiltin(ctx, tx, BuiltinNextcloud)
	if errors.Is(err, store.ErrNotFound) {
		// Deleted before the backfill ran: restore it for these tenants.
		t, _ := BuiltinByKey(BuiltinNextcloud)
		if err := applyLegacySettings(ctx, tx, &t.Template); err != nil {
			return err
		}
		t.Slug = uniqueSlug(ctx, tx, t.Slug)
		key := BuiltinNextcloud
		in, err := ToStore(t.Template, &key)
		if err != nil {
			return err
		}
		id, err := store.CreateCloudTemplate(ctx, tx, tenantID, in)
		if err != nil {
			return err
		}
		tpl.ID = id
	} else if err != nil {
		return err
	}
	_, err = store.AttachLegacyCloudTenants(ctx, tx, tpl.ID)
	return err
}

func uniqueSlug(ctx context.Context, tx pgx.Tx, slug string) string {
	for i := 2; i < 100; i++ {
		if free, err := store.CloudTemplateSlugFree(ctx, tx, slug); err == nil && free {
			return slug
		}
		slug = fmt.Sprintf("%s-%d", strings.TrimSuffix(slug, fmt.Sprintf("-%d", i-1)), i)
	}
	return slug
}

// applyLegacySettings carries the images and port bases an MSP set in
// Cloud Settings (before templates) into the built-in template.
func applyLegacySettings(ctx context.Context, tx pgx.Tx, t *Template) error {
	images, err := store.LegacyCloudImages(ctx, tx)
	if err != nil {
		return err
	}
	for i, v := range t.Variables {
		if img := images[v.Key]; img != "" && ImageRe.MatchString(img) {
			t.Variables[i].Default = img
		}
	}
	bases, err := store.LegacyCloudPortBases(ctx, tx)
	if err != nil {
		return err
	}
	for i, p := range t.Ports {
		if b := bases[p.Key]; b >= 1024 && b <= 65000 {
			t.Ports[i].Base = b
		}
	}
	return nil
}

// --- secrets ---

// FillSecrets generates any generated secret the template defines that
// the tenant doesn't have yet (a new tenant, or a template that gained a
// secret), and checks required password inputs are present. changed
// reports whether secrets must be re-sealed.
func FillSecrets(spec TemplateSpec, sec Secrets) (out Secrets, changed bool, err error) {
	out = Secrets{}
	for k, v := range sec {
		out[k] = v
	}
	for _, v := range spec.Variables {
		if !v.Secret() || out[v.Key] != "" {
			continue
		}
		switch {
		case v.Kind == VarGenerated:
			pw, err := RandomPassword(v.Length)
			if err != nil {
				return nil, false, err
			}
			out[v.Key] = pw
			changed = true
		case v.Required:
			return nil, false, DeployError{fmt.Sprintf("the template requires %s, which this tenant doesn't have", v.Label)}
		}
	}
	return out, changed, nil
}

// --- deploy ---

// DeployError is a user-facing reason a tenant can't be deployed from
// its template as it stands (e.g. the template gained a required input).
type DeployError struct{ Msg string }

func (e DeployError) Error() string { return e.Msg }

// ErrTemplateMissing is returned for a tenant without a template.
var ErrTemplateMissing = DeployError{"the tenant has no environment template"}

// DecodeSpec reads a stored spec (a tenant's snapshot).
func DecodeSpec(raw json.RawMessage) (TemplateSpec, bool) {
	var s TemplateSpec
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &s) != nil || s.Compose == "" {
		return s, false
	}
	return s.clone(), true
}

// TenantSpec is what a tenant deploys with: the spec of its last
// successful deploy, or (none yet, or upgrade) its template's current
// version. version is the template version that spec came from.
func TenantSpec(ctx context.Context, tx pgx.Tx, t store.CloudTenant, upgrade bool) (spec TemplateSpec, version *int, err error) {
	if !upgrade {
		if s, ok := DecodeSpec(t.Spec); ok {
			return s, t.TemplateVersion, nil
		}
	}
	if t.TemplateID == nil {
		return spec, nil, ErrTemplateMissing
	}
	st, err := store.GetCloudTemplate(ctx, tx, *t.TemplateID)
	if err != nil {
		return spec, nil, err
	}
	tpl, err := FromStore(st)
	if err != nil {
		return spec, nil, err
	}
	v := st.Version
	return tpl.TemplateSpec, &v, nil
}

// EffectiveSpec is TenantSpec without a database: the snapshot, else the
// current spec of the tenant's template from a preloaded set.
func EffectiveSpec(t store.CloudTenant, templates map[uuid.UUID]*TemplateSpec) *TemplateSpec {
	if s, ok := DecodeSpec(t.Spec); ok {
		return &s
	}
	if t.TemplateID != nil {
		return templates[*t.TemplateID]
	}
	return nil
}

// Deploy describes one deploy task to build.
type Deploy struct {
	Tenant store.CloudTenant // Name, DataPath, Ports as they should be on Server
	Server store.CloudServer
	// Upgrade deploys the template's current version and its images.
	Upgrade bool
}

// DeployParams builds the parameters of a deploy task (provision,
// upgrade, restore, a move's finalize): the stack from the tenant's spec,
// its pinned images, ports and secrets. Generated secrets the spec gained
// are created and sealed. warning is set when an upgrade can't be fully
// checked.
func DeployParams(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, d Deploy) (params map[string]string, warning string, err error) {
	t := d.Tenant
	spec, version, err := TenantSpec(ctx, tx, t, d.Upgrade)
	if err != nil {
		return nil, "", err
	}
	images := TenantImages(spec, t.Images)
	if d.Upgrade {
		images = SpecImages(spec)
		if warning, err = CheckUpgrade(t.Images, images); err != nil {
			return nil, "", DeployError{err.Error()}
		}
	}
	sec, err := OpenSecrets(box, tenantID, t.ID, t.SecretsSealed)
	if err != nil {
		return nil, "", err
	}
	sec, changed, err := FillSecrets(spec, sec)
	if err != nil {
		return nil, "", err
	}
	if changed {
		sealed, err := SealSecrets(box, tenantID, t.ID, sec)
		if err != nil {
			return nil, "", err
		}
		if err := store.SetCloudTenantSecrets(ctx, tx, t.ID, sealed); err != nil {
			return nil, "", err
		}
	}
	params, err = ProvisionParams(t, d.Server, spec, t.Ports, sec, images)
	if err != nil {
		return nil, "", err
	}
	access, err := AccessFor(ctx, tx, box, t, d.Server, spec, t.Ports)
	if err != nil {
		return nil, "", err
	}
	SetAccessParams(params, access)
	if version != nil {
		params["TEMPLATE_VERSION"] = strconv.Itoa(*version)
	}
	return params, warning, nil
}

// PrepareProvision gets a tenant ready for a (re)deploy or upgrade on its
// own server: allocates ports its spec needs that it doesn't have yet,
// then builds the task parameters. Callers lock the tenant row.
func PrepareProvision(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	t store.CloudTenant, cs store.CloudServer, upgrade bool) (map[string]string, string, error) {
	spec, _, err := TenantSpec(ctx, tx, t, upgrade)
	if err != nil {
		return nil, "", err
	}
	if err := store.LockCloudServer(ctx, tx, cs.ID); err != nil {
		return nil, "", err
	}
	reqs := make([]store.PortRequest, len(spec.Ports))
	for i, p := range spec.Ports {
		reqs[i] = store.PortRequest{Key: p.Key, Base: p.Base}
	}
	if t.Ports, err = store.AllocateCloudPorts(ctx, tx, cs.ID, t.ID, t.Ports, reqs); err != nil {
		return nil, "", err
	}
	return DeployParams(ctx, tx, box, tenantID, Deploy{Tenant: t, Server: cs, Upgrade: upgrade})
}

// ProvisionParams builds a deploy task's parameters. Ports, constants,
// inputs and images travel as VAR_<KEY>; secrets as SECRET_<KEY>, which
// are redacted from the jobs API and scrubbed once the task is applied.
// SPEC_B64 is the definition deployed: written to the tenant folder, and
// adopted as the tenant's spec when the deploy succeeds.
func ProvisionParams(t store.CloudTenant, srv store.CloudServer, spec TemplateSpec,
	ports map[string]int, sec Secrets, images map[string]store.PinnedImage) (map[string]string, error) {
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	p := map[string]string{
		"NAME":        t.Name,
		"DATA_PATH":   t.DataPath,
		"PUBLIC_HOST": srv.PublicHost,
		"ADMIN_EMAIL": t.AdminEmail,
		"COMPOSE_B64": base64.StdEncoding.EncodeToString([]byte(spec.Compose)),
		"SPEC_B64":    base64.StdEncoding.EncodeToString(specJSON),
		"DATA_DIRS":   strings.Join(spec.DataDirs, " "),
		"IMAGE_KEYS":  strings.Join(spec.ImageKeys(), " "),
	}
	for k, v := range ManifestParams(t) {
		p[k] = v
	}
	if strings.TrimSpace(spec.PreStart) != "" {
		p["PRE_START_B64"] = base64.StdEncoding.EncodeToString([]byte(spec.PreStart))
	}
	if strings.TrimSpace(spec.PostInstall) != "" {
		p["POST_INSTALL_B64"] = base64.StdEncoding.EncodeToString([]byte(spec.PostInstall))
	}
	var portKeys, inputKeys []string
	for _, port := range spec.Ports {
		n, ok := ports[port.Key]
		if !ok {
			return nil, fmt.Errorf("no port allocated for %s", port.Key)
		}
		p["VAR_"+port.Key] = fmt.Sprint(n)
		portKeys = append(portKeys, port.Key)
	}
	var envSecrets []string
	for _, v := range spec.Variables {
		switch {
		case v.Secret():
			val := sec[v.Key]
			if val == "" {
				if v.Required {
					return nil, DeployError{fmt.Sprintf("the template requires %s, which this tenant doesn't have", v.Label)}
				}
				continue
			}
			p["SECRET_"+v.Key] = val
			if v.Env {
				envSecrets = append(envSecrets, v.Key)
			}
		case v.Type == TypeImage:
			im, ok := images[v.Key]
			if !ok {
				return nil, DeployError{fmt.Sprintf("no image set for %s", v.Label)}
			}
			p["VAR_"+v.Key] = Pinned(im.Ref, im.Digest)
		case v.Kind == VarConstant:
			p["VAR_"+v.Key] = v.Default
		default: // input
			val, ok := t.Variables[v.Key]
			if !ok || val == "" {
				val = v.Default
			}
			if val == "" && v.Required {
				return nil, DeployError{fmt.Sprintf("the template requires %s, which this tenant doesn't have", v.Label)}
			}
			p["VAR_"+v.Key] = val
			inputKeys = append(inputKeys, v.Key)
		}
	}
	sort.Strings(envSecrets)
	p["ENV_SECRETS"] = strings.Join(envSecrets, " ")
	// Direct access; DeployParams replaces it for a server in a cluster.
	for k, v := range DirectAccess(srv, spec, ports).Params() {
		p[k] = v
	}
	p["PORT_KEYS"] = strings.Join(portKeys, " ")
	p["INPUT_KEYS"] = strings.Join(inputKeys, " ")
	return p, nil
}

// deployedSpec reads the spec and template version a deploy task carried.
func deployedSpec(params json.RawMessage) (json.RawMessage, *int, bool) {
	var p struct {
		Spec    string `json:"SPEC_B64"`
		Version string `json:"TEMPLATE_VERSION"`
	}
	if json.Unmarshal(params, &p) != nil || p.Spec == "" {
		return nil, nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(p.Spec)
	if err != nil {
		return nil, nil, false
	}
	if _, ok := DecodeSpec(raw); !ok {
		return nil, nil, false
	}
	var v *int
	if n, err := strconv.Atoi(p.Version); err == nil {
		v = &n
	}
	return raw, v, true
}

// recordSpec adopts what a successful deploy ran as the tenant's spec.
func recordSpec(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool) error {
	if !ok || t.CloudTenantID == nil {
		return nil
	}
	raw, version, has := deployedSpec(t.Parameters)
	if !has {
		return nil
	}
	if _, err := store.GetCloudTenant(ctx, tx, *t.CloudTenantID); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return store.SetCloudTenantSpec(ctx, tx, *t.CloudTenantID, raw, version)
}

// --- presentation ---

// TenantPort is an allocated port with its template metadata.
type TenantPort struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Port   int    `json:"port"`
	Public bool   `json:"public"`
	URL    string `json:"url,omitempty"`
}

// TenantPorts lists a tenant's ports in template order (ports the
// template no longer defines are listed last, by key).
// urls are the public ports' base URLs (see TenantAccess).
func TenantPorts(spec *TemplateSpec, ports map[string]int, urls map[string]string) []TenantPort {
	out := []TenantPort{}
	seen := map[string]bool{}
	if spec != nil {
		for _, p := range spec.Ports {
			n, ok := ports[p.Key]
			if !ok {
				continue
			}
			seen[p.Key] = true
			tp := TenantPort{Key: p.Key, Label: p.Label, Port: n, Public: p.Public}
			if p.Public {
				tp.URL = urls[p.Key]
			}
			out = append(out, tp)
		}
	}
	var rest []string
	for k := range ports {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		out = append(out, TenantPort{Key: k, Label: k, Port: ports[k]})
	}
	return out
}

// HealthChecks returns the "id key port path" lines the health sweep
// runs for a tenant: one per template port with a health path.
func HealthChecks(id uuid.UUID, spec TemplateSpec, ports map[string]int) []string {
	var out []string
	for _, p := range spec.Ports {
		n, ok := ports[p.Key]
		if !ok || p.HealthPath == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s %d %s", id, p.Key, n, p.HealthPath))
	}
	return out
}

// TemplateSpecs loads every library template's current spec by ID.
func TemplateSpecs(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]*TemplateSpec, error) {
	list, err := store.ListCloudTemplates(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]*TemplateSpec{}
	for _, st := range list {
		if t, err := FromStore(st); err == nil {
			spec := t.TemplateSpec
			out[st.ID] = &spec
		}
	}
	return out, nil
}

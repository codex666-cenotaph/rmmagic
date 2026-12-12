package cloud

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Environment templates. A template is everything needed to deploy one
// kind of customer environment: a docker-compose.yml that references
// ${KEY}s, the ports to allocate per tenant, the variables (per-tenant
// inputs, template-wide constants and generated secrets), the data
// folders to create, and an optional post-install hook run after the
// stack is up. The provision task is generic; all stack-specific
// knowledge lives in the template.

// Variable kinds.
const (
	VarInput     = "input"     // asked for when a tenant is created
	VarConstant  = "constant"  // one value for every tenant (e.g. an image)
	VarGenerated = "generated" // random secret generated per tenant
)

// Variable types (input/constant value validation).
const (
	TypeText     = "text"
	TypeEmail    = "email"
	TypePassword = "password"
	TypeNumber   = "number"
	TypeImage    = "image"
)

// TemplateVar is one variable of a template.
type TemplateVar struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Type     string `json:"type,omitempty"`
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required,omitempty"`
	// Length of a generated secret.
	Length int `json:"length,omitempty"`
	// Env also writes a secret into .env, for ${KEY} use in the compose
	// file. Secrets are otherwise only available as secrets/<key> files.
	Env  bool   `json:"env,omitempty"`
	Help string `json:"help,omitempty"`
}

// Secret reports whether the variable's value is a secret: sealed at
// rest, written to secrets/<key>, redacted and scrubbed from the job.
func (v TemplateVar) Secret() bool { return v.Kind == VarGenerated || v.Type == TypePassword }

// TemplatePort is a host port allocated per tenant, exposed to the stack
// as ${KEY}.
type TemplatePort struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Base is the first port tried; each tenant gets the next free one.
	Base int `json:"base"`
	// Public ports are where users reach the tenant (shown as links).
	Public bool `json:"public,omitempty"`
	// HealthPath, when set, is fetched over http://127.0.0.1:<port> by
	// the health sweep; a 200 counts as up.
	HealthPath string `json:"health_path,omitempty"`
	// Subdomain names a public port that is not the primary one in its
	// generated host name, <tenant>-<subdomain>.<cluster domain> (default:
	// the key in lower case without _PORT, e.g. OO_PORT → oo).
	Subdomain string `json:"subdomain,omitempty"`
}

// TemplateProvide is something a stack offers other tenants of the same
// customer, e.g. "oidc" (Keycloak) or "smtp" (a mail server). Consumers
// always get the provider's URLs; Ports are the port keys they may also
// reach directly (the host firewall opens them to linked tenants only),
// Values the non-secret variables they are told.
type TemplateProvide struct {
	Name   string   `json:"name"`
	Label  string   `json:"label,omitempty"`
	Ports  []string `json:"ports,omitempty"`
	Values []string `json:"values,omitempty"`
}

// TemplateUse is something a stack can use from another tenant of the
// same customer: Key names the link (LINK_<KEY>_* in .env), Provides the
// capability the linked tenant must offer.
type TemplateUse struct {
	Key      string `json:"key"`
	Label    string `json:"label,omitempty"`
	Provides string `json:"provides"`
	Required bool   `json:"required,omitempty"`
	Help     string `json:"help,omitempty"`
}

// TemplateSpec is the deployable part of a template. A tenant keeps the
// spec of its last successful deploy (cloud_tenants.spec).
type TemplateSpec struct {
	Compose string `json:"compose"`
	// Hooks: bash run as root in the tenant folder (all optional).
	// PreStart runs after the images are pulled, before `up` (e.g. load a
	// database dump a restore brought back); a failure aborts the deploy.
	PreStart string `json:"pre_start"`
	// PostInstall runs after `up` on every (re)deploy; a failure leaves
	// the stack up with a warning.
	PostInstall string `json:"post_install"`
	// PreBackup runs before a snapshot of a running stack (e.g. dump the
	// database into the tenant folder); PostBackup after it, always.
	PreBackup  string `json:"pre_backup"`
	PostBackup string `json:"post_backup"`
	// BackupExcludes are folders left out of a running stack's snapshot
	// (PreBackup made them consistent some other way, e.g. a dump). A
	// restore recreates them empty.
	BackupExcludes []string `json:"backup_excludes"`
	// PostFileRestore runs after single files or folders were restored
	// into the stack from a snapshot (e.g. Nextcloud's files:scan), with
	// RESTORED_PATHS (one per line, relative to the tenant folder) and
	// STACK_RUNNING (1/0) set. A failure is a warning, not a failed restore.
	PostFileRestore string `json:"post_file_restore,omitempty"`
	// FileRoot is the folder, relative to the tenant folder, the snapshot
	// browser opens in (e.g. nextcloud-data/data); "" is the tenant folder.
	FileRoot string `json:"file_root,omitempty"`
	// FreezeFirst are services a move stops before the rest of the stack.
	FreezeFirst []string `json:"freeze_first"`
	// Links to other tenants of the same customer.
	Provides  []TemplateProvide `json:"provides"`
	Uses      []TemplateUse     `json:"uses"`
	Variables []TemplateVar     `json:"variables"`
	Ports     []TemplatePort    `json:"ports"`
	DataDirs  []string          `json:"data_dirs"`
}

// Provide returns what the stack offers under a capability name.
func (s TemplateSpec) Provide(name string) (TemplateProvide, bool) {
	for _, p := range s.Provides {
		if p.Name == name {
			return p, true
		}
	}
	return TemplateProvide{}, false
}

// Use returns the use with the given key.
func (s TemplateSpec) Use(key string) (TemplateUse, bool) {
	for _, u := range s.Uses {
		if u.Key == key {
			return u, true
		}
	}
	return TemplateUse{}, false
}

// ImageKeys are the keys of the image variables, in template order.
func (s TemplateSpec) ImageKeys() []string {
	var out []string
	for _, v := range s.Variables {
		if v.Type == TypeImage {
			out = append(out, v.Key)
		}
	}
	return out
}

// Template is a library entry.
type Template struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	TemplateSpec
}

// Var returns the variable with the given key.
func (s TemplateSpec) Var(key string) (TemplateVar, bool) {
	for _, v := range s.Variables {
		if v.Key == key {
			return v, true
		}
	}
	return TemplateVar{}, false
}

// PrimaryPort is the first public port: the tenant's main URL.
func (s TemplateSpec) PrimaryPort() (TemplatePort, bool) {
	for _, p := range s.Ports {
		if p.Public {
			return p, true
		}
	}
	return TemplatePort{}, false
}

// --- validation ---

var (
	ServiceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	KeyRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,39}$`)
	DataDirRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	HealthRe  = regexp.MustCompile(`^/[A-Za-z0-9._~/?&=%+-]*$`)
	// A capability a template provides, e.g. oidc or smtp.
	CapabilityRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	// A use's key: LINK_<KEY>_* in .env.
	UseKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)
	// One DNS label, at most 20 characters.
	SubdomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$`)
)

const (
	// The deployed spec travels as one task parameter (an environment
	// variable, at most 128 KiB on Linux once base64-encoded), so the
	// compose file and hooks together stay well below that.
	maxComposeBytes = 32 << 10
	maxHookBytes    = 16 << 10
	maxStackBytes   = 48 << 10
	maxVars         = 50
	maxPorts        = 20
	maxDataDirs     = 30
)

// reservedKeys are set by the provision task itself, or would break the
// task's (or the hook's) environment.
var reservedKeys = map[string]bool{
	"TENANT": true, "NAME": true, "DATA_PATH": true, "DATA_ROOT": true, "PUBLIC_HOST": true,
	"ADMIN_EMAIL": true, "PATH": true, "HOME": true, "USER": true, "SHELL": true, "IFS": true,
	"PWD": true, "OLDPWD": true, "LANG": true, "TERM": true, "HOSTNAME": true, "UID": true,
	"EUID": true, "PPID": true, "OP": true, "TMPDIR": true, "HOOK": true, "P": true,
	"DEBIAN_FRONTEND": true, "ENV_SECRETS": true, "DATA_DIRS": true,
	// how users reach the tenant, see TenantAccess
	"PUBLIC_URL": true, "PUBLIC_DOMAINS": true, "TRUSTED_PROXIES": true, "PUBLIC_SCHEME": true,
	// the host address tenant ports are published on, see TenantAccess.BindAddr
	"BIND_ADDR": true,
}

var reservedPrefixes = []string{"RMM_", "CM_", "COMPOSE_", "DOCKER_", "BASH", "LC_", "LD_",
	"SECRET_", "VAR_", "SYSTEMD_", "URL_", "LINK_", "LINKED_", "CUSTOMER_"}

func reservedKey(k string) bool {
	if reservedKeys[k] {
		return true
	}
	for _, p := range reservedPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// Validate checks a template definition; the error message is user-facing.
func (t *Template) Validate() error {
	t.Slug = strings.TrimSpace(t.Slug)
	t.Name = strings.TrimSpace(t.Name)
	t.Description = strings.TrimSpace(t.Description)
	if !SlugRe.MatchString(t.Slug) {
		return fmt.Errorf("slug must be 2-41 lowercase letters, digits or dashes")
	}
	if t.Name == "" || len(t.Name) > 128 {
		return fmt.Errorf("name is required (max 128 characters)")
	}
	if len(t.Description) > 2000 {
		return fmt.Errorf("description is too long (max 2000 characters)")
	}
	return t.TemplateSpec.Validate()
}

// Validate checks the deployable part of a template.
func (s *TemplateSpec) Validate() error {
	s.Compose = strings.ReplaceAll(s.Compose, "\r\n", "\n")
	for _, h := range []*string{&s.PreStart, &s.PostInstall, &s.PreBackup, &s.PostBackup, &s.PostFileRestore} {
		*h = strings.ReplaceAll(*h, "\r\n", "\n")
		if len(*h) > maxHookBytes {
			return fmt.Errorf("hooks are limited to 16 KB each")
		}
		if strings.ContainsRune(*h, 0) {
			return fmt.Errorf("hooks must be text")
		}
	}
	if strings.TrimSpace(s.Compose) == "" {
		return fmt.Errorf("the compose file is required")
	}
	if len(s.Compose) > maxComposeBytes {
		return fmt.Errorf("the compose file is too large (max 32 KB)")
	}
	if len(s.Compose)+len(s.PreStart)+len(s.PostInstall)+len(s.PreBackup)+len(s.PostBackup)+len(s.PostFileRestore) > maxStackBytes {
		return fmt.Errorf("the compose file and hooks together are limited to 48 KB")
	}
	if !strings.Contains(s.Compose, "services:") {
		return fmt.Errorf("the compose file needs a services: section")
	}
	if strings.ContainsRune(s.Compose+s.PostInstall, 0) {
		return fmt.Errorf("compose file and hook must be text")
	}
	if len(s.Variables) > maxVars || len(s.Ports) > maxPorts || len(s.DataDirs) > maxDataDirs {
		return fmt.Errorf("too many variables, ports or data folders")
	}
	if s.Variables == nil {
		s.Variables = []TemplateVar{}
	}
	if s.Ports == nil {
		s.Ports = []TemplatePort{}
	}
	if s.DataDirs == nil {
		s.DataDirs = []string{}
	}
	if s.BackupExcludes == nil {
		s.BackupExcludes = []string{}
	}
	if s.FreezeFirst == nil {
		s.FreezeFirst = []string{}
	}
	if len(s.BackupExcludes) > maxDataDirs || len(s.FreezeFirst) > maxDataDirs {
		return fmt.Errorf("too many backup excludes or freeze services")
	}
	for i, d := range s.BackupExcludes {
		d = strings.Trim(strings.TrimSpace(d), "/")
		if !DataDirRe.MatchString(d) || strings.Contains(d, "..") || d == "secrets" || strings.HasPrefix(d, "secrets/") {
			return fmt.Errorf("backup exclude %q must be a relative folder (letters, digits, . _ - /)", d)
		}
		s.BackupExcludes[i] = d
	}
	if s.FileRoot = strings.Trim(strings.TrimSpace(s.FileRoot), "/"); s.FileRoot != "" &&
		(!DataDirRe.MatchString(s.FileRoot) || strings.Contains(s.FileRoot, "..")) {
		return fmt.Errorf("file browser root %q must be a relative folder (letters, digits, . _ - /)", s.FileRoot)
	}
	for i, svc := range s.FreezeFirst {
		svc = strings.TrimSpace(svc)
		if !ServiceRe.MatchString(svc) {
			return fmt.Errorf("freeze-first service %q must be a compose service name", svc)
		}
		s.FreezeFirst[i] = svc
	}
	seen := map[string]bool{}
	checkKey := func(k string) error {
		if !KeyRe.MatchString(k) {
			return fmt.Errorf("key %q must be UPPER_SNAKE_CASE (letters, digits, _; max 40)", k)
		}
		if reservedKey(k) {
			return fmt.Errorf("key %q is reserved", k)
		}
		if seen[k] {
			return fmt.Errorf("key %q is used twice", k)
		}
		seen[k] = true
		return nil
	}
	for i := range s.Ports {
		p := &s.Ports[i]
		p.Label = strings.TrimSpace(p.Label)
		p.HealthPath = strings.TrimSpace(p.HealthPath)
		if err := checkKey(p.Key); err != nil {
			return err
		}
		if p.Label == "" {
			p.Label = p.Key
		}
		if p.Base < 1024 || p.Base > 65000 {
			return fmt.Errorf("port %s: base must be between 1024 and 65000", p.Key)
		}
		p.Subdomain = strings.ToLower(strings.TrimSpace(p.Subdomain))
		if p.Subdomain != "" && !SubdomainRe.MatchString(p.Subdomain) {
			return fmt.Errorf("port %s: subdomain must be lower-case letters, digits and dashes", p.Key)
		}
		if p.HealthPath != "" && !HealthRe.MatchString(p.HealthPath) {
			return fmt.Errorf("port %s: health path must start with / (letters, digits, ./_-~?&=%%+)", p.Key)
		}
	}
	for i := range s.Variables {
		v := &s.Variables[i]
		v.Label = strings.TrimSpace(v.Label)
		v.Help = strings.TrimSpace(v.Help)
		if err := checkKey(v.Key); err != nil {
			return err
		}
		if v.Label == "" {
			v.Label = v.Key
		}
		switch v.Kind {
		case VarGenerated:
			v.Type, v.Default, v.Required = "", "", false
			if v.Length == 0 {
				v.Length = 24
			}
			if v.Length < 12 || v.Length > 64 {
				return fmt.Errorf("variable %s: generated length must be 12-64", v.Key)
			}
		case VarInput, VarConstant:
			v.Length = 0
			if v.Type == "" {
				v.Type = TypeText
			}
			switch v.Type {
			case TypeText, TypeEmail, TypeNumber, TypeImage:
			case TypePassword:
				if v.Kind == VarConstant {
					return fmt.Errorf("variable %s: a constant can't be a password (use a generated secret or an input)", v.Key)
				}
				if v.Default != "" {
					return fmt.Errorf("variable %s: a password can't have a default", v.Key)
				}
			default:
				return fmt.Errorf("variable %s: unknown type %q", v.Key, v.Type)
			}
			if v.Kind == VarConstant {
				v.Required = false
				if err := v.CheckValue(v.Default); err != nil {
					return err
				}
			} else if v.Default != "" {
				if err := v.CheckValue(v.Default); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("variable %s: kind must be input, constant or generated", v.Key)
		}
		if !v.Secret() {
			v.Env = false // non-secrets always go to .env
		}
	}
	if err := s.validateLinks(); err != nil {
		return err
	}
	dirs := map[string]bool{}
	for i, d := range s.DataDirs {
		d = strings.Trim(strings.TrimSpace(d), "/")
		if !DataDirRe.MatchString(d) || strings.Contains(d, "..") || d == "secrets" || strings.HasPrefix(d, "secrets/") {
			return fmt.Errorf("data folder %q must be a relative path (letters, digits, . _ - /)", d)
		}
		if dirs[d] {
			return fmt.Errorf("data folder %q is listed twice", d)
		}
		dirs[d] = true
		s.DataDirs[i] = d
	}
	return nil
}

// validateLinks checks provides and uses against the ports and variables.
func (s *TemplateSpec) validateLinks() error {
	if s.Provides == nil {
		s.Provides = []TemplateProvide{}
	}
	if s.Uses == nil {
		s.Uses = []TemplateUse{}
	}
	if len(s.Provides) > 10 || len(s.Uses) > 10 {
		return fmt.Errorf("at most 10 provides and 10 uses")
	}
	ports := map[string]bool{}
	for _, p := range s.Ports {
		ports[p.Key] = true
	}
	names := map[string]bool{}
	for i := range s.Provides {
		p := &s.Provides[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Label = strings.TrimSpace(p.Label)
		if !CapabilityRe.MatchString(p.Name) {
			return fmt.Errorf("provides %q: the name must be lower-case letters, digits and dashes (e.g. oidc)", p.Name)
		}
		if names[p.Name] {
			return fmt.Errorf("provides %q is listed twice", p.Name)
		}
		names[p.Name] = true
		if p.Label == "" {
			p.Label = p.Name
		}
		if p.Ports == nil {
			p.Ports = []string{}
		}
		if p.Values == nil {
			p.Values = []string{}
		}
		for _, k := range p.Ports {
			if !ports[k] {
				return fmt.Errorf("provides %s: %s is not a port of this template", p.Name, k)
			}
		}
		for _, k := range p.Values {
			v, ok := s.Var(k)
			if !ok {
				return fmt.Errorf("provides %s: %s is not a variable of this template", p.Name, k)
			}
			if v.Secret() {
				return fmt.Errorf("provides %s: %s is a secret; only non-secret values are shared", p.Name, k)
			}
		}
	}
	keys := map[string]bool{}
	for i := range s.Uses {
		u := &s.Uses[i]
		u.Label = strings.TrimSpace(u.Label)
		u.Help = strings.TrimSpace(u.Help)
		u.Provides = strings.TrimSpace(u.Provides)
		if !UseKeyRe.MatchString(u.Key) {
			return fmt.Errorf("use %q: the key must be UPPER_SNAKE_CASE (max 20)", u.Key)
		}
		if keys[u.Key] {
			return fmt.Errorf("use %s is listed twice", u.Key)
		}
		keys[u.Key] = true
		if !CapabilityRe.MatchString(u.Provides) {
			return fmt.Errorf("use %s: name what it needs, e.g. oidc", u.Key)
		}
		if u.Label == "" {
			u.Label = u.Key
		}
	}
	return nil
}

// CheckValue validates one value of an input or constant variable.
func (v TemplateVar) CheckValue(val string) error {
	if val == "" {
		if v.Kind == VarConstant || v.Required {
			return fmt.Errorf("%s is required", v.Label)
		}
		return nil
	}
	for _, c := range val {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("%s must not contain control characters", v.Label)
		}
	}
	// Values in .env are single-quoted literals.
	if (!v.Secret() || v.Env) && strings.ContainsAny(val, `'\`) {
		return fmt.Errorf("%s must not contain quotes or backslashes", v.Label)
	}
	switch v.Type {
	case TypePassword:
		if len(val) < 10 || len(val) > 128 {
			return fmt.Errorf("%s must be 10-128 characters", v.Label)
		}
	case TypeEmail:
		if !EmailRe.MatchString(val) || len(val) > 256 {
			return fmt.Errorf("%s must be a valid email address", v.Label)
		}
	case TypeNumber:
		if _, err := strconv.ParseInt(val, 10, 64); err != nil {
			return fmt.Errorf("%s must be a whole number", v.Label)
		}
	case TypeImage:
		if !ImageRe.MatchString(val) {
			return fmt.Errorf("%s must be a plain image reference like nginx:1.27", v.Label)
		}
	default:
		if len(val) > 512 {
			return fmt.Errorf("%s is too long (max 512 characters)", v.Label)
		}
	}
	return nil
}

// ResolveInputs validates the per-tenant inputs given at creation and
// splits them into stored (non-secret) values and secrets. Unknown keys
// are rejected; missing optional inputs take their default.
func (s TemplateSpec) ResolveInputs(in map[string]string) (vals, secrets map[string]string, err error) {
	vals, secrets = map[string]string{}, map[string]string{}
	for k := range in {
		v, ok := s.Var(k)
		if !ok || v.Kind != VarInput {
			return nil, nil, fmt.Errorf("%s is not an input of this template", k)
		}
	}
	for _, v := range s.Variables {
		if v.Kind != VarInput {
			continue
		}
		val := strings.TrimSpace(in[v.Key])
		if v.Type == TypePassword {
			val = in[v.Key] // passwords are taken verbatim
		}
		if val == "" {
			val = v.Default
		}
		if err := v.CheckValue(val); err != nil {
			return nil, nil, err
		}
		if v.Secret() {
			if val != "" {
				secrets[v.Key] = val
			}
		} else {
			vals[v.Key] = val
		}
	}
	return vals, secrets, nil
}

// --- built-ins ---

//go:embed templates
var templateFS embed.FS

// BuiltinNextcloud is the key of the built-in Nextcloud + Euro-Office
// template: the CloudManager's original stack, and the template tenants
// from before the library are attached to.
const BuiltinNextcloud = "nextcloud-eurooffice"

// Builtin is a template shipped with the server.
type Builtin struct {
	Key string `json:"key"`
	Template
}

var builtins = mustLoadBuiltins()

// Builtins returns the built-in templates, sorted by name.
func Builtins() []Builtin {
	out := make([]Builtin, len(builtins))
	copy(out, builtins)
	for i := range out {
		out[i].Template = cloneTemplate(out[i].Template)
	}
	return out
}

// BuiltinByKey returns one built-in template.
func BuiltinByKey(key string) (Builtin, bool) {
	for _, b := range builtins {
		if b.Key == key {
			b.Template = cloneTemplate(b.Template)
			return b, true
		}
	}
	return Builtin{}, false
}

func cloneTemplate(t Template) Template {
	t.TemplateSpec = t.TemplateSpec.clone()
	return t
}

func (s TemplateSpec) clone() TemplateSpec {
	s.Variables = append([]TemplateVar{}, s.Variables...)
	s.Ports = append([]TemplatePort{}, s.Ports...)
	s.DataDirs = append([]string{}, s.DataDirs...)
	s.BackupExcludes = append([]string{}, s.BackupExcludes...)
	s.FreezeFirst = append([]string{}, s.FreezeFirst...)
	provides := make([]TemplateProvide, len(s.Provides))
	for i, p := range s.Provides {
		p.Ports = append([]string{}, p.Ports...)
		p.Values = append([]string{}, p.Values...)
		provides[i] = p
	}
	s.Provides = provides
	s.Uses = append([]TemplateUse{}, s.Uses...)
	return s
}

// supersededHooks are earlier shipped versions of a built-in's hook
// (templates/<key>/superseded/<hook>-<n>.sh).
func supersededHooks(key, hook string) []string {
	return supersededFiles(key, hook+"-*.sh")
}

// supersededCompose: compose files a built-in shipped before, oldest first.
func supersededCompose(key string) []string {
	return supersededFiles(key, "docker-compose-*.yml")
}

func supersededFiles(key, pattern string) []string {
	files, _ := fs.Glob(templateFS, path.Join("templates", key, "superseded", pattern))
	var out []string
	for _, f := range files {
		if raw, err := templateFS.ReadFile(f); err == nil {
			out = append(out, string(raw))
		}
	}
	return out
}

// Each built-in is a folder under templates/: template.json (metadata,
// ports, variables, data_dirs, backup_excludes, freeze_first, file_root),
// docker-compose.yml and optional hooks pre-start.sh, post-install.sh,
// pre-backup.sh, post-backup.sh and post-file-restore.sh.
func mustLoadBuiltins() []Builtin {
	dirs, err := fs.ReadDir(templateFS, "templates")
	if err != nil {
		panic(err)
	}
	var out []Builtin
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := path.Join("templates", d.Name())
		raw, err := templateFS.ReadFile(path.Join(dir, "template.json"))
		if err != nil {
			panic(err)
		}
		var t Template
		if err := json.Unmarshal(raw, &t); err != nil {
			panic(fmt.Errorf("%s: %w", dir, err))
		}
		compose, err := templateFS.ReadFile(path.Join(dir, "docker-compose.yml"))
		if err != nil {
			panic(err)
		}
		t.Compose = string(compose)
		for file, dst := range map[string]*string{
			"pre-start.sh": &t.PreStart, "post-install.sh": &t.PostInstall,
			"pre-backup.sh": &t.PreBackup, "post-backup.sh": &t.PostBackup,
			"post-file-restore.sh": &t.PostFileRestore,
		} {
			if hook, err := templateFS.ReadFile(path.Join(dir, file)); err == nil {
				*dst = string(hook)
			}
		}
		if err := t.Validate(); err != nil {
			panic(fmt.Errorf("built-in template %s: %w", d.Name(), err))
		}
		out = append(out, Builtin{Key: d.Name(), Template: t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

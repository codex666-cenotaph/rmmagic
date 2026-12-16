package packs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// FormatVersion is the manifest format this server reads. A manifest
// with another format_version is refused rather than half-understood.
const FormatVersion = 1

// Pack kinds and tree parents.
const (
	KindAgent    = "agent"
	KindOS       = "os"
	KindHardware = "hardware"
	KindApp      = "app"

	ParentDevice = "device"
	ParentOS     = "os"
)

// BuiltinPrefix is reserved for packs embedded in the server binary.
const BuiltinPrefix = "core."

// Monitor sources.
const (
	SourceBuiltin = "builtin" // data the agent already sends (stats, services, monitor snapshots)
	SourceServer  = "server"  // computed by the server (last seen, BMC snapshot)
	SourceScript  = "script"  // a script the agent runs (needs approval when imported)
)

// Rule kinds.
const (
	RuleThreshold = "threshold"
	RuleBuiltin   = "builtin"
)

// Value types.
const (
	ValueNumber = "number"
	ValueString = "string"
)

// Pack is one management pack manifest. The JSON form is the export and
// import format (docs/PACKS.md); the built-in packs are embedded as such
// files.
type Pack struct {
	FormatVersion int    `json:"format_version"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Version       string `json:"version"`
	Kind          string `json:"kind"`
	// Parent places the pack in the health tree: "device" (a direct
	// child of the device) or "os" (under the OS node, for applications).
	Parent      string `json:"parent"`
	Description string `json:"description,omitempty"`
	Vendor      string `json:"vendor,omitempty"`

	Detection Detection `json:"detection"`
	Monitors  []Monitor `json:"monitors"`
	Rules     []Rule    `json:"rules"`
	// Reports are report definitions (reports.go). They are kept as
	// written (raw JSON) so the digest of a stored pack does not depend
	// on how this server version models them; Validate parses them into
	// ReportDefs.
	Reports []json.RawMessage `json:"reports,omitempty"`
	// Tags are device tags the pack grants automatically (tags.go,
	// docs/PACKS.md "Automatic tags"). Absent in packs that grant none,
	// so their canonical JSON and digest are unchanged.
	Tags []TagGrant `json:"tags,omitempty"`

	builtin bool
	// lenientReports: invalid report entries are dropped (ParseStored)
	// instead of refusing the pack.
	lenientReports bool
	reportsParsed  bool
	reports        []Report
	reportErrs     []string
}

// Detection decides whether a pack applies to a device. Probes are OR-ed
// (match "any", the default) or AND-ed (match "all").
type Detection struct {
	Match  string  `json:"match,omitempty"`
	Probes []Probe `json:"probes"`
}

// Probe types. always, os, software, bmc, service, os_name, chassis and
// device_role are judged by the server from data it has; file, registry,
// process and script are run by the agent and reported per probe
// (DeviceState.Detections).
const (
	ProbeAlways   = "always"
	ProbeOS       = "os"
	ProbeSoftware = "software"
	ProbeBMC      = "bmc"
	ProbeService  = "service"
	ProbeFile     = "file"
	ProbeRegistry = "registry"
	ProbeProcess  = "process"
	ProbeScript   = "script"
	// Server-side probes over inventory facts (tags.go). Agents never
	// see these types: a bundle carries their result instead
	// (AgentPacks).
	ProbeOSName     = "os_name"     // match: RE2 on the OS product name
	ProbeChassis    = "chassis"     // chassis: [portable|desktop|server|virtual|other]
	ProbeDeviceRole = "device_role" // role: server|workstation
)

// Probe is one detection test; which fields apply depends on Type.
type Probe struct {
	Type string `json:"type"`
	// os: device OS is one of these (linux, windows, darwin).
	OS []string `json:"os,omitempty"`
	// software: a discovery rule name (docs/DISCOVERY.md) found installed.
	// service, process: unit/service or process name.
	Name string `json:"name,omitempty"`
	// file: a path or glob that must exist.
	Path string `json:"path,omitempty"`
	// registry: a key (HKLM\...) that must exist, optionally a value in
	// it, optionally with data matching the regular expression Match
	// (RE2; the value's data as text: strings as-is, numbers in decimal,
	// multi-strings one per line).
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
	Match string `json:"match,omitempty"`
	// script: exit code 0 = detected; one variant per OS.
	Scripts []Script `json:"scripts,omitempty"`
	// os_name uses Match (RE2, case-insensitive) on the OS product name.
	// chassis: the device's chassis class is one of these.
	Chassis []string `json:"chassis,omitempty"`
	// device_role: the role DeviceRole decides is this one.
	Role string `json:"role,omitempty"`
}

// Script is the body of a script probe or monitor for one OS.
type Script struct {
	OS       string `json:"os"`
	Language string `json:"language"`
	Body     string `json:"body"`
}

// Monitor is a source of values for rules.
type Monitor struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Source string `json:"source"`
	// Builtin names the catalogue entry for source builtin or server
	// (see BuiltinMonitors); its values and instances come from the
	// catalogue and are not declared in the manifest.
	Builtin string `json:"builtin,omitempty"`

	// Script monitors only.
	Scripts   []Script      `json:"scripts,omitempty"`
	IntervalS int           `json:"interval_s,omitempty"`
	TimeoutS  int           `json:"timeout_s,omitempty"`
	Instances *InstanceSpec `json:"instances,omitempty"`
	Values    []ValueSpec   `json:"values,omitempty"`
}

// InstanceSpec marks a monitor that reports one set of values per
// instance (mounts, containers, databases, ...).
type InstanceSpec struct {
	Label string `json:"label"`
}

// ValueSpec declares one named value a monitor produces.
type ValueSpec struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Unit string `json:"unit,omitempty"`
	// Decimals rounds numbers in messages; nil = shortest form.
	Decimals *int `json:"decimals,omitempty"`
	// Format "duration": the number is seconds, shown as 1h2m0s.
	Format string `json:"format,omitempty"`
}

// Rule turns monitor values into a state.
type Rule struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Monitor is the id of a monitor of the same pack.
	Monitor string `json:"monitor"`
	// Enabled is the default; nil = true. Assignments can override it.
	Enabled *bool `json:"enabled,omitempty"`

	// threshold rules: Value names a monitor value; the rule is critical
	// when value <Operator> Critical holds, else warning when value
	// <Operator> Warning holds, else healthy. Either level may be unset.
	// Min/Max bound the thresholds an override may set.
	Value    string   `json:"value,omitempty"`
	Operator string   `json:"operator,omitempty"`
	Warning  *Scalar  `json:"warning,omitempty"`
	Critical *Scalar  `json:"critical,omitempty"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`

	// builtin rules: a named Go evaluator (Evaluators) fed by its
	// monitor; Params are its settings (defaults, overridable).
	// threshold rules accept {"instances": [name]} to limit instances.
	Evaluator string          `json:"evaluator,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`

	// Message is the alert text for threshold rules, with placeholders
	// {hostname} {rule} {instance} {value} {threshold} {unit} {severity}.
	Message string `json:"message,omitempty"`
	// HealthyMessage is the rule's text while it is healthy (threshold
	// rules: per value, placeholders {hostname} {rule} {instance} {value}
	// {unit}). Message describes the problem and is the alert text; this
	// describes the good state ("Device online, last seen 20s ago").
	HealthyMessage string `json:"healthy_message,omitempty"`
	// Knowledge is markdown for the person or the assistant handling the
	// alert: what it means, how to check, how to fix.
	Knowledge string `json:"knowledge,omitempty"`
}

// Builtin reports whether the pack is embedded in the server binary.
func (p *Pack) Builtin() bool { return p.builtin }

// Rule returns the rule with the given id.
func (p *Pack) Rule(id string) *Rule {
	for i := range p.Rules {
		if p.Rules[i].ID == id {
			return &p.Rules[i]
		}
	}
	return nil
}

// Monitor returns the monitor with the given id.
func (p *Pack) Monitor(id string) *Monitor {
	for i := range p.Monitors {
		if p.Monitors[i].ID == id {
			return &p.Monitors[i]
		}
	}
	return nil
}

// HasScripts reports whether the pack would run code on devices (a
// script monitor or a script probe). Imported packs with scripts need
// approval before the agent receives them.
func (p *Pack) HasScripts() bool {
	for _, m := range p.Monitors {
		if m.Source == SourceScript {
			return true
		}
	}
	for _, pr := range p.Detection.Probes {
		if pr.Type == ProbeScript {
			return true
		}
	}
	for _, t := range p.Tags {
		if t.Condition == nil {
			continue
		}
		for _, pr := range t.Condition.Probes {
			if pr.Type == ProbeScript {
				return true
			}
		}
	}
	return false
}

// NeedsApproval reports whether an imported pack must be approved by a
// person before it is used: it runs code on devices (HasScripts) or it
// grants tags, which change what tag-scoped assignments, schedules, OS
// update policies and deployments target.
func (p *Pack) NeedsApproval() bool { return p.HasScripts() || len(p.Tags) > 0 }

// Digest is the SHA-256 (hex) of the pack's canonical JSON. An approval
// is bound to it: importing a changed manifest needs a new approval.
//
// Canonical JSON is json.Marshal of the parsed pack, normalized once more
// through a generic value: object keys sorted and numbers in Go's float64
// form. The normalization matters for the free-form parts (rule params,
// reports), which are kept as raw JSON: Postgres jsonb reorders their
// keys and rewrites numbers (1e2 -> 100), and the digest of a stored pack
// must equal the digest it was approved at.
func (p *Pack) Digest() string {
	b, _ := json.Marshal(p)
	var v any
	if json.Unmarshal(b, &v) == nil {
		b, _ = json.Marshal(v)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DefaultEnabled reports the rule's default enabled state.
func (r *Rule) DefaultEnabled() bool { return r.Enabled == nil || *r.Enabled }

// valueSpec returns the declaration of a monitor value: from the
// catalogue for builtin/server monitors, from the manifest for scripts.
func (m *Monitor) valueSpec(name string) *ValueSpec {
	for _, v := range m.values() {
		if v.Name == name {
			return &v
		}
	}
	return nil
}

func (m *Monitor) values() []ValueSpec {
	if m.Source == SourceScript {
		return m.Values
	}
	if b, ok := BuiltinMonitors[m.Builtin]; ok {
		return b.Values
	}
	return nil
}

// ValueSpecs returns the values the monitor produces (from the catalogue
// for builtin/server monitors).
func (m *Monitor) ValueSpecs() []ValueSpec { return m.values() }

// InstanceLabel names the monitor's instances; "" when it reports none.
func (m *Monitor) InstanceLabel() string { return m.instanceLabel() }

// instanceLabel is non-empty when the monitor reports instances.
func (m *Monitor) instanceLabel() string {
	if m.Source == SourceScript {
		if m.Instances == nil {
			return ""
		}
		return m.Instances.Label
	}
	return BuiltinMonitors[m.Builtin].InstanceLabel
}

// Parse decodes and validates an imported manifest. Unknown fields are
// refused so a typo does not silently change what a pack monitors.
func Parse(data []byte) (*Pack, error) {
	p, err := decode(data)
	if err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func decode(data []byte) (*Pack, error) {
	if len(data) > maxManifestBytes {
		return nil, fmt.Errorf("manifest is larger than %d bytes", maxManifestBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Pack
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid manifest: trailing data")
	}
	return &p, nil
}

// MaxManifestBytes is the largest manifest Parse accepts (1 MiB).
const MaxManifestBytes = maxManifestBytes

const (
	maxManifestBytes = 1 << 20
	maxScriptBytes   = 64 << 10
	maxKnowledge     = 20000
)

var (
	packIDRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`)
	localIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	semverRe  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
)

var (
	deviceOSes = []string{"linux", "windows", "darwin"}
	languages  = []string{"bash", "powershell", "python", "batch"}
	operators  = []string{">=", ">", "<=", "<", "==", "!="}
)

// Validate checks a manifest completely. Built-in packs must use the
// core. prefix and imported packs must not.
func (p *Pack) Validate() error {
	if p.FormatVersion != FormatVersion {
		return fmt.Errorf("format_version must be %d", FormatVersion)
	}
	if len(p.ID) > 64 || !packIDRe.MatchString(p.ID) {
		return errors.New("id must be dotted lower-case segments, e.g. vendor.sqlserver (max 64)")
	}
	if p.builtin != strings.HasPrefix(p.ID, BuiltinPrefix) {
		if p.builtin {
			return fmt.Errorf("built-in pack %s must use the %s prefix", p.ID, BuiltinPrefix)
		}
		return fmt.Errorf("the %s prefix is reserved for built-in packs", BuiltinPrefix)
	}
	if strings.TrimSpace(p.Name) == "" || len(p.Name) > 120 {
		return errors.New("name required (max 120 chars)")
	}
	if !semverRe.MatchString(p.Version) || len(p.Version) > 64 {
		return errors.New("version must be semantic (MAJOR.MINOR.PATCH)")
	}
	if len(p.Description) > 4000 || len(p.Vendor) > 120 {
		return errors.New("description (max 4000) or vendor (max 120) too long")
	}
	if err := p.validatePlacement(); err != nil {
		return err
	}
	if err := p.Detection.validate(); err != nil {
		return fmt.Errorf("detection: %w", err)
	}
	if len(p.Monitors) == 0 || len(p.Monitors) > 50 {
		return errors.New("monitors: 1-50 required")
	}
	seen := map[string]bool{}
	for i := range p.Monitors {
		m := &p.Monitors[i]
		if err := m.validate(); err != nil {
			return fmt.Errorf("monitor %q: %w", m.ID, err)
		}
		if seen[m.ID] {
			return fmt.Errorf("monitor %q: duplicate id", m.ID)
		}
		seen[m.ID] = true
	}
	if len(p.Rules) == 0 || len(p.Rules) > 100 {
		return errors.New("rules: 1-100 required")
	}
	seen = map[string]bool{}
	for i := range p.Rules {
		r := &p.Rules[i]
		if err := p.validateRule(r); err != nil {
			return fmt.Errorf("rule %q: %w", r.ID, err)
		}
		if seen[r.ID] {
			return fmt.Errorf("rule %q: duplicate id", r.ID)
		}
		seen[r.ID] = true
	}
	if err := p.validateTags(); err != nil {
		return err
	}
	return p.validateReports()
}

// validatePlacement keeps the tree shape fixed: applications under the
// OS node, the OS and hardware packs directly under the device, and the
// agent/OS roots reserved for the built-in packs.
func (p *Pack) validatePlacement() error {
	switch p.Kind {
	case KindAgent:
		if !p.builtin {
			return errors.New("kind agent is reserved for the built-in agent pack")
		}
		if p.Parent != ParentDevice {
			return errors.New("kind agent must have parent device")
		}
	case KindHardware:
		if p.Parent != ParentDevice {
			return errors.New("kind hardware must have parent device")
		}
	case KindOS:
		want := ParentOS
		if p.ID == CoreOS {
			want = ParentDevice
		}
		if p.Parent != want {
			return fmt.Errorf("kind os must have parent %s", want)
		}
	case KindApp:
		if p.Parent != ParentOS {
			return errors.New("kind app must have parent os")
		}
	default:
		return errors.New("kind must be agent, os, hardware or app")
	}
	return nil
}

func validateScripts(scripts []Script) error {
	if len(scripts) == 0 || len(scripts) > len(deviceOSes) {
		return errors.New("scripts: 1 per OS required")
	}
	seen := map[string]bool{}
	for _, s := range scripts {
		if !slices.Contains(deviceOSes, s.OS) || seen[s.OS] {
			return errors.New("scripts: os must be linux, windows or darwin, once each")
		}
		seen[s.OS] = true
		if !slices.Contains(languages, s.Language) {
			return errors.New("scripts: language must be bash, powershell, python or batch")
		}
		if strings.TrimSpace(s.Body) == "" || len(s.Body) > maxScriptBytes {
			return fmt.Errorf("scripts: body required (max %d bytes)", maxScriptBytes)
		}
	}
	return nil
}

func (d *Detection) validate() error {
	switch d.Match {
	case "", "any", "all":
	default:
		return errors.New("match must be any or all")
	}
	if len(d.Probes) == 0 || len(d.Probes) > 20 {
		return errors.New("probes: 1-20 required")
	}
	for i, pr := range d.Probes {
		if err := pr.validate(); err != nil {
			return fmt.Errorf("probes[%d]: %w", i, err)
		}
	}
	return nil
}

func (pr *Probe) validate() error {
	has := func(fields ...bool) bool {
		for _, f := range fields {
			if f {
				return true
			}
		}
		return false
	}
	name, path, key, scripts, oses := pr.Name != "", pr.Path != "", pr.Key != "" || pr.Value != "" || pr.Match != "", len(pr.Scripts) > 0, len(pr.OS) > 0
	tooLong := len(pr.Name) > 256 || len(pr.Path) > 1024 || len(pr.Key) > 1024 || len(pr.Value) > 256 || len(pr.Match) > 256
	if tooLong {
		return errors.New("field too long")
	}
	chassis, role := len(pr.Chassis) > 0, pr.Role != ""
	if pr.Type != ProbeChassis && chassis || pr.Type != ProbeDeviceRole && role {
		return fmt.Errorf("%s takes no chassis or role", pr.Type)
	}
	switch pr.Type {
	case ProbeOSName:
		if pr.Match == "" || has(name, path, pr.Key != "" || pr.Value != "", scripts, oses) {
			return errors.New("os_name needs match (a regular expression) only")
		}
		if _, err := regexp.Compile("(?i)" + pr.Match); err != nil {
			return fmt.Errorf("os_name match: %w", err)
		}
	case ProbeChassis:
		if !chassis || has(name, path, key, scripts, oses) {
			return errors.New("chassis needs chassis: [portable|desktop|server|virtual|other] only")
		}
		if len(pr.Chassis) > len(ChassisClasses) {
			return errors.New("chassis: too many entries")
		}
		for _, c := range pr.Chassis {
			if !slices.Contains(ChassisClasses, c) {
				return fmt.Errorf("unknown chassis %q", c)
			}
		}
	case ProbeDeviceRole:
		if has(name, path, key, scripts, oses) || (pr.Role != RoleServer && pr.Role != RoleWorkstation) {
			return errors.New("device_role needs role: server or workstation only")
		}
	case ProbeAlways, ProbeBMC:
		if has(name, path, key, scripts, oses) {
			return fmt.Errorf("%s takes no fields", pr.Type)
		}
	case ProbeOS:
		if !oses || has(name, path, key, scripts) {
			return errors.New("os needs os: [linux|windows|darwin] only")
		}
		for _, o := range pr.OS {
			if !slices.Contains(deviceOSes, o) {
				return fmt.Errorf("unknown os %q", o)
			}
		}
	case ProbeSoftware, ProbeService, ProbeProcess:
		if !name || has(path, key, scripts, oses) {
			return fmt.Errorf("%s needs name only", pr.Type)
		}
	case ProbeFile:
		if !path || has(name, key, scripts, oses) {
			return errors.New("file needs path only")
		}
	case ProbeRegistry:
		if pr.Key == "" || has(name, path, scripts, oses) {
			return errors.New("registry needs key (and optionally value and match) only")
		}
		if err := validRegistryKey(pr.Key); err != nil {
			return err
		}
		if pr.Match != "" {
			if pr.Value == "" {
				return errors.New("registry match needs a value")
			}
			if _, err := regexp.Compile(pr.Match); err != nil {
				return fmt.Errorf("registry match: %w", err)
			}
		}
	case ProbeScript:
		if has(name, path, key, oses) {
			return errors.New("script needs scripts only")
		}
		return validateScripts(pr.Scripts)
	default:
		return fmt.Errorf("unknown probe type %q", pr.Type)
	}
	return nil
}

// registryRoots are the hives a registry probe may read (long and short
// names, case-insensitive).
var registryRoots = []string{"HKEY_LOCAL_MACHINE", "HKLM", "HKEY_USERS", "HKU", "HKEY_CURRENT_CONFIG", "HKCC", "HKEY_CLASSES_ROOT", "HKCR"}

// validRegistryKey checks a registry probe key: <root>\<path>, where the
// root is a machine-wide hive (HKEY_CURRENT_USER is the agent's own
// profile, SYSTEM's, and never what an author means).
func validRegistryKey(key string) error {
	root, rest, _ := strings.Cut(key, `\`)
	if !slices.ContainsFunc(registryRoots, func(r string) bool { return strings.EqualFold(r, root) }) {
		return errors.New(`registry key must start with HKLM\, HKU\, HKCC\ or HKCR\ (or the long names)`)
	}
	if strings.Trim(rest, `\`) == "" {
		return errors.New("registry key needs a path below the hive")
	}
	return nil
}

func (m *Monitor) validate() error {
	if !localIDRe.MatchString(m.ID) || len(m.ID) > 64 {
		return errors.New("id must be lower-case letters, digits and _ (max 64)")
	}
	if len(m.Name) > 120 {
		return errors.New("name too long")
	}
	switch m.Source {
	case SourceBuiltin, SourceServer:
		b, ok := BuiltinMonitors[m.Builtin]
		if !ok {
			return fmt.Errorf("unknown builtin monitor %q", m.Builtin)
		}
		if b.Source != m.Source {
			return fmt.Errorf("builtin monitor %q has source %s", m.Builtin, b.Source)
		}
		if len(m.Scripts) > 0 || m.IntervalS != 0 || m.TimeoutS != 0 || m.Instances != nil || len(m.Values) > 0 {
			return errors.New("builtin and server monitors take no scripts, interval, timeout, instances or values")
		}
	case SourceScript:
		if m.Builtin != "" {
			return errors.New("script monitors take no builtin")
		}
		if err := validateScripts(m.Scripts); err != nil {
			return err
		}
		if m.IntervalS < 60 || m.IntervalS > 86400 {
			return errors.New("interval_s must be between 60 and 86400")
		}
		if m.TimeoutS < 1 || m.TimeoutS > 3600 || m.TimeoutS > m.IntervalS {
			return errors.New("timeout_s must be between 1 and min(3600, interval_s)")
		}
		if m.Instances != nil && (strings.TrimSpace(m.Instances.Label) == "" || len(m.Instances.Label) > 60) {
			return errors.New("instances.label required (max 60)")
		}
		if len(m.Values) == 0 || len(m.Values) > 50 {
			return errors.New("values: 1-50 required")
		}
		seen := map[string]bool{}
		for _, v := range m.Values {
			if err := v.validate(); err != nil {
				return fmt.Errorf("value %q: %w", v.Name, err)
			}
			if seen[v.Name] {
				return fmt.Errorf("value %q: duplicate", v.Name)
			}
			seen[v.Name] = true
		}
	default:
		return errors.New("source must be builtin, server or script")
	}
	return nil
}

func (v *ValueSpec) validate() error {
	if !localIDRe.MatchString(v.Name) || len(v.Name) > 64 {
		return errors.New("name must be lower-case letters, digits and _")
	}
	if v.Type != ValueNumber && v.Type != ValueString {
		return errors.New("type must be number or string")
	}
	if len(v.Unit) > 16 {
		return errors.New("unit too long")
	}
	if v.Decimals != nil && (*v.Decimals < 0 || *v.Decimals > 6) {
		return errors.New("decimals must be 0-6")
	}
	if v.Format != "" && v.Format != "duration" {
		return errors.New(`format must be "" or "duration"`)
	}
	if (v.Decimals != nil || v.Format != "" || v.Unit != "") && v.Type != ValueNumber {
		return errors.New("unit, decimals and format apply to numbers only")
	}
	return nil
}

func (p *Pack) validateRule(r *Rule) error {
	if !localIDRe.MatchString(r.ID) || len(r.ID) > 64 {
		return errors.New("id must be lower-case letters, digits and _ (max 64)")
	}
	if strings.TrimSpace(r.Name) == "" || len(r.Name) > 120 {
		return errors.New("name required (max 120 chars)")
	}
	if len(r.Message) > 500 || len(r.HealthyMessage) > 200 || len(r.Knowledge) > maxKnowledge {
		return fmt.Errorf("message (max 500), healthy_message (max 200) or knowledge (max %d) too long", maxKnowledge)
	}
	m := p.Monitor(r.Monitor)
	if m == nil {
		return fmt.Errorf("unknown monitor %q", r.Monitor)
	}
	switch r.Kind {
	case RuleThreshold:
		if r.Evaluator != "" {
			return errors.New("threshold rules take no evaluator")
		}
		spec := m.valueSpec(r.Value)
		if spec == nil {
			return fmt.Errorf("monitor %q has no value %q", r.Monitor, r.Value)
		}
		if !slices.Contains(operators, r.Operator) {
			return errors.New("operator must be one of >= > <= < == !=")
		}
		if spec.Type == ValueString && r.Operator != "==" && r.Operator != "!=" {
			return errors.New("string values support == and != only")
		}
		if r.Min != nil && r.Max != nil && *r.Min > *r.Max {
			return errors.New("min must not exceed max")
		}
		if (r.Min != nil || r.Max != nil) && spec.Type != ValueNumber {
			return errors.New("min/max apply to number values only")
		}
		if r.Warning == nil && r.Critical == nil {
			return errors.New("warning or critical threshold required")
		}
		if err := r.checkThresholds(spec, Thresholds{Warning: r.Warning, Critical: r.Critical}); err != nil {
			return err
		}
		if _, err := decodeThresholdParams(r.Params, m.instanceLabel() != ""); err != nil {
			return err
		}
	case RuleBuiltin:
		ev, ok := Evaluators[r.Evaluator]
		if !ok {
			return fmt.Errorf("unknown evaluator %q", r.Evaluator)
		}
		if m.Builtin != ev.Monitor {
			return fmt.Errorf("evaluator %s needs a %s monitor", r.Evaluator, ev.Monitor)
		}
		if r.Value != "" || r.Operator != "" || r.Warning != nil || r.Critical != nil || r.Min != nil || r.Max != nil || r.Message != "" || r.HealthyMessage != "" {
			return errors.New("builtin rules take no value, operator, thresholds, min, max, message or healthy_message")
		}
		if _, err := ev.decode(r.Params); err != nil {
			return fmt.Errorf("params: %w", err)
		}
	default:
		return errors.New("kind must be threshold or builtin")
	}
	return nil
}

// checkThresholds validates effective thresholds of a threshold rule:
// types match the value, numbers are within min/max, and when both are
// set the critical level is at least as severe as the warning level.
func (r *Rule) checkThresholds(spec *ValueSpec, t Thresholds) error {
	for _, lv := range []struct {
		name string
		v    *Scalar
	}{{"warning", t.Warning}, {"critical", t.Critical}} {
		if lv.v == nil {
			continue
		}
		if lv.v.Type() != spec.Type {
			return fmt.Errorf("%s threshold must be a %s", lv.name, spec.Type)
		}
		if lv.v.IsStr {
			if len(lv.v.Str) > 256 {
				return fmt.Errorf("%s threshold too long", lv.name)
			}
			continue
		}
		if r.Min != nil && lv.v.Num < *r.Min || r.Max != nil && lv.v.Num > *r.Max {
			return fmt.Errorf("%s threshold must be within [%s, %s]", lv.name, fmtBound(r.Min), fmtBound(r.Max))
		}
	}
	if t.Warning != nil && t.Critical != nil && !t.Warning.IsStr {
		w, c := t.Warning.Num, t.Critical.Num
		switch r.Operator {
		case ">=", ">":
			if w > c {
				return errors.New("warning threshold must not be above critical")
			}
		case "<=", "<":
			if w < c {
				return errors.New("warning threshold must not be below critical")
			}
		}
	}
	return nil
}

func fmtBound(v *float64) string {
	if v == nil {
		return "-"
	}
	return Num(*v).String()
}

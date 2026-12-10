package winget

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// Scope values for an install: "machine" installs for all users (the
// default, and what software deployed as SYSTEM should do); "any" lets
// winget pick, for packages that have no machine-wide installer.
const (
	ScopeMachine = "machine"
	ScopeAny     = "any"
)

// Script actions.
const (
	ActionInstall   = "install"
	ActionUpdate    = "update"
	ActionUninstall = "uninstall"
)

// Actions lists the scripts generated for every package, in order.
var Actions = []string{ActionInstall, ActionUpdate, ActionUninstall}

var (
	// Package identifiers are dotted segments ("Google.Chrome",
	// "Microsoft.VisualStudioCode.Insiders", "7zip.7zip").
	idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+\-]{0,127}$`)
	// Versions as winget lists them ("124.0.6367.60", "2.4.1-beta").
	versionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+\-]{0,63}$`)
)

// ValidID reports whether id is a well-formed winget package identifier.
func ValidID(id string) bool { return idRe.MatchString(id) }

// ValidVersion reports whether v is a well-formed version ("" = latest).
func ValidVersion(v string) bool { return v == "" || versionRe.MatchString(v) }

// Spec is what the scripts install.
type Spec struct {
	ID      string // winget package identifier
	Name    string // display name, for messages
	Version string // pinned version; "" installs the latest
	Scope   string // ScopeMachine (default) or ScopeAny
}

// Validate checks the spec and fills defaults.
func (s *Spec) Validate() error {
	s.ID = strings.TrimSpace(s.ID)
	s.Version = strings.TrimSpace(s.Version)
	if !ValidID(s.ID) {
		return fmt.Errorf("invalid winget package id %q", s.ID)
	}
	if !ValidVersion(s.Version) {
		return fmt.Errorf("invalid version %q", s.Version)
	}
	switch s.Scope {
	case "":
		s.Scope = ScopeMachine
	case ScopeMachine, ScopeAny:
	default:
		return fmt.Errorf("scope must be %s or %s", ScopeMachine, ScopeAny)
	}
	if strings.TrimSpace(s.Name) == "" {
		s.Name = s.ID
	}
	return nil
}

// Tag is the script library tag for a package id: script tags are 1-32
// chars of a-z, 0-9, - and _, so "Google.Chrome" becomes "google-chrome".
func Tag(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	t := strings.Trim(b.String(), "-")
	if len(t) > 32 {
		t = strings.TrimRight(t[:32], "-")
	}
	return t
}

// Script parameters of the generic scripts. The agent passes each as the
// environment variable RMM_PARAM_<name>.
const (
	ParamPackageID   = "PackageId"
	ParamPackageName = "PackageName"
	ParamVersion     = "Version"
	ParamScope       = "Scope"
)

// Params are the script parameter values that make the generic scripts
// act on this package.
func (s Spec) Params() map[string]string {
	p := map[string]string{ParamPackageID: s.ID, ParamPackageName: s.Name, ParamScope: s.Scope}
	if s.Version != "" {
		p[ParamVersion] = s.Version
	}
	return p
}

// ScriptName is the library name of the generic script for an action,
// e.g. "Install winget package".
func ScriptName(action string) string {
	verb := map[string]string{ActionInstall: "Install", ActionUpdate: "Update", ActionUninstall: "Uninstall"}[action]
	return verb + " winget package"
}

// MarkerTag identifies the generic script for an action in a tenant's
// library, whatever it has been renamed to.
func MarkerTag(action string) string { return "winget-generic-" + action }

// ScriptDescription describes the generic script for an action.
func ScriptDescription(action string) string {
	what := map[string]string{
		ActionInstall:   "Installs",
		ActionUpdate:    "Updates",
		ActionUninstall: "Uninstalls",
	}[action]
	return what + " any winget package: set PackageId (and optionally Version and Scope). " +
		"Shared by every winget app package; the server keeps it up to date, so edits here are overwritten."
}

// ScriptParameters is the parameter definition list of the generic
// scripts (scripts.parameters).
func ScriptParameters(action string) json.RawMessage {
	defs := []map[string]any{
		{"name": ParamPackageID, "description": "winget package identifier, e.g. Google.Chrome", "required": true},
		{"name": ParamPackageName, "description": "Display name for messages (defaults to the id)"},
	}
	if action == ActionInstall {
		defs = append(defs,
			map[string]any{"name": ParamVersion, "description": "Version to install; empty installs the latest"},
			map[string]any{"name": ParamScope, "description": "machine (all users, default) or any", "default": ScopeMachine},
		)
	}
	raw, _ := json.Marshal(defs)
	return raw
}

// Script returns the PowerShell body of the generic script for an action.
func Script(action string) (string, error) {
	if action != ActionInstall && action != ActionUpdate && action != ActionUninstall {
		return "", fmt.Errorf("unknown action %q", action)
	}
	var b strings.Builder
	err := scriptTmpl.Execute(&b, map[string]string{"Action": action})
	return b.String(), err
}

var scriptTmpl = template.Must(template.New("winget").Parse(`# {{if eq .Action "install"}}Install{{else if eq .Action "update"}}Update{{else}}Uninstall{{end}} a winget (Windows Package Manager) package.
# Shared by every winget app package: the package comes from the script
# parameters PackageId, PackageName{{if eq .Action "install"}}, Version and Scope{{end}}. Maintained by rmmagic;
# edits are overwritten. Runs as SYSTEM, so winget is located in the App
# Installer package (it isn't on SYSTEM's PATH) and installed first if the
# device doesn't have it.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$PackageId   = "$env:RMM_PARAM_PackageId".Trim()
$PackageName = "$env:RMM_PARAM_PackageName".Trim()
$Version     = "$env:RMM_PARAM_Version".Trim()
$Scope       = "$env:RMM_PARAM_Scope".Trim()

# Log writes straight to stdout: Write-Output inside a function would end
# up in its return value.
function Log([string]$message) { [Console]::Out.WriteLine($message) }

# The values only ever reach winget as separate arguments, never as code;
# they are still checked so a typo fails clearly.
if ($PackageId -notmatch '^[A-Za-z0-9][A-Za-z0-9._+\-]{0,127}$') {
    Log "Invalid or missing PackageId parameter: '$PackageId'"
    exit 2
}
if ($Version -and $Version -notmatch '^[A-Za-z0-9][A-Za-z0-9._+\-]{0,63}$') {
    Log "Invalid Version parameter: '$Version'"
    exit 2
}
if (-not $Scope) { $Scope = 'machine' }
if ($Scope -ne 'machine' -and $Scope -ne 'any') {
    Log "Scope must be machine or any, not '$Scope'"
    exit 2
}
if (-not $PackageName) { $PackageName = $PackageId }

# winget exit codes (https://aka.ms/winget-returncodes) this script treats
# specially.
$NO_APPLICABLE_INSTALLER = 0x8A150010 -bor 0  # no installer for the requested scope
$NO_PACKAGE_FOUND        = 0x8A150014 -bor 0  # not installed / not found
$UPDATE_NOT_APPLICABLE   = 0x8A15002B -bor 0  # no newer version
$ALREADY_INSTALLED       = 0x8A150061 -bor 0
$INSTALLER_ALREADY_INST  = 0x8A15010D -bor 0
$REBOOT_TO_FINISH        = 0x8A150109 -bor 0
$REBOOT_INITIATED        = 0x8A15010B -bor 0

function Find-Winget {
    $cmd = Get-Command winget.exe -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'x64' }
    $appsDir = Join-Path $env:ProgramFiles 'WindowsApps'
    $filter = "Microsoft.DesktopAppInstaller_*_${arch}__8wekyb3d8bbwe"
    $dirs = Get-ChildItem -Path $appsDir -Directory -Filter $filter -ErrorAction SilentlyContinue |
        Sort-Object { try { [version](($_.Name -split '_')[1]) } catch { [version]'0.0' } } -Descending
    foreach ($d in $dirs) {
        $exe = Join-Path $d.FullName 'winget.exe'
        if (Test-Path $exe) { return $exe }
    }
    return $null
}

function Install-Winget {
    Log 'winget was not found; installing it (Microsoft.WinGet.Client, Repair-WinGetPackageManager)...'
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    if (-not (Get-PackageProvider -ListAvailable -Name NuGet -ErrorAction SilentlyContinue)) {
        Install-PackageProvider -Name NuGet -MinimumVersion 2.8.5.201 -Force -Scope AllUsers | Out-Null
    }
    if (-not (Get-Module -ListAvailable -Name Microsoft.WinGet.Client)) {
        Install-Module -Name Microsoft.WinGet.Client -Repository PSGallery -Force -Scope AllUsers -AllowClobber | Out-Null
    }
    Import-Module Microsoft.WinGet.Client
    Repair-WinGetPackageManager -AllUsers -Force -Latest | Out-Null
}

# Runs winget and returns its exit code; its output goes to the job log
# without the progress-bar noise.
function Invoke-Winget([string[]]$WingetArgs) {
    Log ("> winget " + ($WingetArgs -join ' '))
    $out = & $script:Winget @WingetArgs 2>&1
    $code = $LASTEXITCODE
    foreach ($line in $out) {
        $l = "$line".TrimEnd()
        if ($l -eq '' -or $l -match '^\s*[-\\|/]\s*$' -or $l -match '[▀-▟]') { continue }
        Log $l
    }
    return [int]$code
}

function Exit-With([int]$code, [string]$message) {
    Log $message
    if ($code -ne 0) { Log ("winget exit code 0x{0:X8}" -f $code) }
    exit $code
}

$script:Winget = Find-Winget
if (-not $script:Winget) {
    try { Install-Winget } catch { Log ("Installing winget failed: " + $_.Exception.Message) }
    $script:Winget = Find-Winget
}
if (-not $script:Winget) {
    Exit-With 1 'winget is not available on this device. It needs Windows 10 1809+, Windows 11 or Windows Server 2022+ with the App Installer.'
}
Log ("Using " + $script:Winget)

$common = @('--id', $PackageId, '--exact', '--source', 'winget', '--accept-source-agreements')
{{if eq .Action "install"}}
$cmd = @('install') + $common + @('--silent', '--accept-package-agreements')
if ($Version) { $cmd += @('--version', $Version) }
$code = 0
if ($Scope -eq 'machine') {
    $code = Invoke-Winget ($cmd + @('--scope', 'machine'))
    if ($code -eq $NO_APPLICABLE_INSTALLER) {
        Log 'No machine-wide installer for this package; retrying without a scope.'
        $code = Invoke-Winget $cmd
    }
} else {
    $code = Invoke-Winget $cmd
}
switch ($code) {
    0                        { Exit-With 0 "$PackageName is installed." }
    $ALREADY_INSTALLED       { Exit-With 0 "$PackageName was already installed." }
    $INSTALLER_ALREADY_INST  { Exit-With 0 "$PackageName was already installed." }
    $REBOOT_TO_FINISH        { Exit-With 0 "$PackageName is installed; a restart is needed to finish." }
    $REBOOT_INITIATED        { Exit-With 0 "$PackageName is installed; the installer is restarting the device." }
    default                  { Exit-With $code "Installing $PackageName failed." }
}
{{else if eq .Action "update"}}
$cmd = @('upgrade') + $common + @('--silent', '--accept-package-agreements')
$code = Invoke-Winget $cmd
switch ($code) {
    0                        { Exit-With 0 "$PackageName is up to date." }
    $UPDATE_NOT_APPLICABLE   { Exit-With 0 "$PackageName is already the latest version." }
    $NO_PACKAGE_FOUND        { Exit-With 0 "$PackageName is not installed; nothing to update." }
    $REBOOT_TO_FINISH        { Exit-With 0 "$PackageName is updated; a restart is needed to finish." }
    $REBOOT_INITIATED        { Exit-With 0 "$PackageName is updated; the installer is restarting the device." }
    default                  { Exit-With $code "Updating $PackageName failed." }
}
{{else}}
$cmd = @('uninstall') + $common + @('--silent')
$code = Invoke-Winget $cmd
switch ($code) {
    0                        { Exit-With 0 "$PackageName is uninstalled." }
    $NO_PACKAGE_FOUND        { Exit-With 0 "$PackageName is not installed." }
    $REBOOT_TO_FINISH        { Exit-With 0 "$PackageName is uninstalled; a restart is needed to finish." }
    $REBOOT_INITIATED        { Exit-With 0 "$PackageName is uninstalled; the uninstaller is restarting the device." }
    default                  { Exit-With $code "Uninstalling $PackageName failed." }
}
{{end}}`))

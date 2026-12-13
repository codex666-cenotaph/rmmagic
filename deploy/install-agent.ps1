<#
.SYNOPSIS
    Install and enroll the rmmagic endpoint agent on Windows.

.DESCRIPTION
    Downloads (or uses a provided) rmmagent.exe, enrolls the device with the
    rmmagic platform, installs it as a Windows service, and starts it.

    Must be run as Administrator.

.PARAMETER Server
    Server base URL, e.g. https://rmm.example.com

.PARAMETER Token
    Enrollment token (rmme_...). Prefer the RMM_ENROLL_TOKEN environment
    variable to avoid the token appearing in shell history.

.PARAMETER StateDir
    Directory for the device identity and command journal.
    Defaults to %ProgramData%\rmmagent.

.PARAMETER Bin
    Path to a pre-built rmmagent.exe binary. If omitted the script downloads
    the latest release from the server.

.PARAMETER InstallDir
    Directory where rmmagent.exe is installed.
    Defaults to %ProgramFiles%\rmmagic.

.PARAMETER SkipEnroll
    Skip enrollment (device already enrolled; just install the service).

.PARAMETER Service
    Install and start the service without prompting.

.PARAMETER NoService
    Skip service installation (binary and enrollment only).

.PARAMETER Yes
    Assume yes for all interactive prompts.

.PARAMETER AllowInsecure
    Accept a plain-http:// server URL on a remote host (unencrypted and
    unauthenticated: trusted test networks only). Without it the URL must be
    https:// (http:// only to localhost). Also RMM_ALLOW_INSECURE=1.

.EXAMPLE
    # Fully automated deployment (token from environment):
    $env:RMM_ENROLL_TOKEN = "rmme_abc123"
    .\install-agent.ps1 -Server https://rmm.example.com -Service -Yes

.EXAMPLE
    # Use a pre-downloaded binary:
    .\install-agent.ps1 -Server https://rmm.example.com -Token rmme_abc123 `
        -Bin .\rmmagent.exe -Service
#>
#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [string]$Server       = $env:RMM_SERVER,
    [string]$Token        = $env:RMM_ENROLL_TOKEN,
    [string]$StateDir     = $(if ($env:RMM_STATE_DIR) { $env:RMM_STATE_DIR } else { Join-Path $env:ProgramData 'rmmagent' }),
    [string]$Bin          = $env:RMM_AGENT_BIN,
    [string]$InstallDir   = $(if ($env:RMM_INSTALL_DIR) { $env:RMM_INSTALL_DIR } else { Join-Path $env:ProgramFiles 'rmmagic' }),
    [switch]$SkipEnroll,
    [switch]$Service,
    [switch]$NoService,
    [switch]$Yes,
    [switch]$AllowInsecure
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Write-Step([string]$msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Write-Ok([string]$msg)   { Write-Host "    $msg" -ForegroundColor Green }
function Write-Warn([string]$msg) { Write-Host "    WARNING: $msg" -ForegroundColor Yellow }

if ($env:RMM_ALLOW_INSECURE -match '^(1|true|yes|on)$') { $AllowInsecure = [switch]$true }

# Same rule as the agent: https://, http:// only to a loopback host, or plain
# http with -AllowInsecure (warned). Checked before anything is downloaded.
function Assert-ServerUrl([string]$url) {
    $uri = $null
    if (-not [Uri]::TryCreate($url, [UriKind]::Absolute, [ref]$uri) -or
        ($uri.Scheme -ne 'https' -and $uri.Scheme -ne 'http')) {
        Write-Error "Server URL must start with https:// (got: $url)"
        exit 1
    }
    if ($uri.Scheme -eq 'https' -or $uri.IsLoopback) { return }
    if ($AllowInsecure) {
        Write-Warn ("INSECURE: plain-HTTP server $url allowed by -AllowInsecure. The agent runs this " +
            "server's commands as SYSTEM; over http anyone on the network path can run code on this " +
            "device. Use https:// outside of isolated test networks.")
        return
    }
    Write-Error ("Refusing plain-HTTP server URL ${url}: the agent runs the server's commands as " +
        "SYSTEM, so a remote server must be reached over https://. Use the server's https:// " +
        "address, or, on a trusted test network only, add -AllowInsecure (or RMM_ALLOW_INSECURE=1).")
    exit 1
}

function Confirm-Step([string]$prompt) {
    if ($Yes -or $Service) { return $true }
    $ans = Read-Host "$prompt [Y/n]"
    return ($ans -eq '' -or $ans -match '^[Yy]')
}

# ---------------------------------------------------------------------------
# 1. Resolve binary
# ---------------------------------------------------------------------------
Write-Step "Resolving agent binary"

$agentExe = Join-Path $InstallDir 'rmmagent.exe'

if ($Bin) {
    if (-not (Test-Path $Bin)) {
        Write-Error "Binary not found: $Bin"
        exit 1
    }
    Write-Ok "Using provided binary: $Bin"
} else {
    # Download from server's release endpoint.
    if (-not $Server) {
        Write-Error "Provide -Server or set RMM_SERVER to download the binary."
        exit 1
    }
    Assert-ServerUrl $Server
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
    $downloadUrl = $Server.TrimEnd('/') + "/releases/latest/rmmagent-windows-$arch.exe"
    $tmpBin = Join-Path $env:TEMP 'rmmagent.exe'
    Write-Ok "Downloading $downloadUrl"
    try {
        $resp = Invoke-WebRequest -Uri $downloadUrl -OutFile $tmpBin -UseBasicParsing -PassThru
    } catch {
        Write-Error ("Download failed: $($_.Exception.Message). " +
            "Register a windows/$arch release under Agent Updates in the dashboard, " +
            "or pass -Bin with a binary you downloaded yourself.")
        exit 1
    }
    # The server sends the release's sha256; verify the bytes we got match.
    $expected = @($resp.Headers['X-Rmm-Agent-Sha256'])[0]
    if ($expected) {
        $actual = (Get-FileHash -Path $tmpBin -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actual -ne $expected.ToLowerInvariant()) {
            Remove-Item $tmpBin -Force -ErrorAction SilentlyContinue
            Write-Error "Checksum mismatch: expected $expected, got $actual. Aborting."
            exit 1
        }
        $ver = @($resp.Headers['X-Rmm-Agent-Version'])[0]
        Write-Ok "Verified sha256 of agent $ver"
    } else {
        Write-Warn "Server sent no checksum (external release URL); skipping verification."
    }
    $Bin = $tmpBin
}

# ---------------------------------------------------------------------------
# 2. Install binary
# ---------------------------------------------------------------------------
Write-Step "Installing binary to $InstallDir"

if (-not (Test-Path $InstallDir)) {
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
}
Copy-Item -Path $Bin -Destination $agentExe -Force
Write-Ok "Installed: $agentExe"

# ---------------------------------------------------------------------------
# 3. Enroll
# ---------------------------------------------------------------------------
if (-not $SkipEnroll) {
    Write-Step "Enrolling device"

    if (-not $Server) {
        $Server = Read-Host "Server URL (e.g. https://rmm.example.com)"
    }
    if (-not $Token) {
        $Token = Read-Host "Enrollment token (rmme_...)"
    }
    Assert-ServerUrl $Server

    $enrollArgs = @('enroll', '--server', $Server, '--token', $Token, '--state-dir', $StateDir)
    if ($AllowInsecure) { $enrollArgs += '--allow-insecure' }
    & $agentExe @enrollArgs
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Enrollment failed (exit $LASTEXITCODE)"
        exit 1
    }
    Write-Ok "Device enrolled; identity stored in $StateDir"
} else {
    Write-Ok "Skipping enrollment (--SkipEnroll)"
}

# ---------------------------------------------------------------------------
# 4. Windows service
# ---------------------------------------------------------------------------
if ($NoService) {
    Write-Ok "Skipping service installation (--NoService)"
    exit 0
}

$installSvc = $Service -or (Confirm-Step "Install and start the rmmagent Windows service?")
if (-not $installSvc) {
    Write-Ok "Skipping service installation."
    exit 0
}

Write-Step "Installing Windows service"

# Remove stale service if present (e.g. re-run of this script).
$existingSvc = Get-Service -Name 'rmmagent' -ErrorAction SilentlyContinue
if ($existingSvc) {
    Write-Warn "Service already exists — removing and reinstalling."
    & $agentExe uninstall-service
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Failed to remove existing service (exit $LASTEXITCODE)"
        exit 1
    }
}

& $agentExe install-service --state-dir $StateDir
if ($LASTEXITCODE -ne 0) {
    Write-Error "Service installation failed (exit $LASTEXITCODE)"
    exit 1
}
Write-Ok "Service registered (rmmagent, auto-start)"

Write-Step "Starting service"
Start-Service -Name 'rmmagent'
Write-Ok "Service started"

Write-Host ""
Write-Host "rmmagic endpoint agent is installed and running." -ForegroundColor Green
Write-Host "Device identity: $StateDir"
Write-Host "To check status: Get-Service rmmagent"
Write-Host "To view logs:    Get-EventLog -LogName Application -Source rmmagent -Newest 20"

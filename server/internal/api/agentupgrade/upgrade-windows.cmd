@echo off
rem rmmagic one-time agent upgrade (Windows). A batch wrapper so PowerShell
rem runs with -ExecutionPolicy Bypass whatever the machine's policy is; the
rem PowerShell part below the marker is read from this file and run.
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$t=[IO.File]::ReadAllText('%~f0'); $m='#'+'PS1'; & ([scriptblock]::Create($t.Substring($t.IndexOf($m)+$m.Length)))"
exit /b %ERRORLEVEL%
#PS1
# Agents installed before update signing was set up have no trusted update
# keys and refuse every update offer. The server sends them this job once:
# download and verify the new binary, make the service restart itself after a
# self-update, and hand the swap to a one-shot SYSTEM scheduled task, which
# keeps running while the service is stopped.
#
# Parameters (set by the server): RMM_PARAM_SHA256, RMM_PARAM_VERSION,
# RMM_PARAM_DOWNLOAD_PATH.
$ErrorActionPreference = 'Stop'
function Fail($msg) { Write-Output "ERROR: $msg"; exit 1 }

$want = "$env:RMM_PARAM_SHA256".ToLower()
$version = "$env:RMM_PARAM_VERSION"
$dlpath = "$env:RMM_PARAM_DOWNLOAD_PATH"
if ($want -notmatch '^[0-9a-f]{64}$') { Fail 'missing or invalid SHA256 parameter' }
if (-not $dlpath.StartsWith('/')) { Fail 'missing or invalid DOWNLOAD_PATH parameter' }
if (-not $version) { Fail 'missing VERSION parameter' }

$svcName = 'rmmagent'
$svc = Get-WmiObject Win32_Service -Filter "Name='$svcName'"
if (-not $svc) { Fail "service '$svcName' not found; reinstall the agent with the install command on the Enrollment page" }
$image = $svc.PathName
if ($image -match '^\s*"([^"]+)"') { $exe = $Matches[1] } else { $exe = ($image -split '\s+')[0] }
if (-not (Test-Path -LiteralPath $exe)) { Fail "agent binary not found at $exe" }
if ($image -match '--state-dir[\s=]+"([^"]+)"') { $state = $Matches[1] }
elseif ($image -match '--state-dir[\s=]+(\S+)') { $state = $Matches[1] }
else { $state = Join-Path $env:ProgramData 'rmmagent' }

$idFile = Join-Path $state 'identity.json'
if (-not (Test-Path -LiteralPath $idFile)) { Fail "no identity.json in $state" }
$server = "$((Get-Content -LiteralPath $idFile -Raw | ConvertFrom-Json).server_url)".TrimEnd('/')
if ($server -notmatch '^https?://') { Fail "no usable server_url in $idFile" }

Write-Output "Agent:    $exe (state $state)"
Write-Output "Upgrade:  version $version from $server"

# --- download and verify -------------------------------------------------------
$work = Join-Path $state 'upgrade'
New-Item -ItemType Directory -Force -Path $work | Out-Null
$new = Join-Path $work "rmmagent-$want.exe"
Remove-Item -LiteralPath $new -Force -ErrorAction SilentlyContinue
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}
$url = "$server$dlpath"
try {
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $new
} catch { Fail "download failed: $url ($($_.Exception.Message))" }

$sha = [Security.Cryptography.SHA256]::Create()
$fs = [IO.File]::OpenRead($new)
try { $got = -join ($sha.ComputeHash($fs) | ForEach-Object { $_.ToString('x2') }) } finally { $fs.Close() }
if ($got -ne $want) {
    Remove-Item -LiteralPath $new -Force -ErrorAction SilentlyContinue
    Fail "sha256 mismatch: expected $want, got $got"
}
& $new version | Out-Null
if ($LASTEXITCODE -ne 0) { Fail "the downloaded agent doesn't run on this machine" }
Write-Output "Verified: sha256 $got"

# --- restart the service after a self-update (or a crash) ---------------------
& sc.exe failure $svcName reset= 86400 actions= restart/5000/restart/5000/restart/5000 | Out-Null
& sc.exe failureflag $svcName 1 | Out-Null

# --- hand the swap to a one-shot SYSTEM task -----------------------------------
# It waits a few seconds so this job's result reaches the server first.
$task = 'rmmagent-upgrade'
$apply = Join-Path $work 'apply.ps1'
$log = Join-Path $work 'apply.log'
@"
`$ErrorActionPreference = 'Continue'
Start-Transcript -LiteralPath '$log' -Force | Out-Null
Start-Sleep -Seconds 5
Stop-Service -Name '$svcName' -Force
`$deadline = (Get-Date).AddSeconds(60)
while ((Get-Service -Name '$svcName').Status -ne 'Stopped' -and (Get-Date) -lt `$deadline) { Start-Sleep -Seconds 1 }
Start-Sleep -Seconds 2
Copy-Item -LiteralPath '$exe' -Destination '$exe.prev' -Force
Copy-Item -LiteralPath '$new' -Destination '$exe' -Force
Start-Service -Name '$svcName'
Start-Sleep -Seconds 20
if ((Get-Service -Name '$svcName').Status -eq 'Running') {
    Write-Output 'rmmagic agent upgraded'
    Remove-Item -LiteralPath '$new' -Force -ErrorAction SilentlyContinue
} else {
    Write-Output 'new agent did not stay up; restoring the previous binary'
    Stop-Service -Name '$svcName' -Force -ErrorAction SilentlyContinue
    Copy-Item -LiteralPath '$exe.prev' -Destination '$exe' -Force
    Start-Service -Name '$svcName'
}
& schtasks.exe /Delete /TN '$task' /F | Out-Null
Stop-Transcript | Out-Null
"@ | Set-Content -LiteralPath $apply -Encoding UTF8

$cmd = "powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$apply`""
& schtasks.exe /Create /TN $task /TR $cmd /SC ONCE /ST 23:59 /RU SYSTEM /RL HIGHEST /F | Out-Null
if ($LASTEXITCODE -ne 0) { Fail "could not create the scheduled task (schtasks exit $LASTEXITCODE)" }
& schtasks.exe /Run /TN $task | Out-Null
if ($LASTEXITCODE -ne 0) { Fail "could not start the scheduled task (schtasks exit $LASTEXITCODE)" }

Write-Output "Upgrade scheduled: the agent restarts as version $version in a few seconds."
Write-Output "Log on the device: $log"
exit 0

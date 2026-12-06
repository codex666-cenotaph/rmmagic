@echo off
rem rmmagic OS updates (Windows). A batch wrapper so PowerShell runs with
rem -ExecutionPolicy Bypass whatever the machine's policy is; the PowerShell
rem part below the marker is read from this file and run.
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$t=[IO.File]::ReadAllText('%~f0'); $m='#'+'PS1'; & ([scriptblock]::Create($t.Substring($t.IndexOf($m)+$m.Length)))"
exit /b %ERRORLEVEL%
#PS1
# Scan for and install Windows updates through the Windows Update Agent
# (the same source Settings > Windows Update and WSUS use).
#
# Parameters (set by the server):
#   RMM_PARAM_ACTION   scan | install | reboot
#   RMM_PARAM_INCLUDE  all | security   (install: security = security,
#                                        critical and definition updates)
#   RMM_PARAM_UPGRADE  0 | 1            (install: also feature updates,
#                                        e.g. Windows 11 24H2)
#   RMM_PARAM_REBOOT   never | if_required | always
#
# Results go to stdout as "OSU key=value" lines the server parses; one
# "OSU update=" line per pending update, tab-separated:
#   id  title  new-version  current-version  security(0/1)  category  reboot(0/1)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

function Clean($v) { return ("$v" -replace "[`t`r`n]+", ' ').Trim() }
# Everything goes straight to stdout, never the pipeline: Invoke-Scan's
# return value must be just its list of updates.
function Log($line) { [Console]::Out.WriteLine("$line") }
function Emit($k, $v) { Log ("OSU {0}={1}" -f $k, (Clean $v)) }
function Fail($msg) { Emit 'error' $msg; exit 1 }

$action = "$env:RMM_PARAM_ACTION"; if (-not $action) { $action = 'scan' }
$include = "$env:RMM_PARAM_INCLUDE"; if (-not $include) { $include = 'all' }
$upgrade = "$env:RMM_PARAM_UPGRADE" -eq '1'
$reboot = "$env:RMM_PARAM_REBOOT"; if (-not $reboot) { $reboot = 'never' }

# --- OS identity ---------------------------------------------------------------

$cv = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'
$name = "$($cv.ProductName)"
# Windows 11 still says "Windows 10" in ProductName; the build tells.
if ([int]$cv.CurrentBuild -ge 22000 -and $name -like 'Windows 10*') {
    $name = $name -replace '^Windows 10', 'Windows 11'
}
$curVersion = "$($cv.DisplayVersion)"; if (-not $curVersion) { $curVersion = "$($cv.ReleaseId)" }
Emit 'os_name' $name
Emit 'os_version' $curVersion
Emit 'os_build' ("{0}.{1}" -f $cv.CurrentBuild, $cv.UBR)
if ("$($cv.InstallationType)" -like 'Server*') { Emit 'class' 'server' } else { Emit 'class' 'workstation' }
Emit 'source' 'wua'

function Test-RebootPending {
    $keys = @(
        'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired',
        'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending'
    )
    foreach ($k in $keys) { if (Test-Path $k) { return $true } }
    try {
        $sys = New-Object -ComObject Microsoft.Update.SystemInfo
        if ($sys.RebootRequired) { return $true }
    } catch { }
    return $false
}

# --- scan ------------------------------------------------------------------------

$session = New-Object -ComObject Microsoft.Update.Session
$session.ClientApplicationID = 'rmmagic'

function Get-UpdateInfo($u) {
    $cats = @($u.Categories | ForEach-Object { $_.Name })
    $kb = (@($u.KBArticleIDs) | ForEach-Object { "KB$_" }) -join ','
    $isUpgrade = ($cats -contains 'Upgrades') -or ($u.Title -match 'Feature update')
    # Definition updates (Defender intelligence, KB2267602) ship several times
    # a day and Defender installs them itself: they are reported in their own
    # category, not as security, so they never mark a device out of date.
    $isSecurity = ($cats -contains 'Security Updates') -or ($cats -contains 'Critical Updates') -or
                  ("$($u.MsrcSeverity)" -ne '')
    $category = 'update'
    if ($isUpgrade) { $category = 'upgrade' }
    elseif ($cats -contains 'Security Updates') { $category = 'security' }
    elseif ($cats -contains 'Critical Updates') { $category = 'critical' }
    elseif ($cats -contains 'Definition Updates') { $category = 'definitions'; $isSecurity = $false }
    elseif ($cats -contains 'Update Rollups') { $category = 'rollup' }
    # Feature updates name their version: "Windows 11, version 24H2".
    $newVersion = ''
    if ($u.Title -match 'version (\w+)') { $newVersion = $Matches[1] }
    $id = $kb; if (-not $id) { $id = $u.Identity.UpdateID }
    $rb = 0
    if ($u.InstallationBehavior.RebootBehavior -ne 0) { $rb = 1 }
    [pscustomobject]@{
        Update = $u; Id = $id; Title = $u.Title; Version = $newVersion
        Security = $isSecurity -and -not $isUpgrade; Upgrade = $isUpgrade
        Category = $category; Reboot = $rb
    }
}

function Invoke-Scan {
    Log 'OSU scan_begin=1'
    $searcher = $session.CreateUpdateSearcher()
    try {
        $res = $searcher.Search("IsInstalled=0 and IsHidden=0 and Type='Software'")
    } catch {
        Fail ("Windows Update search failed: " + $_.Exception.Message)
    }
    $list = @()
    $latest = ''
    foreach ($u in $res.Updates) {
        $i = Get-UpdateInfo $u
        $list += $i
        $cur = ''
        if ($i.Upgrade) { $cur = $curVersion; if ($i.Version) { $latest = $i.Version } }
        $sec = 0; if ($i.Security) { $sec = 1 }
        Log ("OSU update=" + ((@($i.Id, $i.Title, $i.Version, $cur, $sec, $i.Category, $i.Reboot) |
            ForEach-Object { Clean $_ }) -join "`t"))
    }
    if ($latest) { Emit 'latest_version' $latest }
    $up = 0; if (@($list | Where-Object { $_.Upgrade }).Count -gt 0) { $up = 1 }
    Emit 'upgrade_available' $up
    Emit 'pending' $list.Count
    Emit 'security' (@($list | Where-Object { $_.Security }).Count)
    $rp = 0; if (Test-RebootPending) { $rp = 1 }
    Emit 'reboot_required' $rp
    return ,$list
}

# --- main ------------------------------------------------------------------------

switch ($action) {
    'scan' {
        $null = Invoke-Scan
        exit 0
    }
    'reboot' {
        if (Test-RebootPending) { Log 'a restart was pending' }
        Log 'restarting in 1 minute'
        # A minute's grace so this result reaches the server first.
        Emit 'rebooting' 1
        & shutdown.exe /r /f /t 60 /c "rmmagic: restart requested from the dashboard" | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail ("shutdown.exe failed with exit code $LASTEXITCODE") }
        exit 0
    }
    'install' {
        $list = Invoke-Scan
        $before = @($list).Count
        $pick = New-Object -ComObject Microsoft.Update.UpdateColl
        foreach ($i in $list) {
            if ($i.Upgrade -and -not $upgrade) { Log "skipping feature update: $($i.Title)"; continue }
            if ($include -eq 'security' -and -not $i.Security -and -not $i.Upgrade -and $i.Category -ne 'definitions') { Log "skipping (security only): $($i.Title)"; continue }
            if ($i.Update.InstallationBehavior.CanRequestUserInput) { Log "skipping (needs user input): $($i.Title)"; continue }
            if (-not $i.Update.EulaAccepted) { $i.Update.AcceptEula() }
            [void]$pick.Add($i.Update)
        }
        $rc = 0
        $needReboot = $false
        if ($pick.Count -eq 0) {
            Log 'no updates to install'
        } else {
            Log "== downloading $($pick.Count) update(s) =="
            $dl = $session.CreateUpdateDownloader()
            $dl.Updates = $pick
            try { $null = $dl.Download() } catch { Log ("download failed: " + $_.Exception.Message); $rc = 1 }
            $ready = New-Object -ComObject Microsoft.Update.UpdateColl
            foreach ($u in $pick) { if ($u.IsDownloaded) { [void]$ready.Add($u) } }
            if ($ready.Count -gt 0) {
                Log "== installing $($ready.Count) update(s) =="
                $inst = $session.CreateUpdateInstaller()
                $inst.Updates = $ready
                try {
                    $r = $inst.Install()
                    for ($n = 0; $n -lt $ready.Count; $n++) {
                        $code = $r.GetUpdateResult($n).ResultCode
                        $state = @{2 = 'installed'; 3 = 'installed with errors'; 4 = 'FAILED'; 5 = 'aborted'}[[int]$code]
                        if (-not $state) { $state = "result $code" }
                        Log ("  {0}: {1}" -f $ready.Item($n).Title, $state)
                        if ($code -ge 4) { $rc = 1 }
                    }
                    $needReboot = [bool]$r.RebootRequired
                } catch {
                    Log ("install failed: " + $_.Exception.Message); $rc = 1
                }
            }
        }
        $after = @(Invoke-Scan).Count
        $installed = [Math]::Max(0, $before - $after)
        Emit 'installed' $installed
        if ($rc -eq 0) { Emit 'install_status' 'ok' } else { Emit 'install_status' 'failed' }
        if ($needReboot -or (Test-RebootPending)) { $needReboot = $true; Emit 'reboot_required' 1 }
        if ($reboot -eq 'always' -or ($reboot -eq 'if_required' -and $needReboot)) {
            # Two minutes' grace so this result reaches the server first.
            Emit 'rebooting' 1
            & shutdown.exe /r /t 120 /c "rmmagic: restarting to finish OS updates" | Out-Null
        }
        exit $rc
    }
    default { Fail "unknown action '$action'" }
}

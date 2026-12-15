<#
.SYNOPSIS
    Uninstalls the per-user TakLan background agent and startup registration.
.DESCRIPTION
    Portable cleanup script for TakLan.
    By default, removes the current user's running taklan-agent, HKCU startup registration,
    and %LocalAppData%\TakLan\agent files while preserving chat history (history.db).
.PARAMETER AllUsers
    Requires Administrator privileges. Cleans agent files and Run keys across user profiles on this PC.
.PARAMETER PurgeData
    Also deletes local chat history (history.db) and remaining TakLan app data folders.
.PARAMETER RemoveApp
    Also deletes taklan.exe (and LICENSE/README.md/TakLan.png) from the application directory.
#>
param(
    [switch]$AllUsers,
    [switch]$PurgeData,
    [switch]$RemoveApp,
    [string]$AppDir = ""
)

$ErrorActionPreference = "Continue"

if (-not $AppDir) {
    $AppDir = $PSScriptRoot
    if (-not $AppDir) { $AppDir = (Get-Location).Path }
}

function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Remove-RunValuesFromKey {
    param([string]$RegistryPath)
    if (Test-Path $RegistryPath) {
        foreach ($valName in @("TakLanAgent", "TalkLan")) {
            try {
                $prop = Get-ItemProperty -Path $RegistryPath -Name $valName -ErrorAction SilentlyContinue
                if ($null -ne $prop) {
                    Remove-ItemProperty -Path $RegistryPath -Name $valName -Force -ErrorAction SilentlyContinue
                    Write-Host "  [-] Removed startup entry: $RegistryPath\$valName" -ForegroundColor Yellow
                }
            } catch {}
        }
    }
}

function Clean-UserTakLanProfile {
    param(
        [string]$LocalAppDataDir,
        [string]$RoamingAppDataDir,
        [bool]$DeleteHistory
    )

    $localTakLan = Join-Path $LocalAppDataDir "TakLan"
    if (Test-Path $localTakLan) {
        if ($DeleteHistory) {
            Remove-Item -Path $localTakLan -Recurse -Force -ErrorAction SilentlyContinue
            Write-Host "  [-] Removed $localTakLan" -ForegroundColor Yellow
        } else {
            foreach ($sub in @("agent", "ipc.json", "ui_path.txt", "agent.log")) {
                $target = Join-Path $localTakLan $sub
                if (Test-Path $target) {
                    Remove-Item -Path $target -Recurse -Force -ErrorAction SilentlyContinue
                    Write-Host "  [-] Removed $target" -ForegroundColor Yellow
                }
            }
        }
    }

    if ($DeleteHistory -and $RoamingAppDataDir) {
        $roamingTakLan = Join-Path $RoamingAppDataDir "taklan"
        if (Test-Path $roamingTakLan) {
            Remove-Item -Path $roamingTakLan -Recurse -Force -ErrorAction SilentlyContinue
            Write-Host "  [-] Removed $roamingTakLan" -ForegroundColor Yellow
        }
    }
}

Write-Host "==========================================" -ForegroundColor Cyan
Write-Host " TakLan Portable Agent Uninstaller        " -ForegroundColor White
Write-Host "==========================================" -ForegroundColor Cyan

if ($AllUsers -and -not (Test-IsAdmin)) {
    Write-Error "-AllUsers requires an elevated Administrator PowerShell prompt."
    exit 1
}

# 1. Stop running processes
Write-Host "`n[1/3] Stopping running TakLan processes..." -ForegroundColor Cyan
$currentUser = [Security.Principal.WindowsIdentity]::GetCurrent().Name

foreach ($procName in @("taklan", "taklan-agent")) {
    $procs = Get-Process -Name $procName -ErrorAction SilentlyContinue
    foreach ($p in $procs) {
        if ($AllUsers) {
            Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
            Write-Host "  [-] Stopped $procName.exe (PID $($p.Id))" -ForegroundColor Yellow
        } else {
            try {
                $ownerInfo = Get-CimInstance Win32_Process -Filter "ProcessId = $($p.Id)" -ErrorAction SilentlyContinue
                $owner = $null
                if ($ownerInfo) {
                    $ownerRes = Invoke-CimMethod -InputObject $ownerInfo -MethodName GetOwner -ErrorAction SilentlyContinue
                    if ($ownerRes -and $ownerRes.User) {
                        $owner = "$($ownerRes.Domain)\$($ownerRes.User)"
                    }
                }
                if (-not $owner -or $owner -eq $currentUser) {
                    Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
                    Write-Host "  [-] Stopped $procName.exe (PID $($p.Id))" -ForegroundColor Yellow
                }
            } catch {
                Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
            }
        }
    }
}
Start-Sleep -Milliseconds 400

# 2. Remove startup entries & per-user agent files
Write-Host "`n[2/3] Removing startup entries & agent files..." -ForegroundColor Cyan
if ($AllUsers) {
    if (-not (Get-PSDrive -Name HKU -ErrorAction SilentlyContinue)) {
        New-PSDrive -Name HKU -PSProvider Registry -Root HKEY_USERS | Out-Null
    }
    Get-ChildItem -Path HKU:\ -ErrorAction SilentlyContinue | ForEach-Object {
        $sidKey = $_.PSChildName
        if ($sidKey -notmatch '_Classes$' -and $sidKey -ne '.DEFAULT') {
            Remove-RunValuesFromKey "HKU:\$sidKey\Software\Microsoft\Windows\CurrentVersion\Run"
        }
    }

    $usersRoot = Split-Path -Parent $env:USERPROFILE
    Get-ChildItem -Path $usersRoot -Directory -ErrorAction SilentlyContinue | ForEach-Object {
        $localDir = Join-Path $_.FullName "AppData\Local"
        $roamingDir = Join-Path $_.FullName "AppData\Roaming"
        Clean-UserTakLanProfile -LocalAppDataDir $localDir -RoamingAppDataDir $roamingDir -DeleteHistory:$PurgeData
    }
} else {
    Remove-RunValuesFromKey "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
    Clean-UserTakLanProfile -LocalAppDataDir $env:LOCALAPPDATA -RoamingAppDataDir $env:APPDATA -DeleteHistory:$PurgeData
}

# 3. Optional portable executable cleanup
Write-Host "`n[3/3] Checking portable app directory..." -ForegroundColor Cyan
if ($RemoveApp) {
    foreach ($fileName in @("taklan.exe", "TakLan.png", "README.md", "LICENSE")) {
        $f = Join-Path $AppDir $fileName
        if (Test-Path $f) {
            Remove-Item -Path $f -Force -ErrorAction SilentlyContinue
            Write-Host "  [-] Deleted $f" -ForegroundColor Yellow
        }
    }
} else {
    Write-Host "  [i] Portable taklan.exe in '$AppDir' was kept. Delete it manually or pass -RemoveApp." -ForegroundColor Gray
}

if (-not $PurgeData) {
    Write-Host "  [i] Chat history (history.db) was preserved. Pass -PurgeData to delete it." -ForegroundColor Gray
}

Write-Host "`nTakLan background agent uninstall complete." -ForegroundColor Green

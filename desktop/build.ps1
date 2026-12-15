# PowerShell Release Build Script for TakLan
# Dynamically reads version from wails.json, builds embedded taklan-agent.exe + taklan.exe,
# and packages release build folder & zip archive.

$ErrorActionPreference = "Stop"

$ScriptDir = $PSScriptRoot
if (-not $ScriptDir) { $ScriptDir = Get-Location }

# Determine Repo Root & Desktop Directory paths dynamically
if (Test-Path (Join-Path $ScriptDir "wails.json")) {
    $DesktopDir = $ScriptDir
    $RepoRootDir = (Get-Item $DesktopDir).Parent.FullName
    if (-not $RepoRootDir) { $RepoRootDir = $DesktopDir }
} elseif (Test-Path (Join-Path $ScriptDir "desktop\wails.json")) {
    $RepoRootDir = $ScriptDir
    $DesktopDir = Join-Path $RepoRootDir "desktop"
} else {
    Write-Error "Could not find desktop/wails.json in $ScriptDir"
    exit 1
}

# 1. Dynamically read version & application name from wails.json
$WailsJsonPath = Join-Path $DesktopDir "wails.json"
if (-not (Test-Path $WailsJsonPath)) {
    Write-Error "wails.json not found at $WailsJsonPath"
    exit 1
}

$wailsConfig = Get-Content -Raw -Path $WailsJsonPath | ConvertFrom-Json
$version = $wailsConfig.version
$outputFilename = $wailsConfig.outputfilename
if (-not $outputFilename) { $outputFilename = "TakLan" }

Write-Host "==========================================" -ForegroundColor Cyan
Write-Host " Building TakLan Release v$version " -ForegroundColor Green
Write-Host "==========================================" -ForegroundColor Cyan

# 2. Build embedded taklan-agent.exe first inside desktop directory
Write-Host "`n[1/5] Building background agent (taklan-agent.exe)..." -ForegroundColor Yellow
Push-Location $DesktopDir
try {
    $AgentBinDir = Join-Path $DesktopDir "pkg\agentmgr\bin"
    if (-not (Test-Path $AgentBinDir)) {
        New-Item -ItemType Directory -Path $AgentBinDir -Force | Out-Null
    }
    $AgentExeOut = Join-Path $AgentBinDir "taklan-agent.exe"
    go build -ldflags "-H=windowsgui -s -w -X main.Version=$version" -o $AgentExeOut ./cmd/taklan-agent
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Failed to build taklan-agent.exe (exit code $LASTEXITCODE)"
        Pop-Location
        exit $LASTEXITCODE
    }

    # 3. Run Wails Production Build inside desktop directory (embeds taklan-agent.exe)
    Write-Host "`n[2/5] Running Wails production build..." -ForegroundColor Yellow
    wails build
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Wails build failed with exit code $LASTEXITCODE"
        Pop-Location
        exit $LASTEXITCODE
    }
} catch {
    Pop-Location
    Write-Error "Build failed. Ensure Go and Wails CLI are installed and available in PATH."
    exit 1
}
Pop-Location

# 4. Setup Target Release Directory Structure at Repo Root
$ReleaseBaseDir = Join-Path $RepoRootDir "release"
$FolderVersionName = "TakLan-win-v$version"
$TargetReleaseDir = Join-Path $ReleaseBaseDir $FolderVersionName
$ZipArchivePath = Join-Path $ReleaseBaseDir "$FolderVersionName.zip"

Write-Host "`n[3/5] Preparing Release Directory: $TargetReleaseDir" -ForegroundColor Yellow

if (Test-Path $TargetReleaseDir) {
    Remove-Item -Path $TargetReleaseDir -Recurse -Force
}
New-Item -ItemType Directory -Path $TargetReleaseDir -Force | Out-Null

# 5. Copy Release Artifacts (Executable, LICENSE, README, Banner, Uninstall scripts)
Write-Host "`n[4/5] Copying build artifacts into release folder..." -ForegroundColor Yellow

$ExeSource = Join-Path $DesktopDir "build\bin\$outputFilename.exe"
if (-not (Test-Path $ExeSource)) {
    $ExeSource = Join-Path $DesktopDir "$outputFilename.exe"
}

if (Test-Path $ExeSource) {
    Copy-Item -Path $ExeSource -Destination (Join-Path $TargetReleaseDir "$outputFilename.exe") -Force
    Write-Host "  [+] Executable: $outputFilename.exe" -ForegroundColor Green
} else {
    Write-Error "Could not find built executable at $ExeSource"
    exit 1
}

foreach ($asset in @("LICENSE", "README.md", "uninstall.ps1", "uninstall.cmd")) {
    $src = Join-Path $DesktopDir $asset
    if (-not (Test-Path $src)) {
        $src = Join-Path $RepoRootDir $asset
    }
    if (Test-Path $src) {
        Copy-Item -Path $src -Destination (Join-Path $TargetReleaseDir $asset) -Force
        Write-Host "  [+] $asset" -ForegroundColor Green
    } else {
        Write-Warning "$asset file not found"
    }
}

$BannerSource = Join-Path $DesktopDir "TakLan.png"
if (-not (Test-Path $BannerSource)) {
    $BannerSource = Join-Path $RepoRootDir "TakLan.png"
}
if (Test-Path $BannerSource) {
    Copy-Item -Path $BannerSource -Destination (Join-Path $TargetReleaseDir "TakLan.png") -Force
    Write-Host "  [+] TakLan.png (Banner)" -ForegroundColor Green
}

# 6. Create ZIP Archive for distribution
Write-Host "`n[5/5] Creating ZIP Archive: $ZipArchivePath" -ForegroundColor Yellow
if (Test-Path $ZipArchivePath) {
    Remove-Item -Path $ZipArchivePath -Force
}
$ProgressPreference = 'SilentlyContinue'
Compress-Archive -Path "$TargetReleaseDir\*" -DestinationPath $ZipArchivePath -Force
Write-Host "  [+] ZIP Archive created successfully!" -ForegroundColor Green

Write-Host "`n==========================================" -ForegroundColor Cyan
Write-Host " Build & Release Packaging Successful! " -ForegroundColor Green
Write-Host " Release Folder:  $TargetReleaseDir" -ForegroundColor White
Write-Host " Release Archive: $ZipArchivePath" -ForegroundColor White
Write-Host "==========================================" -ForegroundColor Cyan

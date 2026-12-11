# Copyright (C) 2026 Plypad LLC
# SPDX-License-Identifier: AGPL-3.0-only
# Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

# Builds the Plypad Files installer on Windows: Output\PlypadFiles-Setup.exe.
$ErrorActionPreference = 'Stop'

$here     = $PSScriptRoot
$root     = (Resolve-Path (Join-Path $here '..\..')).Path
$launcher = Join-Path $root 'launcher'
$engine   = Join-Path $root 'engine'
$dist     = Join-Path $here 'dist'
$agent    = Join-Path $dist 'plypod_agent.exe'

New-Item -ItemType Directory -Force -Path $dist | Out-Null

Write-Host '== 1. module dependencies ==' -ForegroundColor Cyan
Push-Location $launcher
try {
    & go mod download
    if ($LASTEXITCODE -ne 0) { throw "go mod download failed ($LASTEXITCODE)" }
    & go mod verify
    if ($LASTEXITCODE -ne 0) { throw "go mod verify failed ($LASTEXITCODE)" }
} finally { Pop-Location }

Write-Host '== 2. resources (icon + version info + manifest) ==' -ForegroundColor Cyan
if (-not (Test-Path (Join-Path $launcher 'winres\plypad.ico'))) { throw 'launcher\winres\plypad.ico missing.' }
$winres = Join-Path $env:USERPROFILE 'go\bin\go-winres.exe'
if (-not (Test-Path $winres)) {
    $cmd = Get-Command go-winres -ErrorAction SilentlyContinue
    if ($null -eq $cmd) { throw 'go-winres not found: go install github.com/tc-hib/go-winres@latest' }
    $winres = $cmd.Source
}
Push-Location $launcher
try { & $winres make --arch amd64; if ($LASTEXITCODE -ne 0) { throw "go-winres failed" } } finally { Pop-Location }
Write-Host '   rsrc_windows_amd64.syso'

Write-Host '== 3. launcher.exe (windows/amd64, GUI subsystem = no console) ==' -ForegroundColor Cyan
# Built from a staged copy with the page passed through tools\clean_web.py; -trimpath keeps
# build-machine paths out of the binary.
$stage = Join-Path $dist '_stage'
if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }
Copy-Item -Recurse $launcher $stage
& python (Join-Path $root 'tools\clean_web.py') (Join-Path $launcher 'web\index.html') (Join-Path $stage 'web\index.html')
if ($LASTEXITCODE -ne 0) { throw "clean_web.py failed ($LASTEXITCODE)" }
$page = [IO.File]::ReadAllText((Join-Path $stage 'web\index.html'), [Text.Encoding]::UTF8)
if ($page -match '<!--|/\*|[\u0400-\u04FF]|(?m)^\s*//') { throw "the cleaned page still has a comment near: $($Matches[0])" }
Push-Location $stage
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
    & go build -trimpath -buildvcs=false -ldflags '-H=windowsgui -s -w' -o (Join-Path $dist 'launcher.exe') .
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($LASTEXITCODE)" }
} finally { Pop-Location; Remove-Item -Recurse -Force $stage }
$vi = (Get-Item (Join-Path $dist 'launcher.exe')).VersionInfo
Write-Host "   $($vi.ProductName) $($vi.ProductVersion) / $($vi.CompanyName)"
$blob = [Text.Encoding]::ASCII.GetString([IO.File]::ReadAllBytes((Join-Path $dist 'launcher.exe')))
if ($blob.Contains('Shell_NotifyIcon')) { Write-Host '   ok: system tray linked in' } else { Write-Warning 'tray did NOT link in' }
if ($blob.Contains('ensureRunning') -or $blob.Contains('serverUp')) { Write-Host '   ok: --open self-heal present' } else { Write-Warning '--open self-heal MISSING' }
if ($blob.Contains('ShellClassInfo') -or $blob.Contains('IconResource')) { Write-Host '   ok: folder-icon present' } else { Write-Warning 'folder-icon MISSING' }
if ($blob.Contains('/api/chat/generate')) { Write-Host '   ok: chat tab present' } else { Write-Warning 'chat tab MISSING' }
$leaks = @($env:USERNAME, $root, ($root -replace '\\', '/'), 'go/pkg/mod') | Where-Object { $_ -and $blob.Contains($_) }
if ($leaks) { throw "launcher.exe still carries build-machine paths: $($leaks -join ' | ')" }
Write-Host '   ok: no build-machine paths, page shipped without comments'
if ($blob.Contains('PlypadFilesLauncher')) { Write-Host '   ok: single-instance guard present' } else { Write-Warning 'single-instance mutex MISSING' }

Write-Host '== 4. plypod_agent.exe (engine, Go 1.22.5) ==' -ForegroundColor Cyan
Push-Location $engine
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'; $env:GOTOOLCHAIN = 'go1.22.5'
    & go build -trimpath -buildvcs=false -o $agent .
    if ($LASTEXITCODE -ne 0) { throw "engine build failed ($LASTEXITCODE)" }
} finally { Pop-Location; Remove-Item Env:GOTOOLCHAIN, Env:CGO_ENABLED -ErrorAction SilentlyContinue }
$ablob = [Text.Encoding]::ASCII.GetString([IO.File]::ReadAllBytes($agent))
$missing = @('sanitizeSDP', 'V4_SRFLX') | Where-Object { -not $ablob.Contains($_) }
if ($missing) { throw "plypod_agent.exe lacks: $($missing -join ', ')." }
$aleaks = @($env:USERNAME, $root, ($root -replace '\\', '/'), 'go/pkg/mod') | Where-Object { $_ -and $ablob.Contains($_) }
if ($aleaks) { throw "plypod_agent.exe still carries build-machine paths: $($aleaks -join ' | ')" }
Write-Host '   ok: engine built, no build-machine paths'

Write-Host '== 5. compile the installer ==' -ForegroundColor Cyan
$iscc = @(
    (Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe'),
    'C:\Program Files (x86)\Inno Setup 6\ISCC.exe',
    'C:\Program Files\Inno Setup 6\ISCC.exe'
) | Where-Object { Test-Path $_ } | Select-Object -First 1
if (-not $iscc) { throw 'ISCC.exe not found: winget install JRSoftware.InnoSetup' }
& $iscc (Join-Path $here 'installer.iss') | Select-Object -Last 2
if ($LASTEXITCODE -ne 0) { throw "ISCC failed ($LASTEXITCODE)" }
$setup = Join-Path $here 'Output\PlypadFiles-Setup.exe'

$fi = Get-Item $setup
Write-Host ''
Write-Host ('== DONE: {0}  ({1:N2} MB) ==' -f $fi.FullName, ($fi.Length / 1MB)) -ForegroundColor Green

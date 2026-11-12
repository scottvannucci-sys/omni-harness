# scripts/check.ps1 - the pre-release gate: everything must be green.
# Usage: powershell -File scripts\check.ps1 [-skip-eval]
param(
    [switch]$skipEval
)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$go = Join-Path $root ".toolchain\go\bin"
if (Test-Path $go) { $env:PATH = "$go;$env:PATH" }
$env:GOCACHE = Join-Path $root ".toolchain\gocache"
$env:GOPATH  = Join-Path $root ".toolchain\gopath"
$env:GOTELEMET = "off"
$env:GOTOOLCHAIN = "local"
$tmp = Join-Path $root ".toolchain\tmp"
$env:TMP = $tmp; $env:TEMP = $tmp
Set-Location $root

Write-Host "== gofmt ==" -ForegroundColor Cyan
$fmt = gofmt -l cmd internal
if ($fmt) { Write-Host "gofmt issues: $fmt" -ForegroundColor Red; exit 1 }

Write-Host "== go vet ==" -ForegroundColor Cyan
go vet ./...
if ($LASTEXITCODE -ne 0) { exit 1 }

Write-Host "== go test (incl. provider conformance) ==" -ForegroundColor Cyan
go test ./... -timeout 600s
if ($LASTEXITCODE -ne 0) { exit 1 }

Write-Host "== go build ==" -ForegroundColor Cyan
go build -o bin/omni.exe ./cmd/omni
if ($LASTEXITCODE -ne 0) { exit 1 }

Write-Host "== rust fmt/test/build ==" -ForegroundColor Cyan
$rustRoot = Join-Path $root ".toolchain"
if (Test-Path "$rustRoot\cargo\bin\cargo.exe") {
    $env:RUSTUP_HOME = "$rustRoot\rustup"
    $env:CARGO_HOME  = "$rustRoot\cargo"
    $env:PATH = "$rustRoot\mingw64\mingw64\bin;$rustRoot\cargo\bin;$env:PATH"
    Push-Location tui
    cargo test
    if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }
    cargo build
    if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }
    Pop-Location
} else {
    Write-Host "rust toolchain not found - skipping TUI gate" -ForegroundColor Yellow
}

if (-not $skipEval) {
    Write-Host "== live evals (needs the model endpoint) ==" -ForegroundColor Cyan
    & .\bin\omni.exe eval
    if ($LASTEXITCODE -ne 0) { Write-Host "evals failed"; exit 1 }
}

Write-Host ""
Write-Host "ALL CHECKS GREEN - release candidate ready" -ForegroundColor Green

# Release script (v1.1): build a stamped binary + checksums.
# NOTE: keep this file ASCII-only (em-dashes break PS 5.1 without a BOM).
# Usage: powershell -ExecutionPolicy Bypass -File scripts\release.ps1 [-Version 1.1.0]
# Output: bin\omni-v<version>-windows-amd64.exe + bin\SHA256SUMS.txt
param(
    [string]$Version = "1.1.0"
)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$go = Join-Path $root ".toolchain\go\bin\go.exe"
if (-not (Test-Path $go)) { $go = "go" }
$env:GOCACHE = Join-Path $root ".toolchain\gocache"
$env:GOPATH = Join-Path $root ".toolchain\gopath"
$env:GOTELEMET = "off"; $env:GOTOOLCHAIN = "local"
$env:TMP = Join-Path $root ".toolchain\tmp"; $env:TEMP = $env:TMP
$env:CGO_ENABLED = "0"

$out = Join-Path $root "bin\omni-v$Version-windows-amd64.exe"
& $go build -trimpath -ldflags "-s -w -X main.omniVersion=$Version" -o $out ./cmd/omni
if ($LASTEXITCODE -ne 0) { throw "build failed" }
# the binary must report the stamped version
$reported = (& $out version)
if ($reported -notmatch [regex]::Escape($Version)) { throw "version stamp mismatch: $reported" }

# Rust TUI alongside (same tree); skipped gracefully when the toolchain
# or cargo is unavailable — the Go binary is the release artifact
$cargo = Join-Path $root ".toolchain\cargo\bin\cargo.exe"
if (Test-Path $cargo) {
    $env:RUSTUP_HOME = Join-Path $root ".toolchain\rustup"
    $env:CARGO_HOME = Join-Path $root ".toolchain\cargo"
    $env:PATH = (Join-Path $root ".toolchain\mingw64\mingw64\bin") + ";$env:PATH"
    Push-Location (Join-Path $root "tui")
    try {
        # cargo writes progress to stderr; PS 5.1 + Stop preference turns
        # that into a terminating error — run it with Continue
        $ErrorActionPreference = "Continue"
        & $cargo build --release 2>&1 | Out-Null
        if (Test-Path "target\release\omni-tui.exe") {
            Copy-Item "target\release\omni-tui.exe" (Join-Path $root "bin\omni-tui-v$Version-windows-amd64.exe") -Force
        }
    } finally { Pop-Location }
} else {
    Write-Host "cargo not found - skipping the TUI binary (Go release artifact is complete)"
}

# checksums
$hashFile = Join-Path $root "bin\SHA256SUMS.txt"
Get-ChildItem (Join-Path $root "bin") -Filter "omni*v$Version*" | ForEach-Object {
    $h = (Get-FileHash $_.FullName -Algorithm SHA256).Hash.ToLower()
    "$h  $($_.Name)"
} | Set-Content $hashFile

Write-Host ""
Write-Host "release ready:"
Get-ChildItem (Join-Path $root "bin") -Filter "*v$Version*" | ForEach-Object { Write-Host ("  " + $_.Name) }
Write-Host "  SHA256SUMS.txt"

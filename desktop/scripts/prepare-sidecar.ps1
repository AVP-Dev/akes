param(
    [string]$TargetTriple = "x86_64-pc-windows-msvc"
)

$ErrorActionPreference = "Stop"
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$DesktopDir = Split-Path -Parent $ScriptDir
$RepoRoot = Split-Path -Parent $DesktopDir
$BinDir = Join-Path $DesktopDir "src-tauri\binaries"
New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

$OutPath = Join-Path $BinDir "akes-core-$TargetTriple.exe"
Push-Location $RepoRoot
try {
    $BuildCommit = (git rev-parse HEAD)
    if (-not $BuildCommit) { $BuildCommit = "unknown" }
    $BuildDate = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
    $LdFlags = "-s -w -X=github.com/AVP-Dev/akes/internal/buildinfo.BuildCommit=$BuildCommit -X=github.com/AVP-Dev/akes/internal/buildinfo.BuildDate=$BuildDate"
    $env:CGO_ENABLED = "0"
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    Write-Host "Building AKES Core sidecar (windows/amd64) -> $OutPath"
    go build -buildvcs=true -trimpath -ldflags="$LdFlags" -o $OutPath ./cmd/akes
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

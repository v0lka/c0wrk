<#
.SYNOPSIS
    Windows PowerShell analog of the repository Makefile.

.DESCRIPTION
    Reproduces every Makefile target for a Windows development host. The two
    platform-specific download targets delegate to the existing PowerShell
    scripts (scripts/fetch-onnx.ps1, scripts/fetch-embedding-model.ps1), exactly
    as the Windows branch of the Makefile does.

    Usage:
        ./build.ps1 <target> [options]

    Targets (run `./build.ps1 help` to list them):
        build                  frontend-deps + `wails build` + fetch-onnx + fetch-embedding-model
        build-dml              build + fetch-onnx-directml (Windows DirectML flavor)
        build-gpu              Linux x64 only -> fails closed on Windows
        frontend-deps          `npm install` in frontend/
        test                   `go test ./...` + frontend `npm test`
        bench-startup          startup benchmark (BenchmarkStartupCriticalPath)
        lint                   fmt-check + `golangci-lint run` + frontend `npm run lint`
        fmt-check              fail if `gofmt -l` reports any unformatted Go file
        vulncheck              dependency vulnerability gate (same command as the CI `make vulncheck`)
        dev-desktop            `wails dev` hot-reload loop
        dev-frontend           Vite dev server only (`npm run dev`)
        fetch-onnx             download/install ONNX Runtime (CPU) next to the binary
        fetch-onnx-directml    download/install the ONNX Runtime DirectML flavor (replaces the CPU onnxruntime.dll)
        fetch-onnx-gpu         Linux x64 only -> fails closed on Windows
        fetch-embedding-model  download/install the jina embedding model + tokenizer
        clean-onnx             remove the fetched ONNX Runtime artifacts
        clean                  remove build/bin, .cache and frontend/dist
        bump                   bump the fl1nt dependency to its remote HEAD
        ps-check               parse-check the bundled PowerShell scripts (CI parity)
        help                   show this help

.PARAMETER Target
    Target to run (default: help).

.PARAMETER Version
    Override the version injected through -ldflags. Falls back to $env:VERSION,
    then `git describe --tags --always --dirty`, then "dev".

.PARAMETER GitCommit
    Override the commit hash injected through -ldflags. Falls back to
    $env:GITCOMMIT, then `git rev-parse --short HEAD`, then "none".

.PARAMETER BuildDate
    Override the build timestamp injected through -ldflags. Falls back to
    $env:BUILDDATE, then the current UTC time (yyyy-MM-ddTHH:mm:ssZ).

.EXAMPLE
    ./build.ps1 build

.EXAMPLE
    ./build.ps1 -Target test

.EXAMPLE
    ./build.ps1 build -Version v1.2.3 -GitCommit abc1234
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [string]$Target = "help",

    [string]$Version,
    [string]$GitCommit,
    [string]$BuildDate
)

$ErrorActionPreference = "Stop"

# --- Constants (mirror the Makefile; keep both in lockstep) ----------------------
# govulncheck version pinned for reproducible vulnerability scans.
$GOVULNCHECK_VERSION = "v1.7.0"

# ONNX Runtime version (npmmirror binary mirror of the onnxruntime release
# archives — the original microsoft/onnxruntime GitHub release channel was
# removed on 2026-11-17, and the mirror serves the same archives
# byte-identically).
$ONNX_VERSION = "1.28.1"

# Windows ONNX digests (Makefile ONNX_SHA256 / ONNX_LIB_SHA256): the release
# archive (.zip) and the onnxruntime.dll extracted from it. Recompute both
# whenever $ONNX_VERSION is bumped.
$ONNX_SHA256     = "e46ac7652def5da0e5223372be21185ffff553e0419459f66e0114d460c38162"
$ONNX_LIB_SHA256 = "ab48e807eb96ad3d399c72e5f67dd93fe9c8b452e051fbf27f72d546e1882f4a"

# ONNX Runtime DirectML flavor (Makefile ONNX_DML_*): the onnxruntime-node
# npm package tarball from the npmmirror registry mirror — the only official
# channel carrying a DirectML (win32/x64) build of the C-API library — plus
# the digests of the four DLLs installed from it (the package's
# onnxruntime_binding.node is not installed). This flavor deliberately rides
# its own version instead of $ONNX_VERSION (no stable 1.28.x onnxruntime-node
# exists); the C API wrapper is backward-compatible with the newer library.
# Recompute all digests whenever $ONNX_DML_VERSION is bumped.
$ONNX_DML_VERSION           = "1.29.0"
$ONNX_DML_TARBALL_SHA256    = "cfdfb45ec4044b1fdca43e5d2e180fb6817e649ff8ad1e0dfc90e18e51b67037"
$ONNX_DML_ORT_SHA256        = "5e289b5494cc338d62806f2d24c24aa7cc09a00bbab0404d9169487a45e0053a"
$ONNX_DML_DIRECTML_SHA256   = "b3cd9ac57e096f4d91eacbae212e538ced46d74e7002630408d7e48a1eeca904"
$ONNX_DML_DXCOMPILER_SHA256 = "fdfcaa6a935d1cfe06d17c3dfdbb82613d9fbb3f6422db816392574020769e65"
$ONNX_DML_DXIL_SHA256       = "c3845dfe2bd0af980ca12a33b364e13b4240582280167341e2a35d8fe5dee7a7"

# Embedding model configuration (Makefile EMBEDDING_*).
$EMBEDDING_MODEL_URL        = "https://huggingface.co/jinaai/jina-embeddings-v2-small-en/resolve/main/model.onnx"
$EMBEDDING_TOKENIZER_URL    = "https://huggingface.co/jinaai/jina-embeddings-v2-small-en/resolve/main/tokenizer.json"
$EMBEDDING_MODEL_NAME       = "jina-v2-small.onnx"
$EMBEDDING_TOKENIZER_NAME   = "jina-v2-small-tokenizer.json"
$EMBEDDING_MODEL_SHA256     = "974fdefe71fc9889258f569132b35acae6278874c8d09dbdf7806d23ad0b4497"
$EMBEDDING_TOKENIZER_SHA256 = "e9f999ac74497843ed9f4303246a8f43d9f100ee8aab8e133667903f447ceb48"

# Platform output directories (Windows values of the Makefile APP_BUNDLE_DIR /
# APP_MODELS_DIR). Paths are relative to the repository root.
$APP_BUNDLE_DIR   = "build/bin"
$APP_MODELS_DIR   = "build/bin/models"
$ONNX_CACHE_DIR   = ".cache"
$MODELS_CACHE_DIR = ".cache/models"

# fl1nt dependency (Makefile FL1NT_MODULE / FL1NT_REMOTE). Override the remote
# for a fork via $env:FL1NT_REMOTE.
$FL1NT_MODULE = "github.com/v0lka/fl1nt"
$FL1NT_REMOTE = "https://github.com/v0lka/fl1nt"

# The repository root is the directory that contains this script.
$script:RepoRoot = $PSScriptRoot
if (-not $script:RepoRoot) {
    $script:RepoRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
}

# --- Helpers --------------------------------------------------------------------

function Write-Step([string]$Message) {
    Write-Host "==> $Message" -ForegroundColor Cyan
}

# Runs a native command, aborting the script when it exits non-zero. Optional
# WorkingDirectory is relative to the repository root.
function Invoke-Checked {
    param(
        [Parameter(Mandatory)][string]$Command,
        [string[]]$Arguments = @(),
        [string]$WorkingDirectory
    )

    # Node installs `npm`/`npx` as PowerShell shims (npm.ps1); a machine with the
    # default Restricted ExecutionPolicy blocks them ("running scripts is
    # disabled on this system"). Prefer the .cmd shim so the target works under
    # any script-execution policy.
    if ($Command -eq "npm") { $Command = "npm.cmd" }

    $pushed = $false
    if ($WorkingDirectory) {
        Push-Location -LiteralPath $WorkingDirectory
        $pushed = $true
    }
    # Native tools (npm, go, golangci-lint, wails) legitimately write warnings
    # and progress to stderr. With $ErrorActionPreference = 'Stop' PowerShell
    # turns each such line into a terminating error and aborts the script
    # mid-command (e.g. npm's "allow-scripts" warning), even though the tool
    # succeeded. Relax the preference for the duration of the call and judge
    # success by the exit code instead.
    $prevEap = $ErrorActionPreference
    $code = 1
    try {
        $ErrorActionPreference = 'Continue'
        & $Command @Arguments
        $code = $LASTEXITCODE
    }
    finally {
        $ErrorActionPreference = $prevEap
        if ($pushed) { Pop-Location }
    }
    if ($code -ne 0) {
        throw "command failed with exit code ${code}: $Command $($Arguments -join ' ')"
    }
}

# Runs a git command and returns its stdout lines, or $null when git is missing
# or the command fails (mirrors the Makefile's `... 2>/dev/null || echo <fallback>`).
function Invoke-Git {
    param([Parameter(Mandatory)][string[]]$Arguments)
    try {
        $out = & git @Arguments 2>$null
        if ($LASTEXITCODE -ne 0) { return $null }
        return $out
    }
    catch {
        return $null
    }
}

function Resolve-Version {
    if ($Version) { return $Version }
    if ($env:VERSION) { return $env:VERSION }
    $out = Invoke-Git -Arguments @("describe", "--tags", "--always", "--dirty")
    if ($out) { return ($out | Select-Object -First 1).Trim() }
    return "dev"
}

function Resolve-GitCommit {
    if ($GitCommit) { return $GitCommit }
    if ($env:GITCOMMIT) { return $env:GITCOMMIT }
    $out = Invoke-Git -Arguments @("rev-parse", "--short", "HEAD")
    if ($out) { return ($out | Select-Object -First 1).Trim() }
    return "none"
}

function Resolve-BuildDate {
    if ($BuildDate) { return $BuildDate }
    if ($env:BUILDDATE) { return $env:BUILDDATE }
    return [DateTime]::UtcNow.ToString("yyyy-MM-ddTHH:mm:ss", [System.Globalization.CultureInfo]::InvariantCulture) + "Z"
}

function Get-VersionLdFlags([string]$Stamp) {
    $v = Resolve-Version
    $c = Resolve-GitCommit
    return @(
        "-X github.com/v0lka/c0wrk/core/version.Version=$v"
        "-X github.com/v0lka/c0wrk/core/version.GitCommit=$c"
        "-X github.com/v0lka/c0wrk/core/version.BuildDate=$Stamp"
    ) -join " "
}

# Builds the argument list for `wails build` / `wails dev`, honouring the
# mid-cycle cross-repo go.work flag (-m skips `go mod tidy`, ADR-031). On
# Windows no extra build tags are needed (webkit2_41 is Linux-only).
function Get-WailsBaseArgs([string]$Verb) {
    # Do NOT name the local accumulator $args: that is PowerShell's automatic
    # variable, and a function returning a single-element array is unwrapped to
    # a scalar. A scalar plus `+= @("-ldflags", ...)` then performs STRING
    # concatenation, so `wails` would receive "build -ldflags ..." as one
    # argument and print its top-level help instead of building. `return
    # ,$wargs` forces the array out without unwrapping.
    $wargs = @($Verb)
    if (Test-Path -LiteralPath (Join-Path $script:RepoRoot "go.work")) {
        Write-Host "go.work detected - passing -m (skip 'go mod tidy', ADR-031)" -ForegroundColor Yellow
        $wargs += "-m"
    }
    return ,$wargs
}

# --- Targets --------------------------------------------------------------------

function Target-FrontendDeps {
    Write-Step "Installing frontend dependencies (npm install)"
    Invoke-Checked -Command "npm" -Arguments @("install") -WorkingDirectory "frontend"
}

function Target-FetchOnnx {
    Write-Step "Fetching ONNX Runtime $ONNX_VERSION (Windows CPU)"
    & (Join-Path $script:RepoRoot "scripts/fetch-onnx.ps1") `
        -Version $ONNX_VERSION `
        -OutputDir $APP_BUNDLE_DIR `
        -CacheDir $ONNX_CACHE_DIR `
        -ArchiveSha256 $ONNX_SHA256 `
        -LibSha256 $ONNX_LIB_SHA256
}

function Target-FetchOnnxDirectML {
    Write-Step "Fetching ONNX Runtime $ONNX_DML_VERSION (Windows DirectML flavor)"
    # Replaces the CPU onnxruntime.dll and rewrites both version stamps; the
    # next `fetch-onnx`/`build` deliberately reinstalls the CPU flavor (see
    # the stamp policy in the Makefile's ONNX_DML_* block).
    & (Join-Path $script:RepoRoot "scripts/fetch-onnx-directml.ps1") `
        -Version $ONNX_DML_VERSION `
        -OutputDir $APP_BUNDLE_DIR `
        -CacheDir (Join-Path $ONNX_CACHE_DIR "onnx-directml") `
        -TarballSha256 $ONNX_DML_TARBALL_SHA256 `
        -OnnxRuntimeSha256 $ONNX_DML_ORT_SHA256 `
        -DirectMLSha256 $ONNX_DML_DIRECTML_SHA256 `
        -DxCompilerSha256 $ONNX_DML_DXCOMPILER_SHA256 `
        -DxilSha256 $ONNX_DML_DXIL_SHA256
}

function Target-FetchEmbeddingModel {
    Write-Step "Fetching the jina embedding model + tokenizer"
    & (Join-Path $script:RepoRoot "scripts/fetch-embedding-model.ps1") `
        -OutputDir $APP_MODELS_DIR `
        -CacheDir $MODELS_CACHE_DIR `
        -ModelUrl $EMBEDDING_MODEL_URL `
        -TokenizerUrl $EMBEDDING_TOKENIZER_URL `
        -ModelName $EMBEDDING_MODEL_NAME `
        -TokenizerName $EMBEDDING_TOKENIZER_NAME `
        -ModelSha256 $EMBEDDING_MODEL_SHA256 `
        -TokenizerSha256 $EMBEDDING_TOKENIZER_SHA256
}

function Target-Build {
    Target-FrontendDeps
    $stamp = Resolve-BuildDate
    $ldflags = Get-VersionLdFlags $stamp
    Write-Step "wails build"
    $wailsArgs = @(Get-WailsBaseArgs "build")
    $wailsArgs += @("-ldflags", $ldflags)
    $previousDate = $env:BUILDDATE
    try {
        $env:BUILDDATE = $stamp
        Invoke-Checked -Command "wails" -Arguments $wailsArgs
    } finally {
        $env:BUILDDATE = $previousDate
    }
    Target-FetchOnnx
    Target-FetchEmbeddingModel
}

function Target-BuildDml {
    # Windows DirectML flavor: build normally (always installs the CPU
    # flavor), then swap the ONNX libraries for the DirectML build — the
    # mandatory order mirrors the Makefile's stamp policy (a subsequent plain
    # `build` deliberately reverts to CPU).
    Target-Build
    Target-FetchOnnxDirectML
}

function Target-BuildGpu {
    throw @"
build-gpu is Linux x64 only: the pinned GPU artifact has no Windows build and
no digest can be verified. Run 'build' (CPU flavor) instead.
"@
}

function Target-Test {
    Write-Step "go test ./..."
    Invoke-Checked -Command "go" -Arguments @("test", "./...")
    Write-Step "frontend: npm test"
    Invoke-Checked -Command "npm" -Arguments @("test") -WorkingDirectory "frontend"
}

function Target-BenchStartup {
    Write-Step "startup benchmark (BenchmarkStartupCriticalPath)"
    Invoke-Checked -Command "go" -Arguments @(
        "test", "./desktop",
        "-run", "^$",
        "-bench", "^BenchmarkStartupCriticalPath$",
        "-benchmem"
    )
}

function Target-FmtCheck {
    Write-Step "gofmt -l check"
    # gofmt (a native tool) may emit to stderr; guard it the same way as
    # Invoke-Checked so a warning cannot abort the run under 'Stop'.
    $prevEap = $ErrorActionPreference
    $out = $null
    try {
        $ErrorActionPreference = 'Continue'
        $out = & gofmt -l main.go internal core backend desktop 2>$null
    }
    finally { $ErrorActionPreference = $prevEap }
    if ($out) {
        Write-Host "gofmt violations (run gofmt -w on these files):" -ForegroundColor Red
        $out | ForEach-Object { Write-Host "  $_" }
        throw "gofmt check failed"
    }
    Write-Host "gofmt check passed"
}

function Target-Lint {
    Target-FmtCheck
    Write-Step "golangci-lint run"
    Invoke-Checked -Command "golangci-lint" -Arguments @("run")
    Write-Step "frontend: npm run lint"
    Invoke-Checked -Command "npm" -Arguments @("run", "lint") -WorkingDirectory "frontend"
}

function Target-Vulncheck {
    Write-Step "internal/vulncheck (pinned govulncheck $GOVULNCHECK_VERSION + reviewed allowlist)"
    Invoke-Checked -Command "go" -Arguments @(
        "run", "./internal/vulncheck", "-govulncheck-version", $GOVULNCHECK_VERSION
    )
}

function Target-DevDesktop {
    Write-Step "wails dev"
    $wailsArgs = @(Get-WailsBaseArgs "dev")
    Invoke-Checked -Command "wails" -Arguments $wailsArgs
}

function Target-DevFrontend {
    Write-Step "frontend: npm run dev"
    Invoke-Checked -Command "npm" -Arguments @("run", "dev") -WorkingDirectory "frontend"
}

function Target-FetchOnnxGpu {
    throw @"
fetch-onnx-gpu is Linux x64 only: the pinned artifact has no Windows build and
no digest can be verified. Run 'fetch-onnx' (CPU flavor) instead.
"@
}

function Target-CleanOnnx {
    Write-Step "Removing ONNX Runtime artifacts"
    $files = @(
        "$APP_BUNDLE_DIR/libonnxruntime.dylib",
        "$APP_BUNDLE_DIR/libonnxruntime.so",
        "$APP_BUNDLE_DIR/onnxruntime.dll",
        "$APP_BUNDLE_DIR/libonnxruntime_providers_cuda.so",
        "$APP_BUNDLE_DIR/libonnxruntime_providers_shared.so",
        "$APP_BUNDLE_DIR/.onnxruntime-gpu-version",
        # DirectML flavor (fetch-onnx-directml): the DML onnxruntime.dll is
        # removed by the onnxruntime.dll line above; these are the flavor-only
        # libraries and stamp. Resetting a DirectML install back to CPU is
        # `./build.ps1 clean-onnx` followed by `./build.ps1 build`.
        "$APP_BUNDLE_DIR/DirectML.dll",
        "$APP_BUNDLE_DIR/dxcompiler.dll",
        "$APP_BUNDLE_DIR/dxil.dll",
        "$APP_BUNDLE_DIR/.onnxruntime-directml-version",
        "$ONNX_CACHE_DIR/libonnxruntime.dylib",
        "$ONNX_CACHE_DIR/libonnxruntime.so",
        "$ONNX_CACHE_DIR/onnxruntime.dll"
    )
    foreach ($f in $files) {
        if (Test-Path -LiteralPath $f) { Remove-Item -Force -LiteralPath $f }
    }
    $gpuCache = Join-Path $ONNX_CACHE_DIR "onnx-gpu"
    if (Test-Path -LiteralPath $gpuCache) { Remove-Item -Recurse -Force -LiteralPath $gpuCache }
    $dmlCache = Join-Path $ONNX_CACHE_DIR "onnx-directml"
    if (Test-Path -LiteralPath $dmlCache) { Remove-Item -Recurse -Force -LiteralPath $dmlCache }
    Write-Host "ONNX Runtime library removed from $APP_BUNDLE_DIR/ and $ONNX_CACHE_DIR/"
}

function Target-Clean {
    Write-Step "Removing build artifacts (build/bin, .cache, frontend/dist)"
    foreach ($d in @("build/bin", ".cache", "frontend/dist")) {
        if (Test-Path -LiteralPath $d) { Remove-Item -Recurse -Force -LiteralPath $d }
    }
    foreach ($f in @("build/appicon.png", "desktop/icon/appicon-build.png")) {
        if (Test-Path -LiteralPath $f) { Remove-Item -Force -LiteralPath $f }
    }
    Write-Host "All build artifacts removed"
}

function Target-Bump {
    $remote = if ($env:FL1NT_REMOTE) { $env:FL1NT_REMOTE } else { $FL1NT_REMOTE }
    Write-Step "Resolving HEAD from $remote"
    $out = Invoke-Git -Arguments @("ls-remote", $remote, "HEAD")
    $commit = $null
    if ($out) {
        $commit = ($out | Select-Object -First 1).Trim().Split()[0]
    }
    if (-not $commit) {
        throw @"
bump: could not resolve HEAD from $remote
      check network access or override: `$env:FL1NT_REMOTE = '<url>'
"@
    }
    Write-Host "Bumping $FL1NT_MODULE to $commit ($remote HEAD) ..."
    $env:GOWORK = "off"
    Invoke-Checked -Command "go" -Arguments @("get", "$FL1NT_MODULE@$commit")
    Invoke-Checked -Command "go" -Arguments @("mod", "tidy")
}

# Parse-check the bundled PowerShell scripts (mirrors the CI step that would
# otherwise let a syntax error ship until a Windows build).
function Target-PsCheck {
    Write-Step "Parse-checking PowerShell scripts"
    $scripts = @(
        (Join-Path $script:RepoRoot "build.ps1"),
        (Join-Path $script:RepoRoot "scripts/fetch-onnx.ps1"),
        (Join-Path $script:RepoRoot "scripts/fetch-onnx-directml.ps1"),
        (Join-Path $script:RepoRoot "scripts/fetch-embedding-model.ps1")
    )
    $failed = $false
    foreach ($s in $scripts) {
        $tokens = $null
        $parseErrors = $null
        [System.Management.Automation.Language.Parser]::ParseFile($s, [ref]$tokens, [ref]$parseErrors) | Out-Null
        if ($parseErrors -and $parseErrors.Count -gt 0) {
            $failed = $true
            $parseErrors | ForEach-Object {
                Write-Host "  [$(Split-Path -Leaf $s):$($_.Extent.StartLineNumber)] $($_.Message)" -ForegroundColor Red
            }
        }
        else {
            Write-Host "  OK: $s"
        }
    }
    if ($failed) { throw "PowerShell parse errors found" }
}

function Show-Usage {
    Write-Host @"
Windows PowerShell analog of the c0wrk Makefile.

Usage: ./build.ps1 <target> [options]

Targets:
  build                  frontend-deps + wails build + fetch-onnx + fetch-embedding-model
  build-dml              build + fetch-onnx-directml (Windows DirectML flavor)
  build-gpu              Linux x64 only (fails closed on Windows)
  frontend-deps          npm install (frontend/)
  test                   go test ./... + frontend npm test
  bench-startup          startup benchmark (BenchmarkStartupCriticalPath)
  lint                   fmt-check + golangci-lint run + frontend npm run lint
  fmt-check              gofmt -l check
  vulncheck              pinned govulncheck via internal/vulncheck + reviewed allowlist
  dev-desktop            wails dev (hot-reload)
  dev-frontend           Vite dev server only
  fetch-onnx             install ONNX Runtime (CPU) next to the binary
  fetch-onnx-gpu         Linux x64 only (fails closed on Windows)
  fetch-embedding-model  install the jina embedding model + tokenizer
  clean-onnx             remove ONNX Runtime artifacts
  clean                  remove build/bin, .cache, frontend/dist
  bump                   bump the fl1nt dependency to its remote HEAD
  ps-check               parse-check the bundled PowerShell scripts
  help                   show this help

Options:
  -Version <v>     override the ldflags version (else `$env:VERSION` / git describe / dev)
  -GitCommit <sha> override the ldflags commit  (else `$env:GITCOMMIT` / git rev-parse / none)
  -BuildDate <ts>  override the ldflags date    (else `$env:BUILDDATE` / current UTC)

Examples:
  ./build.ps1 build
  ./build.ps1 test
  ./build.ps1 build -Version v1.2.3
"@
}

# --- Dispatch -------------------------------------------------------------------

$resolved = $Target.ToLowerInvariant()

try {
    Push-Location -LiteralPath $script:RepoRoot
    switch ($resolved) {
        "help"                 { Show-Usage }
        "build"                { Target-Build }
        "build-dml"            { Target-BuildDml }
        "build-gpu"            { Target-BuildGpu }
        "frontend-deps"        { Target-FrontendDeps }
        "test"                 { Target-Test }
        "bench-startup"        { Target-BenchStartup }
        "lint"                 { Target-Lint }
        "fmt-check"            { Target-FmtCheck }
        "vulncheck"            { Target-Vulncheck }
        "dev-desktop"          { Target-DevDesktop }
        "dev-frontend"         { Target-DevFrontend }
        "fetch-onnx"           { Target-FetchOnnx }
        "fetch-onnx-directml"  { Target-FetchOnnxDirectML }
        "fetch-onnx-gpu"       { Target-FetchOnnxGpu }
        "fetch-embedding-model" { Target-FetchEmbeddingModel }
        "clean-onnx"           { Target-CleanOnnx }
        "clean"                { Target-Clean }
        "bump"                 { Target-Bump }
        "ps-check"             { Target-PsCheck }
        default {
            Write-Host "Unknown target: $Target" -ForegroundColor Red
            Write-Host ""
            Show-Usage
            throw "Unknown target: $Target"
        }
    }
}
finally {
    Pop-Location
}

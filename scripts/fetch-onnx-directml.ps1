<#
.SYNOPSIS
    Downloads and installs the ONNX Runtime DirectML flavor (Windows amd64):
    the DML build of onnxruntime.dll plus Microsoft's DirectML runtime DLLs.

.DESCRIPTION
    Downloads the onnxruntime-node <version> npm package tarball (a .tgz) from
    the npmmirror registry mirror (https://registry.npmmirror.com — the npm
    ecosystem's registry mirror operated by cnpm), extracts the four DLLs
    under package/bin/napi-v6/win32/x64/ (onnxruntime.dll, DirectML.dll,
    dxcompiler.dll, dxil.dll), caches them under .cache/, and installs them
    flat next to the executable in build/bin/ so that resolveONNXLibPath()
    finds the library at runtime (it is looked up next to os.Executable()).
    The npm package's onnxruntime_binding.node (the Node.js NAPI binding) is
    deliberately NOT extracted — c0wrk talks to the library through its own
    C-API binding.

    Channel provenance (decided after auditing every candidate channel):
    onnxruntime-node is the only official channel carrying a DirectML
    (win32/x64) build of the ONNX Runtime C-API library. The NuGet DirectML
    packages stop at 1.24.4 (older than the C-API wrapper c0wrk links), the
    npmmirror *binary* mirror carries no DirectML release archive in any
    version, and onnxruntime-node has no stable 1.28.x release. The wrapper
    is backward-compatible with this newer library (the C API's GetApi
    requests the wrapper's ABI version from the newer library), so the
    DirectML flavor rides ONNX_DML_VERSION=1.29.0 while the CPU flavor stays
    on ONNX_VERSION=1.28.1. The tarball digest below was verified
    byte-identical against BOTH the official npm registry
    (registry.npmjs.org) and the npmmirror download, giving the pin
    two-channel provenance in the spirit of the removed-GitHub-release pins
    in fetch-onnx.ps1.

    Every artifact is SHA256-verified before use (Get-FileHash), fail-closed:
    a checksum mismatch removes the bad file and aborts the script with a
    non-zero exit. This covers the downloaded tarball and every DLL, both
    extracted and cached. No digest manifests are attached to npm tarballs,
    so the digests are pinned trust-on-first-use. When invoked from the
    Makefile, the digests are passed in from the ONNX_DML_* variables (the
    Makefile is the single source of truth); recompute them whenever
    ONNX_DML_VERSION is bumped.

    Stamp policy, mirroring the CUDA flavor (see the Makefile's ONNX_GPU_*
    comment): the DirectML build REPLACES the CPU onnxruntime.dll under the
    same file name, so this script writes its own stamp
    (.onnxruntime-directml-version) AND overwrites the CPU stamp
    (.onnxruntime-version) with the suffixed value "<version>-directml". The
    next `fetch-onnx`/`make build` therefore sees a stamp mismatch and
    DELIBERATELY reinstalls the CPU flavor (with a message) instead of
    silently keeping the DirectML libraries — and that CPU reinstall also
    removes the flavor-only DLLs and the DML stamp (the CPU-side twin of
    this overwrite, mirroring the clean-onnx targets), so a CPU-flavored
    tree can never keep DirectML markers. The "already installed"
    short-circuit below additionally requires the CPU stamp to carry the
    suffixed value, so a CPU reinstall can never leave this script treating
    the tree as installed. Consequence: rerun this script after every
    `make build` to restore the DirectML flavor.

    Extraction uses tar.exe (bsdtar, bundled with Windows 10+ and present on
    GitHub windows runners) with the four DLL paths named explicitly, so the
    binding .node never lands on disk. Uses the OS TEMP directory for
    staging — no Unix-only tooling is required on the Windows execution path.

.PARAMETER Version
    onnxruntime-node package version to fetch. Default: 1.29.0. When invoked
    from the Makefile (Windows fetch-onnx-directml target), this is passed
    explicitly from ONNX_DML_VERSION so the Makefile remains the single
    source of truth.

.PARAMETER OutputDir
    Directory where the DLLs are installed. Default: build/bin. When invoked
    from the Makefile, this is passed from APP_BUNDLE_DIR.

.PARAMETER CacheDir
    Cache directory for the downloaded DLLs. Default: .cache/onnx-directml.
    When invoked from the Makefile, this is passed from ONNX_DML_CACHE_DIR.

.PARAMETER TarballSha256
    Expected SHA256 of the downloaded onnxruntime-node <version> .tgz.
    When invoked from the Makefile, passed from ONNX_DML_TARBALL_SHA256.

.PARAMETER OnnxRuntimeSha256
    Expected SHA256 of onnxruntime.dll (the DML build). When invoked from
    the Makefile, passed from ONNX_DML_ORT_SHA256.

.PARAMETER DirectMLSha256
    Expected SHA256 of DirectML.dll. When invoked from the Makefile, passed
    from ONNX_DML_DIRECTML_SHA256.

.PARAMETER DxCompilerSha256
    Expected SHA256 of dxcompiler.dll. When invoked from the Makefile, passed
    from ONNX_DML_DXCOMPILER_SHA256.

.PARAMETER DxilSha256
    Expected SHA256 of dxil.dll. When invoked from the Makefile, passed from
    ONNX_DML_DXIL_SHA256.

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File scripts/fetch-onnx-directml.ps1
#>
[CmdletBinding()]
param(
    [string]$Version           = "1.29.0",
    [string]$OutputDir         = "build/bin",
    [string]$CacheDir          = ".cache/onnx-directml",
    [string]$TarballSha256     = "cfdfb45ec4044b1fdca43e5d2e180fb6817e649ff8ad1e0dfc90e18e51b67037",
    [string]$OnnxRuntimeSha256 = "5e289b5494cc338d62806f2d24c24aa7cc09a00bbab0404d9169487a45e0053a",
    [string]$DirectMLSha256    = "b3cd9ac57e096f4d91eacbae212e538ced46d74e7002630408d7e48a1eeca904",
    [string]$DxCompilerSha256  = "fdfcaa6a935d1cfe06d17c3dfdbb82613d9fbb3f6422db816392574020769e65",
    [string]$DxilSha256        = "c3845dfe2bd0af980ca12a33b364e13b4240582280167341e2a35d8fe5dee7a7"
)

$ErrorActionPreference = "Stop"

# Resolve relative paths against the repository root (parent of this scripts dir),
# so the script works regardless of the caller's current directory.
$ScriptRoot = $PSScriptRoot
if (-not $ScriptRoot) { $ScriptRoot = Split-Path -Parent $MyInvocation.MyCommand.Path }
$RepoRoot = Split-Path -Parent $ScriptRoot

function Resolve-RepoPath([string]$Path) {
    if ([System.IO.Path]::IsPathRooted($Path)) { return $Path }
    return (Join-Path $RepoRoot $Path)
}

# Fail-closed checksum gate: compares the SHA256 of $Path against $Expected.
# An unset/empty $Expected is an error too — nothing unverified is installed.
# On mismatch the bad file is removed and the script aborts (non-zero exit).
function Assert-FileSha256([string]$Path, [string]$Expected, [string]$Label) {
    if ([string]::IsNullOrWhiteSpace($Expected)) {
        throw "No SHA256 digest pinned for $Label ($Path) - refusing unverified install."
    }
    $Actual = (Get-FileHash -Path $Path -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($Actual -ne $Expected.ToLowerInvariant()) {
        Remove-Item -Force -Path $Path -ErrorAction SilentlyContinue
        throw "SHA256 mismatch for $Label ($Path): expected $($Expected.ToLowerInvariant()), got $Actual - bad file removed."
    }
    Write-Host "SHA256 verified: $Path"
}

$OutputDirR = Resolve-RepoPath $OutputDir
$CacheDirR  = Resolve-RepoPath $CacheDir

$TarballName = "onnxruntime-node-$Version.tgz"
$TarballUrl  = "https://registry.npmmirror.com/onnxruntime-node/-/$TarballName"
$ExtractBase = "package/bin/napi-v6/win32/x64"

# The flavor's install set. The archive also carries onnxruntime_binding.node
# (the Node.js NAPI binding), which is deliberately never extracted.
$Files = @(
    @{ Name = "onnxruntime.dll"; Sha256 = $OnnxRuntimeSha256 },
    @{ Name = "DirectML.dll";    Sha256 = $DirectMLSha256 },
    @{ Name = "dxcompiler.dll";  Sha256 = $DxCompilerSha256 },
    @{ Name = "dxil.dll";        Sha256 = $DxilSha256 }
)

$StampValue = "$Version-directml"

$OutputStampPath = Join-Path $OutputDirR ".onnxruntime-directml-version"
# The CPU stamp is OVERWRITTEN with the DirectML value (see the stamp policy
# above): the next fetch-onnx/make build must deliberately reinstall the CPU
# flavor instead of silently keeping the DirectML libraries.
$CpuStampPath = Join-Path $OutputDirR ".onnxruntime-version"

# 1. Already installed in the output directory, for THIS version? All four
# DLLs must be present, not just the main library, and BOTH stamps must carry
# this flavor's suffixed value. The CPU stamp is part of the check because
# this script overwrites it with $StampValue (see the stamp policy above): a
# CPU reinstall after the last DirectML install rewrites it back to the bare
# CPU version and reinstalls a CPU-flavored onnxruntime.dll while the
# flavor-only DLLs and this script's stamp survive. Without the CPU-stamp
# clause the "already installed" short-circuit would keep that tree — CPU
# main library, DirectML markers — and the documented remedy (rerun this
# script after every build) would silently do nothing.
$Installed = $true
foreach ($f in $Files) {
    if (-not (Test-Path (Join-Path $OutputDirR $f.Name))) { $Installed = $false; break }
}
$CpuStampMatches = $false
if (Test-Path $CpuStampPath) {
    $CpuStampMatches = ((Get-Content -Path $CpuStampPath -Raw).Trim() -eq $StampValue)
}
if ($Installed -and (Test-Path $OutputStampPath) -and ((Get-Content -Path $OutputStampPath -Raw).Trim() -eq $StampValue) -and $CpuStampMatches) {
    Write-Host "ONNX Runtime $StampValue already installed at $OutputDirR"
    return
}

New-Item -ItemType Directory -Force -Path $OutputDirR | Out-Null

# 2. Available in the local cache? Every cached DLL is verified against its
# pinned digest first. An empty pinned digest can never match, so a cache
# hit with no pin is impossible — the flow falls through to the download
# branch, where the empty digest fails the tarball verification (fail-closed
# either way).
$CacheHit = $true
foreach ($f in $Files) {
    $CachePath = Join-Path $CacheDirR $f.Name
    if (-not (Test-Path $CachePath)) { $CacheHit = $false; break }
    $CacheDigest = (Get-FileHash -Path $CachePath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($CacheDigest -ne $f.Sha256.ToLowerInvariant()) {
        Write-Host "NOTE: cached $($f.Name) digest does not match version $Version - removing the stale cache entry and downloading instead"
        Remove-Item -Force -Path $CachePath
        $CacheHit = $false
        break
    }
}
if ($CacheHit) {
    Write-Host "Using cached ONNX Runtime DirectML libraries..."
    foreach ($f in $Files) {
        Copy-Item -Path (Join-Path $CacheDirR $f.Name) -Destination (Join-Path $OutputDirR $f.Name) -Force
    }
    Set-Content -Path $OutputStampPath -Value $StampValue -NoNewline
    Set-Content -Path $CpuStampPath   -Value $StampValue -NoNewline
    Write-Host "ONNX Runtime DirectML libraries installed to $OutputDirR"
    return
}

# 3. Download, verify, extract, verify, and install.
New-Item -ItemType Directory -Force -Path $CacheDirR | Out-Null

if (-not (Get-Command tar -ErrorAction SilentlyContinue)) {
    throw "tar.exe not found on PATH; it is required to extract the onnxruntime-node tarball (bundled with Windows 10+)."
}

# Unique temp staging directory under the OS temp path. $env:TEMP is the
# Windows convention; on other hosts (e.g. running this script under pwsh for
# testing) fall back to the .NET per-OS temp resolution.
$BaseTemp = if ($env:TEMP) { $env:TEMP } else { [System.IO.Path]::GetTempPath() }
$TempDir = Join-Path $BaseTemp "c0wrk-fetch-onnx-directml-$([System.Guid]::NewGuid())"
New-Item -ItemType Directory -Force -Path $TempDir | Out-Null
try {
    $ArchivePath = Join-Path $TempDir $TarballName
    Write-Host "Downloading ONNX Runtime DirectML $Version (onnxruntime-node tarball, npmmirror registry mirror)..."
    Invoke-WebRequest -Uri $TarballUrl -OutFile $ArchivePath -UseBasicParsing
    Assert-FileSha256 -Path $ArchivePath -Expected $TarballSha256 -Label "downloaded onnxruntime-node tarball"

    $ExtractDir = Join-Path $TempDir "extract"
    New-Item -ItemType Directory -Force -Path $ExtractDir | Out-Null
    Write-Host "Extracting DirectML libraries ($ExtractBase)..."
    # Name the four DLL paths explicitly: the NAPI binding .node is never
    # extracted onto disk.
    $Members = $Files | ForEach-Object { "$ExtractBase/$($_.Name)" }
    & tar -xzf $ArchivePath -C $ExtractDir @Members
    if ($LASTEXITCODE -ne 0) {
        throw "tar extraction failed with exit code $LASTEXITCODE"
    }

    # Populate the cache, then install flat next to the executable. The DML
    # onnxruntime.dll REPLACES the CPU-flavored one under the same file name.
    foreach ($f in $Files) {
        $Extracted = Join-Path $ExtractDir (Join-Path $ExtractBase $f.Name)
        if (-not (Test-Path $Extracted)) {
            throw "Expected library not found inside archive: $Extracted"
        }
        Assert-FileSha256 -Path $Extracted -Expected $f.Sha256 -Label "extracted $($f.Name)"
        Copy-Item -Path $Extracted -Destination (Join-Path $CacheDirR $f.Name)  -Force
        Copy-Item -Path $Extracted -Destination (Join-Path $OutputDirR $f.Name) -Force
    }

    Set-Content -Path $OutputStampPath -Value $StampValue -NoNewline
    Set-Content -Path $CpuStampPath   -Value $StampValue -NoNewline
    Write-Host "ONNX Runtime DirectML libraries installed to $OutputDirR (onnxruntime.dll replaced with the DML build)"
}
finally {
    Remove-Item -Recurse -Force -Path $TempDir -ErrorAction SilentlyContinue
}

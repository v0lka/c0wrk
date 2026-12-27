# ADR-172: CoreML and DirectML GPU flavors — per-OS flavor ladders and the npm-harvested DirectML distribution channel

## Status

Accepted

## Context

The vector-index embedder's GPU contract was defined per-platform in two
sittings: [ADR-045](045-gpu-embedding-provider.md) built the CUDA route for
NVIDIA machines (provider opt-in, never-silent fallback, locked ORT thread,
external verification) and [ADR-089](089-openvino-embedding-flavor.md)
extended it to Intel hardware via the plugin EP. Two major platforms stayed
outside the contract, and the feats-paritization roadmap (R10, phases 5–6)
committed to closing both — each raising questions the linux flavors never
had to answer:

1. **macOS: the execution provider ships in the stock library.** The T0.1
   spike (recorded in [ADR-045](045-gpu-embedding-provider.md)'s macOS
   territory and pinned by the env-gated probe
   `TestCoreMLProbe_StockDarwinLibraryHasCoreML` in
   `core/vectorindex/embedding/coreml_probe_test.go`) established that the
   stock `onnxruntime-osx-arm64-1.28.1` archive c0wrk already installs
   carries the CoreML execution provider compiled in. There is no
   CoreML-flavored artifact to distribute and no plugin to register — the
   packaging question dissolves, but the *flavor-system* question remains:
   does the updater need a `coreml` flavor, and how does the auto ladder
   express "the hardware rung is the library you already have"?

2. **Windows: the provider exists in no archive c0wrk can verify.** The
   DirectML execution provider (any DirectX 12 adapter — NVIDIA, AMD or
   Intel alike — driven through the D3D12 runtime that is part of the OS
   itself, so unlike CUDA 13 there is **no system runtime dependency**)
   is compiled *into* `onnxruntime.dll` on DirectML builds; there is no
   separate provider plugin to lay beside a CPU library, so a DirectML
   install necessarily REPLACES the CPU library. Every official
   distribution channel for such a Windows build was audited and found
   closed:
   - the official ONNX Runtime Windows release archives (the only thing
     the npmmirror *binary* mirror serves, byte-identically, since the
     microsoft/onnxruntime GitHub release channel was removed) are
     CPU-only in every version;
   - the Microsoft.DirectML NuGet packages — the historical DirectML
     vehicle — stop at 1.24.4, older than the C-API wrapper c0wrk links
     (the NuGet-era artifacts carry C-API wrappers incompatible with the
     pinned wrapper's expectations);
   - the DirectML EP itself moved to "sustained engineering" upstream —
     no new standalone DirectML release archives are produced.
   The one official channel that does carry a DirectML (win32/x64) build
   of the C-API library is the **`onnxruntime-node` npm package**, whose
   `bin/napi-v6/win32/x64/` ships `onnxruntime.dll` plus Microsoft's
   `DirectML.dll`, `dxcompiler.dll` and `dxil.dll`. It has no stable
   1.28.x release, so the harvest rides 1.29.0 — newer than the CPU
   flavor's 1.28.1 (the C API's `GetApi` requests the wrapper's ABI
   version from the newer library, which makes the newer build
   backward-compatible for c0wrk's usage; `onnxruntime_go` v1.29.0
   exports `AppendExecutionProviderDirectML(deviceID)`).

3. **The updater's flavor machinery was single-platform by construction.**
   `flavorFor` short-circuited `goos != "linux" || goarch != "amd64" →
   FlavorCPU`, the asset matrix listed linux/amd64 three times and every
   other platform once, and both places' comments promised that flavors
   diverge only on linux/amd64. A Windows DirectML install updating from
   the CPU archive would silently strip the DirectML libraries — the
   exact silent-downgrade-on-update trap [ADR-046](046-cuda-release-artifact.md)
   was written to eliminate, recreated one platform over.

## Decision

1. **The auto ladder is a per-OS pure function, and each OS carries only
   the rungs it can honor.** `providerLadder(goos)` in
   `core/vectorindex/embedding/embedder.go` returns `coreml` on darwin,
   `directml` on windows, `cuda` → `openvino` on linux, and an empty
   ladder everywhere else (which degrades through the same loud
   no-hardware path). `auto` walks its OS's ladder and falls back to CPU;
   an explicit provider that its OS cannot honor is a hard error at
   embedder creation, into the loud CPU fallback — the portable config is
   loadable everywhere and enforced at runtime, never at config
   validation (config carries no OS scoping).
2. **macOS gets no flavor: the stock library is the CoreML flavor.** The
   `Flavor` enum stays `cpu` | `cuda13` | `openvino` | `directml` — a
   `coreml` value is deliberately NOT added, because flavor identity
   distinguishes *install trees that differ in bytes*, and every macOS
   install carries the same single archive. The darwin rung works on the
   stock install with nothing fetched. CoreML specifics: the append uses
   the wrapper's V2 CoreML entry with the empty options map
   (MLComputeUnits=ALL — ANE, GPU and CPU compute units all eligible);
   the wrapper exposes no device selection, so `device_id` must stay `0`
   (a non-zero id is a hard error at append time, and the settings UI
   normalizes to 0 and pins the control); an explicit `coreml` on a
   non-darwin host is a hard error; the first launch on a model pays
   CoreML's one-time model compilation. CoreML carries no external
   verification probe (no nvidia-smi/xpu-smi analog) — the status payload
   reports the effective provider without a hardware verdict, and
   evidence that the EP runs the model comes from the env-gated
   integration tests (`EMBEDDING_TEST_PROVIDER=coreml`, loud skip on CI).
3. **Windows gets the fourth flavor `directml`, marked by DirectML.dll.**
   The DML build bakes its execution provider into `onnxruntime.dll`
   (there is no provider plugin to dlopen), so the shipped
   `DirectML.dll` beside the binary is the only install-time signal of
   the flavor. `flavorFor` is restructured into per-OS branches:
   linux/amd64 probes the CUDA/OpenVINO markers (CUDA wins when both are
   present — unchanged precedent), windows/amd64 probes `DirectML.dll`,
   everything else reports `cpu`. The fail-closed rule strengthens: the
   empty-exe-path check moves ahead of the platform switch, so an empty
   path or any error resolving or stat-ing the executable degrades to
   `cpu` on every platform, not just linux. A foreign marker (a linux
   library set on windows, all markers on arm64) is invisible to its
   non-owning branch — the platform gate keeps flavor detection honest
   per OS.
4. **Distribution channel: harvest the pinned npm tarball.**
   `make fetch-onnx-directml` (Windows amd64 only; fails closed with no
   download anywhere else, mirroring the arm64-openvino refusal) runs
   `scripts/fetch-onnx-directml.ps1`, which downloads the digest-pinned
   `onnxruntime-node-1.29.0.tgz` from the npmmirror registry mirror and
   SHA256-verifies five digests fail-closed: the tarball plus each of the
   four extracted DLLs. Extraction names the four `bin/napi-v6/win32/x64/`
   DLL members explicitly (tar.exe), so the package's Node.js binding
   (`onnxruntime_binding.node`) never lands on disk. The tarball digest
   was pinned trust-on-first-use with **two-channel provenance**: the
   official npm registry (`registry.npmjs.org`) and the npmmirror download
   verified byte-identical, in the spirit of the removed-GitHub-release
   digest pins in `fetch-onnx.ps1`. npm tarballs attach no digest
   manifests; recomputing all five digests is a documented Makefile
   procedure tied to every `ONNX_DML_VERSION` bump. The install is a
   REPLACING flavor exactly like CUDA: `onnxruntime.dll` is overwritten
   under the same name, and the stamp policy mirrors ADR-045's — the
   script writes `.onnxruntime-directml-version = 1.29.0-directml` AND
   overwrites `.onnxruntime-version` with the same suffixed value, so the
   next `make build`/`make fetch-onnx` deliberately reinstalls the CPU
   flavor (with a message) instead of silently keeping DirectML bytes;
   rerunning `fetch-onnx-directml` after every build restores the flavor.
   The DML and CPU flavors ride different library versions (1.29.0 vs
   1.28.1) by pinning, with the wrapper's ABI-version request as the
   compatibility argument.
5. **The ADR-046 updater machinery extends to windows/amd64 — release
   artifact, same-flavor updates, CI.** The asset matrix lists
   windows/amd64 twice: `c0wrk-desktop-windows-amd64.zip` (CPU) and
   `c0wrk-desktop-windows-amd64-directml.zip` (token
   `windows-amd64-directml`); `SelectAsset`'s exact-first matching with
   anchored tokens keeps either side from ever cross-picking the other's
   archive, and a release without the running flavor's asset stays a hard
   `ErrNoAssetForPlatform`. The release workflow gains a
   `build-windows-directml` job (build → CPU fetch → DirectML fetch →
   embedding models → package, wired into the release job's `needs` —
   seven artifacts total). CI exercises the recipe for real on the
   windows leg (the smoke fetch downloads the actual ~112 MB tarball and
   verifies every digest) and asserts the fail-closed refusal on the
   linux leg on both architectures; the PowerShell fetch scripts are
   syntax-checked as a mandatory step. Flavor switches stay manual
   reinstalls (ADR-046 rule, unchanged), and `supportedPlatforms` keeps
   mirroring the produced artifacts under the matrix-sync test's drift
   guard — extended to the new job, asset and fetch-target mapping.
6. **The embedder contract is provider-uniform.** `directml` joins
   `cuda`/`openvino`/`coreml` on every surface the earlier flavors share:
   load validation and `UpdateVectorIndexSettings` accept it in the same
   closed enum (no OS scoping — the config is portable); an explicit
   request that cannot come up falls back to CPU loudly (WARN +
   `runtime_error` toast `vector_directml_fallback` naming the
   `DirectML.dll`-beside-`onnxruntime.dll` fix hint + requested-vs-
   effective mismatch in every status payload); at the embedding-package
   layer an explicit `directml` stays a hard error. Device semantics:
   `device_id` is the DXGI adapter ordinal (0 = primary display GPU,
   negative values are a hard error per the ONNX Runtime DirectML
   documentation, out-of-range positives fail session creation loudly —
   the CUDA shape). The append disables the memory-pattern optimization
   itself (`SetMemPattern(false)` — a DML EP requirement) so a plain
   request cannot produce options the provider rejects, and a CPU-only
   library fails the append closed right at the provider-API lookup.
   Because the ordinal is a real hardware address rather than a
   resolved-by-the-provider value, `directml` is deliberately NOT a
   device-resolving provider: the settings device picker offers the
   numeric ordinal from the GPU-list probe and never pins it to 0.

## Consequences

**Positive:**

- R10 closes on all three documented OSes: vector-index indexing can ride
  the GPU on macOS (CoreML, zero extra download), Windows (DirectML, any
  DX12 adapter, no system runtime to install) and Linux (CUDA/OpenVINO)
  under one uniform config/observability/fallback contract.
- The Windows silent-downgrade trap is eliminated by construction: a
  directml tree updates only from the directml archive, a CPU tree never
  cross-picks the directml archive, and a missing flavor asset is a
  visible error.
- The distribution channel needs no upstream change and no ORT fork: the
  harvest rides an official npm package with two-channel digest
  provenance, and the wrapper's ABI-version mechanism absorbs the 1.29.0
  library under a 1.28.1-era wrapper discipline.
- The flavor system gains its second divergent platform with zero new
  updater concepts — per-OS marker branches, the same fail-closed
  defaults, the same asset-selection rules and the same matrix-sync drift
  guard.

**Negative:**

- The DirectML flavor rides a library version (1.29.0) different from the
  CPU/CUDA/OpenVINO flavors (1.28.1) — a coordinated bump must update
  `ONNX_DML_VERSION`, five digests, and the stamp value, and revalidate
  on real Windows hardware; there is no compatible-range logic to lean
  on.
- npm tarballs attach no digest manifests, so the five pins are
  trust-on-first-use; the two-channel byte-identity check is the only
  independent corroboration, and it must be repeated on every bump.
- No digest verification covers the *running* Windows install: the
  marker-based flavor detection trusts file presence, not bytes (the same
  posture as every other flavor).
- The DirectML GPU session remains unvalidated on real hardware inside
  this work — CI verifies the fetch recipe and the pure logic; the
  real-adapter session, the WARP software adapter, and the
  Win32_VideoController-ordinal-vs-DXGI-ordinal correspondence are
  deferred manual validations tracked in the feats-paritization roadmap.
- The packaging matrix stays hand-synced in one more place per flavor
  (release.yml job, `supportedPlatforms`, README/CONTRIBUTING tables) —
  the code-checked matrix test is the drift guard, not a compile error.
  Resetting a DirectML install back to CPU needs no extra cleanup:
  `clean-onnx` (Makefile and build.ps1 alike) removes the flavor-only
  DirectML libraries, stamp and cache.

## Alternatives Considered

- **A `coreml` flavor value in the updater enum.** Rejected: flavor
  identity distinguishes install trees that differ in bytes; every macOS
  install carries the same stock archive (the EP is compiled in), so a
  `coreml` flavor would be a constant that never changes asset selection
  and would make the macOS matrix row a lie. The T0.1 spike verdict —
  no flavor, single macOS archive — is recorded in
  [updates.md](../domains/updates.md) and `core/updater/flavor.go`.
- **NuGet DirectML packages as the channel.** Rejected: they stop at
  1.24.4, whose C-API wrapper generation predates and is incompatible
  with the wrapper c0wrk links; a channel c0wrk cannot actually consume
  is not a channel.
- **A dev-snapshot build of ONNX Runtime 1.28.0 with DirectML.**
  Rejected: provenance — an unreleased snapshot has no official
  publication channel to pin digests against, which would fork the
  supply-chain posture (pinned, fail-closed, re-derivable provenance)
  every other flavor upholds.
- **Defer the release artifact (local recipe only).** Rejected: a
  Windows user who hand-installs the flavor would silently lose it on
  the first in-app update — the exact ADR-046 trap, one platform over;
  R10-Windows parity would exist only for source builders.
- **A CUDA flavor for Windows.** Rejected as out of plan: DirectML
  already covers any DX12 adapter including NVIDIA ones, so a Windows
  CUDA distribution would double the artifact matrix for hardware the
  contract already serves; it stays a stretch decision if a real
  workload ever needs it.
- **Runtime download of the DirectML DLLs by the app.** Rejected for the
  reasons ADR-046/ADR-089 rejected runtime GPU downloads: it forks the
  pinned-digest posture into a second, weaker channel and adds a network
  dependency at first GPU use. Build-time packaging belongs next to the
  other ONNX flavors.

## Related

- [ADR-045](045-gpu-embedding-provider.md) — the provider-selection,
  loud-fallback, locked-thread and stamp-policy decisions this ADR extends
  to CoreML and DirectML; ADR-045 stands unchanged.
- [ADR-046](046-cuda-release-artifact.md) — the flavor-aware updater and
  release matrix this ADR widens to windows/amd64 (the flavor system's
  second divergent platform).
- [ADR-089](089-openvino-embedding-flavor.md) — the plugin-EP route and
  additive-install contrast: OpenVINO layers over the CPU base, while
  DirectML replaces it like CUDA does.
- [domains/workspace.md](../domains/workspace.md) — Embedding Execution
  Provider section (per-OS ladder, DirectML provider semantics, GPU-list
  probe, settings surface).
- [domains/updates.md](../domains/updates.md) — the flavor enum, marker
  detection rules, and the seven-artifact platform matrix.

.PHONY: build build-gpu test test-go test-stress bench-startup lint fmt-check vulncheck dev-desktop dev-frontend bump fetch-onnx fetch-onnx-gpu fetch-onnx-openvino fetch-onnx-directml fetch-embedding-model clean-onnx clean frontend-deps

# govulncheck version pinned for reproducible vulnerability scans (CI runs the
# same `make vulncheck` command; upgrade deliberately, both repos in lockstep).
GOVULNCHECK_VERSION := v1.7.0

# ONNX Runtime version, fetched from the npmmirror binary mirror of the
# official release archives (https://registry.npmmirror.com/-/binary/onnxruntime,
# the npm ecosystem's binary host operated by cnpm). History: these artifacts
# were originally pinned from microsoft/onnxruntime GitHub releases; that
# repository (and every release asset URL on it) was removed from GitHub on
# 2026-11-17, but the mirror still carries the same release archives —
# including 1.28.1 (the last version GitHub published, which NuGet never
# received) and every platform build, Windows and macOS included, from a
# registry the frontend toolchain needs anyway. Every artifact below was
# re-downloaded from the mirror and verified byte-identical (SHA256) to the
# GitHub-era pins recorded in this file's git history, so the pins carry
# provenance from both channels.
ONNX_VERSION := 1.28.1

# Detect OS and architecture
UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)

# Platform-specific configuration, together with the pinned SHA256 digests of
# the downloaded release archive (ONNX_SHA256) and of the shared library
# extracted from it (ONNX_LIB_SHA256 — the artifact cached in
# $(ONNX_CACHE_DIR)).
#
# No checksum files are attached to the release archives (true on the removed
# GitHub releases and on the mirror alike), so the digests are pinned
# trust-on-first-use — originally from GitHub releases, re-verified
# byte-identical against a fresh mirror download. When bumping ONNX_VERSION,
# recompute and update every digest below (see also scripts/fetch-onnx.ps1,
# which carries the win-x64 digests):
#   curl -LO <ONNX_URL> && shasum -a 256 <archive>
#   tar -xzf <archive> && shasum -a 256 <archive-top>/lib/<lib name>
ifeq ($(UNAME_S),Darwin)
	ifeq ($(UNAME_M),arm64)
		ONNX_ARCHIVE := onnxruntime-osx-arm64-$(ONNX_VERSION).tgz
		ONNX_LIB_NAME := libonnxruntime.$(ONNX_VERSION).dylib
		ONNX_SHA256 := 18c853e5c5deba90e244e1b953a65121f23747ba2c04e6743885caa6ce1ea12f
		ONNX_LIB_SHA256 := a3504a59b3178c40a972772730a27eda06bf447fb6d4f26c88bf5df81746a167
	else
		# onnxruntime publishes no Intel-only macOS archive (the v1.28.1 mirror
		# listing carries only osx-arm64, matching the removed GitHub releases
		# whose osx-x86_64 asset never existed). No digest can be pinned for a
		# nonexistent asset, so verification fails closed with a clear message
		# instead of installing an unverified file.
		ONNX_ARCHIVE := onnxruntime-osx-x86_64-$(ONNX_VERSION).tgz
		ONNX_LIB_NAME := libonnxruntime.$(ONNX_VERSION).dylib
		ONNX_SHA256 :=
		ONNX_LIB_SHA256 :=
	endif
	ONNX_LIB_OUT := libonnxruntime.dylib
else ifeq ($(UNAME_S),Linux)
	ifeq ($(UNAME_M),aarch64)
		ONNX_ARCHIVE := onnxruntime-linux-aarch64-$(ONNX_VERSION).tgz
		ONNX_SHA256 := 53bab9a5c6ae198b7be75663b780c64caa388d30257fac458c71fbff0a82e98e
		ONNX_LIB_SHA256 := 0ce5f75809ba44fdc766b64edf8961014f0ab7ea3686b1be466a61f1474918ac
	else
		ONNX_ARCHIVE := onnxruntime-linux-x64-$(ONNX_VERSION).tgz
		ONNX_SHA256 := 2529aef968d0ad0603365054bc46ebefa7f0fe3bc12f28c5f729c99ddffe2a81
		ONNX_LIB_SHA256 := e38d2cec3d582c41786bdd428865fc017145599666cb7c82410e52496e7e066d
	endif
	ONNX_LIB_NAME := libonnxruntime.so.$(ONNX_VERSION)
	ONNX_LIB_OUT := libonnxruntime.so
else
	# Windows (assumed via wails build): digests are passed to
	# scripts/fetch-onnx.ps1, which performs the verification with Get-FileHash.
	ONNX_ARCHIVE := onnxruntime-win-x64-$(ONNX_VERSION).zip
	ONNX_LIB_NAME := onnxruntime.dll
	ONNX_SHA256 := e46ac7652def5da0e5223372be21185ffff553e0419459f66e0114d460c38162
	ONNX_LIB_SHA256 := ab48e807eb96ad3d399c72e5f67dd93fe9c8b452e051fbf27f72d546e1882f4a
	ONNX_LIB_OUT := onnxruntime.dll
endif

# Go build tags for Wails (Linux requires webkit2_41 for Ubuntu 24.04+)
ifeq ($(UNAME_S),Linux)
	WAILS_TAGS := -tags webkit2_41
else
	WAILS_TAGS :=
endif

# Mid-cycle cross-repo development (ADR-031, as amended by ADR-142 for the
# engine fork): a gitignored go.work at the repo root routes fl1nt imports to
# the local ../fl1nt checkout. `wails build` / `wails dev` run `go mod tidy`
# before generating bindings, and tidy IGNORES the workspace — it would try
# to resolve packages that exist only in the unpublished fl1nt tree from the
# module proxy and fail the build. While go.work exists, skip the tidy step
# (wails -m); workspace resolution covers the actual compile. Release flow
# (no go.work, fl1nt pinned in go.mod) keeps the default tidy behavior, and
# CI (no go.work) is unaffected.
WAILS_MOD_FLAG := $(if $(wildcard go.work),-m,)

# Application icon staged for `wails build`. Wails always reads the app icon
# from build/appicon.png regardless of the target platform (the build packager's
# buildassets.ReadFile hard-codes that name), so a platform-specific icon must be
# swapped into that exact path for the duration of the build.
#
# Only macOS uses a variant: build/appicon-macos.{svg,png} is the same artwork on
# an opaque solid #1d2025 background, matching the platform's opaque-icon look.
# Windows builds the tracked transparent build/appicon.png directly (`wails build`
# without this Makefile), and Linux is not Darwin, so both keep the transparent
# icon. WAILS_APPICON_STAGE is the shell preamble prepended to the macOS
# `wails build` invocation and is empty elsewhere. It backs the transparent icon
# up to a temp file, overwrites build/appicon.png with the macOS variant, then
# restores the original on shell exit (success or failure) via a trap, so the
# tracked file is never left modified. `set -e` makes a missing variant fail the
# build closed instead of silently shipping the transparent icon. The leading `@`
# keeps the noisy staged command out of the log; the echo announces the variant.
ifeq ($(UNAME_S),Darwin)
	WAILS_WRAPPER := python3 scripts/wails-darwin.py
	WAILS_APPICON_STAGE := @set -e; echo "==> Staging macOS app icon (opaque \#1d2025 background)"; bak=$$(mktemp); cp build/appicon.png "$$bak"; trap 'cp "$$bak" build/appicon.png; rm -f "$$bak"' EXIT; cp build/appicon-macos.png build/appicon.png;
else
	WAILS_APPICON_STAGE :=
endif

# Platform-specific output directories
ifeq ($(UNAME_S),Darwin)
	APP_BUNDLE_DIR := build/bin/c0wrk-desktop.app/Contents/MacOS
	APP_MODELS_DIR := build/bin/c0wrk-desktop.app/Contents/Resources/models
else ifeq ($(UNAME_S),Linux)
	APP_BUNDLE_DIR := build/bin
	APP_MODELS_DIR := build/bin/models
else
	APP_BUNDLE_DIR := build/bin
	APP_MODELS_DIR := build/bin/models
endif

# Versioned mirror URL. The mirror serves the original release archives
# verbatim (verified byte-identical to the GitHub-era pins in this file's git
# history) but attaches no digest manifest — hence the TOFU pins above. The
# pins are per version, so a mirror-side rewrite cannot slip past
# verification: it fails the build loudly.
ONNX_URL := https://registry.npmmirror.com/-/binary/onnxruntime/v$(ONNX_VERSION)/$(ONNX_ARCHIVE)
# Top-level directory inside the extracted archive (the tar extraction root).
# For the Windows .zip the same name is derived inside scripts/fetch-onnx.ps1.
ONNX_DIR := $(ONNX_ARCHIVE:.tgz=)
# Cache directory for downloaded ONNX library
ONNX_CACHE_DIR := .cache
# Version stamp written next to the installed library. Guards against a stale
# library surviving an ONNX_VERSION bump: the "already installed" short-circuit
# compares this stamp against ONNX_VERSION and refreshes the library on
# mismatch. Mirror the same mechanism in scripts/fetch-onnx.ps1 (Windows).
ONNX_STAMP := $(APP_BUNDLE_DIR)/.onnxruntime-version

# --- ONNX Runtime GPU flavor (CUDA 13, Linux x64 only) ---------------------------
# Opt-in GPU variant of the same ONNX_VERSION, installed ONLY by the explicit
# `make fetch-onnx-gpu` target — never by `make build`, which always installs
# the CPU flavor above. Recommended order:
#   make build && make fetch-onnx-gpu
# (build installs CPU first, then the GPU target swaps the main library).
#
# Stamp policy, deliberately asymmetric (see docs/cuda-embedding-research.md,
# "The version stamp trap"): the GPU build's libonnxruntime.so REPLACES the
# CPU one under the same file name, so fetch-onnx-gpu writes its own stamp
# (ONNX_GPU_STAMP) AND overwrites the CPU stamp (ONNX_STAMP) with the same
# suffixed value. The next `make build`/`make fetch-onnx` therefore sees a
# stamp mismatch and DELIBERATELY reinstalls the CPU flavor (with a message)
# instead of silently keeping the GPU libraries. Consequence: rerun
# `make fetch-onnx-gpu` after every `make build` to keep the GPU flavor.
#
# Digests pinned trust-on-first-use exactly like the CPU ones above; on an
# ONNX_VERSION bump recompute all four, ALWAYS from the archive of this exact
# ONNX_VERSION (recomputing the library digests from a neighboring version's
# gpu_cuda13 archive — 1.28.0 instead of 1.28.1 happened on 2026-11-18 —
# yields honest-looking digests of the wrong artifact; providers_shared.so is
# byte-identical across those two versions, so only some pins visibly break,
# which makes the mistake easy to miss):
#   curl -LO <ONNX_GPU_URL> && shasum -a 256 <archive>
#   tar -xzf <archive> && shasum -a 256 <archive-top>/lib/{libonnxruntime.so,libonnxruntime_providers_cuda.so,libonnxruntime_providers_shared.so}
# Windows is out of scope: scripts/fetch-onnx.ps1 keeps fetching the CPU build.
#
# Distribution channel (decided 2026-11-18, supersedes both the removed GitHub
# release channel and the NuGet interlude): the archive below,
# onnxruntime-linux-x64-gpu_cuda13-<version>.tgz, comes from the same npmmirror
# mirror the CPU flavor rides and is the very artifact the removed GitHub
# repository used to publish under this name — digest-verified byte-identical
# to the GitHub-era pin in this file's git history. It is a CUDA-13 build
# (the shipped libonnxruntime_providers_cuda.so carries the CUDA 13 sonames
# libcudart.so.13, libcublas.so.13, libcublasLt.so.13, libcurand.so.10 — the
# CUDA 12 names in its strings are dlopen probes, not link requirements), so
# the host driver stack documented in README/config.example.yaml is unchanged,
# the release archive stays c0wrk-desktop-linux-amd64-cuda13.tar.gz, and the
# in-app updater's flavor matching is untouched. The archive additionally
# bundles libonnxruntime_providers_tensorrt.so, which is deliberately NOT
# installed: the TensorRT EP needs a host TensorRT stack c0wrk does not pin,
# and this flavor's contract is exactly the three libraries below.
ONNX_GPU_ARCHIVE := onnxruntime-linux-x64-gpu_cuda13-$(ONNX_VERSION).tgz
ONNX_GPU_URL := https://registry.npmmirror.com/-/binary/onnxruntime/v$(ONNX_VERSION)/$(ONNX_GPU_ARCHIVE)
ONNX_GPU_DIR := $(ONNX_GPU_ARCHIVE:.tgz=)
ONNX_GPU_ARCHIVE_SHA256 := 9ed39480d57f2d39e84a8b50d243c9a063a786b454195bb08eeac2dcbdfb9a01
ONNX_GPU_CACHE_DIR := $(ONNX_CACHE_DIR)/onnx-gpu
ONNX_GPU_STAMP_VALUE := $(ONNX_VERSION)-gpu-cuda13
ONNX_GPU_STAMP := $(APP_BUNDLE_DIR)/.onnxruntime-gpu-version
ONNX_GPU_LIB := libonnxruntime.so
ONNX_GPU_CUDA_LIB := libonnxruntime_providers_cuda.so
ONNX_GPU_SHARED_LIB := libonnxruntime_providers_shared.so
ONNX_GPU_LIB_SHA256 := 4680895afc920629c16fd4aea9d04e1b40cf6d66cbb1495dead4953de9377e6c
ONNX_GPU_CUDA_LIB_SHA256 := a3a9e9d3d99b8292e9a472176367fd5e03a0dfd07762150f2a8a6c93bdd97e31
ONNX_GPU_SHARED_LIB_SHA256 := c6a12593396095f5670160e284c35d1700b7708cf3037b7042e2a5200ccae772

# --- ONNX Runtime OpenVINO EP flavor (Intel GPU/NPU/CPU, Linux x64 only) ---------
# Second opt-in flavor, installed ONLY by the explicit `make fetch-onnx-openvino`
# target — never by `make build`. Unlike the CUDA flavor it does NOT replace
# libonnxruntime.so: the OpenVINO execution-provider plugin is registered into
# the stock CPU runtime at run time (RegisterExecutionProviderLibrary), so the
# flavor is CPU ONNX Runtime PLUS an additive stack of OpenVINO/TBB libraries.
# Recommended order:
#   make build && make fetch-onnx-openvino
#
# The stack is harvested from the official `onnxruntime-ep-openvino` PyPI wheel
# (Intel's release vehicle for the plugin): the wheel is downloaded as a whole,
# digest-verified fail-closed, and its shared libraries are extracted flat next
# to the executable — the exact layout the step-A spike validated on Arrow Lake
# iGPU (Arc Pro, Xe2). No Python runtime is involved: the wheel is used purely
# as a digest-pinned transport container for the libraries. The wheel bundles
# the full OpenVINO runtime (libopenvino.so.2641, ONNX frontend/IR frontends,
# CPU/GPU/NPU device plugins), TBB and hwloc — one pinned digest governs all of
# them, and unzip's CRC check guards the extraction itself. The plugin library
# (the file ONNX Runtime actually loads) additionally carries its own pinned
# digest, verified after extraction, mirroring ONNX_LIB_SHA256's role above.
# cache.json (an OpenVINO kernel-JIT cache, optional) and the Python package
# files are not installed.
#
# Digests are pinned trust-on-first-use from the PyPI JSON API's declared
# sha256 for the exact wheel file, cross-verified against a fresh download.
# When bumping ONNX_OV_WHEEL_VERSION (or ONNX_VERSION, which the plugin must
# stay ABI-compatible with), recompute both digests:
#   curl -LO <ONNX_OV_WHEEL_URL> && shasum -a 256 <wheel>
#   unzip -j <wheel> 'onnxruntime_ep_openvino/*.so*' -d /tmp/ov && shasum -a 256 /tmp/ov/$(ONNX_OV_PLUGIN_LIB)
# and re-run the integration smoke on real hardware before shipping.
#
# Stamp policy: the OpenVINO flavor is compatible with the CPU flavor's state
# (same libonnxruntime.so, additive libraries), so this target leaves the CPU
# stamp (ONNX_STAMP) untouched and `make build` keeps working over an OpenVINO
# install. It is MUTUALLY EXCLUSIVE with the CUDA flavor, and the stamps
# enforce both directions: this target refuses to run over a CUDA install
# (providers_cuda.so present or GPU stamp matching — the CPU wrapper it would
# lay down must never land on top of a GPU install), and fetch-onnx-gpu
# refuses over an OpenVINO install (the GPU main library would replace the
# CPU base the plugin stack is validated against, while the updater — reading
# the CUDA marker — would hand out CUDA archives that drop the plugin).
# Reset to CPU via `make clean-onnx && make build` before switching flavors.
# Windows/macOS/arm64 are out of scope: the pinned wheel is manylinux x86_64.
ONNX_OV_WHEEL_VERSION := 1.8.0
ONNX_OV_WHEEL := onnxruntime_ep_openvino-$(ONNX_OV_WHEEL_VERSION)-py3-none-manylinux_2_28_x86_64.whl
ONNX_OV_WHEEL_URL := https://files.pythonhosted.org/packages/75/de/1d07df4f71e3505d9ca725b173a746138d0939053fd0ddfed09b2173b5a1/$(ONNX_OV_WHEEL)
ONNX_OV_WHEEL_SHA256 := aaa9544cbfd5d52478967760bc981107850cc8f96ab280d9393ba28d249d802b
ONNX_OV_PLUGIN_LIB := libonnxruntime_providers_openvino_plugin.so
ONNX_OV_PLUGIN_SHA256 := 5496e9ef68b22d20e98d6bba7e92c9b6b8bfd58aab1a6a368da3401ee737f562
ONNX_OV_CACHE_DIR := $(ONNX_CACHE_DIR)/onnx-openvino
ONNX_OV_CACHE_STAMP := $(ONNX_OV_CACHE_DIR)/.openvino-wheel-version
ONNX_OV_STAMP_VALUE := $(ONNX_VERSION)-openvino-ep$(ONNX_OV_WHEEL_VERSION)
ONNX_OV_STAMP := $(APP_BUNDLE_DIR)/.onnxruntime-openvino-version

# --- ONNX Runtime DirectML EP flavor (Windows amd64 only) ------------------------
# Third opt-in flavor, installed ONLY by the explicit `make
# fetch-onnx-directml` target — never by `make build`, which always installs
# the CPU flavor above. The DirectML execution provider is compiled INTO
# onnxruntime.dll itself (no separate provider plugin library exists), so the
# main library is replaced, and Microsoft's DirectML.dll beside the binary is
# the flavor's install-tree marker (core/updater flavor detection).
#
# Distribution channel: the onnxruntime-node npm package tarball from the
# npmmirror registry mirror — the only official channel carrying a DirectML
# (win32/x64) build of the C-API library. The NuGet DirectML packages stop at
# 1.24.4 (older than the C-API wrapper c0wrk links), the npmmirror *binary*
# mirror carries no DirectML release archive in any version, and
# onnxruntime-node has no stable 1.28.x release, so this flavor deliberately
# rides its own ONNX_DML_VERSION instead of ONNX_VERSION: the C API wrapper
# is backward-compatible with the newer library (GetApi requests the
# wrapper's ABI version from the newer library). scripts/fetch-onnx-directml.ps1
# documents the same story for the Windows side.
#
# Digests pinned trust-on-first-use exactly like the CPU/CUDA/OpenVINO ones
# above; recompute all of them when bumping ONNX_DML_VERSION, ALWAYS from the
# tarball of this exact version:
#   curl -LO <ONNX_DML_URL> && shasum -a 256 <tarball>
#   tar -xzf <tarball> && shasum -a 256 <tarball-root>/bin/napi-v6/win32/x64/{onnxruntime.dll,DirectML.dll,dxcompiler.dll,dxil.dll}
# The tarball digest was verified byte-identical against BOTH the official
# npm registry (registry.npmjs.org) and the npmmirror download. The
# package's onnxruntime_binding.node (Node.js NAPI binding) is NOT installed.
#
# Stamp policy, mirroring the CUDA flavor (see the ONNX_GPU_* comment): the
# DML build REPLACES the CPU onnxruntime.dll under the same file name, so
# fetch-onnx-directml writes its own stamp (ONNX_DML_STAMP) AND overwrites
# the CPU stamp (ONNX_STAMP) with the suffixed value. The next `make
# build`/`make fetch-onnx` therefore sees a stamp mismatch and DELIBERATELY
# reinstalls the CPU flavor (with a message) instead of silently keeping the
# DirectML libraries — and that CPU reinstall also removes the flavor-only
# DLLs and the DML stamp (the CPU-side twin of this overwrite, mirroring the
# clean-onnx targets; fetch-onnx-directml's own "already installed"
# short-circuit additionally requires the CPU stamp to carry the suffixed
# value, so a CPU reinstall can never leave the tree misclassified as
# directml). Consequence: rerun `make fetch-onnx-directml` after
# every `make build` to keep the DirectML flavor.
#
# Windows amd64 only — fail-closed elsewhere: no download, no partial install.
ONNX_DML_VERSION := 1.29.0
ONNX_DML_TARBALL := onnxruntime-node-$(ONNX_DML_VERSION).tgz
ONNX_DML_URL := https://registry.npmmirror.com/onnxruntime-node/-/$(ONNX_DML_TARBALL)
ONNX_DML_TARBALL_SHA256 := cfdfb45ec4044b1fdca43e5d2e180fb6817e649ff8ad1e0dfc90e18e51b67037
ONNX_DML_CACHE_DIR := $(ONNX_CACHE_DIR)/onnx-directml
ONNX_DML_STAMP_VALUE := $(ONNX_DML_VERSION)-directml
ONNX_DML_STAMP := $(APP_BUNDLE_DIR)/.onnxruntime-directml-version
ONNX_DML_ORT_SHA256 := 5e289b5494cc338d62806f2d24c24aa7cc09a00bbab0404d9169487a45e0053a
ONNX_DML_DIRECTML_SHA256 := b3cd9ac57e096f4d91eacbae212e538ced46d74e7002630408d7e48a1eeca904
ONNX_DML_DXCOMPILER_SHA256 := fdfcaa6a935d1cfe06d17c3dfdbb82613d9fbb3f6422db816392574020769e65
ONNX_DML_DXIL_SHA256 := c3845dfe2bd0af980ca12a33b364e13b4240582280167341e2a35d8fe5dee7a7

# Embedding model configuration
MODELS_CACHE_DIR := .cache/models
EMBEDDING_MODEL_URL := https://huggingface.co/jinaai/jina-embeddings-v2-small-en/resolve/main/model.onnx
EMBEDDING_TOKENIZER_URL := https://huggingface.co/jinaai/jina-embeddings-v2-small-en/resolve/main/tokenizer.json
EMBEDDING_MODEL_NAME := jina-v2-small.onnx
EMBEDDING_TOKENIZER_NAME := jina-v2-small-tokenizer.json
# Pinned SHA256 digests of the downloaded files.
# EMBEDDING_MODEL_SHA256 is the official Hugging Face LFS oid, taken from the
# repository's LFS pointer file
# (https://huggingface.co/jinaai/jina-embeddings-v2-small-en/raw/main/model.onnx).
# tokenizer.json is stored as a plain git blob (no LFS oid), so its digest is
# trust-on-first-use, pinned from a fresh download. Mirror both values in
# scripts/fetch-embedding-model.ps1 (used on Windows). On a version/model bump,
# recompute: curl -L <url> | shasum -a 256 (the model digest must equal the
# `oid sha256:` line of the raw pointer file).
EMBEDDING_MODEL_SHA256 := 974fdefe71fc9889258f569132b35acae6278874c8d09dbdf7806d23ad0b4497
EMBEDDING_TOKENIZER_SHA256 := e9f999ac74497843ed9f4303246a8f43d9f100ee8aab8e133667903f447ceb48

# --- SHA256 verification (fail-closed) -------------------------------------------
# sha256sum is standard on Linux; macOS ships the Perl shasum instead. Override
# with `make SHASUM=...` on exotic setups. If neither tool exists the digest
# comes back empty and never matches — verification fails closed.
SHASUM ?= $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")

# unzip extracts the OpenVINO EP wheel (fetch-onnx-openvino): a wheel is a zip
# container, and the flavor harvests its shared libraries rather than importing
# anything as Python. Fail-closed like SHASUM: an empty value never matches and
# the recipe aborts with a clear message instead of silently skipping the
# extraction.
UNZIP ?= $(shell command -v unzip >/dev/null 2>&1 && echo unzip || echo "")

# Compares the digest of file $(1) against expected hex digest $(2). On mismatch
# (including an unset/empty $(2)) it prints an error, removes the bad file and
# aborts the whole recipe with a non-zero exit — nothing unverified is ever
# installed. Must stay a single shell line: the recipe lines it is expanded into
# run in one shell, and the inner `exit 1` has to terminate that shell.
define verify_sha256
sha_actual=$$($(SHASUM) "$(1)" | awk '{print $$1}'); \
if [ "$$sha_actual" != "$(2)" ]; then \
	echo "ERROR: SHA256 mismatch for $(1)" >&2; \
	echo "  expected: $(2)" >&2; \
	echo "  actual:   $$sha_actual" >&2; \
	if [ -z "$(2)" ]; then echo "  (no digest pinned for this platform/asset - refusing unverified install)" >&2; fi; \
	rm -f "$(1)"; \
	exit 1; \
fi; \
echo "SHA256 verified: $(1)"
endef

# Installs the OpenVINO EP stack from an already digest-verified wheel: extracts
# the shared libraries and the license note flat into a temp dir, re-verifies
# the plugin library against its own pinned digest (the file ONNX Runtime loads
# at registration time), copies everything next to the executable and writes the
# flavor stamp. Parameter $(1) = path to the verified .whl. Every state-changing
# command carries `|| exit 1` so a partial extraction can never be stamped as
# installed. Must stay a single shell line: the recipe lines it is expanded
# into run in one shell, and the inner `exit 1` has to terminate that shell.
define install_openvino_from_wheel
ov_tmp=$$(mktemp -d); \
$(UNZIP) -o -j "$(1)" 'onnxruntime_ep_openvino/*.so*' 'onnxruntime_ep_openvino/third-party-programs.txt' -d "$$ov_tmp" >/dev/null || exit 1; \
$(call verify_sha256,$$ov_tmp/$(ONNX_OV_PLUGIN_LIB),$(ONNX_OV_PLUGIN_SHA256)); \
cp "$$ov_tmp"/*.so* "$(APP_BUNDLE_DIR)/" || exit 1; \
mv "$$ov_tmp/third-party-programs.txt" "$(APP_BUNDLE_DIR)/openvino-third-party-programs.txt" || exit 1; \
rm -rf "$$ov_tmp"; \
echo "$(ONNX_OV_STAMP_VALUE)" > $(ONNX_OV_STAMP) || exit 1; \
echo "ONNX Runtime OpenVINO EP libraries installed to $(APP_BUNDLE_DIR)"
endef

# --- Build-time version metadata -------------------------------------------------
# Injected into the binary via linker flags (-X). Each variable honours an
# explicit env/override (e.g. `VERSION=v1.0.0 make build`); otherwise it falls
# back to a git-derived value, then to a safe default when git is unavailable.
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GITCOMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILDDATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION_LDFLAGS := -X github.com/v0lka/c0wrk/core/version.Version=$(VERSION) -X github.com/v0lka/c0wrk/core/version.GitCommit=$(GITCOMMIT) -X github.com/v0lka/c0wrk/core/version.BuildDate=$(BUILDDATE)

# Install frontend dependencies
frontend-deps:
	cd frontend && npm install

build: frontend-deps
	$(WAILS_APPICON_STAGE)$(WAILS_WRAPPER) wails build $(WAILS_MOD_FLAG) $(WAILS_TAGS) -ldflags "$(VERSION_LDFLAGS)"
	$(MAKE) fetch-onnx
	$(MAKE) fetch-embedding-model

# GPU (CUDA 13) flavor of `build`: identical steps, except the ONNX Runtime
# fetch installs the GPU libraries (fetch-onnx-gpu) instead of the CPU ones.
# Order matters: wails build runs first, then the GPU fetch REPLACES the CPU
# flavor per the stamp policy above (make build alone would reinstall the CPU
# flavor on a stamp mismatch). Linux x64 only — fetch-onnx-gpu fails closed
# elsewhere, so this target does too.
build-gpu: frontend-deps
	$(WAILS_APPICON_STAGE)$(WAILS_WRAPPER) wails build $(WAILS_MOD_FLAG) $(WAILS_TAGS) -ldflags "$(VERSION_LDFLAGS)"
	$(MAKE) fetch-onnx-gpu
	$(MAKE) fetch-embedding-model

test: test-go
	cd frontend && npm test

# Controlled/default coverage, including real HTTP/PTY/SQLite integration.
# Raw `go test ./...` still includes stress; only these explicit drivers split it.
test-go:
	go test -count=1 -v -skip '^TestStress' ./...

# Fixed repetitions, not retries-to-green. The runner reports and requires
# every category member to run/pass 20 times; any skip/failure/missing test fails.
test-stress:
	go run ./internal/teststress

# Explicit startup performance check. It is intentionally not part of `test`
# or CI's `go test ./...`: benchmark wall-clock metrics depend on host load.
# Compare ns/op and allocs/op across controlled runs to detect regressions.
bench-startup:
	go test ./desktop -run '^$$' -bench '^BenchmarkStartupCriticalPath$$' -benchmem

lint: fmt-check
	golangci-lint run
	cd frontend && npm run lint

# Go dependency vulnerability gate: fails when a vulnerability from the
# official Go vulnerability database is reachable from this module's code.
# Uses the same pinned govulncheck version as the CI `security` job, so local
# and CI results are identical. Requires network access to fetch vuln.go.dev.
#
# The gate is internal/vulncheck rather than govulncheck directly: govulncheck
# has no ignore flag, so an advisory that is unreachable by construction in this
# build is carried as a REVIEWED, DATED entry in
# internal/vulncheck/allowlist.json. The wrapper is fail-closed in every
# direction — an unmatched finding, an EXPIRED entry and an entry that no longer
# matches any finding all fail the run, so an exception can never become a
# permanent or silent waiver.
# Windows (no make): go run ./internal/vulncheck -govulncheck-version v1.7.0
vulncheck:
	go run ./internal/vulncheck -govulncheck-version $(GOVULNCHECK_VERSION)

# golangci-lint's `run` mode skips the formatters section (gofumpt is enabled
# under linters.formatters but only executes via `golangci-lint fmt`), so
# gofmt violations would otherwise pass `make lint` silently. This check
# fails on any file that gofmt would rewrite. Every Go file in the module is
# covered: the package dirs plus the root main.go and internal/.
fmt-check:
	@unformatted=$$(gofmt -l main.go internal core backend desktop 2>/dev/null); \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt violations (run gofmt -w on these files):"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

# Full desktop hot-reload loop: builds and runs the Wails app with the live
# frontend dev server attached. WAILS_TAGS is required on Linux — without
# `-tags webkit2_41` the cgo build fails against webkit2gtk-4.0 (absent on
# Ubuntu 24.04+ and Arch) and `wails dev` does NOT exit: it prints the build
# error, keeps the Vite watcher alive and waits for a file change, so the
# session looks healthy while no window ever appears.
dev-desktop:
	$(WAILS_WRAPPER) wails dev $(WAILS_MOD_FLAG) $(WAILS_TAGS)

# Frontend-only Vite server. No Go, no window: `window.runtime`/`window.go`
# are absent, so the UI stays on the startup splash (backend:ready never
# arrives and the listProjects safety-net RPC throws into a silent catch).
# Useful for markup and HMR work, not for anything that calls into Go.
dev-frontend:
	cd frontend && npm run dev

# Download and extract ONNX Runtime library next to the executable.
# Darwin/Linux: bash recipe below. Windows: delegate to scripts/fetch-onnx.ps1
# (uses Expand-Archive; no /tmp, tar, or unzip on the path).
# Every artifact is SHA256-verified before use, fail-closed: a mismatch removes
# the bad file and aborts with a non-zero exit. This covers the downloaded
# archive, the library extracted from it, and the cached copy. The installed
# copy is byte-identical to the cache and is NEVER rewritten in place: an
# install_name_tool-style edit modifies the signed Mach-O after signing and
# invalidates its embedded code signature, so macOS SIGKILLs the process at
# dlopen (CODESIGNING Invalid Page). The library is dlopened by absolute path
# (desktop/startup.go resolveONNXLibPath), so its LC_ID_DYLIB install name is
# never consulted. The installed copy is guarded by a version stamp: an
# ONNX_VERSION bump replaces the stale installed library instead of skipping on
# "already exists".
#
# CPU/GPU stamp policy (see docs/cuda-embedding-research.md): `make
# fetch-onnx-gpu` installs the GPU flavor and overwrites this stamp with a
# "-gpu-cuda13" suffixed value, so the short-circuit below NEVER keeps GPU
# libraries by accident — the stamp mismatch makes this target deliberately
# reinstall the CPU flavor (echoed below). Rerun `make fetch-onnx-gpu` after
# every `make build` to keep the GPU flavor.
ifneq ($(filter $(UNAME_S),Darwin Linux),)
fetch-onnx:
	@mkdir -p $(APP_BUNDLE_DIR); \
	if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT)" ] && [ "$$(cat "$(ONNX_STAMP)" 2>/dev/null)" = "$(ONNX_VERSION)" ]; then \
		echo "ONNX Runtime $(ONNX_VERSION) already installed at $(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT)"; \
	else \
		if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT)" ]; then \
			echo "NOTE: stamp mismatch at $(ONNX_STAMP) (found '$$(cat "$(ONNX_STAMP)" 2>/dev/null)', expected '$(ONNX_VERSION)') - deliberately reinstalling the CPU flavor over it"; \
			rm -f $(APP_BUNDLE_DIR)/libonnxruntime_providers_cuda.so $(APP_BUNDLE_DIR)/libonnxruntime_providers_shared.so $(ONNX_GPU_STAMP); \
		fi; \
		cache_hit=0; \
		if [ -f "$(ONNX_CACHE_DIR)/$(ONNX_LIB_OUT)" ]; then \
			cache_digest=$$($(SHASUM) "$(ONNX_CACHE_DIR)/$(ONNX_LIB_OUT)" | awk '{print $$1}'); \
			if [ "$$cache_digest" = "$(ONNX_LIB_SHA256)" ]; then \
				echo "Using cached ONNX Runtime library..."; \
				cp $(ONNX_CACHE_DIR)/$(ONNX_LIB_OUT) $(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT); \
				cache_hit=1; \
			else \
				echo "NOTE: cached library digest does not match $(ONNX_VERSION) - removing the stale cache entry and downloading instead"; \
				rm -f "$(ONNX_CACHE_DIR)/$(ONNX_LIB_OUT)"; \
			fi; \
		fi; \
		if [ "$$cache_hit" = 0 ]; then \
			mkdir -p $(ONNX_CACHE_DIR); \
			echo "Downloading ONNX Runtime $(ONNX_VERSION) ($(ONNX_ARCHIVE))..."; \
			rm -rf /tmp/$(ONNX_ARCHIVE) /tmp/$(ONNX_DIR); \
			curl -f -L -o /tmp/$(ONNX_ARCHIVE) $(ONNX_URL); \
			$(call verify_sha256,/tmp/$(ONNX_ARCHIVE),$(ONNX_SHA256)); \
			echo "Extracting ONNX Runtime library ($(ONNX_DIR)/lib/$(ONNX_LIB_NAME))..."; \
			tar -xzf /tmp/$(ONNX_ARCHIVE) -C /tmp; \
			$(call verify_sha256,/tmp/$(ONNX_DIR)/lib/$(ONNX_LIB_NAME),$(ONNX_LIB_SHA256)); \
			cp /tmp/$(ONNX_DIR)/lib/$(ONNX_LIB_NAME) $(ONNX_CACHE_DIR)/$(ONNX_LIB_OUT); \
			cp /tmp/$(ONNX_DIR)/lib/$(ONNX_LIB_NAME) $(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT); \
			rm -rf /tmp/$(ONNX_ARCHIVE) /tmp/$(ONNX_DIR); \
		fi; \
		echo "$(ONNX_VERSION)" > $(ONNX_STAMP); \
		echo "ONNX Runtime library installed to $(APP_BUNDLE_DIR)/$(ONNX_LIB_OUT)"; \
	fi
else
fetch-onnx:
	@powershell -ExecutionPolicy Bypass -File scripts/fetch-onnx.ps1 -Version $(ONNX_VERSION) -OutputDir $(APP_BUNDLE_DIR) -CacheDir $(ONNX_CACHE_DIR) -ArchiveSha256 $(ONNX_SHA256) -LibSha256 $(ONNX_LIB_SHA256)
endif

# Install the opt-in GPU (CUDA 13) flavor of ONNX Runtime for Linux x64:
# libonnxruntime.so (GPU build) + libonnxruntime_providers_cuda.so +
# libonnxruntime_providers_shared.so, all next to the executable, so the
# runtime dlopens the CUDA execution provider from the main library's
# directory. The GPU main library REPLACES the CPU one installed by
# fetch-onnx; the reverse happens on the next `make build` (see the stamp
# policy comment above the ONNX_GPU_* variables).
# Linux x64 only — fail-closed elsewhere: no download, no partial install.
# Every artifact is SHA256-verified fail-closed exactly like fetch-onnx:
# the downloaded archive and all three extracted libraries.
# NOTE: the CUDA provider requires a matching CUDA 13 driver stack on the
# host; without it the app silently falls back to the CPU execution provider.
ifeq ($(UNAME_S)$(UNAME_M),Linuxx86_64)
fetch-onnx-gpu:
	@mkdir -p $(APP_BUNDLE_DIR); \
	if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_OV_PLUGIN_LIB)" ]; then \
		echo "ERROR: refusing to install the CUDA GPU flavor over an OpenVINO install:" >&2; \
		echo "  $(APP_BUNDLE_DIR)/$(ONNX_OV_PLUGIN_LIB) marks an openvino-flavored tree," >&2; \
		echo "  and the GPU libonnxruntime.so would replace the CPU base that stack is validated against." >&2; \
		echo "  Reset to CPU first: make clean-onnx && make build" >&2; \
		exit 1; \
	fi; \
	if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_GPU_CUDA_LIB)" ] && [ "$$(cat "$(ONNX_GPU_STAMP)" 2>/dev/null)" = "$(ONNX_GPU_STAMP_VALUE)" ]; then \
		echo "ONNX Runtime $(ONNX_GPU_STAMP_VALUE) already installed at $(APP_BUNDLE_DIR)"; \
	else \
		cache_hit=0; \
		if [ -f "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_LIB)" ] && [ -f "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_CUDA_LIB)" ] && [ -f "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_SHARED_LIB)" ]; then \
			cache_d1=$$($(SHASUM) "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_LIB)" | awk '{print $$1}'); \
			cache_d2=$$($(SHASUM) "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_CUDA_LIB)" | awk '{print $$1}'); \
			cache_d3=$$($(SHASUM) "$(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_SHARED_LIB)" | awk '{print $$1}'); \
			if [ "$$cache_d1" = "$(ONNX_GPU_LIB_SHA256)" ] && [ "$$cache_d2" = "$(ONNX_GPU_CUDA_LIB_SHA256)" ] && [ "$$cache_d3" = "$(ONNX_GPU_SHARED_LIB_SHA256)" ]; then \
				echo "Using cached ONNX Runtime GPU libraries..."; \
				cache_hit=1; \
				cp $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_LIB); \
				cp $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_CUDA_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_CUDA_LIB); \
				cp $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_SHARED_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_SHARED_LIB); \
				echo "$(ONNX_GPU_STAMP_VALUE)" > $(ONNX_GPU_STAMP); \
				echo "$(ONNX_GPU_STAMP_VALUE)" > $(ONNX_STAMP); \
				echo "ONNX Runtime GPU libraries installed to $(APP_BUNDLE_DIR)"; \
			else \
				echo "NOTE: cached GPU libraries do not match $(ONNX_GPU_STAMP_VALUE) - removing the stale cache entries and downloading instead"; \
				rm -f $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_LIB) $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_CUDA_LIB) $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_SHARED_LIB); \
			fi; \
		fi; \
		if [ "$$cache_hit" = 0 ]; then \
			mkdir -p $(ONNX_GPU_CACHE_DIR); \
			echo "Downloading ONNX Runtime $(ONNX_GPU_STAMP_VALUE) for $(UNAME_S)/$(UNAME_M) ($(ONNX_GPU_ARCHIVE))..."; \
			rm -rf /tmp/$(ONNX_GPU_ARCHIVE) /tmp/$(ONNX_GPU_DIR); \
			curl -f -L -o /tmp/$(ONNX_GPU_ARCHIVE) $(ONNX_GPU_URL); \
			$(call verify_sha256,/tmp/$(ONNX_GPU_ARCHIVE),$(ONNX_GPU_ARCHIVE_SHA256)); \
			echo "Extracting ONNX Runtime GPU libraries ($(ONNX_GPU_DIR)/lib/)..."; \
			tar -xzf /tmp/$(ONNX_GPU_ARCHIVE) -C /tmp; \
			$(call verify_sha256,/tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_LIB),$(ONNX_GPU_LIB_SHA256)); \
			$(call verify_sha256,/tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_CUDA_LIB),$(ONNX_GPU_CUDA_LIB_SHA256)); \
			$(call verify_sha256,/tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_SHARED_LIB),$(ONNX_GPU_SHARED_LIB_SHA256)); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_LIB) $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_LIB); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_CUDA_LIB) $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_CUDA_LIB); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_SHARED_LIB) $(ONNX_GPU_CACHE_DIR)/$(ONNX_GPU_SHARED_LIB); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_LIB); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_CUDA_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_CUDA_LIB); \
			cp /tmp/$(ONNX_GPU_DIR)/lib/$(ONNX_GPU_SHARED_LIB) $(APP_BUNDLE_DIR)/$(ONNX_GPU_SHARED_LIB); \
			echo "$(ONNX_GPU_STAMP_VALUE)" > $(ONNX_GPU_STAMP); \
			echo "$(ONNX_GPU_STAMP_VALUE)" > $(ONNX_STAMP); \
			rm -rf /tmp/$(ONNX_GPU_ARCHIVE) /tmp/$(ONNX_GPU_DIR); \
			echo "ONNX Runtime GPU libraries installed to $(APP_BUNDLE_DIR)"; \
		fi; \
	fi
else
fetch-onnx-gpu:
	@echo "ERROR: fetch-onnx-gpu is Linux x64 only (got $(UNAME_S)/$(UNAME_M)):" >&2; \
	echo "  the pinned artifact $(ONNX_GPU_ARCHIVE) has no build for this platform," >&2; \
	echo "  and no digest can be verified. Run plain 'make build' (CPU flavor) instead." >&2; \
	exit 1
endif

# Install the opt-in OpenVINO EP flavor of ONNX Runtime for Linux x64: the
# stock CPU libonnxruntime.so (ensured by delegating to fetch-onnx) plus the
# OpenVINO execution-provider plugin and its OpenVINO/TBB runtime libraries,
# harvested from the digest-pinned PyPI wheel (see the ONNX_OV_* block above).
# The main library is NOT replaced — the plugin is additive — so the CPU stamp
# stays valid and `make build` keeps working over an OpenVINO install.
# Mutually exclusive with the CUDA flavor; the stamp policy comment on the
# ONNX_OV_* block documents why both directions refuse to mix.
# Linux x64 only — fail-closed elsewhere: no download, no partial install.
# Every artifact is SHA256-verified fail-closed exactly like fetch-onnx: the
# downloaded wheel, the cached wheel on every reuse, and the plugin library
# after every extraction (unzip's CRC check guards the remaining libraries).
ifeq ($(UNAME_S)$(UNAME_M),Linuxx86_64)
fetch-onnx-openvino:
	@if [ -z "$(UNZIP)" ]; then \
		echo "ERROR: unzip not found on PATH; it is required to extract the OpenVINO EP wheel" >&2; \
		exit 1; \
	fi; \
	mkdir -p $(APP_BUNDLE_DIR); \
	if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_GPU_CUDA_LIB)" ] || [ "$$(cat "$(ONNX_GPU_STAMP)" 2>/dev/null)" = "$(ONNX_GPU_STAMP_VALUE)" ]; then \
		echo "ERROR: refusing to install the OpenVINO flavor over a CUDA (cuda13) install:" >&2; \
		echo "  $(APP_BUNDLE_DIR) carries the CUDA-flavored ONNX Runtime (marker: $(ONNX_GPU_CUDA_LIB)," >&2; \
		echo "  or stamp $(ONNX_GPU_STAMP) = $(ONNX_GPU_STAMP_VALUE))." >&2; \
		echo "  The OpenVINO stack requires the CPU libonnxruntime.so as its base; laying it down here" >&2; \
		echo "  would downgrade the GPU flavor - the exact silent downgrade the flavor system forbids." >&2; \
		echo "  Reset to CPU first: make clean-onnx && make build" >&2; \
		exit 1; \
	fi; \
	$(MAKE) fetch-onnx || exit 1; \
	if [ -f "$(APP_BUNDLE_DIR)/$(ONNX_OV_PLUGIN_LIB)" ] && [ "$$(cat "$(ONNX_OV_STAMP)" 2>/dev/null)" = "$(ONNX_OV_STAMP_VALUE)" ]; then \
		echo "ONNX Runtime OpenVINO EP $(ONNX_OV_STAMP_VALUE) already installed at $(APP_BUNDLE_DIR)"; \
	elif [ -f "$(ONNX_OV_CACHE_DIR)/$(ONNX_OV_WHEEL)" ]; then \
		echo "Using cached ONNX Runtime OpenVINO EP wheel..."; \
		$(call verify_sha256,$(ONNX_OV_CACHE_DIR)/$(ONNX_OV_WHEEL),$(ONNX_OV_WHEEL_SHA256)); \
		$(call install_openvino_from_wheel,$(ONNX_OV_CACHE_DIR)/$(ONNX_OV_WHEEL)); \
	else \
		mkdir -p $(ONNX_OV_CACHE_DIR); \
		echo "Downloading ONNX Runtime OpenVINO EP $(ONNX_OV_STAMP_VALUE) for $(UNAME_S)/$(UNAME_M)..."; \
		curl -f -L -o /tmp/$(ONNX_OV_WHEEL) $(ONNX_OV_WHEEL_URL) || exit 1; \
		$(call verify_sha256,/tmp/$(ONNX_OV_WHEEL),$(ONNX_OV_WHEEL_SHA256)); \
		mv -f /tmp/$(ONNX_OV_WHEEL) $(ONNX_OV_CACHE_DIR)/$(ONNX_OV_WHEEL) || exit 1; \
		echo "$(ONNX_OV_STAMP_VALUE)" > $(ONNX_OV_CACHE_STAMP) || exit 1; \
		$(call install_openvino_from_wheel,$(ONNX_OV_CACHE_DIR)/$(ONNX_OV_WHEEL)); \
	fi
else
fetch-onnx-openvino:
	@echo "ERROR: fetch-onnx-openvino is Linux x64 only (got $(UNAME_S)/$(UNAME_M)):" >&2; \
	echo "  the pinned artifact $(ONNX_OV_WHEEL) is a manylinux x86_64 wheel," >&2; \
	echo "  and no digest can be verified for this platform. Run plain 'make build' (CPU flavor) instead." >&2; \
	exit 1
endif

# Install the opt-in DirectML EP flavor of ONNX Runtime for Windows amd64:
# the DML build of onnxruntime.dll (the execution provider is compiled into
# the main library — there is no provider plugin to dlopen) plus Microsoft's
# DirectML.dll, dxcompiler.dll and dxil.dll, all flat next to the executable,
# replacing the CPU-flavored onnxruntime.dll. The stamp policy comment on the
# ONNX_DML_* block documents why both stamps are rewritten.
# Windows amd64 only — fail-closed elsewhere: no download, no partial install.
# Every artifact is SHA256-verified fail-closed exactly like fetch-onnx: the
# downloaded tarball and all four extracted DLLs.
# NOTE: the DirectML execution provider requires a DirectX 12-capable GPU on
# the host; without one the app falls back to the CPU execution provider.
ifneq ($(filter $(UNAME_S),Darwin Linux),)
fetch-onnx-directml:
	@echo "ERROR: fetch-onnx-directml is Windows amd64 only (got $(UNAME_S)/$(UNAME_M)):" >&2; \
	echo "  the pinned artifact $(ONNX_DML_TARBALL) carries only a win32/x64 DirectML build," >&2; \
	echo "  and no digest can be verified for this platform. Run plain 'make build' (CPU flavor) instead." >&2; \
	exit 1
else
fetch-onnx-directml:
	@powershell -ExecutionPolicy Bypass -File scripts/fetch-onnx-directml.ps1 -Version $(ONNX_DML_VERSION) -OutputDir $(APP_BUNDLE_DIR) -CacheDir $(ONNX_DML_CACHE_DIR) -TarballSha256 $(ONNX_DML_TARBALL_SHA256) -OnnxRuntimeSha256 $(ONNX_DML_ORT_SHA256) -DirectMLSha256 $(ONNX_DML_DIRECTML_SHA256) -DxCompilerSha256 $(ONNX_DML_DXCOMPILER_SHA256) -DxilSha256 $(ONNX_DML_DXIL_SHA256)
endif

# Download embedding model and tokenizer next to the executable.
# Darwin/Linux: bash recipe below. Windows: delegate to
# scripts/fetch-embedding-model.ps1 (Invoke-WebRequest; no /tmp/tar on the path).
# All copies (installed, cached, freshly downloaded) are SHA256-verified
# fail-closed: a mismatch removes the bad file and aborts with a non-zero exit.
ifneq ($(filter $(UNAME_S),Darwin Linux),)
fetch-embedding-model:
	@mkdir -p $(APP_MODELS_DIR); \
	if [ -f "$(APP_MODELS_DIR)/$(EMBEDDING_MODEL_NAME)" ] && [ -f "$(APP_MODELS_DIR)/$(EMBEDDING_TOKENIZER_NAME)" ]; then \
		echo "Embedding model already exists at $(APP_MODELS_DIR)/"; \
		$(call verify_sha256,$(APP_MODELS_DIR)/$(EMBEDDING_MODEL_NAME),$(EMBEDDING_MODEL_SHA256)); \
		$(call verify_sha256,$(APP_MODELS_DIR)/$(EMBEDDING_TOKENIZER_NAME),$(EMBEDDING_TOKENIZER_SHA256)); \
	elif [ -f "$(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME)" ] && [ -f "$(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME)" ]; then \
		echo "Using cached embedding model..."; \
		$(call verify_sha256,$(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME),$(EMBEDDING_MODEL_SHA256)); \
		$(call verify_sha256,$(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME),$(EMBEDDING_TOKENIZER_SHA256)); \
		cp $(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME) $(APP_MODELS_DIR)/$(EMBEDDING_MODEL_NAME); \
		cp $(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME) $(APP_MODELS_DIR)/$(EMBEDDING_TOKENIZER_NAME); \
		echo "Embedding model installed to $(APP_MODELS_DIR)/"; \
	else \
		mkdir -p $(MODELS_CACHE_DIR); \
		if [ ! -f "$(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME)" ]; then \
			echo "Downloading embedding model..."; \
			curl -f -L -o $(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME) $(EMBEDDING_MODEL_URL); \
		fi; \
		$(call verify_sha256,$(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME),$(EMBEDDING_MODEL_SHA256)); \
		if [ ! -f "$(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME)" ]; then \
			echo "Downloading tokenizer..."; \
			curl -f -L -o $(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME) $(EMBEDDING_TOKENIZER_URL); \
		fi; \
		$(call verify_sha256,$(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME),$(EMBEDDING_TOKENIZER_SHA256)); \
		cp $(MODELS_CACHE_DIR)/$(EMBEDDING_MODEL_NAME) $(APP_MODELS_DIR)/$(EMBEDDING_MODEL_NAME); \
		cp $(MODELS_CACHE_DIR)/$(EMBEDDING_TOKENIZER_NAME) $(APP_MODELS_DIR)/$(EMBEDDING_TOKENIZER_NAME); \
		echo "Embedding model installed to $(APP_MODELS_DIR)/"; \
	fi
else
fetch-embedding-model:
	@powershell -ExecutionPolicy Bypass -File scripts/fetch-embedding-model.ps1 -OutputDir $(APP_MODELS_DIR) -CacheDir $(MODELS_CACHE_DIR) -ModelUrl $(EMBEDDING_MODEL_URL) -TokenizerUrl $(EMBEDDING_TOKENIZER_URL) -ModelName $(EMBEDDING_MODEL_NAME) -TokenizerName $(EMBEDDING_TOKENIZER_NAME) -ModelSha256 $(EMBEDDING_MODEL_SHA256) -TokenizerSha256 $(EMBEDDING_TOKENIZER_SHA256)
endif

# Remove downloaded ONNX Runtime files
clean-onnx:
	@rm -f $(APP_BUNDLE_DIR)/libonnxruntime.dylib
	@rm -f $(APP_BUNDLE_DIR)/libonnxruntime.so
	@rm -f $(APP_BUNDLE_DIR)/onnxruntime.dll
	@rm -f $(APP_BUNDLE_DIR)/libonnxruntime_providers_cuda.so
	@rm -f $(APP_BUNDLE_DIR)/libonnxruntime_providers_shared.so
	@rm -f $(APP_BUNDLE_DIR)/.onnxruntime-gpu-version
	@rm -f $(APP_BUNDLE_DIR)/libonnxruntime_providers_openvino_plugin.so*
	@rm -f $(APP_BUNDLE_DIR)/libopenvino*.so*
	@rm -f $(APP_BUNDLE_DIR)/libtbb*.so*
	@rm -f $(APP_BUNDLE_DIR)/libhwloc.so.*
	@rm -f $(APP_BUNDLE_DIR)/openvino-third-party-programs.txt
	@rm -f $(APP_BUNDLE_DIR)/.onnxruntime-openvino-version
	# DirectML flavor (Windows amd64): the DML onnxruntime.dll is removed by
	# the onnxruntime.dll line above; these are the flavor-only libraries,
	# stamp, and cache (fetch-onnx-directml's ONNX_DML_CACHE_DIR). Resetting
	# a DirectML install back to CPU is `make clean-onnx && make build`.
	@rm -f $(APP_BUNDLE_DIR)/DirectML.dll
	@rm -f $(APP_BUNDLE_DIR)/dxcompiler.dll
	@rm -f $(APP_BUNDLE_DIR)/dxil.dll
	@rm -f $(APP_BUNDLE_DIR)/.onnxruntime-directml-version
	@rm -f $(ONNX_CACHE_DIR)/libonnxruntime.dylib
	@rm -f $(ONNX_CACHE_DIR)/libonnxruntime.so
	@rm -f $(ONNX_CACHE_DIR)/onnxruntime.dll
	@rm -rf $(ONNX_GPU_CACHE_DIR)
	@rm -rf $(ONNX_OV_CACHE_DIR)
	@rm -rf $(ONNX_DML_CACHE_DIR)
	@echo "ONNX Runtime library removed from $(APP_BUNDLE_DIR)/ and $(ONNX_CACHE_DIR)/"

clean:
	rm -rf build/bin .cache frontend/dist
	@echo "All build artifacts removed"

# --- fl1nt dependency ------------------------------------------------------------

# fl1nt primitives module path and its public VCS remote. The remote is queried
# directly (git ls-remote) to discover the latest commit WITHOUT requiring a
# local checkout — the sibling ../fl1nt clone is optional and may be absent.
# Override the remote for a fork:
#   make bump FL1NT_REMOTE=https://github.com/yourfork/fl1nt
FL1NT_MODULE := github.com/v0lka/fl1nt
FL1NT_REMOTE ?= https://github.com/v0lka/fl1nt

# Bump the fl1nt dependency pseudo-version to the latest commit of its remote
# repository. The commit is resolved directly from the remote (git ls-remote
# HEAD), so NO local checkout is needed. GOWORK=off forces resolution from the
# module source (proxy/VCS) instead of the local workspace replacement defined
# in the local go.work (repo root, gitignored).
bump:
	@set -eu; \
	COMMIT=$$(git ls-remote $(FL1NT_REMOTE) HEAD | awk '{print $$1}'); \
	if [ -z "$$COMMIT" ]; then \
		echo "bump: could not resolve HEAD from $(FL1NT_REMOTE)" >&2; \
		echo "      check network access or override: make bump FL1NT_REMOTE=<url>" >&2; \
		exit 1; \
	fi; \
	echo "Bumping $(FL1NT_MODULE) to $$COMMIT ($(FL1NT_REMOTE) HEAD) ..."; \
	GOWORK=off go get $(FL1NT_MODULE)@$$COMMIT; \
	GOWORK=off go mod tidy

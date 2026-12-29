# Contributing to c0wrk

Thanks for your interest in hacking on **c0wrk** — a desktop AI coding-agent built with Wails v2 (Go backend + React 19 / Vite 6 / TS frontend).

> [!WARNING]
> c0wrk is in **Early Alpha**. Features, APIs, and configuration formats may change without notice.

This document covers everything a contributor needs: architecture, requirements, building from source, development workflow, and the release process. For day-to-day coding conventions, also read [`AGENTS.md`](AGENTS.md) — it is the authoritative guide for coding agents and humans alike.

---

## Table of contents

- [Architecture](#architecture)
- [Frontend stack](#frontend-stack)
- [Requirements](#requirements)
- [Linux build dependencies](#linux-build-dependencies)
- [Windows build](#windows-build)
- [Build from source](#build-from-source)
- [Configuration](#configuration)
- [Development commands](#development-commands)
- [Build / Run](#build--run)
- [Project structure](#project-structure)
- [Troubleshooting](#troubleshooting)
- [Continuous integration](#continuous-integration)
- [Releasing](#releasing)

---

## Architecture

High-level layers and responsibilities:

- **`desktop/`** — Wails app lifecycle; embeds `*backend.FrontendAPI` whose promoted methods are exposed to the frontend via Wails bindings.
- **`backend/`** — application/view-model layer: config loading, session/project management, persistence wiring, installer/watcher behavior. Frontend-callable methods split across `backend/frontend_api_*.go` by area.
- **`core/`** — orchestration logic: planner, router, reflector, tool registry, MCP gateway, security policy application.
- **`frontend/`** — React + TypeScript UI; communicates with Go via generated Wails bindings (`frontend/wailsjs/go/desktop/App`).

> **Important layering rule:** `backend/` and `desktop/` import `core` directly. `core/` owns the engine packages and is the primary consumer of [fl1nt](https://github.com/v0lka/fl1nt). No convenience re-export layers exist — all types are imported from their source packages. See the [core–fl1nt contract](specs/contracts/core-fl1nt.md).

Detailed system specs live in [`specs/`](specs/) — start with [`specs/INDEX.md`](specs/INDEX.md) to find the right document for your task.

## Frontend stack

- **React 19** + **TypeScript ~5.7** + **Vite 6**
- **Tailwind CSS v4** (One Dark default + One Light override via `data-theme="light"`, both via `@theme` custom properties; toggled by `themeStore`)
- **Zustand 5** for state management. Domain stores cover chat, plans, sessions/projects, file tree/viewer, input mode, blackboard, Git, settings/UI/theme/sound, vector index, goals/reviews, attachments/workdirs, updates, and the per-session terminal registry; see [`AGENTS.md`](AGENTS.md#state-management-zustand-stores) for the current catalog.
- **shadcn/ui** (new-york style) + **Radix UI** primitives
- **lucide-react** icons, **react-markdown** 10, **highlight.js** 11, **Mermaid** 11 (lazy-loaded)
- In-app code/markdown editing via **CodeMirror 6**, embedded terminal via **xterm.js**, virtualized lists via **@tanstack/react-virtual**, character-level diffs via **diff** v9, file-tree icons via Nerd Fonts
- Communication with Go goes through typed wrappers in `frontend/src/api/*` over Wails RPC, plus session-scoped and global events. [`specs/contracts/event-catalog.md`](specs/contracts/event-catalog.md) is the authoritative event catalog.

See the "Frontend architecture" section of [`AGENTS.md`](AGENTS.md) for the full design-system, state-management, and event-handling conventions.

## Requirements

Verified from project configuration and build files:

- **Go 1.27.5** (single root module; `go.mod` at repo root). The `go` directive in `go.mod` and the `go-version` pins in `.github/workflows/*.yml` must stay in lockstep — CI builds with exactly this toolchain and `govulncheck` scans its stdlib, so bump both together whenever Go ships a security patch.
- **Node.js 24 + npm** (used by Wails frontend commands and `frontend/package.json` scripts). CI pins `node-version: "24"`.
- **Wails v2 CLI, matching the version pinned in `go.mod`** (`github.com/wailsapp/wails/v2`, currently **v2.16.0**) — CI and the release workflow install the same pinned version (`go install github.com/wailsapp/wails/v2/cmd/wails@v2.16.0`); `wails build`/`wails dev` are used by the Makefile and, on Windows, by [`build.ps1`](build.ps1).
- **golangci-lint v2.14.0** (for `make lint` / `./build.ps1 lint`) — pinned to match CI (`go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0`).
- **govulncheck v1.7.0** (for `make vulncheck` / `./build.ps1 vulncheck`) — the Makefile pins the version and `internal/vulncheck` runs it via `go run` against a reviewed exception list, so no separate install is needed.
- **`git`** — required for CODE mode only; checked on first project switch. CHAT mode (No Project) works without git.
- **`rg` (ripgrep)** — auto-downloaded by the tool-manager on first run; no manual install needed.
- Platform support in the Makefile ONNX fetch logic:
  - macOS (`arm64`, `x86_64`)
  - Linux (`aarch64`, `x64`)
  - Windows (`x64`, via zip runtime artifact path)

## Linux build dependencies

Wails v2 requires native libraries for the WebKit GTK backend, and `desktop/window_activation_linux.go` links libX11 directly (`#cgo pkg-config: x11` — the EWMH window activation behind a notification click).

**Ubuntu/Debian 24.04+:**

```bash
sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev libx11-dev build-essential pkg-config
```

**Fedora 39+:**

```bash
sudo dnf install gtk3-devel webkit2gtk4.1-devel libX11-devel gcc pkg-config
```

**Arch Linux:**

```bash
sudo pacman -S gtk3 webkit2gtk-4.1 libx11 base-devel
```

The X11 development package is listed explicitly even though the GTK one already
pulls it in (`gdk-3.0.pc` carries `x11` in `Requires.private`): the dependency is
ours now, and relying on GTK to keep providing it would turn a future GTK change
into an unexplained `pkg-config` failure.

For CI/headless builds, also install `xvfb` (`sudo apt install xvfb` on Debian/Ubuntu).

> End users running a prebuilt binary only need the runtime shared libraries (`libgtk-3-0`, `libwebkit2gtk-4.1-0`) — see [README.md](README.md#linux-amd64-and-arm64).

## Windows build

c0wrk builds on Windows with the same Go toolchain as CI. The `Makefile` carries
a Windows branch, but GNU Make is not part of a default Windows install — a
PowerShell analog of every Makefile target ships at the repository root as
**[`build.ps1`](build.ps1)**. Use it instead of `make` on Windows.

### Prerequisites

Install once per machine. Every version below is pinned to what CI uses
([`.github/workflows/ci.yml`](.github/workflows/ci.yml)):

- **Go 1.27.5** — `winget install GoLang.Go`, or the official MSI from
  [go.dev/dl](https://go.dev/dl/). Must match the `go 1.27.5` directive in `go.mod`.
- **Node.js 24 + npm** — `winget install OpenJS.NodeJS.LTS`. CI pins `node-version: "24"`.
- **Wails v2 CLI (v2.16.0)** —
  `go install github.com/wailsapp/wails/v2/cmd/wails@v2.16.0`.
- **golangci-lint v2.14.0** —
  `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0`.
  `winget install GolangCI.golangci-lint` also works but currently installs a
  newer minor — pin v2.14.0 to match CI exactly.
- **A C toolchain (MinGW-w64 gcc)** — **required.** `onnxruntime_go` (direct
  via `core/vectorindex/embedding`) is CGO-dependent, so `go build`, `go test`, `golangci-lint`, and
  `wails build` all need a working C compiler. Install MSYS2 (from
  [msys2.org](https://www.msys2.org/)) and add the `mingw-w64-x86_64-gcc`
  package (`pacman -S mingw-w64-x86_64-gcc`), or an equivalent MinGW-w64
  distribution, then put its `...\mingw64\bin` on `PATH`. CI does the same via
  `msys2/setup-msys2` (`msystem: MINGW64`, `install: mingw-w64-x86_64-gcc`).
- **WebView2 Runtime** — bundled with Windows 11 and current Windows 10. If
  `wails doctor` reports it missing, install the Evergreen Runtime from Microsoft.
- **`git`** — required for CODE mode and used by the `build` / `bump` targets.
- **PowerShell 5.1+** — ships with Windows; `build.ps1` runs under the default
  Windows PowerShell.

`rg` (ripgrep) is auto-downloaded by the tool-manager on first run — no manual
install. `upx` and `nsis` (used only to compress / install a release) are optional
and not needed for a normal development build.

### Environment

- **CGO must be enabled** (`CGO_ENABLED=1`, as CI exports it for the whole
  Windows job) so the CGO-dependent dependencies compile with the MinGW gcc.
- **Keep LF line endings.** A CRLF checkout breaks `gofmt -l` (which would flag
  every Go file) and Go tooling that assumes LF. The repository ships a
  [`.gitattributes`](.gitattributes) (`* text=auto eol=lf`) that makes LF
  canonical regardless of the host config, and CI additionally runs
  `git config --global core.autocrlf false` before checkout. If you checked the
  tree out with `core.autocrlf=true`, set it to `false` (or rely on
  `.gitattributes`) and re-checkout before running `./build.ps1 fmt-check`.
- **`GODEBUG=http2client=0`** — CI sets this to dodge intermittent
  `proxy.golang.org` HTTP/2 stream resets when fetching modules (seen with the
  Windows-only `conpty` dependency). Set it if module downloads flake.

### Building

From the repository root:

```powershell
./build.ps1 build        # frontend-deps + wails build + fetch-onnx + fetch-embedding-model
./build.ps1 test         # go test ./... + frontend npm test
./build.ps1 lint         # fmt-check + golangci-lint + frontend eslint
./build.ps1 vulncheck    # pinned govulncheck + reviewed allowlist
./build.ps1 help         # list every target
```

`build.ps1` mirrors the Makefile target-for-target, with the divergences
documented in the rows below: `test` behaves differently, `clean-onnx` removes
fewer artifacts (OpenVINO is Linux-only — see its row), and `test-go` /
`test-stress` / `fetch-onnx-openvino` have no `build.ps1` wrapper.

| Makefile | `build.ps1` |
| --- | --- |
| `make build` | `./build.ps1 build` |
| `make frontend-deps` | `./build.ps1 frontend-deps` |
| `make test` | `./build.ps1 test` — **diverges**: runs plain `go test ./...`, which includes the `TestStress*` tests, and drops `make test-go`'s `-count=1 -v -skip '^TestStress'` flags; the frontend half (`npm test`) is identical |
| `make test-go` | *no target* — run `go test -count=1 -v -skip '^TestStress' ./...` directly |
| `make test-stress` | *no target* — run `go run ./internal/teststress` directly |
| `make bench-startup` | `./build.ps1 bench-startup` |
| `make lint` | `./build.ps1 lint` |
| `make fmt-check` | `./build.ps1 fmt-check` |
| `make vulncheck` | `./build.ps1 vulncheck` |
| `make dev-desktop` | `./build.ps1 dev-desktop` |
| `make dev-frontend` | `./build.ps1 dev-frontend` |
| `make fetch-onnx` | `./build.ps1 fetch-onnx` |
| `make fetch-onnx-openvino` | *no target* — Linux-x64-only OpenVINO EP flavor ([ADR-089](specs/decisions/089-openvino-embedding-flavor.md)); the target itself fails closed on any other platform and the pinned artifact is a manylinux x86_64 wheel, so the Windows wrapper deliberately omits it |
| `make fetch-embedding-model` | `./build.ps1 fetch-embedding-model` |
| `make clean-onnx` | `./build.ps1 clean-onnx` — **diverges**: the Makefile additionally removes the Linux-only OpenVINO EP artifacts (`libonnxruntime_providers_openvino_plugin.so*`, `libopenvino*`/`libtbb*`/`libhwloc*`, `openvino-third-party-programs.txt`, `.onnxruntime-openvino-version`, the `onnx-openvino` cache dir — [ADR-089](specs/decisions/089-openvino-embedding-flavor.md)); the Windows wrapper cleans the CPU + CUDA artifacts only |
| `make clean` | `./build.ps1 clean` |
| `make bump` | `./build.ps1 bump` |
| `make build-gpu` / `make fetch-onnx-gpu` | `./build.ps1 build-gpu` / `./build.ps1 fetch-onnx-gpu` — **fail closed on Windows** |

`build.ps1` also exposes `./build.ps1 ps-check`, which parse-checks the bundled
PowerShell scripts — the same step the CI Windows job runs.

The ONNX Runtime fetch and the embedding-model fetch delegate to
[`scripts/fetch-onnx.ps1`](scripts/fetch-onnx.ps1) and
[`scripts/fetch-embedding-model.ps1`](scripts/fetch-embedding-model.ps1); both use
`Expand-Archive` / `Invoke-WebRequest` (no Unix tooling) and verify every artifact
fail-closed against the SHA256 digests passed in from `build.ps1`.

`-Version`, `-GitCommit`, and `-BuildDate` override the injected linker metadata
(the same values the Makefile derives from git/time); the `VERSION`, `GITCOMMIT`,
and `BUILDDATE` environment variables are honoured as fallbacks.

> The GPU (CUDA-13) flavor is **Linux amd64 only**: the pinned artifact has no
> Windows build and no digest can be verified, so `build-gpu` and `fetch-onnx-gpu`
> fail closed. Use the CPU flavor on Windows.

## Build from source

### 1) Clone the repository

```bash
git clone https://github.com/v0lka/c0wrk.git c0wrk
cd c0wrk
```

### 2) Install the toolchain

`make` does not install the build tools for you. Install Go 1.27.5 and Node.js 24 (see [Requirements](#requirements)), then the Wails CLI at the version pinned in `go.mod` and golangci-lint at the version CI uses (needed for `make lint`, one of the pre-PR checks):

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.16.0
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0
```

`go install` puts the binaries in `$(go env GOPATH)/bin` (usually `~/go/bin`), which is often not on `PATH`. Add it in your shell profile (`~/.bashrc`, `~/.zshrc`):

```bash
export PATH="$PATH:$(go env GOPATH)/bin"
```

On Windows the directory is `%USERPROFILE%\go\bin`, which is not on `PATH` by default either. Append it to your user `PATH` from PowerShell, then open a new terminal:

```powershell
[Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path', 'User') + ";$(go env GOPATH)\bin", 'User')
```

Then install the native libraries for your platform:

- **Linux** — the WebKitGTK 4.1 / GTK 3 / X11 development packages listed in [Linux build dependencies](#linux-build-dependencies).
- **macOS** — the Xcode Command Line Tools (`xcode-select --install`).
- **Windows** — the MinGW-w64 gcc toolchain and WebView2 runtime listed in [Windows build](#windows-build).

Check the setup:

```bash
wails doctor
```

### 3) Prepare frontend dependencies

```bash
make frontend-deps
```

> On Windows use `./build.ps1 frontend-deps` (see [Windows build](#windows-build)) — a default Windows install has no `make`.

### 4) Create user config

Copy the example config into place:

```bash
mkdir -p ~/.c0wrk
cp config.example.yaml ~/.c0wrk/config.yaml
```

Then edit provider credentials (for example `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, and `TAVILY_API_KEY`) and adjust provider/model settings in `~/.c0wrk/config.yaml`.

## Configuration

Primary config reference: **[`config.example.yaml`](config.example.yaml)**.

Key points:

- Environment placeholders are supported as `${ENV_VAR}`.
- The active LLM provider is resolved from `llm.default_model` — the Router looks up which provider has the model in its enabled `models` list.
- MCP servers are configured under `mcp.servers`. Per-capability activation modes live under `capabilities.{skills,agents,mcp}.<name>.{chat_mode,code_mode}` (`auto` | `manual` | `disabled`, independently per CHAT/CODE context; empty = `auto`) — see [`specs/domains/capabilities.md`](specs/domains/capabilities.md) and ADR-084. The legacy `mcp.servers.<name>.mode` key is folded into `capabilities.mcp` at load and erased, so it disappears at the next save.
- Security policy is configured exclusively by capability group under `security.groups`; the legacy `security.default_policy` and `security.tool_policies` keys are inert. The `execute` group alone supports a command blocklist — **empty by default**: c0wrk ships no predefined patterns, and the deterministic floor is the flowsh shell-analysis criteria C1–C10 rather than a pattern list. See [`specs/decisions/024-group-policies.md`](specs/decisions/024-group-policies.md) and [`specs/decisions/052-flowsh-command-analysis.md`](specs/decisions/052-flowsh-command-analysis.md).
- `experimental.enabled` (default off) is an all-or-nothing master switch for the features under active development: the E2S execution mode, the browser web-access sidecar (a compound gate: it mounts only while `experimental.enabled && web_access.enabled`, and a mid-session flip of either switch mounts or stops it live), the Settings → General Session Statistics and Web Access blocks, and — behind the same backend-resolved switch — the per-purpose `llm.service_models` pins (ADR-131) and answer presentation (ADR-154). RESEARCH and Model Profiles are NOT gated by it — RESEARCH is always on for every real project (its own `research.enabled` sidebar gate defaults on), and Model Profiles has its own `model_profiles.enabled` master toggle. `executor.verify_on_edit` is opt-in and runs only a config-authored command through the unattended hard-safety path.
- Main agent calls carry a request budget resolved per request: by default the adaptive per-model request budgets (`fl1nt/llmbudget`, ADR-071; kill-switch `timeouts.adaptive_budget.enabled`, default on), while a positive `timeouts.llmRequestTimeout` is a fixed override that is never escalated (0 = "no opinion"; the kill-switch off restores the legacy fixed regime, where 0 behaves as 600 s). One-shot title, commit-message, and prompt-optimization calls use `timeouts.serviceLLMRequestTimeout`.
- Runtime limits are configurable under `toolLimits`, `timeouts`, `executor`, and `vector_index`; update checks use the `updates` section.
- The SQLite database is always stored at `~/.c0wrk/database.db` (the `memory.database` config key has been retired).

Runtime config lives at `~/.c0wrk/config.yaml` (default dir constant `config.DefaultAgentDir = ".c0wrk"`). On macOS, `startup.go` calls `config.LoadShellEnvironment()` **before** any other init because Finder-launched apps don't inherit the shell env — preserve this ordering if you touch `Startup`.

## Development commands

Project-level commands (from the `Makefile`):

```bash
make frontend-deps   # npm install in frontend/
make test            # go test -count=1 -v -skip '^TestStress' ./... + cd frontend && npm test (vitest)
make test-stress     # required probabilistic category: go run ./internal/teststress (20 race/shuffled repetitions)
make fmt-check       # fail if gofmt would rewrite any Go source
make lint            # make fmt-check + golangci-lint + frontend ESLint
make dev-desktop     # full desktop hot-reload loop (wails dev + platform tags)
make dev-frontend    # frontend Vite dev server only (no Go bridge)
make build           # versioned wails build + ONNX runtime + embedding model
make vulncheck       # Go dependency vulnerability gate (pinned govulncheck + reviewed allowlist)
make bump            # update the pinned fl1nt revision with GOWORK=off (release point only)
make clean           # remove build/bin, .cache, frontend/dist
```

> **Windows:** there is no `make` on a default install — every target above except `test-stress` (which has no wrapper; run `go run ./internal/teststress` directly) has a `./build.ps1 <target>` equivalent (`./build.ps1 build`, `./build.ps1 test`, …). See [Windows build](#windows-build) for prerequisites and the full target mapping, including its two divergences.

Asset/runtime fetch commands:

```bash
make fetch-onnx            # download/copy ONNX Runtime library into app bundle
make fetch-embedding-model # download/copy embedding model + tokenizer into app bundle
make clean-onnx            # remove ONNX runtime libs from app bundle/cache
# Opt-in ONNX flavors (see the Windows-build table for their build.ps1 status):
make fetch-onnx-gpu        # CUDA 13 flavor, linux/amd64 only — replaces the CPU library (ADR-046)
make fetch-onnx-openvino   # OpenVINO EP flavor, Linux x64 only — additive plugin stack (ADR-089)
```

### Focused Go workflows

- Single package (root module): `go test ./core/...`
- Single test: `go test ./core -run TestOrchestrator_HandleResultContainsRoutingDecision -v`
- Tests use in-package style (`package agent`, not `agent_test`); many packages have a `testhelpers_test.go`.

### Cross-repository fl1nt workflow

`c0wrk` remains a single published Go module with no checked-in `go.work`, `go.work.sum`, or `replace` directive. For a fresh local c0wrk/fl1nt workspace, run `go work init . ../fl1nt` from the c0wrk repository root. Add `../flowsh` with `go work use` only for a cycle involving that checkout.

At the release point, publish Flowsh first if it changed, then publish fl1nt (advancing its Flowsh pin if needed). Run `make bump` to update c0wrk's `go.mod`/`go.sum` from the remote with `GOWORK=off` and verify the standalone module with `GOWORK=off` before release. See [ADR-144](specs/decisions/144-workspace-and-fl1nt-dependency-boundary.md).

### Frontend-only workflows

```bash
cd frontend && npm run lint | build | dev | test
```

Frontend tests use **vitest** (`npm test` / `npm run test:watch`); test files live alongside source (`*.test.ts`).

## Build / Run

### Development

Full desktop hot-reload workflow — builds and runs the app with the live
frontend dev server attached:

```bash
make dev-desktop
```

On Windows use `./build.ps1 dev-desktop`.

On Linux this passes `-tags webkit2_41`. Invoking `wails dev` directly without
that tag fails the cgo build against `webkit2gtk-4.0` (absent on Ubuntu 24.04+
and Arch) — and `wails dev` does not exit on that failure, so it looks like it
is running while no window ever appears.

Frontend-only development server (markup and HMR work; no Go bridge, so the UI
stays on the startup splash):

```bash
make dev-frontend
```

On Windows use `./build.ps1 dev-frontend`.

### Production build

```bash
make build
```

On Windows use `./build.ps1 build`.

This runs:

1. frontend dependency install,
2. `wails build` with `core/version.Version`, `GitCommit`, and `BuildDate` linker metadata,
3. ONNX runtime fetch/copy,
4. embedding model/tokenizer fetch/copy.

Set `VERSION`, `GITCOMMIT`, or `BUILDDATE` to override the Makefile's git/time-derived defaults for a local build. The release workflow supplies the release tag as `VERSION` on every platform.

### ONNX runtime requirement

The built application needs the platform ONNX Runtime library next to the executable (inside the macOS app bundle, or in `build/bin` on Linux/Windows).

After `make build`, this is handled automatically. If you run `wails build` directly, run this afterward:

```bash
make fetch-onnx
```

Vector index needs ONNX Runtime plus a quantized embedding model + tokenizer (fetched by `make fetch-embedding-model`). The embedder loads asynchronously after `EventBackendReady`; vector search RPCs return empty results until ready.

## Project structure

```text
.
├── desktop/        # Wails app entrypoints, lifecycle, embeds backend.FrontendAPI
├── backend/        # App/view-model layer: config/session/project/persistence/workspace services
├── core/           # Orchestrator/router/reflector/orchestration/tool + MCP wiring
├── frontend/       # React + TS app and generated Wails JS bindings
├── specs/          # System specs: architecture, contracts, domains, decisions (see specs/INDEX.md)
├── config.example.yaml
├── wails.json
├── Makefile          # POSIX build entrypoint (GNU Make)
├── build.ps1         # Windows PowerShell analog of the Makefile
└── .gitattributes    # forces LF line endings repo-wide
```

## Troubleshooting

- **Config not detected**: ensure the file is exactly at `~/.c0wrk/config.yaml`.
- **App fails after build due to missing ONNX library**: run `make fetch-onnx`.
- **Missing embedding model files**: run `make fetch-embedding-model`.
- **`wails` or `golangci-lint` not found**: the tool is not installed or not on `PATH`. Install it and add `$(go env GOPATH)/bin` to `PATH` — see [Install the toolchain](#2-install-the-toolchain). The message depends on the target and platform, and in every case `make` itself exits with status 2:
  - `make dev-desktop` / `make lint`: `make: wails: No such file or directory` (or `make: golangci-lint: …`), followed by `make: *** [...] Error 127` (`Error 1` on macOS's stock GNU Make 3.81).
  - `make build`: its quoted `-ldflags` argument sends the recipe through `/bin/sh`, so the shell reports it instead — `/bin/sh: wails: command not found` (`/bin/sh: 1: wails: not found` where `/bin/sh` is dash, as on Debian/Ubuntu), followed by `Error 127`.
  - Windows (`./build.ps1`): PowerShell reports `The term 'wails' is not recognized …`; add `%USERPROFILE%\go\bin` to `PATH` as shown in the same step.
- **`make dev-frontend` shows only the splash screen**: expected — it runs Vite alone, with no Wails runtime behind it. Use `make dev-desktop` for the full desktop loop.
- **`wails dev` prints `Package 'webkit2gtk-4.0' not found` and never opens a window**: pass the Linux build tag (`wails dev -tags webkit2_41`), or just use `make dev-desktop`, which applies it for you. The command deliberately keeps running after a failed build, so the missing window is the only symptom.
- **Generated Wails bindings drift** (`frontend/wailsjs/go/desktop/App.*`): regenerate via `wails build` or `wails dev` (do not hand-edit generated files).
- **Windows: `cgo: C compiler "gcc" not found`** during `go build` / `go test` / `wails build`: install the MinGW-w64 gcc and put `...\mingw64\bin` on `PATH`, then set `CGO_ENABLED=1` (see [Windows build](#windows-build)). `onnxruntime_go` is CGO-dependent, so a missing gcc fails the whole build.
- **Windows: `gofmt -l` flags every file** (or `./build.ps1 fmt-check` fails wholesale): the tree was checked out with CRLF. The repo's [`.gitattributes`](.gitattributes) normalizes to LF; if it is not in effect, set `git config core.autocrlf false` and re-checkout.
- **Windows: `npm`/`npx` reports "running scripts is disabled on this system"**: the machine's PowerShell execution policy blocks the `npm.ps1` shim. `build.ps1` invokes `npm.cmd` instead, so run targets through `./build.ps1 <target>` rather than raw `npm`.

## Continuous integration

CI runs on pushes to `main`, pull requests targeting `main`, and manual `workflow_dispatch`, across Linux (amd64 **and** arm64), macOS, and Windows (see [`.github/workflows/ci.yml`](.github/workflows/ci.yml)). Every OS/arch leg runs the default Go suite and the probabilistic stress suite as **separate steps** — `go test -count=1 -v -skip '^TestStress' ./...` filtered through awk so only failures, skips and stray diagnostics reach the log, then `go run ./internal/teststress` (20 race/shuffled repetitions; a failure, a skip or missing coverage fails the leg) — plus the frontend vitest run; Go and frontend lint run on Linux amd64, macOS, and Windows (the Linux arm64 leg skips them), while the `npm audit` gate runs on the Linux amd64 leg only. A single OS-independent `security` job runs `make vulncheck`. Every OS build leg installs the same pinned toolchain — Go 1.27.5, Node 24, Wails v2.16.0, golangci-lint v2.14.0 (golangci-lint is installed on the amd64 legs only — the Linux arm64 leg skips it — and the OS-independent `security` job installs only the Go toolchain) — and the Windows job additionally sets `CGO_ENABLED=1` with MinGW-w64 gcc and normalizes line endings (`core.autocrlf false`). Before opening a PR, run the full local validation sequence:

```bash
make build
make lint
make test
make test-stress
make vulncheck
```

On Windows (no `make`):

```powershell
./build.ps1 build
./build.ps1 lint
./build.ps1 test
go run ./internal/teststress   # build.ps1 has no test-stress target
./build.ps1 vulncheck
```

All five must pass clean. `make lint` includes `fmt-check`; `make test` runs the default Go suite (`go test -count=1 -v -skip '^TestStress' ./...` — real HTTP/PTY/SQLite integration stays in) and the frontend tests (`cd frontend && npm test` via vitest), while `make test-stress` runs the required probabilistic category separately. `./build.ps1 test` is the one divergence: it runs plain `go test ./...`, which still includes the `TestStress*` tests.

Every contribution must also follow [`SECURITY.md`](SECURITY.md). Treat files, web/MCP output, attachments, clipboard/drop content, and generated artifacts as untrusted; preserve capability-group policy, path/symlink/SSRF/blocklist gates, and never place secrets in source, logs, prompts, facts, or test fixtures. If behavior, a cross-layer interface, configuration, or an architectural invariant changes, update the affected documents under [`specs/`](specs/) according to [`specs/META.md`](specs/META.md); accepted ADRs are immutable and are superseded by a new ADR.

See the "Pre-PR checklist" section of [`AGENTS.md`](AGENTS.md) for implementation conventions.

---

## Releasing

This section describes how to cut a release of **c0wrk**, the artifact inventory published by each release, and how end users install the (currently **unsigned**) desktop builds.

> Signed builds are not available yet. See [Follow-ups](#follow-ups-not-done-in-v1) for the notarization / code-signing roadmap.

### Cutting a release

Releases are produced by the `release.yml` GitHub Actions workflow. It builds the app for all platforms and publishes a GitHub Release with auto-generated notes and six downloadable artifacts (four platform archives plus the two opt-in Linux amd64 flavors, CUDA 13 and OpenVINO).

**Standard flow: tag and push**

```bash
git tag v0.1.0
git push origin v0.1.0
```

What happens next:

1. Pushing a tag named `v*` triggers the **Release** workflow ([`.github/workflows/release.yml`](.github/workflows/release.yml)).
2. The workflow builds the app for **4 targets** (macOS arm64, Linux amd64/arm64, Windows amd64) plus two opt-in flavors of Linux amd64 — a CUDA-13 GPU one and an OpenVINO one — injects the release tag plus commit/build time into `core/version`, and bundles the ONNX Runtime shared library and embedding models.
3. It bundles the c0wrk `LICENSE` in all six archives, generates `SHA256SUMS`, and publishes the GitHub Release tied to that tag with auto-generated release notes.

Verify the result under **Releases** → your tag, then promote / announce the release URL.

### Manual test run (no tag push)

To exercise the workflow without cutting a real release:

1. Open the repo on GitHub → **Actions** tab.
2. Select the **Release** workflow in the left sidebar.
3. Click **Run workflow**.
4. Enter a `tag_name` (e.g. `v0.1.0-test`) in the prompt.
5. Watch the run complete and review the generated GitHub Release + artifacts.
6. **Delete the generated release** (Releases → the test tag → `Delete`) so it does not appear in the project's public release history. Also delete the test tag if you don't want it to linger.

> A manual run still creates a real (draft-quality) GitHub Release — always clean it up after verifying.

### Artifact inventory

Each release publishes seven platform archives plus `SHA256SUMS`. Unzip/extract the archive matching your OS and architecture.

| Filename                              | Target                       | Contents                                                                          |
| ------------------------------------- | ---------------------------- | --------------------------------------------------------------------------------- |
| `c0wrk-desktop-macos-arm64.zip`       | macOS (Apple Silicon, arm64) | `c0wrk-desktop.app` bundle with bundled `libonnxruntime.dylib` + embedding models |
| `c0wrk-desktop-linux-amd64.tar.gz`    | Linux (amd64)                | `c0wrk-desktop` binary + `libonnxruntime.so` + embedding models                   |
| `c0wrk-desktop-linux-amd64-cuda13.tar.gz` | Linux (amd64, NVIDIA GPU) | `c0wrk-desktop` binary + CUDA-13-flavored `libonnxruntime.so` + CUDA provider libraries + embedding models |
| `c0wrk-desktop-linux-amd64-openvino.tar.gz` | Linux (amd64, Intel GPU/NPU) | `c0wrk-desktop` binary + `libonnxruntime.so` (CPU) + OpenVINO EP plugin + OpenVINO/TBB runtime libraries + embedding models |
| `c0wrk-desktop-linux-arm64.tar.gz`    | Linux (arm64)                | `c0wrk-desktop` binary + `libonnxruntime.so` + embedding models                   |
| `c0wrk-desktop-windows-amd64.zip`     | Windows (amd64)              | `c0wrk-desktop.exe` + `onnxruntime.dll` + embedding models                        |
| `c0wrk-desktop-windows-amd64-directml.zip` | Windows (amd64, DirectML GPU) | `c0wrk-desktop.exe` + DirectML-flavored `onnxruntime.dll` + `DirectML.dll` + `dxcompiler.dll` + `dxil.dll` + embedding models |

> The ONNX Runtime shared library and the quantized embedding model + tokenizer are bundled so vector search works out of the box — no extra download step is required on the user's machine. The in-app updater verifies the selected archive fail-closed against `SHA256SUMS`; artifacts are still unsigned, so the checksum establishes release-byte integrity but not authorship if the release account and checksum are both compromised. The updater is flavor-aware: a cuda13 install only ever updates from the cuda13 archive, an openvino install only from the openvino archive, a directml install only from the directml archive, and a plain install only from the plain archive ([ADR-046](specs/decisions/046-cuda-release-artifact.md)).

End-user installation steps for each platform live in [README.md](README.md).

### Follow-ups (not done in v1)

These items are deliberately **out of scope** for the first release and tracked here for future work:

- **Apple notarization + Developer ID** — produce a notarized, stapled macOS app so Gatekeeper does not block it.
- **Windows code-signing certificate** — sign `c0wrk-desktop.exe` to silence SmartScreen.
- **Universal macOS binary** — ship a single `c0wrk-desktop-macos-universal` artifact covering both arm64 and amd64.

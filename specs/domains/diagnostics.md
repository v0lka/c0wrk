# App-Level Diagnostics

## Purpose

One on-demand bundle that captures what the running app was doing at an instant — every goroutine's stack plus a JSON snapshot of the backend's state — so a user (or support) gets a single file instead of a log hunt. Three writers produce the SAME bundle: the `DumpDiagnostics` RPC (Settings → General → Diagnostics → "Collect diagnostics", available in No Project too), SIGUSR1 (darwin/linux) for a UI that cannot answer, and — Windows — the `--dump-diagnostics` CLI flag, which signals the live instance through a fixed named kernel event (`Local\c0wrk-diagnostics-dump`, `desktop/diagnostics_signal_windows.go`). Nothing is collected automatically. This is the on-demand complement of [crash-logging.md](crash-logging.md) (automatic crash/exit evidence) and the sibling of the vector-index bundle ([workspace.md](workspace.md) Pass liveness) — the three share the directory and the goroutine dump, nothing else.

## Key Files

- `backend/frontend_api_diagnostics.go` — the one writer (`writeDiagnosticsBundle`: goroutine dump → snapshot → render → 0600 file, the dump captured FIRST and every snapshot section bounded by a timeout), the snapshot sections (`diagnosticsSnapshot` and the per-section builders), the RPC (`DumpDiagnostics`) and the non-RPC entry (`FrontendAPILifecycle.WriteDiagnostics`, the signal path — on the Lifecycle so it never joins the Wails RPC surface; `SetDiagnosticsAgentDir` hands the writer the pre-Init output directory).
- `desktop/diagnostics_signal.go` — the untagged half of the on-demand channels: the shared dump call (`dumpDiagnosticsOnTrigger(trigger)`; `diagnosticsDumpFn` is its package-level test seam), the release recorder (`setDiagnosticsSignalStop`), the Shutdown-side release (`stopDiagnosticsSignalHandler`) and the CLI-facing `RequestDiagnosticsDump` wrapper dispatching to the per-platform `requestDiagnosticsDump` implementations. Untagged on purpose: BOTH armed channels (SIGUSR1 on darwin/linux, the named event on Windows) consume the dump call, its seam and the recorder, so every untagged declaration is referenced on every release platform — the dead-code constraint that once kept everything unix-side (`golangci-lint unused` on an excluded platform) is satisfied by the sharing itself, not by an exclusion.
- `desktop/diagnostics_signal_unix.go` — the SIGUSR1 mechanics only (`diagnosticsSignal`/`diagnosticsSignalName`, `installDiagnosticsSignalHandler` arming `startDiagnosticsSignalHandler`, the coalescing loop with the accessor logger), plus this platform's `requestDiagnosticsDump` answer: darwin/linux have no instance-targeted channel, so the CLI flag returns the SIGUSR1 recipe as an error.
- `desktop/diagnostics_signal_windows.go` — the named-event channel: the fixed default name `Local\c0wrk-diagnostics-dump` (one live instance — the single-instance lock — owns it; `diagnosticsEventName` is a package var only so the Windows tests can substitute a per-test unique name through the same seam as `diagnosticsDumpFn`, and production never overrides it), `installDiagnosticsSignalHandler` (CreateEvent auto-reset/nonsignaled, fail-soft: a CreateEvent failure Warns and leaves the RPC the only writer; the listener goroutine's `WaitForSingleObject(INFINITE)` turns every SetEvent into a dump with the `event` trigger), `startDiagnosticsEventHandler` (stop = the stopping flag + a wake-up SetEvent + join + CloseHandle — an in-flight dump may still complete, bounded, like the unix loop's parked signal), and the CLI side `requestDiagnosticsDump` (AttachConsole fail-soft with the os.Stdout/os.Stderr rewire, then `OpenEvent(EVENT_MODIFY_STATE)` → `SetEvent`; a missing event is the "no live instance" CLI error).
- `desktop/diagnostics_signal_other.go` — the no-op `installDiagnosticsSignalHandler` and the same recipe-hint `requestDiagnosticsDump` on platforms with neither channel (the hint lives in the two tagged files because a shared untagged helper referenced only there would be dead code on Windows).
- `desktop/startup.go` — hands the Phase 0 agent directory to the writer (`SetDiagnosticsAgentDir`) and arms the handler right after Phase 1 (the logger exists); releases it at the end of `Shutdown`, after every teardown step.
- `backend/vector_roots.go` — `VectorRoots.Diagnostics`: the per-root registry snapshot (focus, factory/disable/shutdown flags, every live manager with its status, the roots still draining).
- `core/capcatalog.go` — `CapabilityCatalog.Diagnostics`: the skill/agent catalog's directory bookkeeping (kinds, watcher state, generation, scan counts) and set counts.
- `backend/config/paths.go` — `DiagnosticsDir` (`<agentDir>/diagnostics/`), shared with the vector-index bundle.
- `core/vectorindex/manager.go` — `GoroutineDump`: the 512 KiB-capped all-goroutine stack dump both bundles and the stall watchdog share.
- `frontend/src/components/settings/DiagnosticsSettings.tsx` — the Settings → General block (right after Log Level); `frontend/src/api/diagnostics.ts` is the RPC wrapper. The block renders on every host and transport; its hint (`diagnosticsHint.ts`) names the hang recipe per host: the `--dump-diagnostics` CLI command on a LOCAL Windows host (`isWindowsHost()`), the SIGUSR1 sentence on a LOCAL macOS/Linux host — and NEITHER over the web-access transport (`isMacHost`/`isLinuxHost`/`isWindowsHost` read the client's navigator strings, while the channels are properties of the desktop host process, so over the web-access transport both sentences are withheld; the client OS says nothing about the host).
- `frontend/src/components/settings/DiagnosticsSettings.test.tsx` — the block's contract test, including the hint's host/transport matrix (SIGUSR1 named on local macOS/Linux, the CLI command on local Windows, both withheld over the web transport).
- `backend/frontend_api_diagnostics_test.go`, `desktop/diagnostics_signal_unix_test.go`, `desktop/diagnostics_signal_windows_test.go`, `core/capcatalog_diagnostics_test.go` — the contract tests; the unix signal test sends a REAL SIGUSR1 to the test process, the windows one opens and signals the real named event from a second goroutine (both run on their CI legs).

## Core Types

```go
// DiagnosticsDump is what both writers return.
type DiagnosticsDump struct {
    Path      string // under <agentDir>/diagnostics/
    Bytes     int64
    Truncated bool   // the goroutine dump hit its 512 KiB cap
    Trigger   string // "rpc" | "signal" | "event" — DiagnosticsTriggerRPC / DiagnosticsTriggerSignal / DiagnosticsTriggerEvent
}
```

Bundle layout — one file, `c0wrk-<UTC-nanosecond-stamp>.txt`, mode 0600:

```
c0wrk diagnostics
collected: <RFC3339Nano, UTC>
trigger: rpc | signal | event
version: <version> (commit <hash>, built <date>)
pid: <pid>, goroutines: <count>
[sections: PARTIAL — the backend had not finished initializing …]   ← only while the seed is unpublished
[goroutine dump: TRUNCATED at the 512 KiB cap]                        ← only at the cap

## app                  { version, git_commit, build_date, pid, go_version, goos, go_arch, collected,
                           sections_ready, num_goroutine, heap_alloc_bytes, sys_bytes, num_gc,
                           agent_dir, config_path?, log_level?, active_project {id, name?, path?, no_project} | null,
                           error? }
## sessions             { count, active, unfinished, hung, error?,
                           sessions[] { id, project_id, name, active, archived, pinned, has_unfinished_task,
                                        unfinished_task_status?, model?, last_active_at, compacting?, hung? } }
## projects             { projects[] { id, name, workspace_path?, is_external, is_no_project, active }, error? }
## mcp                  { servers[], error? }   ← the GetMCPStatus wire shape verbatim (secret-free)
## capability_catalog   { workspace?, skill_dirs, agent_dirs, skills, agents, catalog? { closed, directories[], skill_sets, agent_sets }, error? }   ← skills/agents are the ListSkills/ListAgents public rosters (hidden Subagent Profiles excluded), served from cached sets only
## vector_roots         { focus, factory_ready, disabled, shutdown, capacity,
                           live[] { root, project_id, focus, last_used, indexing, status }, closing[], error? }
## goroutines           <runtime.Stack(all=true) dump, capped>
```

`vector_roots.live[].indexing` is `Manager.Indexing()` — the pass-counter flag the idle-first LRU eviction reads (the wire `status` state is a UI projection and is NOT used for the flag).

## Flow

```
 trigger                                   writers (and the ONLY writers)
   │
   ├─ Settings click ──▶ DumpDiagnostics ──▶ seedAcquire (waits like every RPC) ─┐
   ├─ SIGUSR1 ────────▶ signal loop ─────▶ WriteDiagnostics("signal") — NEVER waits │
   │ (darwin/linux)      (coalesced,                                             │
   │                     failure → Warn, keeps serving)                          │
   └─ CLI --dump-diagnostics ──▶ OpenEvent → SetEvent ──▶ event loop ──▶ WriteDiagnostics("event")
     (Windows; main.go dispatches it        (fixed name Local\c0wrk-        — NEVER waits
      BEFORE the GPU-relaunch wait and      diagnostics-dump; coalesced,
      the single-instance lock)             failure → Warn, keeps serving)   │
                                                                             ▼
                                                   writeDiagnosticsBundle(trigger)
                                                   ├─ vectorindex.GoroutineDump()   (512 KiB cap; captured FIRST —
                                                   │                                  a pure runtime.Stack never blocks)
                                                   ├─ diagnosticsSnapshot           (each section bounded; a hang → error:"section timed out")
                                                   │    app facts + vector registry  — read without the seed
                                                   │    sessions / projects / mcp /
                                                   │    capability_catalog        — only with the seed published;
                                                   │                                  else error:"backend not ready"
                                                   ├─ render: header + one JSON block per section + the dump
                                                   └─ MkdirAll <agentDir>/diagnostics 0755
                                                      → OpenFile(O_WRONLY|O_CREATE|O_EXCL, 0600) → write → close
                                                   → Info "diagnostics bundle written" → DiagnosticsDump{…, Trigger}
```

Lifecycle of the on-demand channels: `Startup` hands the Phase 0 agent directory to the writer (`SetDiagnosticsAgentDir`) and arms the platform channel right after Phase 1 (the SIGUSR1 loop on darwin/linux, the named-event listener on Windows — a `CreateEvent` failure is fail-soft: one Warn, and the DumpDiagnostics RPC stays the only writer), so a hang in Phase 2 (a first-run tool install) or later still answers the channel — the writer degrades its sections rather than waiting for the seed, and the pre-seed directory lets it write a bundle before `Init` publishes the seed. Released at the END of `Shutdown`: a wedged teardown step is exactly what a dump should still capture. The loop goroutine is joined by the stop function; a second stop is a no-op.

## Invariants

- Nothing is written without an explicit trigger: the RPC, the SIGUSR1 loop and the Windows named-event loop are the only writers, and none runs on a schedule, a stall, or a crash.
- The bundle file is created 0600 with `O_EXCL`: a pre-existing file is never overwritten and never re-permissioned, and every collection is its own UTC-nanosecond-named file under `config.DiagnosticsDir(agentDir)`.
- The goroutine section is present in every bundle, including one written before the backend finished initializing. It is captured FIRST — a pure `runtime.Stack` that never blocks — and every lock-taking snapshot section runs under a bounded timeout, so a backend lock hang (the case the signal handler exists for) still yields a bundle; a timed-out section carries `error: "section timed out"`.
- The signal path never waits for the seed and never reads a seed field without the `seedPublished` edge: an unpublished seed yields `app.sections_ready=false` and the seed-backed sections (sessions, projects, mcp, capability_catalog) carry `error: "backend not ready"`; the instance logger is read only through that edge (otherwise the record goes to `slog.Default()`). The pre-Init output directory comes from the dedicated pre-seed directory `Startup` hands the writer (`SetDiagnosticsAgentDir`), not from the seed field `agentDir`, which is read under `configMu` only once the seed is published.
- A section whose source is unavailable records the cause in its own `error` field; it never fails the bundle. The RPC fails when there is no agent directory, the diagnostics directory or bundle file cannot be created, or the bundle cannot be written or closed.
- The MCP section is the `GetMCPStatus` wire shape — names, transport, connection state, tool names, error, per-context modes; never args, env or headers.
- The `capability_catalog` skill/agent lists are the RPCs' public rosters: a `hidden: true` Subagent Profile is excluded, as `ListAgents` excludes it.
- The snapshot is read-only: `CapabilityCatalog.Diagnostics` and `VectorRoots.Diagnostics` probe, scan, watch and build nothing — a diagnostics dump must not change the state it reports. The `capability_catalog` skill/agent lists come from the catalog's already-cached sets only (`CachedSkillDescriptors` / `CachedAgentDescriptors`); a cold or stale cache leaves the list empty with an explicit cold error instead of building. Registry bookkeeping is copied under the registry lock and each manager's status is read outside it (a status read takes the manager's own locks, never under the registry's).
- The armed loops survive a failed dump (one Warn with the cause) and keep serving later requests; requests arriving while a dump is in flight are coalesced (SIGUSR1: a buffer of one; Windows: the auto-reset event parks exactly one wake-up). Both loops log through the App's logger accessor at each record, so a later logger re-init (`maybeReinitLogger`) is observed rather than writing to a closed bootstrap sink.
- All triggers produce the same structure from the same inputs; only the header's `trigger` line and the result's `Trigger` differ, so a reader can tell a click from a signal from a CLI request without opening the logs.
- The channels are armed per platform: SIGUSR1 on darwin and linux, the fixed-name event `Local\c0wrk-diagnostics-dump` on Windows (the single-instance lock guarantees exactly one live listener owns it), nothing elsewhere (the Shutdown-side release is a nil-guarded no-op there). Everything the armed channels consume — the dump call, its seam, the release recorder — is untagged and referenced from both armed platforms; only the channel mechanics and the per-platform `requestDiagnosticsDump` answers stay in their tagged files.
- The CLI dispatch (`main.go`, specs/domains/cli.md): `--dump-diagnostics` runs BEFORE the GPU-relaunch handover wait and the single-instance gate — it talks to the already-running instance, is never a competing app instance, and its messages must reach the real stdout/stderr. Windows: `OpenEvent(EVENT_MODIFY_STATE)` → `SetEvent` → stdout, exit 0 (the dump itself is asynchronous — the CLI cannot report the bundle's path); a missing event → the "no live instance" error on stderr, exit 1. darwin/linux/other: the SIGUSR1 recipe error on stderr, exit 1. The GUI-subsystem release binary re-attaches to the launching console first (AttachConsole fail-soft + the std-handle rewire — without it the messages would be lost, and a `go test` run, already owning a console, keeps its handles).

## Configuration

No knobs. The directory is fixed by `config.DiagnosticsDir(agentDir)`; the goroutine dump cap is `core/vectorindex`'s 512 KiB constant (`maxShutdownDumpBytes`); the unix handler's signal is `SIGUSR1` and the Windows event's name is the compiled-in `diagnosticsEventName` default (a package var only for the test seam, like `diagnosticsDumpFn` — production never overrides it) — both compiled in, no config surface.

## Extension Points

- A new section: add a struct with an `error` field, a builder method on `FrontendAPI` that is empty-safe without its source, a field on `diagnosticsSnapshot`, and one `writeDiagnosticsSection` line in the renderer. Fill it inside the seed-published branch unless it is readable without the seed.
- A new trigger: call `FrontendAPILifecycle.WriteDiagnostics` with a new `DiagnosticsTrigger*` constant — the trigger is recorded in the header and the result. Keep the entry on the Lifecycle (never a Wails-bound method).
- A new armed channel: mirror `startDiagnosticsEventHandler` — `installDiagnosticsSignalHandler` arms via the untagged `setDiagnosticsSignalStop` (the stop must join the loop goroutine), the loop coalesces concurrent requests, a failed dump Warns and keeps serving, and the dump goes through the shared `dumpDiagnosticsOnTrigger` so the untagged declarations stay referenced on every platform that arms a channel.
- Per-root registry facts: extend `VectorRootsDiagnostics` — copy under `vr.mu`, read manager state after unlocking.
- Catalog bookkeeping: extend `CapabilityCatalogDiagnostics` under `c.mu`; the snapshot stays a pure read.

## Related Specs

- [cli.md](cli.md) — the `--dump-diagnostics` grammar (a listed, user-facing flag), the dispatch ordering (before the GPU-relaunch wait and the single-instance lock) and the stream/exit-code contract.
- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the `DumpDiagnostics` / `DiagnosticsDump` contract rows.
- [workspace.md](workspace.md) — the per-root registry `vector_roots` reports on, and the sibling vector-index bundle (`DumpVectorIndexDiagnostics`: same directory, same goroutine dump, a vector-only snapshot).
- [capabilities.md](capabilities.md) — the capability catalog whose bookkeeping `capability_catalog.catalog` reports.
- [crash-logging.md](crash-logging.md) — the automatic crash/exit evidence system this domain complements; it owns SIGTERM/SIGINT/SIGHUP and leaves SIGQUIT to the runtime, this domain owns SIGUSR1 (darwin/linux) and the Windows named event.
- [frontend/settings-search.md](frontend/settings-search.md) — the `general:diagnostics` search unit (placed right after `general:log-level`).
- [../architecture/data-flow.md](../architecture/data-flow.md) — the startup phase where the on-demand channels are armed.

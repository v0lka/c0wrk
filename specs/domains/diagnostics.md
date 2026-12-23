# App-Level Diagnostics

## Purpose

One on-demand bundle that captures what the running app was doing at an instant — every goroutine's stack plus a JSON snapshot of the backend's state — so a user (or support) gets a single file instead of a log hunt. Two writers produce the SAME bundle: the `DumpDiagnostics` RPC (Settings → General → Diagnostics → "Collect diagnostics", available in No Project too) and SIGUSR1 (darwin/linux) for a UI that cannot answer. Nothing is collected automatically. This is the on-demand complement of [crash-logging.md](crash-logging.md) (automatic crash/exit evidence) and the sibling of the vector-index bundle ([workspace.md](workspace.md) Pass liveness) — the three share the directory and the goroutine dump, nothing else.

## Key Files

- `backend/frontend_api_diagnostics.go` — the one writer (`writeDiagnosticsBundle`: goroutine dump → snapshot → render → 0600 file, the dump captured FIRST and every snapshot section bounded by a timeout), the snapshot sections (`diagnosticsSnapshot` and the per-section builders), the RPC (`DumpDiagnostics`) and the non-RPC entry (`FrontendAPILifecycle.WriteDiagnostics`, the signal path — on the Lifecycle so it never joins the Wails RPC surface; `SetDiagnosticsAgentDir` hands the writer the pre-Init output directory).
- `desktop/diagnostics_signal_unix.go` — the SIGUSR1 handler loop (`startDiagnosticsSignalHandler`, armed by `installDiagnosticsSignalHandler`, logging through the App's logger accessor so a later re-init is observed), the App-side dump call (`dumpDiagnosticsOnSignal`; `diagnosticsDumpFn` is its package-level test seam) and the release recorder (`setDiagnosticsSignalStop`); `desktop/diagnostics_signal_other.go` is the no-op on platforms without SIGUSR1; `desktop/diagnostics_signal.go` holds only the release (`stopDiagnosticsSignalHandler`) — the one untagged piece, since Shutdown calls it on every platform. Everything else stays in the unix file by design: an untagged declaration referenced only from build-tag-excluded files is dead code on the excluded platform, which is exactly what the Windows lint leg (`golangci-lint` unused) catches — the seam is a package var for the same reason (an App field would be unreferenced there).
- `desktop/startup.go` — hands the Phase 0 agent directory to the writer (`SetDiagnosticsAgentDir`) and arms the handler right after Phase 1 (the logger exists); releases it at the end of `Shutdown`, after every teardown step.
- `backend/vector_roots.go` — `VectorRoots.Diagnostics`: the per-root registry snapshot (focus, factory/disable/shutdown flags, every live manager with its status, the roots still draining).
- `core/capcatalog.go` — `CapabilityCatalog.Diagnostics`: the skill/agent catalog's directory bookkeeping (kinds, watcher state, generation, scan counts) and set counts.
- `backend/config/paths.go` — `DiagnosticsDir` (`<agentDir>/diagnostics/`), shared with the vector-index bundle.
- `core/vectorindex/manager.go` — `GoroutineDump`: the 512 KiB-capped all-goroutine stack dump both bundles and the stall watchdog share.
- `frontend/src/components/settings/DiagnosticsSettings.tsx` — the Settings → General block (right after Log Level); `frontend/src/api/diagnostics.ts` is the RPC wrapper. The block renders on every host and transport; its hint (`diagnosticsHint.ts`) names the SIGUSR1 fallback only on a LOCAL macOS/Linux host (`!isWebTransport() && (isMacHost() || isLinuxHost())`) — `isMacHost`/`isLinuxHost` read the client's navigator strings, while the handler is a property of the desktop host process, so over the web-access transport the sentence is withheld (the client OS says nothing about the host).
- `frontend/src/components/settings/DiagnosticsSettings.test.tsx` — the block's contract test, including the hint's host/transport gating (SIGUSR1 named on local macOS/Linux, withheld on Windows and over the web transport).
- `backend/frontend_api_diagnostics_test.go`, `desktop/diagnostics_signal_unix_test.go`, `core/capcatalog_diagnostics_test.go` — the contract tests; the signal test sends a REAL SIGUSR1 to the test process.

## Core Types

```go
// DiagnosticsDump is what both writers return.
type DiagnosticsDump struct {
    Path      string // under <agentDir>/diagnostics/
    Bytes     int64
    Truncated bool   // the goroutine dump hit its 512 KiB cap
    Trigger   string // "rpc" | "signal" — DiagnosticsTriggerRPC / DiagnosticsTriggerSignal
}
```

Bundle layout — one file, `c0wrk-<UTC-nanosecond-stamp>.txt`, mode 0600:

```
c0wrk diagnostics
collected: <RFC3339Nano, UTC>
trigger: rpc | signal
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
   └─ SIGUSR1 ────────▶ signal loop ─────▶ WriteDiagnostics("signal") — NEVER waits │
   (darwin/linux)        (coalesced,                                             │
                         failure → Warn, keeps serving)                           ▼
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

Lifecycle of the signal handler: `Startup` hands the Phase 0 agent directory to the writer (`SetDiagnosticsAgentDir`) and arms the handler right after Phase 1, so a hang in Phase 2 (a first-run tool install) or later still answers SIGUSR1 — the writer degrades its sections rather than waiting for the seed, and the pre-seed directory lets it write a bundle before `Init` publishes the seed. Released at the END of `Shutdown`: a wedged teardown step is exactly what a dump should still capture. The loop goroutine is joined by the stop function; a second stop is a no-op.

## Invariants

- Nothing is written without an explicit trigger: the RPC and the SIGUSR1 handler are the only writers, and neither runs on a schedule, a stall, or a crash.
- The bundle file is created 0600 with `O_EXCL`: a pre-existing file is never overwritten and never re-permissioned, and every collection is its own UTC-nanosecond-named file under `config.DiagnosticsDir(agentDir)`.
- The goroutine section is present in every bundle, including one written before the backend finished initializing. It is captured FIRST — a pure `runtime.Stack` that never blocks — and every lock-taking snapshot section runs under a bounded timeout, so a backend lock hang (the case the signal handler exists for) still yields a bundle; a timed-out section carries `error: "section timed out"`.
- The signal path never waits for the seed and never reads a seed field without the `seedPublished` edge: an unpublished seed yields `app.sections_ready=false` and the seed-backed sections (sessions, projects, mcp, capability_catalog) carry `error: "backend not ready"`; the instance logger is read only through that edge (otherwise the record goes to `slog.Default()`). The pre-Init output directory comes from the dedicated pre-seed directory `Startup` hands the writer (`SetDiagnosticsAgentDir`), not from the seed field `agentDir`, which is read under `configMu` only once the seed is published.
- A section whose source is unavailable records the cause in its own `error` field; it never fails the bundle. The RPC fails when there is no agent directory, the diagnostics directory or bundle file cannot be created, or the bundle cannot be written or closed.
- The MCP section is the `GetMCPStatus` wire shape — names, transport, connection state, tool names, error, per-context modes; never args, env or headers.
- The `capability_catalog` skill/agent lists are the RPCs' public rosters: a `hidden: true` Subagent Profile is excluded, as `ListAgents` excludes it.
- The snapshot is read-only: `CapabilityCatalog.Diagnostics` and `VectorRoots.Diagnostics` probe, scan, watch and build nothing — a diagnostics dump must not change the state it reports. The `capability_catalog` skill/agent lists come from the catalog's already-cached sets only (`CachedSkillDescriptors` / `CachedAgentDescriptors`); a cold or stale cache leaves the list empty with an explicit cold error instead of building. Registry bookkeeping is copied under the registry lock and each manager's status is read outside it (a status read takes the manager's own locks, never under the registry's).
- The SIGUSR1 loop survives a failed dump (one Warn with the cause) and keeps serving later signals; signals arriving while a dump is in flight are coalesced (a buffer of one). It logs through the App's logger accessor at each record, so a later logger re-init (`maybeReinitLogger`) is observed rather than writing to a closed bootstrap sink.
- Both triggers produce the same structure from the same inputs; only the header's `trigger` line and the result's `Trigger` differ, so a reader can tell a click from a signal without opening the logs.
- The handler is armed on darwin and linux only; on Windows the RPC is the only writer and the Shutdown-side release is a nil-guarded no-op.

## Configuration

No knobs. The directory is fixed by `config.DiagnosticsDir(agentDir)`; the goroutine dump cap is `core/vectorindex`'s 512 KiB constant (`maxShutdownDumpBytes`); the handler's signal is `SIGUSR1`.

## Extension Points

- A new section: add a struct with an `error` field, a builder method on `FrontendAPI` that is empty-safe without its source, a field on `diagnosticsSnapshot`, and one `writeDiagnosticsSection` line in the renderer. Fill it inside the seed-published branch unless it is readable without the seed.
- A new trigger: call `FrontendAPILifecycle.WriteDiagnostics` with a new `DiagnosticsTrigger*` constant — the trigger is recorded in the header and the result. Keep the entry on the Lifecycle (never a Wails-bound method).
- Per-root registry facts: extend `VectorRootsDiagnostics` — copy under `vr.mu`, read manager state after unlocking.
- Catalog bookkeeping: extend `CapabilityCatalogDiagnostics` under `c.mu`; the snapshot stays a pure read.

## Related Specs

- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the `DumpDiagnostics` / `DiagnosticsDump` contract rows.
- [workspace.md](workspace.md) — the per-root registry `vector_roots` reports on, and the sibling vector-index bundle (`DumpVectorIndexDiagnostics`: same directory, same goroutine dump, a vector-only snapshot).
- [capabilities.md](capabilities.md) — the capability catalog whose bookkeeping `capability_catalog.catalog` reports.
- [crash-logging.md](crash-logging.md) — the automatic crash/exit evidence system this domain complements; it owns SIGTERM/SIGINT/SIGHUP and leaves SIGQUIT to the runtime, this domain owns SIGUSR1.
- [frontend/settings-search.md](frontend/settings-search.md) — the `general:diagnostics` search unit (placed right after `general:log-level`).
- [../architecture/data-flow.md](../architecture/data-flow.md) — the startup phase where the signal handler is armed.

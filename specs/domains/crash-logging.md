# Crash & Exit Logging

## Purpose

Guarantees that the fact and the cause of ANY application termination — crash, kill, signal, or clean quit — leave evidence on disk. Motivated by a real incident (2026-08-28): the app "disappeared" mid-session with an empty debug log; forensics (macOS unified log + SQLite message timeline) later proved a clean window-close quit, but nothing in c0wrk's own logs could distinguish that from a crash. This subsystem removes that ambiguity.

## Coverage matrix

| Cause | Evidence written |
| ----- | ---------------- |
| Panic in any goroutine | Go runtime dump → fd 2 → `logs/stderr.log` |
| Runtime fatal error (OOM, deadlock detector) | Go runtime dump → fd 2 → `logs/stderr.log` |
| SIGSEGV/SIGQUIT/SIGABRT in Go code | runtime dump (stderr.log) + OS crash report (.ips) |
| Native crash (WebKit/ONNX, cgo) | OS crash report only; next-start marker warning points at it |
| SIGTERM/SIGINT/SIGHUP | signal line in `logs/stderr.log` before default-disposition death |
| SIGKILL / OS OOM-kill (uncatchable) | liveness marker survives → WARN at next start |
| Clean quit (close button, Cmd+Q, updater quit) | `application shutdown: starting/complete` INFO in session log + exit-code banner |

## Mechanism

1. **fd redirection (`redirect_unix.go` / `redirect_windows.go`)** — `install` dup2's the capture file's descriptor onto fd 1 and 2 (Unix). This is required (not merely assigning `os.Stdout`/`os.Stderr` variables) because the Go runtime writes panic/fatal dumps with raw `write(2)` on fd 2, and native libraries do the same; none consult Go-level variables. The default `log.Logger` (and therefore `slog.Default()`) is rewired via `log.SetOutput` so pre-Startup slog output is persisted. On Windows, only the Go-level variables are redirected (GUI processes have no C-level stderr); marker detection still covers abnormal exits.
2. **Append-only `stderr.log`** with a startup banner (`pid`, version, commit, start time) and an exit banner (exit code, uptime). Rotation at 4 MiB renames to `stderr.old.log`; content is never truncated. Banners delimit runs in the shared file.
3. **Termination signals** (`SIGTERM`, `SIGINT`, `SIGHUP`) are logged, then re-raised after `signal.Reset` so the process keeps its true exit-by-signal cause. `SIGQUIT` is intentionally NOT intercepted: Go's default handler dumps every goroutine stack to stderr — that dump is the evidence. `SIGUSR1` is not a termination signal here either: the on-demand diagnostics handler ([diagnostics.md](diagnostics.md)) owns it (darwin/linux) and answers it with a bundle under `diagnostics/`, never a re-raise.
4. **Liveness marker `app.running.json`** (pid, version, commit, started_at, stderr_log) is written at startup and removed ONLY on clean exit (`mainImpl` after `wails.Run` returns), and only when the marker still records this process's pid — a marker overwritten by a concurrently started instance stays in place, preserving that instance's evidence. A surviving marker proves abnormal termination even when nothing could be logged (SIGKILL, power loss). At Install a leftover marker is stashed as `app.running.prev.json` instead of being overwritten. Because a second instance's Install would stash the *running* first instance's live marker and then orphan its own (the Wails single-instance relay exits via `os.Exit(0)` inside `wails.Run`, skipping `RemoveMarker`) — fabricating an unclean-shutdown warning at the next start — `mainImpl` gates installation on the app-level single-instance lock ([ADR-075](../decisions/075-single-instance-lock.md)): a process that finds `~/.c0wrk/app.lock` already held never installs the capture at all.
5. **Startup reporting** — `crashlog.ReportUncleanShutdown(log, logDir)` runs in `App.Startup` after the logger reinit (`maybeReinitLogger`), so the report lands in the session log of the current run even when a non-default `log_level` swaps the file. When the stashed pid is still alive (`processAlive`: signal 0 on Unix, `OpenProcess` on Windows), an overlap WARN is logged instead of an unclean-shutdown WARN — two instances ran concurrently or the OS recycled the pid, so a crash cannot be concluded. Otherwise it logs the unclean-shutdown WARN (prev pid/version/start, pointer to `stderr.log`, its rotated copy `stderr.old.log`, and the OS crash-report directory). Either way the stashed marker is consumed. The call RETURNS whether the previous run genuinely crashed (true only for the dead-pid marker; live pid, unparsable marker and read failure are not crashes): `App.prevRunCrashed` stores the verdict for the tray's crash-loop self-heal ([tray.md](tray.md)).

## Key Files

- `backend/crashlog/crashlog.go` — `Install`, `Capture` (nil-tolerant `RemoveMarker`/`LogExit`), marker stashing, rotation, `ReportUncleanShutdown`; `ForceExit(code)` runs the clean-exit hooks (`RemoveMarker` + `LogExit`) on the process-wide capture (`currentCapture`, published by `install`) and then `os.Exit` — the forced-exit path the desktop shutdown watchdog uses when the normal `main` return is never reached. `StderrLogPath(logDir)` plus the `RunBannerPrefix`/`ExitBannerPrefix` run delimiters are the capture's read side: the Linux webview GPU watchdog snapshots the append-only file's offset at arm time and scans only this run's tail for the DMABUF grey-window signatures, and the next-start post-mortem splits the file into runs by those banners to inspect the PREVIOUS one. A launch whose stderr is therefore unobservable (install failed, or the opt-out below) makes the GPU policy resolver demote a fresh `auto` to `never` — see [webview-gpu-policy.md](webview-gpu-policy.md)
- `desktop/shutdown_watchdog.go` — the last-resort teardown watchdog loop (deadline policy in `core/shutdown`: `shutdown.hardDeadline`; unset resolves to `shutdown.DefaultHardDeadline()` = 60 s, the historical floor sitting above the cumulative worst-case teardown ceiling over the sequential bounded steps): a wedged `App.Shutdown` past the deadline logs at Error and forces exit through `crashlog.ForceExit(0)`, so a forced-but-legitimate quit still removes the marker and writes its closing banner instead of being misreported as a crash on the next launch
- `backend/crashlog/process_unix.go` — pid liveness probe (signal 0; EPERM = alive; darwin/linux)
- `backend/crashlog/process_windows.go` — pid liveness probe (OpenProcess; ERROR_ACCESS_DENIED = alive)
- `backend/crashlog/redirect_unix.go` — dup2-based fd redirect + signal re-raise (darwin/linux)
- `backend/crashlog/redirect_windows.go` — Go-variable redirect + exit-based re-raise
- `main.go` — installs capture before `NewWailsLogger` (opt-out `C0WRK_DISABLE_CRASH_CAPTURE=1`, exact value; gated on the single-instance lock, ADR-075); removes marker on clean return; logs exit code before `os.Exit`
- `core/instancelock` (`instancelock.go`, `lock_unix.go` with `flock`, `lock_windows.go` with `LockFileEx`) — `AcquireSingleInstanceLock` / `InstanceLock`: the app-level advisory lock (`~/.c0wrk/app.lock`, path from `config.SingleInstanceLockPath`) whose held/unheld answer gates the crash-capture install; the desktop Wails option rides `desktop/singleinstance.go`
- `desktop/startup.go` — `ReportUncleanShutdown` call after the logger reinit; explicit `application shutdown: starting/complete` INFO logs in `App.Shutdown`, with the session log closed after the `complete` record so the closing bracket always persists

## Invariants

- The marker is removed on clean exits only, and only when it records this process's pid; panic paths deliberately skip removal so the next start reports the crash.
- Wails' own quit paths never bypass `App.Shutdown` (OnShutdown hook), and the session log closes after the final `application shutdown: complete` record, so a clean quit always ends with a closing bracket; an abrupt log end means abnormal termination by construction. The one bounded exception is the shutdown watchdog (`desktop/shutdown_watchdog.go` over `core/shutdown`'s deadline policy, `shutdown.hardDeadline`): a teardown wedged past the deadline forces exit, and that forced path deliberately runs `crashlog.ForceExit` so it too removes the marker and writes its exit banner — a forced quit is still not misreported as a crash.
- The forced exit (the shutdown watchdog) and every normal exit share the same clean-exit hooks: `crashlog.ForceExit` performs `RemoveMarker` + `LogExit` on the process-wide capture before `os.Exit`, so the surviving-marker / missing-banner "unclean shutdown" signal cannot be fabricated by a legitimate forced quit.
- An unclean-shutdown WARN requires the stashed marker's pid to be gone; a live pid yields an overlap WARN (concurrent instances or pid reuse).
- The `--self-update` helper child process never installs the capture (it returns before `Install`), so the updater's lifecycle does not touch the parent's marker or stderr.log.
- A second-instance relay process never installs the capture either ([ADR-075](../decisions/075-single-instance-lock.md)): `mainImpl` probes `instancelock.AcquireSingleInstanceLock` (`~/.c0wrk/app.lock`, path from `config.SingleInstanceLockPath`) before `Install`, and a held lock means the process lives only to relay its launch data through the Wails `SingleInstanceLock` and exit — no marker stash, no marker write, no fd redirection. The probe fails open (a broken lock file is treated as first instance), so the gate can never brick startup.
- `C0WRK_DISABLE_CRASH_CAPTURE=1` (env) skips installation — dev ergonomics for `wails dev` live console output; production builds must never set it.
- Existing layers remain: top-level `recover` in `mainImpl` logs main-goroutine panics via slog before re-panicking; `desktop/wails_logger.go` persists Wails-internal Fatal/Error to `wails.log`.

## Non-goals

- No quit interception logic of its own: window-close interception lives in the exit guard (`desktop/exit_guard.go`, `OnBeforeClose` → `app:exit_requested` → frontend `ExitConfirmDialog` → `ConfirmExit`; see [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md)). Every confirmed quit still funnels through `App.Shutdown`, so the closing-bracket invariant above is unaffected (the shutdown watchdog's forced exit is the one bounded exception, and it routes through `crashlog.ForceExit`); an abrupt log end remains abnormal termination by construction.
- No in-process capture of pure native crashes (WebKit/ONNX) — those are covered by OS crash reports (.ips) plus the next-start marker warning.

# Verify on Edit

## Purpose

Mechanical edit verification: after every successful `write_file` / `edit_file` in a CODE task, c0wrk runs a user-configured verification command (tests, linter, build) and injects its truncated output back into the agent context as a system observation. This replaces self-attested "done" claims with an edit → verify → result cycle the model cannot skip.

## Key Files

- `backend/config/config.go` - `VerifyOnEditConfig` (`executor.verify_on_edit.{enabled, command, timeout, max_output_chars}`)
- `config.example.yaml` - documented example block (default off)
- `backend/config/verify_on_edit_test.go` - config parsing/timeout fallback tests
- `backend/configadapter.go` - maps `VerifyOnEditConfig` into `core.BuilderVerifyOnEditConfig`
- `core/builder.go` - `Build` arms the runner when enabled AND a workspace is active
- `core/verify_on_edit.go` - `buildEditVerifyRunner` (the runner itself), `parseVerifyOnEditTimeout` (invalid/empty → 2m fallback), `parseExitStatus`, `Orchestrator.verifyOnEditForMode` (CHAT suppression)
- `core/tools/registry_unattended.go` - `ToolRegistry.ExecuteUnattended` — the confirmation-free execution path with every hard security gate intact
- `core/orchestrator.go` / `core/conductor.go` - plumbing into `OrchestratorDeps` / `conductorDeps` → `core/executor.Executor.SetVerifyOnEdit` (engine executor)
- `core/orchestrator_e2s.go` / `core/e2s/loop.go` - the E2S loop arms the same runner (`Config.EditVerify` / `Config.EditVerifyMaxChars`), debounced once per action whose dispatch contained a successful `write_file`/`edit_file`
- `core/executor/verify_on_edit.go` - SDK-side debounce, `EditVerifyResult`, `FormatVerifyNote` (rune-safe output truncation)
- `core/conductor/conductor.go` - `ConductorConfig.VerifyOnEdit` wiring into the executor
- `core/prompts/orchestrator_system.md` / `core/prompts/orchestrator_lite.md` - the two "Edit → Verify Cycle" prompt sections instructing the model to fix failures before finishing

## Core Types

```go
// c0wrk side (core/verify_on_edit.go) — the runner is built ONLY from config.
type EditVerifyRunner = agent.EditVerifyRunner // func(ctx) agent.EditVerifyResult

type VerifyOnEditConfig struct {
    Enabled        bool   // master switch, default false
    Command        string // shell command; required when enabled
    Timeout        string // Go duration; empty/invalid falls back to 2m; capped by timeouts.bashMaxTimeout
    MaxOutputChars int    // 0 → agent.DefaultVerifyOnEditCap (4000)
}
```

The runner marshals `{command, timeout, working_directory}` and calls `registry.ExecuteUnattended(ctx, tools.ShellExecToolName(), input)` — the platform shell tool (`bash_exec` on Unix, `posh_exec` on Windows; both share the input schema, the `[Process killed: timeout exceeded]` marker, and the trailing `exit status N` exec error, so the mapping below is platform-portable). The verify command therefore executes under the operator's `shell_exec` launch-shape override when one is configured ([ADR-058](../decisions/058-shell-execution-override.md)) — author it in the declared shell's syntax. The result maps to `agent.EditVerifyResult{Output, ExitCode, TimedOut, Timeout, Err}` (timeout detected via the `[Process killed: timeout exceeded]` marker, exit code parsed from the trailing `exit status N`). The configured timeout is clamped to `timeouts.bashMaxTimeout` (with a warning logged) because the shell tool enforces its own `MaxTimeout` on every command — without the clamp, a larger `verify_on_edit.timeout` would silently never take effect, and `EditVerifyResult.Timeout` echoes the effective limit into the timeout note.

## Flow

```
config.yaml executor.verify_on_edit.enabled=true
  → builder.Build: buildEditVerifyRunner(sessionRegistry, workspace, command, timeout, bashMaxTimeout, logger)
  → OrchestratorDeps.VerifyOnEdit → conductorDeps.verifyOnEdit
  → RunConductor → conductor.ConductorConfig.VerifyOnEdit
  → executor.SetVerifyOnEdit(runner, maxOutputChars)
  → per response group with ≥1 successful write_file/edit_file:
      runner() runs ONCE (debounced per group)
      FormatVerifyNote → "[verify_on_edit] …" appended to the group's last
      observation (before ToolResult emission: both LLM context and UI see it)

E2S tasks arm the same runner through core/e2s Config.EditVerify, debounced
once per action whose dispatched sub-calls contained a successful edit.
```

A pending verification also flushes at the two boundaries that would otherwise
drop it: an implicit text-only finish (the note lands in the final output) and a
pause checkpoint (the note is recorded as a user-nudge step so a resumed run
sees it). The checkpoint flush runs under its own short SDK budget — 5s,
`defaultVerifyOnEditCheckpointBudget`, not host-configurable — so a pause stays
a prompt cooperative stop: the budget is the deadline of the context the runner
receives, so a cancellation-honoring runner returns its ordinary timeout note,
and the flush waits a further 250 ms abandon grace
(`verifyOnEditCheckpointAbandonGrace`) for that result before dropping a runner
that ignores cancellation and recording a synthetic "verification did not
complete within the pause-checkpoint budget" nudge in its place. Both notes
leave the edit unverified and let the pause proceed on time.

Suppression points: No Project (CHAT) mode (`verifyOnEditForMode` → nil) and specialized passes (`RunConductor` nils `deps.verifyOnEdit` when `systemPromptOverride != nil` — the goal-derivation and independent-verifier passes). Goal-loop iterations keep the runner armed like any CODE-task Conductor run ([ADR-139](../decisions/139-goal-generator-verifier-cycle.md) removed the former goal-loop suppression point, whose rationale — mechanical verification "duplicating what the executor of the underlying task already reports" — was tied to the self-declared verdict channel that decision removed).

## Security Model

The command ALWAYS originates from user configuration, never from model output — which is why running it requires no interactive confirmation. `ExecuteUnattended` nevertheless keeps every hard gate, fail-closed:

1. structural input validation (`sdktools.ValidateToolInput` — required keys, declared types, unknown keys, recursively into nested objects and array items),
2. disabled tools (No Project mode),
3. execute-group policy `deny`,
4. **canonical** hard safety reasons (judge + symlink detection + managed-worktree traversal, canonicality checked independently for each signal) — a canonical hard reason (blocklist match, a flowsh control — exfiltration flow / privilege escalation / system-path write / destructive write outside the session roots / download cradle —, a symlink escape, or a managed-worktree traversal) blocks outright because there is no confirmation flow to escalate to. A **non-canonical** hard reason — most notably the flowsh ⊤ limitation `command_unbounded_analysis` ("the analyzer could not bound this command") — passes: the command is the user's own verification config and an analysis limitation is not grounds to break the opted-in verification loop (`./x.sh`, an unknown CLI's `--version`).

For shell tools the deterministic flowsh analysis is computed once per call and attached for the tool's Judge exactly as in `Execute` (ADR-052).

**The `.aiignore` access boundary does not gate the verify command.** The command is user configuration, never model output, and the boundary exists to constrain the model's read surfaces ([ADR-162](../decisions/162-aiignore-access-boundary-and-lazy-ignore-resolution.md)). The runner therefore replaces the task context's ignore checker with a no-op (`core/verify_on_edit.go` `operatorAuthoredIgnore`) before the unattended dispatch: `ExecuteUnattended` honours a judge `Deny` like every dispatch path, and that floor never fires for the verify command. Every other hard gate above — blocklist, canonical flowsh criteria, symlink/worktree traversal — applies to it unchanged. Pinned by `core/verify_on_edit_aiignore_test.go` (`TestEditVerifyRunner_UngatedByAIIgnore`, `TestExecuteUnattended_HonoursJudgeDeny`).

Deliberately skipped (input is fixed config, not model output): pre/post-execute hooks, advisory judging of soft reasons, HITL confirmation. `ExecuteUnattended` must never be wired into a model-facing tool-execution path.

## Invariants

- The verification command comes exclusively from `executor.verify_on_edit.command` in user config; the model cannot set, change, or suggest it.
- The runner is nil (feature fully inert) when disabled, when the command is empty, or when no workspace is active.
- Verification runs on ordinary CODE-mode Conductor turns — goal-loop iterations included — and on E2S actions with a workspace active; CHAT (No Project) mode and prompt-overridden specialized passes (goal derivation, independent verifier) suppress it.
- A successful edit marks the run dirty; the command runs at most once per response group (Conductor) or per action (E2S) — debounce — never twice for the same edit.
- Failed edits, reads, and rejected tool calls never trigger verification.
- Injected output is capped (`max_output_chars`, SDK default 4000) with an explicit truncation marker; the cut is rune-safe (never splits a multi-byte UTF-8 rune).
- A positive exit is reported as `VERIFICATION FAILED`; a timeout and a negative (blocked-or-killed) exit are reported as `NOT verified` — never as a pass.
- The effective timeout is `min(executor.verify_on_edit.timeout, timeouts.bashMaxTimeout)`; a clamp logs a warning and `EditVerifyResult.Timeout` carries the effective limit into the timeout note, so the model is never advised to raise a knob that cannot take effect. A pause-checkpoint flush additionally bounds that same run by the SDK's 5s checkpoint budget.
- Fail-surface mapping is exact: infrastructure failures (input marshaling, registry execution errors) surface as the `Err` note ("could not run verification command"); policy/blocklist/canonical-criterion denials and signal kills carry no `exit status N`, so they parse to a negative exit code and surface as the `ExitCode < 0` note ("verification command did not complete (blocked or killed — no exit code). The edit was NOT verified"). Either way the edit is never reported as verified — never as a silent pass.
- The verify command is ungated by the `.aiignore` access boundary: the runner replaces the task context's ignore checker with a no-op, so the unattended path's judge-Deny floor never fires for it, while every other hard gate applies unchanged.

## Related Specs

- [tool-system/README.md](tool-system/README.md) — the registry pipeline and the gate order `ExecuteUnattended` keeps
- [../decisions/052-flowsh-command-analysis.md](../decisions/052-flowsh-command-analysis.md) — the deterministic shell analysis and the canonical / non-canonical hard-reason split
- [../decisions/058-shell-execution-override.md](../decisions/058-shell-execution-override.md) — the `shell_exec` launch shape and declared dialect the verify command inherits
- [../decisions/162-aiignore-access-boundary-and-lazy-ignore-resolution.md](../decisions/162-aiignore-access-boundary-and-lazy-ignore-resolution.md) — the `.aiignore` access boundary the verify command is deliberately exempt from
- [../architecture/security-model.md](../architecture/security-model.md) — the policy-independent judge-Deny floor `ExecuteUnattended` honours
- [e2s.md](e2s.md) — the E2S loop's per-action arming of the same runner

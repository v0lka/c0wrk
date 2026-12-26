# ADR-136: First-class waiting tools — `wait`, `wait_for_one`, `wait_for_all`

## Status

Accepted

> **Historical scope (2026-12-06):** The former short-circuit replay owner and companion implementation in Decision’s Wiring paragraph, and the old engine attribution and source path in the per-call-ceiling amendment, are provenance. The executor now enforces the exemption in `core/executor` using the shared wait-name set from `fl1nt/agent`. The amendment’s unconditional exemption still governs; the earlier replaceable-default behavior remains historical.

## Context

The agent had no sanctioned way to wait. When a dev server needed a few seconds to come up, the only tool that could pause the loop was the shell: `bash_exec("sleep N")`. That costs a shell call per pause, renders as a command in the UI (indistinguishable from real work), runs under the shell policy/judge and the executor's per-call timeout, and says nothing about *what* was being waited for. For async delegations the situation was worse: `delegate(mode: async)` returns immediately with an id and pointed at `read_step_output`, so a Conductor that needed the result either polled `read_step_output` in a loop (burning iterations and possibly reading a partial result), slept through the shell and hoped, or called `finish` and bounced off the finish guard — which named `read_step_output` as the only way to wait for a result that `read_step_output` cannot wait for.

The delegation registry already recorded every settle (`Complete`, `CompletePaused`, `Cancel`) but exposed no signal a waiter could observe: `Done(id)` closes on a goroutine's *exit*, deliberately not on `Cancel`, and is per-delegation — it is the auto-retry seam, not a wake-up broadcast.

## Decision

Three `system`-group, always-allowed tools, registered in `RegisterBuiltinTools` next to `delegate`/`cancel_delegation`:

- **`wait`** — `{seconds: number}` (required). Blocks on a `time.Timer` racing `ctx.Done()`. `seconds <= 0` (or missing) is `invalid_call`; `seconds > 600` is clamped to **600** and the result says so (`Waited 600s. (clamped from 1000s to the 600s maximum)`). Success is `Waited Ns.`; a cancelled run returns `ctx.Err()` from `Execute`, never a "Waited" text. Available to every agent (Conductor, subagents, plan-step executors, E2S).
- **`wait_for_one`** — `{delegate_id, timeout?}`. Resolves `DelegationRegistryFrom(ctx)` (nil → error result), rejects an unknown id with an error naming it, then parks on the registry's broadcast until that delegation is terminal. Returns one `### id` block with `Status:` and `Output:`/`Error:` (`IsError: false`, including for failed/cancelled/paused delegations).
- **`wait_for_all`** — `{delegates: string[] (minItems 1), timeout?}`. Same loop over every id: duplicates collapse, **every** unknown id is named in one error before any waiting, returns when the LAST id settles with one block per id.
- **Timeouts (`wait_for_*`)**: default **120 s**, `<= 0` → `invalid_call`, `> 600` clamped. Expiry is **not an error**: `Still running after Ns: id (status), …` plus the hint to call again or `cancel_delegation`. Terminal = completed / failed / cancelled / paused.
- **Error classes**: malformed input, non-positive `seconds`/`timeout`, empty `delegates` → `invalid_call`; missing registry and unknown ids → `ErrorResult` with the **zero** kind (execution class).

**Registry wake-up signal.** `DelegationRegistry` gains a broadcast `changed chan struct{}` (created open by both constructors) and `StateChanged() <-chan struct{}`; `notifyLocked()` closes-and-replaces it and is called on **every exit path** of `Complete`, `CompletePaused` and `Cancel` (`defer` ahead of the unlock). `Register` and `Start` never signal. The wait loop takes the channel **before** reading state, which is the lost-wakeup guard: a transition either closes the channel the waiter already holds or happened before it was taken, so the state read sees it. A close (not a send) is what makes it a broadcast to any number of waiters.

**Wiring.** `wait_for_one`/`wait_for_all` join `conductorOnlyToolNames` (stripped from every regular subagent), the redelegating re-add loop (`delegate`, `cancel_delegation`, both waits — by registry lookup), `delegationCatalogFor`'s `Allow(...)` (the launcher-present signal), both verifier exclusion sets, and `e2sStrippedToolNames`; `wait` stays out of all of them. `wait` joins the E2S watchdog's `toolCallTimeoutExemptTools`. All three join `coreNonCacheableToolNames` (the eager tool-result cache behind `tool_result_read`) so a later read can never hand back a stale "Waited 5s." or a `wait_for_*` listing that describes a registry state that has moved on; the sp4rk short-circuit replay is a whitelist the waits are not on, so a replayed wait cannot skip the wait in the first place. The sp4rk side (companion change) exempts the three names from the executor's circuit breaker, the repeat-identical-call breaker and the per-call tool timeout — standalone calls; an identical WHOLE `batch` re-issued every turn is still keyed by the batch repeat detector, so a batched poll must vary the batch or use standalone wait calls to stay under its nudge/abort ladder — types the result error class (`ToolResult.ErrorKind`, `InvalidCallResult`), and makes the finish guard's pending-delegations nudge name `wait_for_all(ids)` / `wait_for_one(id)` ahead of `read_step_output`. The `delegate` tool's async result line names the waits first and `read_step_output` as the pull alternative. The waiting guidance in `orchestrator_system.md` / `orchestrator_lite.md` / `e2s.md` / `e2s-lite.md` is NOT a static line: each prompt carries a placeholder (`{waiting_section}` / `{waiting_directive}` / `{waiting_bullet}`) that `prompts.SubstituteWaitingDirective` renders from the run's ADVERTISED set — naming `wait(seconds)`, the two settle waits, or both, and removed when the run holds none (a Model Profiles narrowing or `wait_tools: false`; see `specs/domains/model-profiles.md`, **Prompt rule**). The E2S default `core` preset admits `wait` (`e2sCorePresetTools`) so the prompt never names a tool the catalog rejects, and the E2S anti-spin detector exempts the three waits exactly like the executor's repeat detector (the SAME wait is a poll; an exempt call resets the tracker). The `re_derivation` verifier keeps excluding the waits, so its directive mandates a BLOCKING delegation. Compact one-liners exist for all three and the `subagents` Model-Profiles cluster gains the two waits. Both `wait_for_*` tools carry `Untrusted: true` exactly like `delegate` — they render a subagent's output, which may carry content the subagent read from external sources (ASI07). Under Model Profiles the `wait_tools` knob alone governs the three tools and is narrowing-independent: `false` strips them at every Conductor entry (fresh, `Resume`, and both goal-loop entries), `true` keeps them through the narrowing even unpinned (the filter hands them to `SelectTools` as guaranteed names — the small-model profiles that narrow are the ones that would otherwise fall back to shell sleeps), and the Settings picker therefore never offers them (a pin would be inert in either state); a `/agent` request guarantees the whole delegation lifecycle (`delegate`, `cancel_delegation`, both waits, `read_step_output`) so the narrowing never leaves a launched delegation unawaitable, and the Settings picker omits the waits while the strip is active (see `specs/domains/model-profiles.md`, **Wait tools**). Frontend: three marker cards (`Waiting: 5s`, `Waiting for: del_1`, `Waiting for: del_1, del_2`) whose body is the generic collapsible result block — the still-running listing a timed-out wait returns is a NON-error and must be readable, or it renders exactly like a settled wait.

## Consequences

- The agent never needs a shell `sleep`: a pause is one tool call with a visible purpose, exempt from the per-call timeout by name, and it is never replayed from cache (not on the short-circuit whitelist; not eagerly stored for `tool_result_read`).
- Async delegations are *awaited*, not polled: one `wait_for_all` returns every result at the actual settle time, and the finish guard now points at a tool that can actually wait.
- A `wait_for_*` timeout is a cheap re-wait, never a failure; the delegations keep running.
- Every future settling transition in the registry must call `notifyLocked()` — a transition that does not is a defect that parks a waiter until its timeout (documented as an invariant and in the conductor-tools breaking-change checklist).
- The registry now owns a second channel family (`changed` alongside `doneChans`); the two have distinct semantics (status transition vs goroutine exit) and must not be merged — `Cancel` closes `changed` and deliberately does not close `doneChans`.
- A redelegating subagent gets the waits with `delegate`; a regular subagent does not. The verifier and E2S never see them. Plain `wait` reaches everyone.
- Three more system-group tools that bypass policy by construction (security review: none touches the filesystem, network or a process; they only block and read registry state).

## Alternatives Considered

- **Keep `bash_exec("sleep N")` and document it.** Rejected: a shell call per pause, indistinguishable from real work in the UI, subject to the shell policy/judge and the per-call timeout, and says nothing about what is awaited.
- **Poll `read_step_output` with short `wait`s between probes.** Rejected: blind to the actual settle time (N probes, a partial read when a probe lands early, iterations spent), and it makes the "never sleep to pass" rule the model has to follow into a rule it has to break.
- **Make the finish guard join pending delegations instead of nudging.** Rejected: the Conductor's finish guard is deliberately a gate, not a join — an implicit wait hides the wait from the model and the UI, and a runaway delegation would park `finish` for the whole run. Waiting stays an explicit model decision.
- **Reuse `Done(id)` as the wake-up channel.** Rejected: it closes on the goroutine's *exit* and deliberately NOT on `Cancel`; it is per-delegation and reaped once closed. A `wait_for_all` would need N channels and still miss cancels; the auto-retry seam depends on `Done`'s exact semantics, so changing them was out of the question.
- **Per-delegation `sync.Cond` or a per-waiter registration list.** Rejected: `Cond` has no `select` (it cannot race a timer or `ctx.Done()`), and a registration list needs bookkeeping under the lock plus removal on every exit path. A close-and-replace channel is a broadcast with zero per-waiter state and composes with `select` by construction.
- **Send on a buffered channel instead of closing.** Rejected: a send wakes exactly one waiter per buffer slot; the number of concurrent waiters is not known in advance, and a full buffer would either block the settling path or drop the wake-up.
- **Make `wait_for_*` available to every subagent (not conductor-only).** Rejected: without a registry in context they can only error; advertising a tool that is guaranteed to fail is noise in every subagent prompt. They ride with `delegate` exactly.
- **Report a `wait_for_*` timeout as an error.** Rejected: nothing failed — the delegations are still running, and a non-error listing lets the model re-wait or cancel without the executor's breakers reading a healthy re-wait as a failing tool.
- **Unbounded `seconds` / `timeout`.** Rejected: a mistyped duration (36000 instead of 36) would park the run for ten hours with no way back short of cancelling the task. The 600 s cap bounds the damage and the result names the clamp.

## Related

- [Built-in tools](../domains/tool-system/builtins.md#waiting-tools-wait-wait_for_one-wait_for_all) — bounds, status semantics, error classes, exemptions.
- [Conductor tools contract](../contracts/conductor-tools.md) — conductor-only set, redeleg re-add, catalog allowance, error-class table.
- [Delegation](../domains/orchestration/delegation.md) — the registry's `StateChanged()` wake-up signal and the async "waiting instead of polling" section.
- [E2S](../domains/e2s.md) — `wait` kept and watchdog-exempt, the two waits stripped.
- [Model profiles](../domains/model-profiles.md) — the `subagents` cluster members.
- [Frontend rendering](../domains/frontend/rendering.md) — the three marker cards.
- [ADR-021](021-subagents.md) — subagent delegation; [ADR-083](083-e2s-self-sufficiency.md) — E2S self-sufficiency (why E2S strips the waits); [ADR-024](024-group-policies.md) — the `system` group contract these tools rely on.

## Amendment (wait tools' per-call-ceiling exemption is unconditional)

2026-11-29. The sp4rk engine change this ADR describes exempted the three
wait names from the executor's per-call tool timeout as members of the
DEFAULT exempt set, which the `timeouts.toolCallTimeoutExemptTools` knob (and
the underlying `Executor.SetToolCallTimeoutExempt`) replaces wholesale — so
an explicit config list omitting the wait names (or an explicit empty
"no exemptions" list) could still hand the waits to the ceiling, and the
config surface had to warn operators to keep the names. From this date the
exemption is unconditional instead: sp4rk's `alwaysExemptWaitTools`
(`agent/tool_watchdog.go`) keeps `wait`/`wait_for_one`/`wait_for_all` out of
the ceiling's reach regardless of any replacement or cleared set
(`Executor.isToolCallTimeoutExempt` checks it first; pinned by
`TestExecutor_WaitToolsExemptRegardlessOfReplacementSet`), so a replacement
set can only ADD exemptions for a host's own long-running tools — it can
never remove the waits'. The E2S watchdog's own non-configurable exempt set
and every other part of this decision are unchanged; the retired
"keep the three names in any explicit list" guidance and the wait names in
the config example line are consequences of this amendment.

## Amendment (parked waits are interruptible by user actions)

2026-12-26. The wait tools this ADR decided were uninterruptible: once a
wait parked, the only ways out were its own timeout or cancelling the whole
task, so a user watching a `wait` outlast its purpose — or a live message
arriving while a `wait_for_all` parked — had no lever short of Stop. From
this date a parked wait can be ended early by a user action, and the
interrupt is a USER ACTION, NOT AN ERROR. The run's executor owns one
request-scoped `tools.WaitInterrupter` (`core/tools`; installed at request
entry next
to the pause signal, cleared on exit — `Orchestrator.installWaitInterrupter`),
the wait tools register while parked and select on its signal, and an
interrupted result is `IsError: false` stating exactly the two facts the tool
knows — the wait was ended by a user action, and that is not an error —
without asserting anything about why the user acted or whether the awaited
event happened: `wait` → `Waited {elapsed}s of {requested}s. Interrupted by
the user. Not an error — proceed.`; `wait_for_one`/`wait_for_all` → the
still-running listing behind `Interrupted by the user after {elapsed}s. Not
an error — the delegations keep running.` (nothing is cancelled; an interrupt
that lands on a list that settled in the render window degrades to the plain
settled listing, and this path never renders the cause). Two user entries:
the stop-wait button (`FrontendAPI.InterruptWait` → `Manager.InterruptWait`
→ `InterruptParkedWait("")` — the empty reason renders the generic shape;
idle/paused sessions and empty parks answer `(false, nil)`, a normal outcome,
never an error) and the live-send branch, which queues the message FIRST and
interrupts SECOND with the nudge reason (`WaitInterruptNudgeReason`) — the
one cause whose result shape may claim a message follows. Stop keeps priority
over a pending interrupt, and a cancelled run still surfaces `ctx.Err()`,
never an interrupted result. The scope is MAIN-FLOW only: `subagentCtx`,
`redelegTaskCtx` and the goal verifier strip the interrupter from their
contexts, so subagent waits stay non-interruptible (a run wired without an
interrupter keeps the legacy behavior), while the goal-loop turns and E2S
parks carry the request's interrupter. Wiring additions: the per-request
interrupter alongside `activePause`, the `interruptible` flag on the three
wait cards' frontend configs with the main-flow-gated "Interrupt wait" header
action, and the `InterruptWait` row in the session RPC table. Everything else
above — the per-call-ceiling amendment included — is unchanged.
Behavior: [domains/tool-system/builtins.md](../domains/tool-system/builtins.md)
(*User interrupts*), [domains/session-lifecycle.md](../domains/session-lifecycle.md)
(§ Live-send, the interrupt RPC), [contracts/desktop-frontend.md](../contracts/desktop-frontend.md)
(`InterruptWait`), [domains/frontend/rendering.md](../domains/frontend/rendering.md)
(§ Waiting-Tool Cards), [contracts/conductor-tools.md](../contracts/conductor-tools.md)
(wait result contract).

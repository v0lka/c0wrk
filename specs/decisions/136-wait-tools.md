# ADR-136: First-class waiting tools — `wait`, `wait_for_one`, `wait_for_all`

## Status

Accepted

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

**Wiring.** `wait_for_one`/`wait_for_all` join `conductorOnlyToolNames` (stripped from every regular subagent), the redelegating re-add loop (`delegate`, `cancel_delegation`, both waits — by registry lookup), `delegationCatalogFor`'s `Allow(...)` (the launcher-present signal), both verifier exclusion sets, and `e2sStrippedToolNames`; `wait` stays out of all of them. `wait` joins the E2S watchdog's `toolCallTimeoutExemptTools`. All three join `coreNonCacheableToolNames` — a short-circuit cache replay of "Waited 5s." would skip the wait, and a cached `wait_for_*` result would describe a registry state that has moved on. The sp4rk side (companion change) exempts the three names from the executor's circuit breaker, the repeat-identical-call breaker and the per-call tool timeout, types the result error class (`ToolResult.ErrorKind`, `InvalidCallResult`), and makes the finish guard's pending-delegations nudge name `wait_for_all(ids)` / `wait_for_one(id)` ahead of `read_step_output`. The `delegate` tool's async result line names the waits first and `read_step_output` as the pull alternative. One prompt line in `orchestrator_system.md` / `orchestrator_lite.md` ("To pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool") and the `wait`-only equivalent in `e2s.md` / `e2s-lite.md`. Compact one-liners exist for all three and the `subagents` Model-Profiles cluster gains the two waits. Frontend: three body-less marker cards (`Waited: 5s`, `Waiting for: del_1`, `Waiting for: del_1, del_2`).

## Consequences

- The agent never needs a shell `sleep`: a pause is one tool call with a visible purpose, exempt from the per-call timeout by name, and it cannot be replayed from cache.
- Async delegations are *awaited*, not polled: one `wait_for_all` returns every result at the actual settle time, and the finish guard now points at a tool that can actually wait.
- A `wait_for_*` timeout is a cheap re-wait, never a failure; the delegations keep running.
- Every future settling transition in the registry must call `notifyLocked()` — a transition that does not is a defect that parks a waiter until its timeout (documented as an invariant and in the conductor-tools breaking-change checklist).
- The registry now owns a second channel family (`changed` alongside `doneChans`); the two have distinct semantics (status transition vs goroutine exit) and must not be merged — `Cancel` closes `changed` and deliberately does not close `doneChans`.
- A redelegating subagent gets the waits with `delegate`; a regular subagent does not. The verifier and E2S never see them. Plain `wait` reaches everyone.
- Three more system-group tools that bypass policy by construction (security review: none touches the filesystem, network or a process; they only block and read registry state).

## Alternatives Considered

- **Keep `bash_exec("sleep N")` and document it.** Rejected: a shell call per pause, indistinguishable from real work in the UI, subject to the shell policy/judge and the per-call timeout, and says nothing about what is awaited.
- **Poll `read_step_output` with short `wait`s between probes.** Rejected: blind to the actual settle time (N probes, a partial read when a probe lands early, iterations spent), and it makes the "never sleep to pass" rule the model has to follow into a rule it has to break.
- **Make the finish guard join pending delegations instead of nudging.** Rejected: the sp4rk Conductor's finish guard is deliberately a gate, not a join — an implicit wait hides the wait from the model and the UI, and a runaway delegation would park `finish` for the whole run. Waiting stays an explicit model decision.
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

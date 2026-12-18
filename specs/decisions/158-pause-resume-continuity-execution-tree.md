# ADR-158: Pause→Resume Continuity for the Execution Tree

## Status

Accepted — extends [ADR-048](./048-unified-recovery-ledger.md): the unified recovery ledger, its one-directional unit lifecycle and the single settlement funnel it established are kept, and the funnel's `paused` row changes in one respect — the relaunched unit's outcome is now **substituted into the parent's interrupted step** instead of being summarised to the model. The verifier-pause recovery ADR-048 introduced (a pause inside the verification pass is a pause, never a rejection) is kept and completed: a paused verification pass is **resumed from its checkpoint**, not re-run. [ADR-139](./139-goal-generator-verifier-cycle.md)'s verifier pass ("it never resumes from a checkpoint") is amended accordingly.

## Context

Pause/resume is cooperative: the universal pause signal is checked at every step boundary of every conductor run, the executor stops with `agent.ErrPaused`, and the task is persisted as paused. What happens next is the subject of this ADR.

Today a pause **unwinds** the execution tree and a resume **relaunches** it, then tells the model what happened. That is a notification protocol, not state restoration, and it loses the one piece of state the system cannot re-derive: the model's own decision.

1. **The interrupted call is not in the checkpoint.** When the pause trips while a tool call is in flight, the executor's pause arm (`core/executor/executor_run.go`, `processToolCalls` — the `isPauseError` branch) abandons the tool and returns the checkpoint with the comment *"treat the tool's side effects as having possibly occurred even though the run does not record its step"*. The assistant step that carried the call — the thought, the reasoning and the `delegate`/`execute_plan` action — was received from the provider and is in memory, but is discarded together with the call's context. On resume the model sees a trajectory that ends one step *before* its own decision and decides again.
2. **When the step is recorded, its observation describes the mechanism.** `buildDelegateToolResult` (`core/tools/delegate.go`) renders a paused delegation as *"(paused by the user at a step boundary; its partial trajectory is checkpointed and the system resumes it automatically when the task resumes)"*; `buildExecutePlanResult` (`core/tools/execute_plan.go`) renders *"Plan execution paused by the user — … Paused steps are checkpointed; the system continues the plan automatically when the task resumes."* The mainline resume wave (`resumePausedWork` / `resumeUnits`, `core/orchestrator.go`) then appends *"## Auto-resumed subagents — … have been settled by the system"* (and the sub-delegation counterpart) to the reconstructed task message. Every one of these is a system text about pause/resume placed in front of the model.
3. **The verification pass is not a resumable unit.** A pause inside the goal verifier checkpoints its in-flight delegates in the ledger correctly (ADR-048), but the `goal_verification` container is left `running` with an empty trajectory — the verifier's own steps are not saved — and `resumeGoalLoop` re-enters the generator: the interrupted turn runs again, a new claim is produced and a **new** verification pass starts, which may delegate different work and ignore the paused delegates. This is the behaviour the domain spec prescribes, not an accident: [goal-mode.md](../domains/goal-mode.md#independent-verification) (*"it never resumes from a checkpoint"*), the flow diagram's *"Resume re-runs verification"*, and [delegation.md](../domains/orchestration/delegation.md#durable-unit-ledger-and-resume-relaunch) (*"an isolated pass is re-derived by the loop that owns it"*).

The observed failure that motivated this ADR is the third point compounding with the second: a goal task paused during its verification pass, resumed after an app restart, re-ran the generator turn, started a fresh pass whose model chose different delegations than the paused ones, and the pass's LLM call then expired under the adaptive request budget — the loop synthesized a rejection and a remediation turn that nobody had asked for (the verdict side is [ADR-159](./159-guaranteed-verifier-verdict-and-phase-markers.md)).

Forces at play:

- The checkpoint infrastructure already exists and is trustworthy: the blackboard `StepResult` carries a paused subagent's `[]agent.Step`, the unit ledger carries the unit `Spec` and its `Steps` (ADR-048), and the resume wave already settles children before parents before the first LLM call. The missing piece is the **parent's** interrupted step and the **verifier's** trajectory.
- Isolation guarantees must survive: the verifier's blackboard is isolated from the task's, so the mainline funnel must keep skipping isolated-namespace units; only the loop that owns an isolated pass may resume it.
- `interrupted` (a crash or an app exit) is not `paused`: a crash leaves no in-memory model response to preserve, so the ADR-048 fresh-relaunch semantics for `interrupted` units are untouched.
- The resume contracts that already hold — no budget re-charge, the first resumed turn continues the interrupted one, the verifier's read-only mandate, the Model Profiles goal gate on resume — are constraints, not variables.

## Decision

### 1. Pause is a checkpoint of the execution tree; resume is a restoration (D1)

A cooperative pause records **the whole execution tree** — every in-flight unit's trajectory (unchanged) and the parent's interrupted step (new, §2). A resume restores that tree into the same state:

- The resume wave keeps running **before the model's first LLM call** and keeps settling every non-terminal mainline unit through the one ADR-048 funnel, deepest-first (children before parents). Its `paused` row stays "relaunch seeded from the checkpoint"; what changes is what the wave does with the relaunched unit's **outcome** — it is returned to the parent by id, not summarised.
- The parent's interrupted step is completed by **substitution**: its observation becomes the real result of the relaunched unit, built by the same builders a live call uses, so the parent's next prompt contains `delegate` + `Status: completed` (or `execute_plan`'s per-step result) exactly as if the call had returned. No model decision is involved in the continuation.
- A pause re-tripped during the wave re-checkpoints the wave (`pausedAgain`) without an LLM call; the pending step is preserved for the next resume.
- **Reconstruction that is impossible is an explicit resumable error** (`task_failed_resumable` with the cause), never a silent fallback to the summary protocol. Legacy checkpoints written before this ADR carry no pending step; for those the wave **synthesizes** the orchestration step from the ledger specs (the `delegate`/`execute_plan` arguments are rebuildable from the unit `Spec`), so a pre-ADR paused task resumes with the same continuity.

**No model-visible text about pause or resume.** The following are removed from every trajectory and every reconstructed prompt: the `## Auto-resumed subagents` and `## Auto-resumed sub-delegations` summaries, the per-run fallback note, the paused-result prose of `buildDelegateToolResult`/`buildExecutePlanResult` (§2), and the resume reference in the nudge headings (`## User follow-up on resume`, `## User follow-up provided on resume` — a user nudge remains the user's own message under a neutral heading; it is the user's words, not a system note, and stays). `session_paused`/`session_resumed` remain **UI** events; pause/resume is a control-plane fact and belongs to the control plane, the chat transcript and the phase markers of [ADR-159](./159-guaranteed-verifier-verdict-and-phase-markers.md), never to the model's context.

### 2. The pending step (D2) and its encoding (D7)

**The checkpoint records the interrupted call.** When the pause trips during an in-flight tool call, the executor's pause arm synthesizes a **pending step** from the model response it already holds — the assistant step with its thought, reasoning content/items and the action (tool name + arguments) — and appends it as the last step of the checkpoint, marked pending. This applies to the single-call path and to the grouped (parallel tool calls) path alike: completed siblings are recorded normally, the interrupted call is the pending tail. The step is recorded in both places a paused trajectory lives — the executor result's `Steps` and, through the existing writer, the blackboard `StepResult` and the unit ledger `Steps`.

**Encoding (D7): an additive `Pending bool` field on fl1nt's `memory.Step`** (`json:"pending,omitempty"`). The marker is a first-class field of the step type every checkpoint consumer already decodes, so the resume funnel, the seeding path and the persister need no text matching. It is a cross-repository change (fl1nt owns `memory.Step`); it is additive and wire-compatible — a step without the field decodes as not-pending, so every existing checkpoint loads unchanged.

**On resume, the pending step's observation is substituted per tool:**

| Pending call | Substituted observation |
| ------------ | ----------------------- |
| `delegate` | The relaunched delegation's real result (`buildDelegateToolResult` over its settled outcome) — the same shape a live call returns |
| `execute_plan` | The plan arm's real per-step result (`buildExecutePlanResult` over the relaunched steps); steps completed before the pause are not re-run |
| `wait`, `wait_for_one`, `wait_for_all` | Re-executed — they are pure waits over live registry state, nothing to substitute |
| Any other tool | A neutral result stating that the call was **interrupted before completion and its side effects may have occurred** — a fact about the tool, not about the pause (the side-effects caveat is what the executor already assumes when it abandons a call) |

The substitution runs **before** the ContextManager is seeded and **before** the trajectory is persisted, so the model, the stored history and every later reader see the same substituted step.

**Orchestration tools return a sentinel, not prose.** While a `delegate` or `execute_plan` call has paused sub-results, the tool returns `agent.ErrPaused` as a Go error from the executor's pause path — the same sentinel a step-boundary pause produces — instead of a normal result whose content describes the pause. `ErrPaused` is control flow for the executor and the resume wave; it never becomes an observation. The `finish`-guard, `batch` and the waiting tools keep their existing handling of a paused sub-call.

### 3. The verification pass is a resumable unit (D3)

The verification pass becomes a unit the goal loop can resume the way it resumes a generator turn:

- **On pause inside the pass:** the verifier's own trajectory is written as the `goal_verification` container's checkpoint (`Checkpoint(verifier steps)`) and the container is settled `paused` through the ledger-bound `unitSink` (`core/unit_sink.go`). `GoalState.PendingVerification {Turn, Attempt, PassMode, VerificationMode, Escalated, StartedAt, Resumes}` is persisted with the goal state and records which pass was interrupted and how it was shaped.
- **On resume with the phase present:** `resumeGoalLoop` continues the **verifier pass** instead of the generator. The pass is rebuilt in its isolated scope: the isolated ledger relaunches the verifier's paused delegations from their checkpoints (the read-only grant clamp and the shell write guard stay armed — a resumed verifier is as read-only as a fresh one), the pending `delegate` step is substituted (§2), `RunConductor` is seeded with the verifier's checkpointed trajectory, and the verdict is handled by the existing confirm/reject/blocked branches. There is **no generator turn** and **no budget re-charge**: the iteration was already charged and its claim already exists.
- **Paused again** inside the resumed pass → a fresh checkpoint and the same `paused` settle; `Resumes` increments.
- **Isolation is preserved.** The mainline funnel keeps skipping units recorded in the verifier's isolated namespace (a mainline relaunch would write the outcome onto the live task blackboard); the owning loop — `resumeGoalLoop` — resumes them, so `TestResumeFunnel_VerifierUnitNotRelaunchedByMainlineFunnel` keeps every isolation assertion. The verifier's fresh seeded blackboard on a resumed pass is seeded from the **same** inputs as the original (the full finish report and the journal), never from the task's live blackboard.
- **Crash is not pause.** A pass left `interrupted` by a crash or an app exit has no in-memory trajectory to restore and keeps ADR-048's fresh-relaunch semantics; a legacy goal state without `PendingVerification` keeps the pre-ADR path (re-enter the generator). Both are the documented fallbacks, not the continuity path.

### Spec formulations replaced by this decision

Each row names the current wording and the section that carries it; the implementation tasks update them through `vibespec-update`.

| Spec | Anchor | Current formulation | Replaced by |
| ---- | ------ | ------------------- | ----------- |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification | *"It is built from fresh Conductor deps … — it never resumes from a checkpoint"* | A resumed pass is seeded from the `goal_verification` checkpoint (§3); fresh deps only on the first pass and on the `interrupted` fallback |
| [goal-mode.md](../domains/goal-mode.md#flow) | Flow (verification gate) | *"Resume re-runs verification"* | Resume **continues** the interrupted verification pass |
| [goal-mode.md](../domains/goal-mode.md#persistence--resume) | Persistence & Resume | *"The verifier is an isolated Conductor pass, so its units are durably recorded through the task's unit ledger … which lets its work survive a restart"* (delegates only) | The verifier's own trajectory is checkpointed on the container; `PendingVerification` is part of the persisted `GoalState` ([Core Types](../domains/goal-mode.md#core-types)) |
| [goal-mode.md](../domains/goal-mode.md#pause-is-session-level-universal-pause-signal) | Pause is Session-Level | *"Resume re-enters `resumeGoalLoop` … which continues the loop under the still-active goal"* | Names the phase split: generator turn → continue the turn; verifier pass → continue the pass |
| [delegation.md](../domains/orchestration/delegation.md#durable-unit-ledger-and-resume-relaunch) | Durable Unit Ledger and Resume Relaunch ("One funnel on Resume") | *"an isolated pass is re-derived by the loop that owns it"* | *"an isolated pass is resumed with continuity by the loop that owns it"* — the mainline funnel still skips isolated units |
| [delegation.md](../domains/orchestration/delegation.md#durable-unit-ledger-and-resume-relaunch) | One funnel on Resume, `paused` row | *"relaunch seeded from the checkpoint"* (+ the wave summary describing the relaunch to the model) | Relaunch seeded, **and the outcome is substituted into the parent's pending step**; no summary |
| [delegation.md](../domains/orchestration/delegation.md#cooperative-subagent-pause-and-resume) | Cooperative Subagent Pause and Resume | Describes the subagent checkpoint only; silent about the parent's interrupted step | Gains the pending step: the parent's checkpoint ends with the interrupted action marked `Pending` (§2) |
| [session-lifecycle.md](../domains/session-lifecycle.md#resume-wave-silent-replay-of-completed-steps) | Resume wave: silent replay of completed steps | *"the wave summary omits pre-wave successful steps … skips those steps when writing summary lines"* | The wave writes no summary lines; it returns per-id results for substitution |
| [session-lifecycle.md](../domains/session-lifecycle.md#task-resumption) | Task Resumption / Unified recovery ledger | *"subagent failures surface in their results — the wave summary is factual data for the resumed task, never instructions"* | No wave summary; a failure surfaces as the substituted `Status: failed` result of the pending step |
| [session-lifecycle.md](../domains/session-lifecycle.md#session-pause--resume--nudge) | Session Pause / Resume / Nudge | *"under the 'User follow-up on resume' heading, ahead of the auto-resume wave summary"* | A neutral heading; no wave summary ahead of it |
| [model-profiles.md](../domains/model-profiles.md#essential-tools-narrowing) | Essential Tools (narrowing) | *"the auto-resume wave's factual summary is the compensation"* for a resumed task that lost its lifecycle tools | The pending-step substitution is the compensation (the relaunched delegations' results arrive as tool results; `wait_for_*`/`read_step_output` re-guaranteed on resume) |
| [conductor-tools.md](../contracts/conductor-tools.md#delegate) | `delegate` — Cooperative pause and resume | *"its partial `[]agent.Step` trajectory is stored on the blackboard … rather than treated as a fresh failure"* (subagent side only) | Adds the caller side: a paused sub-result makes `delegate` return `agent.ErrPaused`; the pending step carries the call |
| [conductor-tools.md](../contracts/conductor-tools.md#execute_plan) | `execute_plan` — result shape | *"per-step status (completed/failed/paused)"* rendered as a normal result | A paused step makes `execute_plan` return `agent.ErrPaused`; the per-step status is produced only when the call completes |
| [executor.md](../domains/orchestration/executor.md#engine-behavior) | Engine Behavior | *"Run failure … `ExecutionStatusPaused` on `agent.ErrPaused`"* — silent on what a paused checkpoint contains | The paused checkpoint's last step is the interrupted action marked `Pending`; side effects assumed possible |
| [core-fl1nt.md](../contracts/core-fl1nt.md#interfaces) | Interfaces (`ConductorConfig.ResumeSteps`) | *"Prior ReAct steps seeded into the ContextManager + Executor on resume"* | Seeding happens after pending-step substitution; fl1nt `memory.Step` gains the additive `Pending` field |

## Consequences

Positive:

- A pause/resume cycle is invisible to the model's reasoning: the parent's prompt after resume is the prompt it would have had if the call had returned normally — no re-decision, no divergent delegation tree, no system prose about the mechanism in the context window.
- The verification pass stops being the one unit a pause could silently restart; the user's pause during verification costs exactly the wall-clock of the pause.
- The pending marker is typed data on the step type every consumer already decodes — no sentinel text to keep in lockstep between c0wrk and fl1nt, and no risk of a model-authored observation being mistaken for a marker.
- The legacy path (synthesized orchestration step from ledger specs) keeps pre-ADR paused tasks resumable without a migration.

Negative / accepted trade-offs:

- D7 is a cross-repository change: fl1nt must publish `memory.Step.Pending` and c0wrk must bump the pin ([ADR-144](./144-workspace-and-fl1nt-dependency-boundary.md)) before the standalone build carries the field; until then the workspace build is the only one that sees it.
- Substitution is per-tool by construction: a tool outside the orchestration/wait set cannot be given a real result, so its pending step resolves to the neutral "interrupted, side effects possible" result — correct, but less informative than a real observation.
- `delegate`/`execute_plan` returning `agent.ErrPaused` changes their error contract for callers that inspect results (`batch` sub-calls, the waiting tools, the finish guard); each caller must treat the sentinel as control flow, which the implementation tasks verify by test.
- The frontend may render a relaunched delegation's `SubAgentBlock` under the same id as the pre-pause block; the implementation must keep the dedupe by id so a resume does not duplicate the card.
- The wave summary's one genuine benefit — a human-readable note in the transcript that work was relaunched — moves out of the model's context; the UI keeps it through `work_units`/`session_resumed` and the phase markers of ADR-159.

## Alternatives Considered

- **Freeze the goroutines (keep the paused tree's goroutines, contexts and registries alive across the pause).** Rejected: it creates two resume paths with different guarantees — an in-process freeze that restores live state, and a post-restart reconstruction that cannot — so every guarantee would have to be stated twice and tested twice; a shutdown during a pause (the motivating case: the user closed the app) still needs the reconstruction path, so nothing is saved; and an unbounded pause would hold goroutines, memory, the single-flight lock and every MCP task/elicitation context open for as long as the user stays away. The pause signal is cooperative by design precisely so nothing is held across the boundary.
- **Relaunch + summary (the status quo).** Rejected: the model's decision is discarded and re-made after resume — the observed session delegated a different tree than the one that was paused; the summary is a system text about the mechanism placed in the context window, which the model may act on; and the verification pass is re-run from scratch, re-charging the verifier's cost and re-rolling its delegation choices. The summary was a compensation for the missing pending step, not a design goal.
- **Encode the pending step as a text sentinel in the observation, recognised by the resume funnel (D7 option B, c0wrk-only).** Rejected: the funnel would classify steps by matching prose — fragile against prompt/format changes, leaky (the sentinel is in the very observation that must be hidden from the model), and invisible to fl1nt's own step consumers. A typed additive field costs one cross-repo publish and buys a marker no reader can misinterpret.
- **Re-issue the parent's tool call through the registry on resume instead of substituting the result.** Rejected: the unit was already relaunched by the wave, so a second `delegate` would either be refused by the duplicate guard or launch the work twice; `execute_plan` would re-dispatch steps whose pre-pause siblings already completed. The result must be the relaunched unit's, consumed by id.

## Related

- [ADR-048](./048-unified-recovery-ledger.md) — the ledger, the one-directional lifecycle and the settlement funnel this ADR extends
- [ADR-139](./139-goal-generator-verifier-cycle.md) / [ADR-155](./155-differential-generator-verifier-cycle.md) — the verifier pass whose pause this ADR makes resumable; the verdict guarantee is [ADR-159](./159-guaranteed-verifier-verdict-and-phase-markers.md)
- [ADR-030](./030-session-context-restore.md) — session context restore on resume (unchanged)
- [delegation.md](../domains/orchestration/delegation.md), [session-lifecycle.md](../domains/session-lifecycle.md), [goal-mode.md](../domains/goal-mode.md), [executor.md](../domains/orchestration/executor.md) — the domain specs whose formulations this decision replaces
- [conductor-tools.md](../contracts/conductor-tools.md), [core-fl1nt.md](../contracts/core-fl1nt.md) — the tool and engine boundaries the pending step and the `ErrPaused` sentinel cross
- [ADR-144](./144-workspace-and-fl1nt-dependency-boundary.md) — the fl1nt pin bump D7 requires

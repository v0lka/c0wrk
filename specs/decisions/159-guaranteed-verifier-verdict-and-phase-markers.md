# ADR-159: Guaranteed Verifier Verdict and Formal Phase Markers

## Status

Accepted — extends [ADR-155](./155-differential-generator-verifier-cycle.md): the differential cycle, the verdict authority, the pass-mode matrix and the structural read-only mandate are unchanged; the hard guarantee ADR-155 left as *"a possible later hardening"* is delivered for a different property — every adjudication ends in a **declared, explained verdict** (finding closure stays directive-level, by ADR-155's own reasoning). Completes [ADR-048](./048-unified-recovery-ledger.md)'s second defect for the non-pause case: a verification pass that **errors** or **ends without a verdict** is a typed resumable failure, never a rejection. [ADR-139](./139-goal-generator-verifier-cycle.md)'s verdict authority stands. Pairs with [ADR-158](./158-pause-resume-continuity-execution-tree.md) (the pause case of the same pass).

## Context

The verifier is the single verdict authority: a claim becomes `met` only on its `confirmed` verdict. That authority has a hole — two ways of reaching `not_met` in which **the verifier judged nothing**:

1. **A pass that errors.** The verifier's own LLM call fails (adaptive request budget, transport, context cancelled). `defaultGoalVerifier` (`core/orchestrator_goal.go`) catches the pass error and **synthesizes a REJECT** (*"verification pass ended without a verdict…"*): `not_met`, `evidence: null`, a rejection journaled, a verdict message injected into the trajectory, a remediation iteration launched. The goal was never refuted; the infrastructure hiccuped.
2. **A pass that ends without a verdict.** The verifier's step budget runs out, or the model simply stops. `declare_verification` is its only output channel and nothing forces a declaration before the pass ends — `finish` is in its toolset and is accepted. The domain spec prescribes the same synthesis: *"a pass that ends without declaring a verdict (hit the step budget, errored, or context cancelled) is treated as a REJECT — the condition could not be independently confirmed."*

Both were observed in production sessions: the motivating goal task's resumed verification pass expired under the adaptive budget and a remediation turn followed a rejection nobody issued; the same shape had occurred on 2026-12-17 in another session. [ADR-048](./048-unified-recovery-ledger.md) closed the **pause** variant of this hole (a pause inside the pass is a pause); the error and no-verdict variants stayed open.

A smaller gap sits next to it: `declare_verification` requires `reason` only for `blocked` and evidence only for `confirmed` — a confirmed (`met`) verdict can be unexplained, and a plain rejection can carry neither reason nor findings.

**Phase markers.** Goal mode has no formal events for its phases. `derivation started`, `generator turn started/continued`, `claim submitted`, `verification started`, `goal paused/resumed` are invisible to the transcript: a user watching a goal session cannot tell from the chat whether the loop is working, verifying, or paused — the only state signals are the status-bar badge and the `goal_status` snapshot. Two rendering consequences compound this:

- **"Goal met" is a `status` service message** (`goalTransition.ts`) persisted **before** the generator's final report, so `splitTurnWork` (`lib/turnWork.ts`) classifies it as a work marker and folds it into the collapsible turn-work block — the single most important line of a goal session disappears when the block settles. `not_met`/`blocked` have a dedicated `goal_verdict` card (`GoalVerdictBlock`); `met` has none, because `goal_verdict` is emitted only for rejections and blocked verdicts.
- **Verifier turns are unscoped.** The verifier's steps carry no `plan_step_id`, so they render as top-level work of the generator's turn, and the verifier's final text persists as an ordinary `assistant` answer — a reader cannot tell the verifier's voice from the generator's.

Forces:

- ADR-155 rejected a Go-level gate on **finding closure** because "closed" is the verifier's own judgment and a structural gate would second-guess the verdict authority. The verdict's **existence** is a different property: it does not inspect the verdict's content, only that one was declared — so a structural gate on it does not touch the authority.
- The executor already has the seam: `SetFinishGuard` (`core/conductor/conductor.go`) installs the pending-async guard the Conductor uses to refuse a `finish` while delegations are in flight (delegation.md, *Finish Guard Semantics*). The guard is a composition point.
- `runGoalTurns` already has the error shape for **generator** turns: bounded retries (`goalTurnMaxErrorRetries`), then a resumable failure with the cause on `GoalState.LastError`, the goal left `active`, no anti-spin misclassification. The verifier pass has no equivalent.
- ADR-158 makes the pass resumable from a checkpoint, which is what makes "retry the pass" cheap and exact rather than a re-run.

## Decision

### 1. The verdict is guaranteed structurally (D4)

**No-verdict finish guard.** The verification pass installs a `FinishGuard` on its executor through the existing `SetFinishGuard` seam, **composed** with the Conductor's pending-async guard through a new `ConductorConfig.FinishGuard` field (the Conductor contributes the pending-delegations predicate, the goal loop the no-verdict one; the executor still sees one guard): a `finish` is accepted only when the pass holds no pending async delegations **and** a verdict has been recorded in the pass's `VerificationSink`. Otherwise the guard rejects the finish and injects a nudge step — the pending-delegations error when delegations are in flight (unchanged), otherwise *"declare a verdict through `declare_verification` — confirmed, rejected, or blocked — before finishing."* The guard stays a gate, not a join: it never waits for a delegation on the model's behalf (ADR-136's rejected alternative stays rejected) and never declares a verdict itself.

**Typed errors instead of a synthesized verdict.** `defaultGoalVerifier` returns:

- `ErrVerificationNoVerdict` when the pass ended without a recorded verdict (step budget exhausted, model stopped, guard nudges exhausted);
- the pass's error, wrapped with `%w`, when the pass errored (LLM/transport/budget/context);
- the pause sentinel `agent.ErrPaused` with a nil outcome when the pass was paused (unchanged — ADR-048; the pass is resumed per ADR-158);
- an outcome only when the verifier **declared** one.

It never returns a synthesized rejection. `GoalState.LastVerdict` therefore never holds a verdict-less `not_met`; `GoalState.LastVerdict.Reason` is always the verifier's own words.

**The error branch in `runGoalTurns`.** A verifier error takes a branch that mirrors the generator-turn error branch, one level up:

1. **Bounded retry of the pass** — the verification pass is retried from its checkpoint (ADR-158 §3) at most twice (a new `goalVerificationMaxErrorRetries` cap, mirroring `goalTurnMaxErrorRetries`), each retry resuming the same pass shape (attempt, mode, pass mode, escalated flag) with the same claim, never a new generator turn and never a budget re-charge.
2. **Resumable failure** when the retries are exhausted — `ExecutionStatusFailed` carrying the typed cause on `GoalState.LastError` / `HandleResult.Err`, `task_failed_resumable`, the goal **active**. There is **no `goal_verdict`, no `not_met`, no journal entry, no verdict message in the trajectory, no remediation directive**; the auto-retry classifier sees the wrapped provider/transport chain exactly as it does for a generator-turn error.
3. **Resume** re-enters the verification pass through the `PendingVerification` phase (ADR-158), not the generator.

A `cancel` or shutdown during the pass keeps its current semantics: no verdict, no retry, no failure row.

**`reason` is mandatory for every verdict kind.** `declare_verification` requires a non-empty `reason` for `confirmed` and for a plain rejection as well as for `blocked` (evidence stays mandatory for `confirmed`, optional otherwise; `findings` stay optional and complete-when-present). An empty or whitespace `reason` is an `invalid_call` rejected before the sink is reached — the verdict is discarded and the pass may declare again.

**What this buys.** `not_met` means exactly one thing: the verifier judged the claim and rejected it. A rejection is always actionable (a reason, optionally findings); a `met` is always explained; a verification failure is always resumable and never masquerades as the goal's outcome.

### 2. Goal cards are pinned; `goal_verdict` is emitted for `met` (D5)

- `goal_verdict` is emitted for **every** adjudication: `met` (confirmed), `not_met`, `blocked` — same payload, same deterministic id (`goal-verdict-{created_at}-{attempt}`), same persistence (role `goal_verdict`). The `met` card renders through `GoalVerdictBlock` with a `Met` badge (the `GoalVerdictView` already carries the badge).
- The **"Goal met" `status` notice is removed for a CONFIRMED claim** (the card is its single surface). The `status`-notice shape remains only where no verdict exists to render — `exhausted`, `blocked_idle`, and the two verifier-less `met` paths (`goal_loop.verification: off`, marked `"off"`, and the defensive nil-seam, marked `"no_verifier"` — never `"confirmed"`): both emit no card, so their "Goal met (turn N/M)" notice stays the completion's only transcript line. There is therefore never a duplicate of the verdict card, and — for sessions recorded since this ADR — never a `met` with neither card nor notice. (A confirmed-met snapshot persisted BEFORE the `met` card existed carries `verification: "confirmed"` and no card row, so on reload it renders neither, exactly as before; the rule keys on the marker, not on the card's presence.)
- `goal_verdict` and `goal_phase` rows are **pinned**: `splitTurnWork` treats them like launcher cards and step blocks — outside any collapsible work block, in stream order, with the same deterministic ids so the live card and the reloaded history row merge instead of duplicating.

### 3. Phase markers are formal backend events (D6)

A new persisted session event **`goal_phase`** (role `goal_phase`) marks every phase entry of the goal loop, emitted by the backend at the loop's own transition points — never synthesized by the frontend:

| Phase | Emitted when | Payload |
| ----- | ------------ | ------- |
| `derivation_started` | `deriveGoal` begins | `{}` |
| `turn_started` | a generator turn begins (fresh or after a rejection) | `{turn, remediation: bool}` |
| `turn_continued` | a resumed generator turn continues the interrupted one (ADR-158) | `{turn}` |
| `claim_submitted` | a finished iteration's `finish` report becomes the claim | `{turn, attempt}` |
| `verification_started` | a verification pass begins — fresh, retried (D4), or resumed (ADR-158) | `{turn, attempt, mode, pass_mode, resumed: bool}` |
| `goal_paused` | the loop pauses (cooperative pause, any phase — mid-turn, inside the gate's pass, or inside a resumed pass; every pause branch emits it) | `{turn, attempt}` — `attempt` = the run's 1-based pause-cycle ordinal (`GoalState.PauseCount`, persisted) |
| `goal_resumed` | the loop resumes | `{turn, attempt}` — `attempt` = the run's resume-cycle ordinal (`GoalState.ResumeCount`, persisted) |

Exactly one event per phase entry; **deterministic ids** (`goal-phase-{created_at}-{phase}-{turn}[-{attempt}]`) so a reload merges the live row with its persisted twin; the payload is additive. `attempt` is the 1-based ordinal of the entry within its kind — the claim's number, the pass's attempt, or (for `goal_paused`/`goal_resumed`) the pause/resume cycle ordinal: the turn counter does not move across a pause → resume → pause at the same turn, so without the cycle ordinal the second cycle's markers would carry the first cycle's ids and the id-upsert would collapse them — the id exists to merge a live marker with its own persisted twin, never two distinct entries. The cycle counters live on the persisted `GoalState`, so the ordinals keep counting across an app restart. The event is its own dedicated type (`Emitter.GoalPhase`), not a `service` phase, and is persisted through the session persister's role mapping (`backend/session/event_persister.go`) and admitted by the import whitelist (`backend/session/import_dest.go`).

**Verifier turns are scoped.** The verifier pass's conductor events are emitted under `plan_step_id = goal_verification` (the unit id) with a synthetic `subagent_launch`/`subagent_complete` pair for the unit, so the frontend renders the pass as one `SubAgentBlock`-shaped **pinned block** — the verifier's steps inside it, its final text as the block's body rather than a top-level `assistant` answer. The block's id is the unit id, so a resumed pass (ADR-158) continues the same block.

### Spec formulations replaced by this decision

| Spec | Anchor | Current formulation | Replaced by |
| ---- | ------ | ------------------- | ----------- |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (the verdict paragraph) | *"a pass that ends **without** declaring a verdict (hit the step budget, errored, or context cancelled) is treated as a **REJECT** — the condition could not be independently confirmed"* | `ErrVerificationNoVerdict` / the wrapped pass error → bounded retry of the pass → resumable failure; never a verdict (§1) |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (the verdict paragraph) | *"A confirmed verdict **requires non-empty, complete evidence** … a blocked verdict requires a non-empty `reason`"* | `reason` required for every verdict kind; evidence for `confirmed` as before |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (the gate branches) | *"a pass that ends without a verdict"* is one of the outcomes the gate reads; no error branch exists | The gate reads a typed verifier error: retry branch (≤2, from checkpoint) and resumable-failure branch (§1) |
| [goal-mode.md](../domains/goal-mode.md#core-types) | Core Types (`GoalState`) | `LastVerdict` — *"the synthesized claim or the synthesized rejection/blocked verdict"* | The synthesized claim or a **declared** rejection/blocked verdict; a verifier failure lives in `LastError` (typed), never in `LastVerdict` |
| [goal-mode.md](../domains/goal-mode.md#events) | Events | *"three for loop telemetry and verdicts (`goal_status` / `goal_progress` / `goal_verdict`)"* | Four — `goal_phase` joins as a dedicated, persisted event type |
| [goal-mode.md](../domains/goal-mode.md#events) | Events (`goal_verdict` row) | *"`verdict` is `not_met` (a rejection — the loop continues) or `blocked`"* | `met` \| `not_met` \| `blocked` — every adjudication |
| [goal-mode.md](../domains/goal-mode.md#events) | Events (`goal_status` row) | *"`verdict`/`reason` reflect `gs.LastVerdict` — the synthesized claim on a finish, the synthesized `not_met` on a rejection"* | Unchanged for a declared rejection; no synthesized `not_met` exists anymore |
| [conductor-tools.md](../contracts/conductor-tools.md#goal-mode-tools) | Goal-Mode Tools (`declare_verification`) | *"`confirmed: true` requires concrete evidence; `blocked: true` … requires a non-empty `reason` … A pass that ends without a declaration is treated by the loop as a reject"* | `reason` for every kind; a pass without a declaration is a typed error, not a reject |
| [conductor-tools.md](../contracts/conductor-tools.md#error-propagation) | Error Propagation (`declare_verification` violation row) | *"`blocked` without a non-empty `reason`, `confirmed` without evidence"* | *any verdict without a non-empty `reason`*, `confirmed` without evidence |
| [conductor-tools.md](../contracts/conductor-tools.md#error-propagation) | Error Propagation (`finish` row) | *"The `FinishGuard` the Conductor installs … rejects the finish and injects the pending IDs as a nudge step"* | The guard is a composition (`ConductorConfig.FinishGuard`); the verifier pass adds the no-verdict predicate (§1) |
| [delegation.md](../domains/orchestration/delegation.md#finish-guard-semantics) | Finish Guard Semantics | *"the executor consults its finish guard … which checks the Delegation Registry for pending async delegations"* | The pending-async check is one predicate of a composed guard; the goal verifier's pass contributes the no-verdict predicate |
| [event-catalog.md](../contracts/event-catalog.md#goal-mode) | Goal Mode (`goal_verdict`) | *"emitted when the independent verifier adjudicates a met claim: `verdict` is `not_met` … or `blocked`"* | `met` added; a `goal_phase` row with the seven phases and the role `goal_phase` |
| [rendering.md](../domains/frontend/rendering.md#display-item-types-25-kinds) | Display Item Types (`goal_verdict`) | *"the rejection of a 'met' claim … verdict badge (`not_met` … / `blocked` …)"* | The adjudication card for all three verdicts; a new `goal_phase` kind (`GoalPhaseMarker`) |
| [rendering.md](../domains/frontend/rendering.md#turn-work-containers) | Turn work containers | Work = *"thoughts, tool cards, intermediate assistant texts, service markers"*; *"the step blocks and launcher cards themselves render outside any collapsible"* | `goal_verdict`/`goal_phase` join the pinned set (outside every collapsible); the "Goal met" `status` marker no longer exists to be folded |
| [rendering.md](../domains/frontend/rendering.md#turn-work-containers) | Turn work containers (Step hierarchy, delegated plans) | Nesting by `plan_step_id` covers delegated subagents' plan steps | The verifier pass's events carry `plan_step_id = goal_verification` and nest under the pass's pinned block |

## Consequences

Positive:

- A rejection is always the verifier's judgment; an infrastructure failure is always visible as a failure (`LastError`, `task_failed_resumable`) and never costs the user a remediation turn or a journal entry.
- The pass retry is cheap and exact because it resumes from the checkpoint (ADR-158) — the retry does not re-derive the pass or re-delegate differently.
- The model cannot end a verification pass silently: `finish` without a verdict is bounced with an actionable nudge, so the no-verdict path shrinks to the cases the guard cannot cover (step budget, crash).
- A goal session reads as a timeline: pinned verdict cards (`met` included) and one-line phase markers survive collapsed work blocks and reloads; the verifier's voice is a scoped block, not an assistant answer.
- Every verdict is explained — `met` carries the verifier's reason, which `goal_status.verification_reason` already surfaces.

Negative / accepted trade-offs:

- The guard adds one more nudge-and-retry cycle to a verifier that tries to `finish` early — bounded by the pass's step budget, and the nudge names the exact way out.
- Two more bounded-retry knobs/paths to test (pass retry from checkpoint; retry exhaustion → failure row); the `PendingVerification` phase must record the error for the resumed pass to render its state honestly.
- `goal_verdict` for `met` means one more persisted row per goal run, and `goal_phase` adds up to seven rows per turn — compact one-line markers with deterministic ids keep the transcript readable; the rows are content-bearing (role `goal_phase`) so they survive restart.
- The frontend's `DisplayItemKind` count changes (24 → 25) and `splitTurnWork`'s pinned set grows — the project-wide test that pins the kind list must be updated in the same change.
- Finding closure remains directive-level (ADR-155's reasoning stands); this ADR guarantees the verdict, not its completeness.

## Alternatives Considered

- **Keep the synthesized REJECT and make it distinguishable (a `reason` prefix such as "verification failed").** Rejected: it still journals a rejection, still injects a verdict message into the trajectory, still launches a remediation iteration and still spends a budgeted turn on a non-judgment; a prefix is a textual heuristic for what is a typed control-flow fact (the same reasoning that removed keyword-mapping `blocked` out of the finish report in ADR-139).
- **Map a verifier error to `blocked_idle` (a resumable halt).** Rejected: `blocked_idle` means the verifier judged the goal unachievable or the agent went idle — both are judgments about the goal; an infrastructure error is a judgment about nothing, and the badge ("Goal blocked") would misreport it. The generator-turn error branch (resumable `failed`, goal `active`) is the honest shape, so the verifier gets the same one.
- **Infinite retry of the pass (never surface a failure).** Rejected: a persistent provider outage would park the single-flight lock indefinitely; the bounded ladder (≤2) with a resumable failure keeps the user in control, matching the generator-turn cap.
- **Force the verdict by making `finish` unavailable to the verifier (remove it from the toolset).** Rejected: a verifier that cannot finish has no way to end a pass it considers complete-but-unjudged except by declaring — which is the goal, but it also removes the legitimate early exit for a pass that found the claim malformed before any check; the guard achieves the same with an actionable nudge and leaves the tool present for the step-budget path to be the only silent exit.
- **Derive phase markers on the frontend from `goal_status` transitions.** Rejected: `goal_status` is a state snapshot, not an event log — it cannot express "verification started (attempt 2, resumed)" or "turn continued" as distinct entries, it is emitted on every transition (so phase entry would be inferred by diffing), and background sessions would each need the same inference. A formal persisted event is one emission point per phase and one row per entry.
- **Render "Goal met" by fixing the `status` notice's position (persist it after the report).** Rejected: the notice is a service marker by kind, so `splitTurnWork` would still fold it whenever the turn has later work; the fix is to make the verdict a first-class pinned card, which also gives `met` the same persistence and id-stability `not_met` already has.

## Related

- [ADR-155](./155-differential-generator-verifier-cycle.md) — the differential cycle this ADR extends (its deferred hard guarantee, for the verdict's existence)
- [ADR-139](./139-goal-generator-verifier-cycle.md) — the verdict authority and the `blocked` contract
- [ADR-048](./048-unified-recovery-ledger.md) — the pause case of the same hole, closed there
- [ADR-158](./158-pause-resume-continuity-execution-tree.md) — the resumable verification pass this ADR's retry and resume branches rely on
- [ADR-136](./136-wait-tools.md) — the finish guard as a gate, not a join (preserved by the composition)
- [goal-mode.md](../domains/goal-mode.md), [delegation.md](../domains/orchestration/delegation.md), [conductor-tools.md](../contracts/conductor-tools.md), [event-catalog.md](../contracts/event-catalog.md), [rendering.md](../domains/frontend/rendering.md) — the specs whose formulations this decision replaces
- [session-lifecycle.md](../domains/session-lifecycle.md) — the persisted-row roles (`goal_phase` joins the content roles)

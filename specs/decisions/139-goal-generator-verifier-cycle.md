# ADR-139: Goal-Mode Generator–Verifier Cycle

## Status

Accepted — supersedes Decision 1 of [ADR-019](./019-goal-mode.md) (the self-agent + evidence-mandate primary verdict; ADR-019's Decisions 2–6 survive) and amends the calibration of [ADR-086](./086-goal-mode-suggestion.md); superseded in part by [ADR-155](./155-differential-generator-verifier-cycle.md) (the repeat-verification method and the rejection feedback channel; the verdict-authority, finish-terminal, isolation, and read-only invariants survive, strengthened); extended by [ADR-161](./161-guaranteed-verifier-verdict-and-phase-markers.md) (every adjudication ends in a declared, explained verdict — a pass that errors or ends without one is a typed resumable failure, never a rejection)

## Context

Goal mode (ADR-019) terminated on the working agent's structured self-verdict: the agent called `declare_goal_status` with `"met"` plus mandatory evidence, and an independent verifier backstop re-checked each claimed `"met"` (ADR-019 D1, as revised). Three structural defects accumulated around that protocol:

1. **Two parallel completion channels.** The executor already owns a completion protocol — `finish` — so goal mode maintained a second, verdict-only one on top of it: a dedicated tool, a per-turn sink, stop-tool wiring (`Executor.SetStopTools`) whose only purpose was to make the declaration terminal, and a prompt contract telling the agent which of the two "I'm done" spellings to use when. Every seam (tool registration, sink plumbing through subagent contexts, compact descriptions, Model Profiles gating) existed to service a channel whose payload — a final report — is exactly what `finish` already produces.
2. **Untrusted-by-construction evidence.** The evidence mandate asked the working agent to curate evidence for a claim the verifier then re-checked anyway. The report was structurally a claim, never a verdict — yet the loop's `verification: off` mode trusted the mandated evidence, and the mandate's validation (non-empty `{type, ref, summary}` entries) measured form, not truth.
3. **Fragile rejection feedback.** A rejected `"met"` fed back through a one-shot marker (`gs.LastVerification`) read by a volatile prompt section (`renderGoalModeVolatile`) that surfaced on exactly the turn after the rejection and was then cleared. A pause/resume or restart could swallow the notice; the rejection count and history lived only in the emitted event payload, not in the goal's state; and iteration context crossed the turn boundary only through the blackboard trajectory, so the next iteration saw the verifier's finding nowhere durable.

Meanwhile `blocked` existed only as a self-declared status ("needs external input") — the agent judging its own hopelessness — and the agent could spin the loop by re-declaring `"met"` from a no-work turn.

## Decision

The goal loop becomes a **generator–verifier cycle**: the working agent (generator) ends every iteration with an ordinary `finish` report — a claim, never a verdict — and the independent verifier is the single verdict authority. Seven mechanics implement it:

### 1. `finish` is the iteration terminal and the met claim

`declare_goal_status` is removed entirely (tool, `GoalStatusSink`, stop-tool wiring, prompt contract). A goal iteration ends when its Conductor run ends: `finish` (`ExecutionStatusSuccess`) terminates the run and its report becomes the loop's input — the loop synthesizes the `met` claim from the report text (`execResultOutput`: `Output` first, `Summary` only as a fallback). A step-limit iteration with working tool calls simply hands control to the next iteration. The loop, not the agent, owns the turn boundary; the goal executor receives the Conductor's standard completion block (plan-context on a fresh iteration, single-step `finish` on a resumed one), and `core/prompts/goal_mode.md` states the finish protocol ("finish = final report; an independent verifier re-checks it; a rejected attempt returns as a verdict").

### 2. Per-iteration continuations on one accumulated context window

`GoalState.Conversation` (persisted, restored on resume) accumulates, in order: the final answer of each finished iteration (assistant), the verdict message of each rejection and each blocked verdict (user — the review-loop pattern: feedback arrives as a user message), and the partial output of a step-limit iteration (assistant, marked "partial progress, not a final answer"). Each iteration is a fresh `RunConductor` whose `ConversationHistory` is the entry snapshot plus `gs.Conversation` (`appendGoalConversation`, aliasing-free copy); the original request is re-threaded as the task message of every iteration. Iterations share one growing window instead of re-seeing the bare entry snapshot.

### 3. The verdict is a message, not a marker

`gs.LastVerification` and `renderGoalModeVolatile` are removed. A rejection is journaled cumulatively (`GoalState.Rejections` — `{attempt, reason, evidence, at}`, persisted, restored on resume; its length is the "rejected K" count) and its verdict text (`goalVerdictMessageText`) is appended to the accumulated trajectory, so every later iteration — including across pause/resume and restart — sees the finding. The same text is emitted and persisted as a dedicated `goal_verdict` event / chat message (role `goal_verdict`), rendered as a dedicated `goal_verdict` DisplayItem. The per-iteration prompt carries a cache-break progress line, `renderGoalModeProgress`: "[Goal progress] iteration N[/M]; rejected K".

### 4. Verifier seeding and prior rejections

The verification pass is seeded with the **full finish report** — `SetFinalResult` on the fresh isolated blackboard plus the report rendered into the directive's `{reported_evidence}` (the claimed verdict's `Reason` carries the report; `renderReportedEvidence` presents it as unverified claims) — and with the **rejection journal** (`{prior_rejections}` in both mode directives, `renderPriorRejections`): the verifier judges the current claim knowing every prior rejection's findings.

### 5. The `blocked` verdict

`declare_verification` gains a `blocked` field with fail-closed validation: `confirmed` and `blocked` are mutually exclusive; `blocked` requires a non-empty reason; evidence entries must be complete when cited. `blocked` is legitimate ONLY for unachievability as formulated (contradictory criteria, a hard external dependency, a required user action) — "the executor ran out of time" is a plain reject. A blocked verdict halts the goal as `blocked_idle` (resumable), appends a user-addressed verdict message to the accumulated trajectory, and emits/persists a `goal_verdict` (`verdict: "blocked"`). It is deliberately NOT journaled in `Rejections` (the journal counts rejected "met" claims; unachievability is a different finding). The self-declared "blocked" status class disappears — blocked is a verdict the verifier owns.

### 6. Anti-spin v2

The idle rule survives (zero working tool calls without `finish` and without an error → `blocked_idle`, with the resumed-first-turn tolerance), joined by a spin rule: a `finish` with zero working tool calls immediately after a rejected claim (`RejectedInPriorIteration`, persistent across pause/resume) → `blocked_idle` — the finish→reject→finish-with-no-work loop is halted instead of burning the remaining turns.

### 7. Suggestion-gate calibration (amends ADR-086)

The classifier verdict gains `verification_shape` (`executable` | `re_derivation`). `suggest=true` now requires `explicit_criteria=true` AND `verification_shape="re_derivation"` — the offer is reserved for process/quality done-criteria whose clean re-run is itself the proof; a runnable criterion (tests, a named command, a build) calibrates to `executable` and no offer. The parser fail-closes an unknown/missing shape on a `suggest=true` verdict to no-offer, and the gate re-checks the shape before the proposer (belt-and-suspenders). An ACCEPTED suggestion biases the goal derivation toward the predicted mode (advisory note substituted at `{verification_mode_bias}` in both derivation directives; the user can still edit the mode at the `propose_goal` sign-off). ADR-086's gate position, blocking card, fail-open contract, decline suppression, and budget behavior stand.

**verify-on-edit stays armed on goal iterations.** The goal-loop suppression point is removed: its rationale (commit cc94a40b — mechanical verification "would duplicate what the executor of the underlying task already reports") was tied to the self-declared verdict channel this ADR removes. A goal iteration's edits are ordinary CODE-task edits; the CHAT mode gate and the specialized-pass suppression (derivation, verifier) stand.

### Supersession scope

ADR-019 **Decision 1** (self-agent + evidence-mandate as the primary verdict, with the independent verification backstop re-checking it) is superseded in full — including its stop-tool turn-boundary revision. The backstop half survives in strengthened form: the verifier is no longer a re-check of a self-verdict but the only verdict authority, still executor-scale, isolated (fresh seeded blackboard), read-only, and mode-driven. ADR-019's surviving decisions:

- **D2** — derive-then-confirm UX (unchanged).
- **D3** — persist + pause/resume (unchanged; the accumulated trajectory and rejection journal now persist with the `GoalState`).
- **D4** — anti-spin auto-pause (survives, refined by the v2 spin rule above).
- **D5** — per-iteration `Executor.Run` via `RunConductor`, not a long-lived executor (survives; the cross-iteration context channel is now the accumulated conversation window, not the blackboard trajectory).
- **D6** — route once at goal entry (unchanged).

## Consequences

Positive:

- One completion protocol: the executor finishes the way every Conductor run finishes, and the loop derives the claim from the report — no second tool, sink, or stop-tool seam to register, gate, strip, and document.
- Rejection feedback is persistent and cumulative: it survives pause/resume and restart, is visible in the chat stream (`goal_verdict` rows), and every later iteration sees every prior finding.
- The verifier's verdict authority is honest: the generator's report is structurally a claim, and only the isolated verifier can convert it into termination.
- `blocked` names unachievability-as-formulated with a user-addressed verdict message, replacing the agent's self-assessment of its own hopelessness.
- Anti-spin v2 catches the finish→reject→finish spin loop the idle rule missed.

Negative / accepted trade-offs:

- Under `goal_loop.verification: off` (or a nil verifier seam), a finish report terminates the goal on its word — the evidence mandate no longer backstops `off`; the report is inspectable by the user, and the setting is now an explicit "trust the report" choice.
- Finish answers and verdict messages grow the accumulated window; the entry snapshot is truncated once and the Conductor's ordinary context management governs the rest.
- One more dedicated event type and DisplayItem kind (`goal_verdict`) to maintain across emitter, persister, store, and renderer.

## Alternatives Considered

- **Keep the self-verdict channel, strengthen the backstop instead** (retain `declare_goal_status`, raise the verifier, make the rejection marker persistent). Rejected: it preserves the duplicate completion channel, the stop-tool machinery, and a mandate that asks the agent to curate evidence for a claim that is re-checked anyway. Making the one-shot marker persistent inside the old protocol means accumulating side state to reconstruct what the finish report already carries; the marker's fragility across pause/resume was a symptom of the channel, not a bug to patch.
- **A long-lived bespoke goal executor holding the ReAct loop across iterations** (instead of per-iteration continuations). Rejected: it duplicates and diverges from the Conductor's tested per-run semantics (ADR-019 D5's own rationale) — routing, compaction, delegation, and recovery invariants would each need a second implementation — while the accumulated-window continuation delivers the same context persistence through the stock Conductor.
- **Keyword-mapping `blocked` out of the finish response** (parse the report text for obstacle phrasing instead of a structured verdict field). Rejected: a textual heuristic over a self-authored report is gameable and ambiguous — reports legitimately describe obstacles they overcame — and unachievability is a verdict about the goal's formulation, not a property of the report's wording. It belongs in the verifier's structured output channel, where fail-closed validation (mutual exclusion, reason mandate) can hold.

## Related

- [domains/goal-mode.md](../domains/goal-mode.md) — the full domain spec (generator–verifier cycle mechanics)
- [contracts/conductor-tools.md](../contracts/conductor-tools.md) — the goal-mode tool surface after the removal
- [contracts/event-catalog.md](../contracts/event-catalog.md) — `goal_status` payload and the `goal_verdict` event
- [decisions/019-goal-mode.md](./019-goal-mode.md) — goal mode itself (Decision 1 superseded; 2–6 survive)
- [decisions/086-goal-mode-suggestion.md](./086-goal-mode-suggestion.md) — the suggestion gate this ADR re-calibrates
- [decisions/048-unified-recovery-ledger.md](./048-unified-recovery-ledger.md) — the verifier-pause / errored-turn recovery contracts
- [decisions/110-goal-mode-chat-activation.md](./110-goal-mode-chat-activation.md) — the `/goal`/`/goal:N` entry
- [decisions/024-group-policies.md](./024-group-policies.md) — the `system` group both surviving goal-mode tools occupy

## Historical Note

2026-12-18 — Extended by [ADR-161](./161-guaranteed-verifier-verdict-and-phase-markers.md):

- Decision 5's `declare_verification` validation (`blocked` requires a non-empty reason; evidence entries must be complete): ADR-161 makes `reason` mandatory for EVERY verdict kind — a confirmed (`met`) verdict is explained too.
- Decision 5's verdict set gains no new verdict: a verification pass that **errors** or **ends without a declaration** is a typed resumable failure (`ErrVerificationNoVerdict` / the wrapped pass error), retried from its checkpoint (≤ 2) by the gate and never converted into a `not_met` — the authority of Decision 1's "single verdict authority" is thereby closed: `not_met` means exactly one thing, the verifier judged the claim and rejected it. A no-verdict `finish` inside the pass is bounced by a finish guard composed with the Conductor's pending-async join guard (`ConductorConfig.FinishGuard`).

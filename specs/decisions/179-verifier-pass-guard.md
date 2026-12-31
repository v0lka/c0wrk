# ADR-179: Verifier Pass Guard — the Verdict Ends the Pass

## Status

Accepted — extends [ADR-161](./161-guaranteed-verifier-verdict-and-phase-markers.md): the guaranteed-verdict decision's **no-verdict** direction (a pass cannot end without a declared verdict) is unchanged. This ADR closes the **opposite** direction — a verdict recorded while the run continues — and the delegation runaway that direction exposed. The verdict authority ([ADR-139](./139-goal-generator-verifier-cycle.md)) stands: nothing here synthesizes a verdict.

## Context

[ADR-161](./161-guaranteed-verifier-verdict-and-phase-markers.md) made the verifier's verdict structurally guaranteed from one side: `declare_verification` is the pass's only output channel, and a `finish` attempted **before** a verdict is recorded is bounced by the no-verdict finish guard. The other side was left to the model's good will: `declare_verification` writes the pass's `VerificationSink` and returns an echo, but it is **not terminal** — `runGoalVerifierPass` reads `sink.Last()` only after `RunConductor` returns, and the run returns on `finish`, the step budget, an error or a pause. A verifier that declares and then keeps working is, structurally, a verifier that has not finished.

That hole was observed in production (session `2bf65001`, 2026-12-31, goal mode, `re_derivation`, model `gpt-6.3-astra`). The verifier delegated one fresh read-only review, recorded a **correct** `confirmed=false` with two findings at minute four of the pass — and then launched **fifteen more** delegations of the same `git diff HEAD` over the next thirty-three minutes, alternating "incomplete" and "complete" verdicts from the delegates, never re-declaring. The pass consumed ~18M input tokens and 380 LLM calls after the verdict was already on record; the step budget (120) was never reached; the user paused the session and switched the model to resolve it. The shape recurred across sessions and **only on GPT-family models** — a GLM verifier resumed into the same position declared in one call.

Three layers produced it:

1. **Structural (model-independent).** A recorded verdict did not end the pass; there was no cap on delegations per pass; and the executor's same-tool circuit breaker could not see the loop — it requires **consecutive** same-tool calls with similarly sized results, so the `read_step_output` and `update_checklist` the verifier interleaved between delegations reset the chain every time, and the delegate results varied 2–8 KB.
2. **Prompt.** No verification directive mentioned `finish`, "stop", or what follows a verdict; the `re_derivation` directive instead said "probe beyond the delegation when needed". The verifier's system prompt carried the **family overlay's worker execution directives** — "You MUST conduct exhaustive research BEFORE any code modification… **NEVER end your turn without having made concrete progress toward the goal. If stuck… try an alternative approach**" — which exist **only in the OpenAI-family overlays** (`orchestrator_openai_flagship.md`, `orchestrator_openai_codex.md`): the prompt-level correlate of the GPT-only observation. And the tool's echo for a reject read *"Verification recorded: NOT CONFIRMED… The condition could not be verified"* — an unresolved state, which reads as "not yet — try again", not as a decision.
3. **Model.** The GPT verifier's reasoning channel was empty on every step; each step was a local decision under the last message ("could not be verified" → "one more result"), and two contradicting fresh runs were resolved by launching a third rather than by a verdict — a pursuit of the "clean run" the goal's own condition made unreachable.

Forces:

- ADR-161 rejected a Go-level gate on finding **closure** because "closed" is the verifier's judgment; the verdict's **existence** was a different property. "The pass is over once a verdict exists" is the same kind of property — it inspects only that a verdict was recorded, never its content.
- `armVerifierToolExec` already decorates the verifier's tool executor with structural restrictions (the catalog pin, the shell write guard) and is the single arming point for the fresh and the resumed pass; `finish` is handled inline by the Executor (`handleFinishCall`) and never reaches a tool executor, so a tool-exec decorator is a guard that refuses everything **except** the one call the model must make.
- The verifier's own `delegate` call carries the pass's `VerificationSink` in its context, while every delegated child's context has the sink cleared — a decorator can tell the pass's own calls from its subtree's without a new plumbing key.

## Decision

### 1. Post-verdict guard — a nudge, not a termination (variant b)

The verifier pass installs a **pass guard** (`verifierPassGuardToolExec`, `core/orchestrator_goal.go`) as the **outermost** decorator on its tool executor (`armVerifierToolExec`, alongside the catalog pin and the shell guard, for the fresh and the resumed pass alike). Once the pass's sink holds a recorded verdict, **every tool call other than `read_step_output` is refused** with an in-band error result carrying the call-finish nudge (*"a verdict is already recorded in this pass, so the pass is over: call `finish` now. Do not launch another run, re-declare, or gather more evidence — a reject is a complete verdict, and disagreement between fresh runs is itself a reject."*). Nothing refused reaches the inner executor: no delegate is launched, no evidence is re-gathered, and a second `declare_verification` can never overwrite the recorded verdict.

- `finish` is exactly the call the guard cannot refuse — it never reaches a tool executor, and the no-verdict finish guard now accepts it. The model is **nudged, not terminated**: it keeps its chance to end the pass consciously.
- The `read_step_output` exception is the pending-async join guard's own sanctioned poll ([conductor.md](../domains/orchestration/conductor.md)): a verdict declared over an in-flight async delegation must still be able to let it settle so `finish` can be accepted, instead of being stuck between a join-refused finish and a guard-refused poll.
- A model that ignores the nudge is bounded by the pass's existing exits: the step budget ends the run, and the **recorded verdict stands** — a confirmed verdict wins outright, a declared non-confirmed verdict stands (ADR-161's precedence is untouched). The worst case after a verdict is a tail of cheap refused calls, never another delegation.

### 2. The pass's own delegations are capped — a gate on launching, never a verdict

The same guard counts the pass's own `delegate` launches **per pass, never reset by interleaved calls** (the counter lives on the decorator; a `read_step_output` or `update_checklist` between delegations no longer hides the loop), and refuses the launch past `verifierDelegateCapPerPass` (**3**) with the declare-now nudge naming the cap. Three leaves room for a run that failed to execute (errored, paused, returned nothing) and for the widened re-check a delta pass calls for, and refuses the "one more independent run" that produced no new evidence in the incident. The cap is a constant in the shape of `goalVerificationMaxErrorRetries`, not a config knob.

The verdict is **never synthesized from a delegate's output**: the cap refuses the launch and points the model at `declare_verification` — the verifier still judges, in its own words (ADR-161's "`LastVerdict.Reason` is always the verifier's own words" is preserved). A resumed pass starts with a fresh cap; its relaunch wave bypasses the tool executor and never counts.

**Scoping.** Both rules key on the `VerificationSink` in the **call context**: a call whose context carries none — a delegated child's (the launcher clears the sink so a child can never issue a verdict), the resume wave's relaunches — passes through untouched, so the decorator can never narrow a child's toolset or count a child's re-delegation against the pass.

### 3. The judge's prompt is a judge's — `buildVerifierSystemPrompt` with the judge family overlay

The verifier's system prompt is built by `buildVerifierSystemPrompt` (`core/systemprompt.go`) — the specialized composition with the Lite swap (`buildSpecializedSystemPromptWithLite`'s exact behavior) plus `systemPromptSpec.judgeRole`, which selects `prompts.JudgeFamilyPrompt(family)` for the family overlay:

- the **OpenAI-family overlays** (`openai_flagship`, `openai_codex`) yield an **empty** overlay — their entire content is worker execution directives (research-before-modification, never-end-turn, the research checklist, the autonomous-agent style, frontend design guidance);
- **every other family's overlay is kept verbatim** — kimi/qwen/glm/mistral/anthropic/… carry reasoning and tool-call **format** discipline and end with "when finished, call the finish tool", which a small-model judge needs and which is judge-neutral.

Every other shared section (Epistemic Discipline, injection defense, workspace, env, AGENTS.md, skills) is appended unchanged; the Lite scaffold/few-shot still apply. The derivation agent and the main orchestrator keep the regular overlay — the worker's contract is untouched. A content test pins that no retained judge overlay carries a worker directive.

### 4. Every directive states the end of the pass; the re_derivation directives state the single-launch rule

All eight (mode × pass × Lite) verification directives (`core/prompts/goal_{verification,rederivation}[_delta][_lite].md`) now say: after `declare_verification`, call `finish` immediately; a reject is a complete verdict, not a request to try again; contradictory or insufficient evidence IS the reject. The four `re_derivation` directives add: the fresh run is launched **once** — a further `delegate` only for a run that failed to execute (or the widened re-check the delta steps call for), never to overrule a run that produced findings, and a disagreement between runs is itself a reject; further delegations are refused once the pass's budget is spent. The directives stay **number-free** (the cap's number lives in the refusal text), so the constant can move without a prompt edit.

### 5. The tool's echo is a decision, not a state

`declare_verification`'s echo for every verdict kind ends with *"The pass is complete — call `finish` now; do not launch another run, re-declare, or gather more evidence."* A reject is worded **`REJECTED (confirmed=false)`** — "the condition could not be verified — a complete verdict, not a request to try again" — never the unresolved-sounding `NOT CONFIRMED`. The tool description (within the description guard's 1200-character limit) states that the declaration is the pass's last substantive call and that a reject is complete.

### Spec formulations replaced by this decision

| Spec | Anchor | Current formulation | Replaced by |
| ---- | ------ | ------------------- | ----------- |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (the verdict paragraph) | *"a `finish` attempted before a verdict is recorded is bounced by the pass's no-verdict finish guard … what remains (step budget, crash) is the typed failure"* | The no-verdict direction unchanged; the **recorded-verdict direction** closed by the pass guard (post-verdict refusal + per-pass delegate cap, §1–2) |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (the pass's system prompt) | *"via `buildSpecializedSystemPrompt` (or its Lite counterpart through `buildSpecializedSystemPromptWithLite`)"* | `buildVerifierSystemPrompt` with the judge family overlay (§3) |
| [goal-mode.md](../domains/goal-mode.md#independent-verification) | Independent Verification (`re_derivation` bullet) | the fresh run is delegated; nothing about repeats | The single-launch rule and the per-pass cap (§2, §4) |
| [goal-mode.md](../domains/goal-mode.md#anti-spin) | Anti-Spin | *"Two rules halt a stuck loop as `blocked_idle`"* (both generator-side) | The two generator-side rules unchanged; the verifier pass guard is the per-pass third rule (§1–2) |
| [goal-mode.md](../domains/goal-mode.md#invariants) | Invariants | no end-of-pass invariant | **The verdict ends the pass** (§1–4) |
| [conductor-tools.md](../contracts/conductor-tools.md#goal-mode-tools) | Goal-Mode Tools (`declare_verification`) | the echo "names the finding count"; nothing about what follows a declaration | The verdict ends the pass: the echo says so, `REJECTED` wording, the guard refuses everything but `finish` (§1, §5) |
| [conductor-tools.md](../contracts/conductor-tools.md#error-propagation) | Error Propagation (`finish` row) | the host predicate contributes the no-verdict gate | Unchanged, plus the pass guard as the converse; two new rows for the guard's refusals (§1–2) |
| [conductor.md](../domains/orchestration/conductor.md) | Flow (step 1, step 6) | family overlay unconditional; finish guard = no-verdict gate | The judge variant for the verifier's factory; the pass guard named next to the finish guard |
| [model-profiles.md](../domains/model-profiles.md) | Prompt-variant parity for goal agents | the verifier swaps via `buildSpecializedSystemPromptWithLite`; shared sections unchanged in both modes | The verifier swaps via `buildVerifierSystemPrompt` (same swap + `judgeRole`); the family overlay is the judge variant in both modes (§3) |

## Consequences

**Positive**

- The post-verdict tail is bounded **structurally, for every model**: the worst case after a recorded verdict is a run of cheap refused calls until `finish` or the step budget, with the verdict preserved; the pass's own delegations are capped at three per pass regardless of interleaving. The incident's 33-minute, ~18M-token tail is no longer reachable.
- The GPT-specific prompt driver is removed from the judge: the "never end your turn / try an alternative approach" contract no longer reaches a verifier on the OpenAI families, and the judge's prompt no longer depends on the family's **worker** style for them. The single-launch rule and the end-of-pass contract are in the directive itself, so every model reads them.
- The tool's echo and description now read as a decision with one call left, not as an unresolved state.
- The guard is additive like the shell guard and the grant clamp — no security gate is weakened, the read-only mandate is untouched, and ADR-161's precedence (confirmed wins, pause before reject, a declared verdict stands) is unchanged.

**Negative / costs**

- Each refused call costs one LLM round-trip (bounded by the step budget; the nudge is designed to make the next call `finish`).
- A verifier that could genuinely use a fourth delegation (a delta pass with prose-only rejections needing a widened re-check after two failed launches) must declare from the evidence it has. The cap is a constant; raising it needs evidence, and is a one-line change plus this ADR's amendment.
- A second `declare_verification` can no longer correct a just-recorded verdict. "Declare exactly once" was already the tool's contract; the guard now enforces the corollary that the first recorded verdict is THE verdict.
- OpenAI-family judges lose the overlay's "ALWAYS verify conclusions through tool calls before stating them as fact" — the shared Epistemic Discipline (`verification_mandate.md`, appended to every tool-enabled prompt) carries the same rule, so nothing judge-relevant is lost.
- The judge prompt still varies by family for the judge-neutral families (their overlays are kept by design); the content test (`TestJudgeFamilyPrompt_OmitsWorkerDirectives`) is what keeps a future worker directive out of a retained overlay.

## Alternatives Considered

- **Variant (a) — hard early return.** Terminate the Conductor run as soon as the sink holds a verdict (cancel the run context or early-return at the next step boundary). Rejected: it races in-flight tool calls and async delegations, forces a new "ended by verdict" exit shape through the pause/error/verdict precedence ADR-161 fixed, complicates the checkpoint/resume path, and removes the model's chance to end the pass consciously. Variant (b) was chosen because the existing exits already bound the worst case and the nudge is the gentler, composable fix.
- **Synthesize the verdict from the N-th delegate's result** ("after N the result is forcibly turned into a verdict"). Rejected: it violates the verdict authority — `GoalState.LastVerdict.Reason` would carry a delegate's words, not the verifier's (ADR-161 §1). The cap therefore gates **launching** and points the model at its own declaration.
- **A general interleaving-resistant same-tool detector in the executor's circuit breaker** (count every tool by name across the run, for every agent). Rejected: a behavior change for every agent — legitimate `read_file`/`ripgrep`/`read_step_output` interleavings would trip a non-resetting counter — and the per-pass delegate cap is the stricter, verifier-local answer to the actual loop. The executor's consecutive-call detector stays as it is.
- **Remove the whole family overlay for the judge** (a family-independent judge prompt). Rejected: the kimi/qwen/glm/mistral overlays carry tool-call format discipline and end with "when finished, call the finish tool immediately" — a small-model judge would lose them. Only the OpenAI-family overlays are worker-directives-only, so only they are omitted.
- **Override-after** — keep the overlay and append a "judge role override" section saying the worker directives do not apply. Rejected: the contradictory instructions remain in the prompt, and the stronger "NEVER" is exactly what the looping models obey. The directives are removed, not contradicted.
- **A config knob for the delegate cap.** Rejected for now: it is a structural safety limit in the shape of `goalVerificationMaxErrorRetries`; a knob invites raising it to "fix" a looping model. Revisit with production evidence.
- **Prompt-only fix** (directives + overlay + echo). Rejected: the structural hole is model-independent — a different model, or the same model on another day, keeps the ~100-step tail available. The guard is the fix; the prompts remove the driver that made GPT find the hole reliably.

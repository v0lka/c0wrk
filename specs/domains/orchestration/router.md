# Router

> **Engine fork ([ADR-142](../../decisions/142-engine-fork-c0wrk-sp4rk.md))**: the engine cycle code — executor, router, reflector, subagent, conductor/orchestration — is forked from sp4rk into c0wrk (`core/executor`, `core/router`, `core/reflector`, `core/subagent`, `core/conductor`). c0wrk is the canonical owner of the behavior documented here; sp4rk keeps its own engine for external consumers, so links to sp4rk specs/ADRs below are historical origin, not canonical references. The forked engine consumes the same `fl1nt/agent` types as before (ADR-141).

## Role

c0wrk classifies each user request by domain, complexity, and matched skills, then selects a model for the Conductor. Classification itself is a **c0wrk engine** primitive (`github.com/v0lka/c0wrk/core/router`, forked from sp4rk — ADR-142); the c0wrk constructor lives in the package itself (`core/router/core.go`, `NewCore` — ADR-142) and consumes the `RoutingDecision` to drive skill activation, compaction selection, and the continuation fast-path. The Router no longer determines an execution mode or triggers clarification — both are handled inside the Conductor loop via tool calls.

The classification algorithm (prompt, domain/complexity scales, skill matching, validation) is documented in [the sp4rk router spec](https://github.com/v0lka/sp4rk/blob/main/specs/domains/orchestration/router.md) (historical origin; c0wrk's canonical implementation is `core/router`).

## Key Files

- `core/router/core.go` — merged c0wrk constructor (`NewCore`: the c0wrk routing prompt, the last `router.history_window` messages (default 10) as routing context, and the host-injected `formatRouterContextSections` (`core/router_context.go`), which appends the AGENTS.md block plus — in RESEARCH mode — the research-awareness block and the advisory intent→`research-*` skill hints)
- `core/prompts/router_system.md` — routing classification prompt
- `core/orchestrator_handle.go` — invokes the router and applies c0wrk-specific routing policy (`routeOrContinue` continuation fast-paths, `routeAndActivateSkills` skill merge + Routing event, the essential-tools parse fallback)
- `core/continuation_fastpath.go` — the heuristic continuation fast-path: the closed continuation-phrase detector (`isContinuationStyleMessage`) and the session-scoped routing-verdict cache (`routingVerdictCache` + the `noteRoutingVerdict` / `cachedRoutingVerdict` / `invalidateRoutingVerdict` orchestrator methods)

Engine file: `core/router/router.go` (Router struct, `Route` method) — see [the sp4rk router spec](https://github.com/v0lka/sp4rk/blob/main/specs/domains/orchestration/router.md) (historical origin).

## RoutingDecision (consumed by c0wrk)

```json
{
  "domain": "code",
  "complexity": 3,
  "needs_clarification": false,
  "matched_skills": ["go-testing", "go-error-handling"]
}
```

The `mode` field from the prior pipeline is removed (the Conductor decides execution granularity via `delegate` or not). The `needs_clarification` field **still exists** on the engine `RoutingDecision` type, but c0wrk **ignores** it (`core/orchestrator_handle.go`: "Router.NeedsClarification is ignored: the Conductor decides when to ask") — clarification is a Conductor tool call (`ask_user`), not a routing-driven pipeline branch.

### Tool Matching (not used — removed)

c0wrk does **not** use the router's semantic tool matching: `coreRouter.SetToolMatching` is never called, so the `TOOL-MATCHING` and `JSON-OUTPUT-SCHEMA` prompt placeholders resolve to empty/default content and the routing output carries no `matched_tools` field. The Model Profiles essential-tools narrowing is a static selection over the profile's pins, the protected tools, and every MCP tool (see [../model-profiles.md](../model-profiles.md) and [ADR-035](../../decisions/035-remove-small-llm-tool-budget.md)); `RoutingDecision.MatchedTools` exists on the engine type but stays empty and unconsumed.

### Domain → Compaction Strategy (c0wrk consumption)

c0wrk's Conductor selects a compaction strategy from `routing.Domain`:

| Domain | Meaning | Compaction Strategy (Conductor context) |
| ------ | ------- | --------------------------------------- |
| `code` | File modifications, implementation | sliding_window |
| `research` | Information gathering, analysis | summarization |
| `general` | Mixed or unclear primary activity | sliding_window (hierarchical if complexity >= 4) |
| `mixed` | Explicitly mixed activities | sliding_window |

### Complexity → Conductor Guidance (c0wrk consumption)

The complexity score informs the Conductor's system-prompt guidance on whether to delegate, and it sizes the ReAct step budget: `RunConductor` sets `ConductorConfig.MaxSteps = complexity × stepsPerComplexity` (the constant 30 in `core/conductor.go`), giving 30 (complexity 1) through 150 (complexity 5). `buildSubAgentTask` derives a subagent's default budget from the same formula; a delegation's `max_steps` or a Subagent Profile's `max-steps` overrides it. See [conductor.md](conductor.md#step-limit-and-circuit-breakers) and [delegation.md](delegation.md).

| Complexity band | Conductor guidance |
| --------------- | ------------------ |
| `<= 1` (simple) | Handle inline — read files, search, answer, call `finish`. No checklist, `delegate`, or plan needed. |
| `>= 2` | The Conductor decides whether to plan. Planning is RECOMMENDED (not required) when complexity is high (`> 3`) OR the task decomposes into ordered steps — `declare_plan` then `execute_plan`. Every plan task MUST declare `depends_on` — the prerequisite ids it consumes output/artifacts/decisions from, or an explicit `[]` for a task with no dependencies; omitting the field fails validation (a spurious edge only serializes; a missing edge runs the steps in parallel). Otherwise handle it plan-less: proceed inline or `delegate` coherent units to subagents. A plan-less path MUST open a checklist (`update_checklist` with empty `step_id`). |

Regardless of band, a global skill-prescribed clause overrides the bands when an active skill mandates an approval gate (`declare_plan` with `await_approval`), and the `>= 2` band carries the planning-vs-delegation orthogonality reminder (`declare_plan` and `delegate` must not be mixed).

## c0wrk Routing Policy

### Routing and Reflection Models

Routing and reflection are one-shot LLM calls on the session's OWN router, so by default they ride the session's ACTIVE provider/model and follow a mid-session model switch with no extra machinery. The opt-in config pins `llm.service_models.router` and `llm.service_models.reflector` re-route each onto its own composite `provider/model` ([ADR-131](../../decisions/131-per-purpose-model-overrides.md)): the resolution happens once per session/router build (`core/builder.go` `buildCoreAgents` wraps each consumer's caller separately — two consumers never share one pinned wrapper), is checked provider-name-only against that router, and fails soft — an unresolvable pin is absent from the resolved set and the consumer keeps the session model, with one aggregated Warn for unknown providers. A resolved pin stamps `req.Provider`/`req.Model` onto every routing/reflection request (each call re-stamps, so a mid-task `SetModel` never redirects it) while the routing budget class and the rest of the request shape are unchanged; without a pin the caller passes through as the same instance — pre-override wiring, byte-for-byte. A config edit applies to sessions built after the save.

### Post-Routing Goal-Mode Suggestion Gate

The router itself never judges goal-mode suitability (its decision shape is closed — see ADR-012 and [ADR-086](../../decisions/086-goal-mode-suggestion.md)). Instead, on a FRESH plain task, c0wrk runs a post-routing policy step after `routeOrContinue` returns: a one-shot classifier (`ServiceKindGoalSuggest`, `core/prompts/goal_suggest.md`) receives the raw message plus the advisory routing decision and, on an obvious goal-mode fit whose done-criteria the message text EXPLICITLY states (an implicit goal — one merely implied by the task formulation itself — is never offered; a suggested verdict without the explicit-criteria flag fail-closes to no-suggestion), a blocking desktop card offers activation BEFORE any execution starts. Acceptance enters the goal loop with THIS routing decision (`runGoalLoopRouted` — the one-routing-decision invariant holds, no second router call); a decline continues the plain path and suppresses suggestions for the session. Every failure fails open. Cheap preconditions (domain ≠ `general`, complexity ≥ `goal_loop.suggest.min_complexity`) keep the classifier away from messages that can never be goals. The continuation fast-path short-circuits the gate exactly where it short-circuits the router. See [goal-mode.md](../goal-mode.md) (Suggested Activation) for the full contract.

### Skill Merge

Selected (router-matched) skills are merged with user-specified skills (from `/skill` references in the message) via `mergeSkillNames()` — a deduplicated union where router-matched skills come first. The combined set is activated for the task: their bodies render verbatim in the system prompt and they narrow the available toolset only — tool policy always comes from `security.groups` ([ADR-024](../../decisions/024-group-policies.md)), there is no skill policy layer. When `HandleOptions.UserSkills` is non-empty, the orchestrator augments the routing message with skill descriptions (`resolveTaskMessage` → `buildSkillAugmentedRoutingMessage`) so the router classifies domain/complexity based on the skill's purpose.

### Continuation Fast-Path

`routeOrContinue` skips the router LLM call on two fast-paths; both re-emit the Routing event with the reused decision and reactivate skills from it identically, so the downstream wiring (domain/complexity context, Routing event, skill activation) is byte-for-byte what a routed task would have produced.

**Restored task.** When `opts.TaskID` is non-empty (a continuation) AND the restored blackboard has BOTH an existing plan AND a routing decision, the orchestrator reuses the prior `RoutingDecision` and reactivates skills from it. The plan gate prevents a plan-less continuation from mis-routing (e.g. "continue step 10" without a plan would be misclassified). The re-applied decision is noted into the verdict cache, keeping it warm across resume.

**Heuristic continuation message** (`core/continuation_fastpath.go`). When the message is continuation-style — an exact match against a closed BILINGUAL phrase set (English and Russian: translations of the English entries plus common colloquial synonyms — "continue"/"продолжай", "ok"/"ок"/"хорошо", "thanks"/"спасибо", …) after normalization (lowercase, trailing sentence punctuation AND internal commas stripped — Russian politeness forms require the comma, "продолжай, пожалуйста" —, typographic apostrophes `’` folded to `'`, `ё` folded to `е`), bounded to one line and 32 runes, with question/tool/code/quoting markers (`?`, `/`, backticks, `@`, `"` and Cyrillic guillemets `«»„“”`, …) rejected outright — the orchestrator reuses the routing verdict the session last ran with instead of paying the routing round-trip. The trigger is exact-match-only: "continue step 10"/"продолжай с шага 10", "ok: run the tests", and every off-list message stay substantive and route. Goal mode never takes this fast-path (the goal loop routes its own entry); E2S never reaches routing at all.

The verdict cache is a single slot on the session's own Orchestrator, stamped with the session ID and the active model. A session switch or a model switch invalidates it (a mismatched lookup clears the slot and reports a miss); every real routing stage clears the slot BEFORE the router runs, so a routing failure leaves no consultable verdict; and a substantive message always routes and re-notes the fresh verdict on success. The cache is c0wrk orchestration policy only — the router engine is untouched.

**Misroute window and compaction impact.** A stale-verdict reuse is bounded to at most one task. The reused domain/complexity drives that task's compaction-strategy selection (see the Domain → Compaction Strategy table above), the Conductor step budget (complexity × 30), and matched-skill reactivation — so one misroute may run a single turn under the previous task's compaction strategy (e.g. `summarization` instead of `sliding_window`) with a step budget off by one band. The next substantive message always routes and refreshes the cache, closing the window.

### No Project Mode
In No Project (CHAT) mode, `SetNoProjectMode()` disables only `semantic_search` — there is no vector index without a project, so the tool would fail or return stale results from the previous CODE-mode project. All other tools, including `ripgrep` and `glob`, stay available under the normal `security.groups` policies, and no extra shell-command blacklist is installed (dev/build commands such as `git` follow the regular `execute` group policy). The routing domain is honest: code-flavored CHAT questions classify as `"code"` — its compaction strategy (`sliding_window`) assumes no project — instead of being rewritten to `"general"`.

## Error Handling

- LLM call failure → return error (no fallback routing). The task row is flipped to failed only when it is live — a fresh task (`opts.TaskID == ""`) or the goal path; a normal-path continuation's restored status stays untouched.
- Unparseable routing JSON → the engine's repair policy re-asks with the schema as the retry hint (two repair retries, three attempts total); exhaustion returns an error wrapping `router.ErrRoutingParse`.
- `router.ErrRoutingParse` → return error — except when the Model Profiles essential-tools variant is enabled: the orchestrator then continues with a default routing decision (`RoutingDecision{Domain: general, Complexity: defaultResumeComplexity}` = 3, logged/emitted "Routing fallback: unparseable routing JSON — continuing with default routing") and the essential-tools filter still applies its static selection (the tool set is never re-expanded to the full registry). The unprofiled path errors as documented.
- Routing-failure verdict invalidation: the routing stage clears the heuristic fast-path's cached verdict BEFORE the router runs, so a failed routing leaves the slot empty — a follow-up continuation-style message routes (and fails) again instead of silently reusing the pre-failure verdict.

(Validation rules — domain clamping, complexity range, skill dedup — are engine behavior; see the sp4rk router spec at fork time (historical origin).)

## Invariants

- Route always returns a valid `RoutingDecision` (no nil on success)
- The orchestrator's task-continuation fast-path skips the router entirely when `opts.TaskID` is non-empty AND the restored blackboard has BOTH an existing plan AND a routing decision
- The orchestrator's heuristic continuation fast-path skips the router only for an exact continuation-style message whose cached verdict is valid for BOTH the current session and the current model; goal mode never takes it, and E2S never reaches routing
- A cached routing verdict is always stamped with the session ID and the active model it was captured under; a session switch or a model switch invalidates it
- Every substantive message routes through the router and refreshes the cached verdict; a routing failure leaves no cached verdict
- The router never modifies the tool registry or any state (pure classification)
- c0wrk never branches on `RoutingDecision.NeedsClarification` (explicitly ignored in `orchestrator_handle.go`); clarification is a Conductor responsibility via `ask_user`. The field may still be set by the engine, but it drives no c0wrk pipeline branch.
- User-specified skills are merged with router-matched skills in the orchestrator, not in the router
- Tool matching is never enabled: `SetToolMatching` is not called, `MatchedTools` stays empty and unconsumed (ADR-035); the router never modifies the tool set

## Related Specs

- [sp4rk router](https://github.com/v0lka/sp4rk/blob/main/specs/domains/orchestration/router.md) — historical origin of the classification algorithm, prompt, validation (c0wrk's canonical implementation is `core/router`)
- [README.md](README.md) — orchestration overview
- [conductor.md](conductor.md) — routing decision feeds the Conductor
- [../memory/compaction.md](../memory/compaction.md) — domain → strategy mapping
- [../model-profiles.md](../model-profiles.md) — essential-tools narrowing applies a static tool selection; router tool matching is not used
- [../../decisions/012-conductor-orchestration-pipeline.md](../../decisions/012-conductor-orchestration-pipeline.md) — rationale for removing mode/clarification

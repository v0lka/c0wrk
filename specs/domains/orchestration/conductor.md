# Conductor

> **Engine ownership (ADR-142)**: c0wrk owns the execution and orchestration packages (`core/executor`, `core/router`, `core/reflector`, `core/subagent`, `core/conductor`). They consume shared `fl1nt/agent` types.

## Role

A single `Executor.Run` instance that owns a user task end-to-end, using the ReAct loop to think, call tools (including `delegate` for subagents and `declare_plan` for roadmaps), and finish. The Conductor is the only top-level execution entry point in the orchestration domain.

## Key Files

- `core/conductor.go` — Conductor entry point (`RunConductor`): installs the system-prompt factory, injects the Delegation Registry + ChecklistGuard + the launcher/publisher/reflection/plan-checker handles into context, manages `inlineStepLifecycle`, and launches the engine `conductor.Conductor` that owns the `Executor.Run`; also hosts `conductorLauncher` (delegation and plan waves, `buildSubAgentTask`, `resolveTaskTools`)
- `core/tools/declare_step_complete.go` — `declare_step_complete` tool (inline plan-step completion signal)
- `core/tools/execute_plan.go` — `execute_plan` tool (runs declared plan steps in DAG order)
- `github.com/v0lka/fl1nt/agent (workspace context plumbing)` — `ChecklistGuardFunc` type + context helpers (`WithChecklistGuard`, `ChecklistGuardFromContext`)
- `github.com/v0lka/fl1nt/tools/builtins/checklist.go` — `update_checklist` tool (consults `ChecklistGuardFunc` before emitting update)
- `core/orchestrator_handle.go` — HandleMessage body that invokes the Conductor after routing
- `core/executor/executor.go` — `Executor.Run` (the ReAct loop; the Conductor is an Executor configured with Conductor-specific tools and prompt)
- `core/systemprompt.go` — `buildSystemPrompt` and Conductor-specific prompt sections
- `core/prompts/shell_substitute.go` — `SubstituteShellTool` resolves the `{shell_tool}` placeholder in embedded prompt markdown to the active platform's shell-exec tool name (`bash_exec` on Unix, `posh_exec` on Windows); applied at each prompt-assembly call site so embedded prompts stay platform-agnostic raw templates
- `core/tools/delegation_registry.go` — Delegation Registry injected into the Conductor context

## Behavior

### Lifecycle

```
RunConductor(ctx, message, bb, availableTools, deps, plansDir)  // core/conductor.go
│   (routing travels on ctx: DomainFromContext / ComplexityFromContext;
│    active skills via WithActiveSkills — neither is a parameter)
│
├─ 1. Install the system-prompt factory (ConductorConfig.SystemPrompt)
│     ├─ Core: orchestrator system + family overlay + verification mandate
│     │    (orchestrator system + plan context have their `{shell_tool}` placeholders
│     │     resolved to the active platform's shell tool via prompts.SubstituteShellTool;
│     │     a specialized run's factory supplies its own core directive — the goal
│     │     verifier's buildVerifierSystemPrompt takes the JUDGE variant of the family
│     │     overlay, prompts.JudgeFamilyPrompt, ADR-179)
│     ├─ [Model Profiles Lite] when the active profile's system_prompt.lite is on, the verbose
│     │    orchestrator core directive swaps to the compact OrchestratorSystemLite,
│     │    optionally appending the reasoning scaffold and few-shot blocks. The
│     │    shared sections (family, verification, injection defense, workspace,
│     │    env, AGENTS.md, skills) are appended UNCHANGED. See [../model-profiles.md](../model-profiles.md).
│     ├─ Workspace + temp dir
│     ├─ Environment block
│     ├─ Vector search hints
│     ├─ Active skills (verbatim bodies, no truncation)
│     └─ Conductor guidance section:
│          - when to delegate vs handle inline
│          - declare_plan before large implementations
│          - ask_user when requirements are unclear
│          - reflect when trajectory looks wrong
│
├─ 2. Receive the tool set — assembled by the Orchestrator, not here
│     (ListFiltered(disabledToolNames()) → stripGatedMCPTools →
│     StripGoalModeTools); RunConductor passes it through unchanged
│     ├─ File ops, search, web. No Project (CHAT) drops semantic_search
│     │    alone (NoProjectDisabledTools, applied by ListFiltered) —
│     │    ripgrep and glob stay available under security.groups
│     ├─ Internal tools (always present):
│     │    ask_user, finish, store_fact, search_facts,
│     │    update_checklist, declare_step_complete, read_step_output,
│     │    list_step_outputs, read_final_result, semantic_search (CODE only),
│     │    wait (fixed pause — not conductor-only, every agent keeps it,
│     │    [ADR-136](../../decisions/136-wait-tools.md))
│     └─ Conductor tools (always present):
│          delegate, declare_plan, execute_plan, reflect, cancel_delegation,
│          wait_for_one, wait_for_all (delegation-settle waits, ADR-136)
│
├─ 3. Hand the ContextManager factory to the engine Conductor
│     (ConductorConfig.ContextFactory via adaptContextFactory; the engine
│     creates the ContextManager for the run)
│
├─ 4. Inject Delegation Registry into context (both the c0wrk key and the
│     engine context key the finish guard reads)
│     (lives for the duration of this Conductor run)
│
├─ 5. conductor.NewConductor(cfg).Run(ctx, message, bb, availableTools,
│     events, compactionStrategy) — the engine Conductor creates and owns the
│     single Executor.Run (cfg carries MaxSteps, the tool executor + registry,
│     the context factory, ToolCache / PerToolTruncation, the circuit breaker,
│     HITL, NonCacheableTools, ConversationHistory, ResumeSteps, PauseChecker,
│     ToolCallTimeout(+Exempt), VerifyOnEdit and the host FinishGuard — the
│     c0wrk goal verifier's no-verdict predicate, ADR-161)
│     │
│     │  The Conductor thinks and acts in a loop:
│     │
│     │  - reads files, searches codebase → understanding
│     │  - calls ask_user → clarifies requirements
│     │  - calls declare_plan → publishes roadmap, optionally blocks for approval
│     │  - calls execute_plan → runs all plan steps in DAG order with parallelism
│     │  - calls delegate → launches subagent(s), awaits results
│     │  - calls wait_for_one / wait_for_all → awaits async delegations
│     │    explicitly (no implicit join; ADR-136) or polls read_step_output
│     │  - calls reflect → invokes Reflector on current trajectory
│     │  - calls finish → ends the task with a final answer
│     │
│     └─ Returns ExecutorResult { Output, Steps, Finished, AbortReason, Summary }
│
├─ 6. On finish: the executor's finish guard (Executor.SetFinishGuard — ONE
│     guard, COMPOSED by the engine Conductor: the pending-async-delegations
│     check first, then the host's ConductorConfig.FinishGuard predicate)
│     rejects finish while async delegations are pending (the join recipe)
│     or while the host's precondition is unmet (the goal verifier's
│     no-verdict gate, ADR-161 — "declare a verdict before finishing"; the
│     verifier pass's tool-exec pass guard covers the converse — once a
│     verdict is recorded every call but finish (and the read_step_output
│     poll) is refused with the call-finish nudge, and the pass's delegate
│     launches are capped per pass, ADR-179); the
│     executor injects a nudge and retries — finish is accepted only once
│     each pending delegation completes or is cancelled via cancel_delegation
│     AND the host predicate passes (no implicit join: the model waits
│     explicitly via wait_for_one / wait_for_all, ADR-136, or polls
│     read_step_output; the host predicate never joins or declares anything)
│
└─ 7. Return conductor.ExecutionResult { Output, Summary, Steps, Plan,
      Blackboard, AttemptCount, Reflections, Status, FailedSteps }
```

### Decision Heuristics (system-prompt guidance)

The Conductor chooses how to handle a task based on its system prompt, not on a structural mode switch:

| Signal | Guidance |
| ------ | -------- |
| Task is a single read/answer | Handle inline; do not call `delegate` — unless the user `/`-mentioned subagents (see the next row). |
| User `/`-mentioned subagents (`## Requested Subagents`) | MUST delegate the corresponding work to them via `delegate(agent: "name")`, whatever the complexity; see [router.md](router.md). |
| Task involves multiple files or subsystems and warrants user sign-off | Call `declare_plan` with `mode: "await_approval"`, then `execute_plan` to run the steps. |
| Declaring a plan step's dependencies | EVERY plan task MUST declare `depends_on` — list the prerequisite task ids whose output, artifacts, or decisions it consumes, or declare an explicit `[]` (empty array) for a task with no dependencies; omitting the field fails validation at declaration (a transitively implied edge is dropped at publish — the published graph is the canonically reduced DAG; a missing edge runs the steps in parallel). The model-facing prompt render expands the published graph back to its full transitive closure through one isolated method, `conductor.ExpandStepDependencies` (`core/reflector/reflector.go`, the `## Plan` section): published artifacts and execution keep the reduced form, redundancy lives only in prompts. See [ADR-069](../../decisions/069-plan-step-dependencies-mandatory.md) and [ADR-159](../../decisions/159-plan-graph-transitive-reduction.md). |
| Plan-less task needs context optimization | Call `delegate` with one task per coherent unit of work. |
| Requirements are ambiguous | Call `ask_user` before delegating or implementing. |
| An interactive skill is active and prescribes an approval gate | Call `declare_plan` with `mode: "await_approval"` before implementing; after approval, run `execute_plan` to execute the steps. |
| Trajectory looks wrong after several delegations | Call `reflect`; act on the SuggestedAction (retry, replan, abort). |
| A delegation failed | Call `reflect` on the failed trajectory, or retry with a revised task. |

These are soft heuristics. The Conductor follows them via instruction-following, not via structural enforcement. See [../../decisions/012-conductor-orchestration-pipeline.md](../../decisions/012-conductor-orchestration-pipeline.md#skill-enforcement-resolved-structurally) for the rationale.

### Skill Rendering

Active skill bodies are injected verbatim into the Conductor system prompt via `formatActiveSkills`. Each `### Skill: <name>` block renders `Description:` (the frontmatter description) and `Directory:` — the skill's on-disk directory, omitted when the resolver found no backing directory — above the body; the section preamble names the `read_skill_resource` contract (a skill's bundled materials live under its Directory path and are read as `read_skill_resource(skill, <path relative to the skill's directory>)`). The renderer lives in the shared system-prompt prefix, so subagent and specialized launches render the identical section. The Conductor can follow interactive skill instructions because it has the tools to do so: `ask_user` for clarifications, `declare_plan` for approval gates, `delegate` for decomposition. No agent-specific metadata is attached to the skill — portability is preserved. Activation also carries a containment effect: each active skill's directory joins the session's allowed containment roots (gated by `skills.allow_resource_roots`), so bundled resources are readable through the ordinary read tools by absolute path — see [Active-Skill Directories](../../architecture/security-model.md#active-skill-directories).

### Context Management

The Conductor uses the same `ContextManager` and compaction strategies as the prior executor. For long tasks, the Conductor is expected to delegate heavy investigation to subagents (which carry their own context); the Conductor context then holds only summaries and decisions, keeping it bounded. The compaction strategy is selected from `routing.Domain`:

| Domain | Strategy |
| ------ | -------- |
| `code` | sliding_window |
| `research` | summarization |
| `general` | sliding_window (hierarchical if complexity >= 4) |
| `mixed` | sliding_window |

### Conversation History Injection

When launched from `HandleMessage` (new message or continuation), the
Conductor receives the recent conversation history (last
`ConductorHistoryWindow` messages, default 20) via `SetPriorConversation`
on the ContextManager. The history appears in the prompt between the system
message(s) and the current task content, giving the LLM dialogue context for
follow-up messages. Without this, a follow-up like "implement variant a"
would have no referent — the Conductor would see only the current message.

`Resume` injects the same windowed history: the last `ConductorHistoryWindow`
messages (default 20) after `dropFailedExchangeTail` against the task's
original request (regression pinned by
`TestResume_InjectsPriorConversationHistory`), so a resumed task keeps the
session's prior dialogue while a retried request is never shown twice with a
failure note in between. The Conductor still continues the same interrupted
task: the original request is the task message and the restored blackboard
carries the task state (plan, step results, facts).

On top of the history, `Resume` seeds the persisted ReAct
**trajectory** (`resumeSteps`) into the ContextManager via its optional
`StepSeedable.SeedSteps` capability and into the Executor via the
`WithResumeSteps` option. Before either seeding — and before any persistence —
the checkpoint's **pending step** (the interrupted `delegate`/`execute_plan`/wait
call the pause arm recorded, `memory.Step.Pending`) receives the resume wave's
settled outcome as its real observation ([ADR-160](../../decisions/160-pause-resume-continuity-execution-tree.md) §2; `core/orchestrator_pending.go`),
so the seeded trajectory never renders an empty observation or a system note
about the pause: the model reads the call as returned. The seeded steps render
as assistant+tool messages in the prompt, the step counter continues from
`len(resumeSteps)+1`, and the full trajectory (seeded + new steps) syncs to the
TrajectoryStore on every step — carrying the substituted step. A
routing decision and a plan are **optional** — routing is reused if persisted
(otherwise the `general` domain), and a plan-less task runs the standalone
checklist.

**Never-routed exception (re-route on resume).** A task whose original run
failed before routing completed carries no persisted routing decision (routing
is written only after the router succeeds) and no execution state — the shape a
fresh send leaves when the router's LLM call fails (e.g. a network error),
leaving a resumable `failed` row. Silently defaulting such a task to `general`
would skip the routing stage. The session layer arms the one-shot
`Orchestrator.RequestResumeReroute` request before `Resume` (both
`Manager.ResumeTask` and the nudge-resume path, only when `routing == nil`, the
trajectory is empty, and no plan was persisted), and `Resume` then re-runs
`routeAndActivateSkills` against the task's original request — emitting the
normal Routing event and applying the fresh domain/complexity/skills — instead
of defaulting. A task that WAS routed (a persisted decision) or that has any
execution state keeps its decision and is never re-classified; a resume never
re-routes a continuation. The flag is consumed once at `Resume` entry
(`consumeResumeReroute`) and dropped on the session layer's cancel/abandon paths
(`ClearResumeReroute`, via `Manager.clearResumeRequests`). Goal and E2S resumes
are unaffected: `resumeGoalLoop` keeps its own routing handling and E2S never
routes by design.

Known limitation: an explicit `/`-mention ref is **not re-applied** by a
re-route. The backend strips `/`-mention refs from the stored request text
(`core.PreprocessMessageText`, called backend-side on every send path —
`backend/frontend_api_session.go` and `backend/session/manager.go`), so the
stored original request carries neither
skills nor agents, and the requested `UserSkills`/`UserAgents` (threaded
through `HandleOptions` on the fresh path) are unavailable on resume —
`TaskState` carries no field for them and `Resume`/`ResumeTask` receive no
`HandleOptions`. Closing the gap requires a persistence-schema change; the
re-routed run still gets the classifier-matched skills.

### Step Limit and Circuit Breakers

The Conductor's ReAct iteration limit is derived from routing complexity, not configured: `complexity × stepsPerComplexity` (constant 30 in `core/conductor.go`), giving a budget of 30 (complexity 1) to 150 (complexity 5). The complexity is read from the routing context (`ComplexityFromContext`). The Conductor is subject to the same circuit breakers as any `Executor.Run` instance (repeat, truncation, parse error, schema-validation rejection, fruitless, same tool). On step-limit or circuit-breaker abort, `HITLHandler.OnStepLimit` is called with the same four options (AllowOnce, AllowMore, AllowAlways, Deny) as the prior executor. See [executor.md](executor.md) for circuit breaker details.

On a resumed run (`WithResumeSteps`), the budget counts only **new** steps: `effectiveMaxSteps = maxSteps + len(resumeSteps)` while the step counter continues from `len(resumeSteps)+1`. The seeded trajectory is prior work, never a charge against the resumed budget — charging it made a resume whose trajectory had reached the budget a structural no-op (the loop body never ran: no LLM call, no step-limit HITL, a silent zero-step partial), which destroyed the task checkpoint via the empty final flush and surfaced as an amnesic resume. With the extended budget the loop is always entered and a resumed run gets a full `maxSteps` of new iterations; the `OnStepLimit` boundary fires exactly `maxSteps` new steps in, with the displayed pair (`stepNum` from `len+1`, `effectiveMaxSteps = maxSteps+len`) staying coherent.

### Wrap-Up Nudge

The Conductor inherits the engine's `handleWrapUpNudge` heuristic (`github.com/v0lka/c0wrk/core/executor`): as the ReAct loop approaches the step budget, a soft nudge is injected once to steer the agent toward wrapping up. It fires when `stepNum >= effectiveMaxSteps - 3` (and only when the budget is large enough: `effectiveMaxSteps > 3`), at most once per run:

- **Default** (no recent productive mutations): a wrap-up message recommending the agent summarize and call `finish`, while leaving the door open to continue — if it does, `OnStepLimit` asks the user to extend the budget at the limit.
- **Active progress** (a successful mutating tool call within a recent lookback window): a continuation-oriented variant that encourages completing the work in progress rather than abandoning it, again keeping the `OnStepLimit` path open.

These are soft nudges, not enforcement — the hard step-budget limit is enforced by `OnStepLimit`.

### Inline Step Lifecycle

When the Conductor executes a declared plan inline (without delegating to subagents), plan-step lifecycle is managed by `inlineStepLifecycle` in `core/conductor.go`:

- **PlanStepStart** is inferred from the first `update_checklist(step_id=X)` call. No separate start tool is needed.
- **PlanStepComplete** is emitted by the `declare_step_complete` tool (explicit signal). The Conductor calls it after finishing an inline step.
- **Finish fallback**: after the Conductor run returns, `inlineStepLifecycle.completeAll(success, errMsg)` auto-completes any steps that were started but not explicitly completed via `declare_step_complete` (a cooperative pause skips the sweep entirely — a pause is a checkpoint, not a terminal outcome). This prevents steps from being stuck in "running" state. The fallback only sweeps steps of a plan **declared in the current run** (`planDeclaredInRun()`); a plan restored from a previous (completed) task is ignored, so a plan-less continuation does not synthesize terminal events for the old task's steps. A plan the user **abandoned** is likewise no longer plan-active, so `completeAll` does not sweep it either — its steps are settled at abandon time by `conductorPublisher.AbandonPlan` instead (see the abandon invariant below).

This inline lifecycle governs only steps the Conductor executes itself. When the Conductor instead calls **`execute_plan`**, `conductorLauncher.Execute` walks the DAG in dependency-ordered waves — `defaultPlanStepWave` builds one isolated subagent per ready step and fans out through the launcher's shared-slot `runSubAgentsParallel` — and plan-step lifecycle is driven by the `planStepEventTranslator`, not by `inlineStepLifecycle`. The translator emits `PlanStepStart` / `PlanStepComplete` / `PlanStepPaused` on the root emitter (adapting `SubAgentLaunch` / `SubAgentComplete` / `SubAgentPaused`). To prevent `completeAll()` from double-completing steps already finished by `execute_plan`, the `inlineStepLifecycle.markCompleted(stepID)` records each completed step; `completeAll()` skips any step already marked completed. Steps that never launched (unsatisfiable dependencies or `SubAgentTask` build failure) never trigger the translator, so `Execute` / `defaultPlanStepWave` emit a synthesized `PlanStepStart` + `PlanStepComplete(success=false)` pair directly before marking them — ensuring they are not left stuck "pending". `execute_plan` is resumable: a second call skips steps that already have a successful result on the blackboard and re-runs failed/never-started steps; an optional `steps` argument forces the named steps (and their transitive dependents, resolved to a fixpoint) to re-run, and an id absent from the plan fails the whole call in `forcedRerunSet` before any wave launches. Plan steps resolve their dependencies in a run-local registry (`DelegationKindPlanStep` units on the shared ledger), separate from the Conductor's delegation registry. `declare_plan` echoes the wave layering it computed (`planExecutionWaves` → `formatExecutionWaves` in `core/tools/declare_plan.go`, e.g. `Execution waves: 1=[step_1, step_3] · 2=[step_2]`) so an under-specified dependency graph is visible before `execute_plan` runs it. It still refuses a plan restored from a previous (completed) task: the guard consults `planRunState` (fresh per run), so a restored plan — not declared in the current run — is rejected with an error directing the Conductor to publish a new plan or use `delegate`.

Checklist updates (`update_checklist`) are purely observational — they emit `step_todo_update` events but do not drive plan-step lifecycle. The checklist and plan-step lifecycle are decoupled: the checklist tracks work-in-progress **sub-tasks within a single step** (e.g. "read file X", "modify function Y", "run tests"); `declare_step_complete` marks the step done. A checklist must NOT list plan steps as its items — the plan panel already tracks plan steps, and duplicating them as checklist items is an error.

A standalone checklist (no `step_id`) is emitted when the Conductor calls `update_checklist` without a declared plan. The `step_todo_update` event carries an empty `step_id`, and the frontend renders it as a first-class `DisplayItem.kind='checklist'` card in the chat (sinking to the end while active).

### Checklist Guard

The Conductor installs a `ChecklistGuardFunc` into the context (`agent.WithChecklistGuard`, built by `newChecklistGuard(planState)`) that rejects standalone (empty `step_id`) `update_checklist` calls once a plan is active **in the current Conductor run** — with one **pre-existing exception**: a standalone checklist that was already emitted *earlier in the same run* (before the plan was declared) stays updatable. The guard consults a per-run `planRunState` (its `isActive()` state — set by `conductorPublisher.Publish`, cleared on abandon; see the plan-workflow invariants) — NOT the raw blackboard plan. A plan restored from a previous (completed) task does NOT trip the guard: on a continuation, the new Conductor run starts with a fresh `planRunState` (inactive), so the continuation is free to act plan-less (standalone checklist), declare its own plan, or delegate. When it rejects, the guard returns a message instructing the agent to pass a `step_id` and to not list plan steps as checklist items. This enforces the conceptual separation between plan-level tracking (`declare_plan` / plan panel) and step-level sub-task tracking (`update_checklist`).

The exception rests on a **monotone flag**. `planRunState.standaloneChecklist` is set the first time a standalone checklist is emitted (`markStandaloneChecklist`, called from `inlineStepLifecycle.onChecklistUpdate` when `stepID == ""`) and is never cleared. Because the guard rejects an empty-`step_id` call while the plan is active unless the flag is already set, the flag is only ever set while the plan is *inactive* — before a `declare_plan`, or after an abandon deactivated an earlier one. Its live value is therefore exactly "a standalone checklist already exists earlier in this run", and no snapshot taken at declare time is needed. The practical effect: a model that laid out a plan-less checklist and then refined the work into plan steps may keep updating its original checklist instead of being retroactively rejected, while a model that declared the plan *first* can never open a new standalone checklist.

The guard is consulted in `UpdateChecklistTool.Execute` after parsing succeeds and before the update callback is invoked. Subagents inherit the guard via context, but it is inert for them because subagent `step_id` is always set (inferred from context by `RunSubAgent`).

## Error Handling

- **LLM call failure** in the Conductor loop: propagated as an `Executor.Run` error; the engine Conductor maps it to `ExecutionStatusFailed` and `persistTaskOutcome` marks the task failed (still resumable).
- **Delegation failure** (a subagent error, or `ExecutorResult.Finished` false): reported as TEXT inside the `delegate` tool result — a per-task `Status: failed` + `Error: <reason>` block plus a trailing note naming the failed ids — with `ToolResult.IsError` false and a nil tool error; the Conductor decides whether to retry, reflect, or finish. This replaces the prior outer retry loop.
- **Context cancelled** (user pressed Stop): propagated immediately; pending async delegations are cancelled via context-tree cancellation.
- **Conductor step limit reached without finish**: `ExecutorResult.Finished` is false, which the engine Conductor maps to `ExecutionStatusPartial`; `persistTaskOutcome` leaves the task `in_progress` (resumable). Exception (see [Executor error handling](executor.md#error-handling)): when the boundary ends on a Deny (or an `OnStepLimit` callback failure) while a checklist-gate-intercepted finish left a guard-passed answer, the executor completes gracefully — `Finished: true` with that answer as the output and the checklist auto-closed — which maps to a normal success instead of a partial (see the engine conductor spec's Error Handling and its executor spec § Checklist gate).

## Invariants

- Exactly one Conductor `Executor.Run` instance is active per task at any time.
- The Conductor tool set always includes `delegate`, `declare_plan`, `execute_plan`, `reflect`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, `wait`, `ask_user`, `finish`, `update_checklist`, `declare_step_complete`, `read_step_output`, `list_step_outputs`, `read_final_result`, and `search_facts`, regardless of routing domain or No Project mode. These are `system`-group tools (`sdktools.GroupSystem`, ADR-024) and bypass policy.
- The Conductor installs a `ChecklistGuardFunc` that rejects **starting** a standalone (empty `step_id`) `update_checklist` once a plan is active **in the current run**, but keeps accepting a standalone checklist emitted *earlier in the same run* — the monotone `planRunState.standaloneChecklist` flag, which can only be set while the plan is inactive (before a declare, or after an abandon) — so a plan-less checklist is never retroactively rejected when the work is later refined into plan steps. A restored plan from a previous (completed) task does NOT count as declared — the guard consults a per-run `planRunState`, not the raw blackboard plan.
- When a plan is declared **in the current run**, `delegate` is disabled (PlanChecker guard via `launcher.HasDeclaredPlan()`); `execute_plan` is the only execution path for plan steps. A restored plan does not disable `delegate`.
- A user **abandon** decision in `declare_plan`'s `await_approval` mode deactivates the plan workflow for the remainder of the run: `declare_plan` calls the optional `planAbandoner` capability (`conductorPublisher.AbandonPlan()`), which (1) clears the `planRunState.declared` flag — only `declared`, since `continuable` is a run-start seed abandon can never reach (a continuable resume returns the soft "already approved" hint before the approval prompt) — and (2) settles the abandoned plan's steps by emitting one terminal `PlanStepComplete(success=false, "plan abandoned")` per step. The run therefore regains plan-less behavior: `HasDeclaredPlan()` goes false so `delegate` is re-enabled and a standalone checklist is accepted again, while `execute_plan` refuses the now-inactive plan ("not declared in this run ... abandoned at the approval prompt"). The explicit settlement is required precisely *because* the run is no longer plan-active: the finish-fallback `completeAll` is gated on `planDeclaredInRun()`, so it will no longer sweep the abandoned plan's steps, and without this they would hang "pending" in the plan panel forever. No step was started (approval precedes any execution), so no `PlanStepStart` is emitted. The abandoned plan is NOT cleared from the blackboard — it remains a historical artifact. `approve`, `present`, and **`request_changes`** all leave the workflow active: `request_changes` deliberately keeps it so the model must revise and re-declare within the same workflow (delegate stays disabled).
- Active skill bodies are rendered verbatim in the Conductor system prompt (no truncation).
- The Model Profiles Lite swap only replaces the core directive; the injection-defense section is injected separately and UNCHANGED in both modes (strict constraint). The swap is gated on the Model Profiles master toggle (`model_profiles.enabled`) AND the active profile's `system_prompt.lite`, and never applies to specialized runs (e.g. goal derivation). See [../model-profiles.md](../model-profiles.md).
- The Conductor context is isolated from subagent contexts: subagents carry their own `ContextManager`, and only their summaries return to the Conductor as tool results.
- The Delegation Registry is scoped to a single Conductor run; it is injected into the context at launch and does not outlive the run.
- `finish` with pending async delegations is rejected: the executor's finish guard (`Executor.SetFinishGuard`, set by the engine Conductor as the composition of the pending-async check and the optional host `ConductorConfig.FinishGuard` — `composeFinishGuard`) errors while async delegations are pending, and the executor injects a nudge and retries rather than accepting finish. Finish is accepted only once each pending delegation completes or is cancelled via `cancel_delegation`; there is no implicit join — waiting is the model's own explicit call (`wait_for_one` / `wait_for_all`, [ADR-136](../../decisions/136-wait-tools.md)) or a `read_step_output` poll.
- The Conductor never receives a fully-specified plan step as a task message (unlike the prior executor). Its task message is the user's original message plus routing context; decomposition is the Conductor's own decision via `delegate`.

## Related Specs

- [README.md](README.md) — orchestration overview
- [delegation.md](delegation.md) — delegate tool and Delegation Registry
- [executor.md](executor.md) — ReAct loop (the primitive the Conductor is built on)
- [router.md](router.md) — routing decision feeds the Conductor
- [../../contracts/conductor-tools.md](../../contracts/conductor-tools.md) — Conductor tool surface contract
- [../../decisions/012-conductor-orchestration-pipeline.md](../../decisions/012-conductor-orchestration-pipeline.md) — architectural decision

# Contract: Conductor Tools

## Boundary Rule

Conductor tools (`delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, `declare_plan`, `execute_plan`, `declare_step_complete`, `reflect`) are `system`-group tools (`sdktools.GroupSystem`, ADR-024) registered on the shared registry in `core/tools/builtin_registration.go`; the Conductor's available-tool list is that registry's `ListFiltered` output, assembled in `core/orchestrator.go`. They are always allowed (bypass policy and judge) and are never available to regular plan-step executors — `conductorOnlyToolNames` in `core/conductor.go` strips them from every subagent toolset, and only a blocking subagent with `allow_redelegate: true` gets `delegate` + `cancel_delegation` + `wait_for_one` + `wait_for_all` added back (async delegations always take the non-redelegating path). The plain `wait` tool is NOT conductor-only: it needs no collaborator and every agent (subagents, plan-step executors, E2S) keeps it. `declare_step_complete` joins the conductor-only set because the StepCompleteFunc it drives survives context inheritance: a delegated child calling it would terminate steps of the PARENT task's plan. `subagentCtx` additionally strips the StepCompleteFunc value itself, so even a smuggled call lands in the tool's documented no-Conductor error (dispatch-level enforcement rides the subagent dispatch catalog — see below).

Planning and delegation are **orthogonal** mechanisms:
- **Planning** (`declare_plan` + `execute_plan`) manages task complexity and gets user sign-off. `execute_plan` runs all plan steps in DAG order with parallelism, emitting `plan_step_start`/`plan_step_complete` events.
- **Delegation** (`delegate`) optimizes Conductor context usage and session time for plan-less tasks. It emits `subagent_launch`/`subagent_complete` events.
- They must never be mixed: once a plan is declared, `delegate` is disabled (enforced by a `PlanChecker` guard) and `execute_plan` is the only execution path for plan steps.

## Interfaces

| Interface | Package | Consumed By | Purpose |
| --------- | ------- | ----------- | ------- |
| `delegate` tool | `core/tools` | Conductor | Launch subagents with DAG + async (plan-less tasks only) |
| `cancel_delegation` tool | `core/tools` | Conductor, subagent (redelegate) | Cancel a pending/running async delegation |
| `wait_for_one` tool | `core/tools` | Conductor, subagent (redelegate) | Block until one async delegation settles; return its `Status:`/`Output:` (or `Error:`) block, or a non-error still-running listing on timeout (default 120 s, cap 600 s) |
| `wait_for_all` tool | `core/tools` | Conductor, subagent (redelegate) | Block until every listed async delegation settles (duplicates collapse, all unknown ids named in one error); same settled/timeout shapes as `wait_for_one` |
| `wait` tool | `core/tools` | Conductor, every subagent, plan-step executors, E2S | Wall-clock pause for `seconds` (≤600, over-cap clamped and reported); `invalid_call` for `seconds <= 0`; `ctx.Err()` on a cancelled run |
| `declare_plan` tool | `core/tools` | Conductor | Publish a roadmap to the blackboard and UI; optionally block for user approval |
| `execute_plan` tool | `core/tools` | Conductor | Execute all steps of the declared plan in DAG order with parallelism; emits plan-step events via emitter adapter |
| `declare_step_complete` tool | `core/tools` | Conductor | Terminate one inline plan step (`PlanStepComplete` via `inlineStepLifecycle.completeStep`); conductor-only — a delegated child must never drive the parent plan's lifecycle |
| `reflect` tool | `core/tools` | Conductor | Invoke the Reflector on the current trajectory or a sub-task trajectory |
| `DelegationRegistry` | `core/tools` | `delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all` (via context); the `finish` join guard reads it through `conductor.PendingDelegations` | Track active/completed delegations for one Conductor run; `StateChanged()` broadcasts every settle to the wait tools |
| `DelegationLauncher` | `core/tools` | `delegate` tool (via context; implemented by `conductorLauncher`) | Builds and runs the subagents of a delegate call |
| `RunSubAgent` / `RunSubAgentsParallel` | `github.com/v0lka/c0wrk/core/subagent` | `core/conductor.go` (`conductorLauncher`) | Execute an isolated `Executor.Run` in a goroutine |
| `PlanStepExecutor` | `core/tools` | `execute_plan` tool (via context; implemented by `conductorLauncher`) | Execute the declared plan's steps in DAG order |
| `PlanChecker` | `core/tools` | `delegate` tool | Reports whether a plan is declared (enforces orthogonality guard) |
| `ReflectionRunner` | `core/tools` | `reflect` tool (via context; implemented by `conductorReflectionRunner`) | Runs a reflection over the current or a sub-task trajectory |
| `Reflector.Reflect` | `github.com/v0lka/c0wrk/core/reflector` | `core/conductor.go` (`conductorReflectionRunner`) | Produce a Reflection (root cause, action plan, suggested action) |
| `PlanPublisher` | `core/tools` | `declare_plan` tool (via context; implemented by `conductorPublisher`) | Serializes, persists, emits and blackboards the declared plan |
| `SerializePlan` | `core` | `core/conductor.go` (`conductorPublisher.Publish`) | Serialize a Plan to markdown for UI display and plan-file persistence |
| `Plan` / `PlanStep` | `github.com/v0lka/c0wrk/core/conductor` | `core/conductor.go`, `core/plan_serializer.go` | DAG data structures; the wave loop selects ready steps itself, so `conductor.FindReadySteps` stays unused in c0wrk |

## Initialization

Conductor tools are registered at startup in `core/tools/builtin_registration.go`. Each constructor tags the tool `ToolGroup: sdktools.GroupSystem` (`BaseTool` field) — the **reserved `system` group** that bypasses policy (ADR-024). Membership is declared on the tool itself; there is no out-of-band name set:

```go
// core/tools/delegate.go (representative)
return &DelegateTool{
    BaseTool: &sdktools.BaseTool{
        ToolGroup:       sdktools.GroupSystem, // bypasses security.groups policy
        ToolName:        "delegate",
        ToolDescription: toolDelegateDescription,
        Schema:          json.RawMessage(`…`),
        Policy:          sdktools.PolicyAlwaysAllow,
    },
}
// system-group c0wrk tools: delegate, cancel_delegation, wait, wait_for_one,
// wait_for_all, declare_plan, execute_plan, reflect, propose_goal,
// declare_verification, ask_user, declare_step_complete
// (see builtins.md catalog)
```

The Conductor tool set is the shared registry's descriptor list: `core/orchestrator.go` calls `ListFiltered(disabledToolNames())`, then `stripGatedMCPTools`, and — on the non-goal path — `tools.StripGoalModeTools`. The conductor-only tools are present because `RegisterBuiltinTools` put them on the shared registry; `core/conductor.go` only ever *removes* them, from subagent toolsets: `conductorOnlyToolNames` names them (`delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, `declare_plan`, `execute_plan`, `declare_step_complete`, `reflect`), `stripConductorOnlyTools` drops them from a descriptor list, and `stripSubagentTools` additionally drops the goal-loop actor tools. `wait` is deliberately absent from that set — it is a system tool every agent keeps.

Subagent tool sets are assembled by `conductorLauncher.resolveTaskTools` in `core/conductor.go` — the launcher the `delegate` tool reaches through `DelegationLauncher` — from the `tools` field of each task (group tokens; the `system` group always included). Every branch ends in `stripSubagentTools`, so `delegate`, `cancel_delegation`, `wait_for_one` and `wait_for_all` are absent from a subagent's resolved set; `runRedelegBlocking` adds exactly those four back, by registry lookup, for a task whose `allow_redelegate` is true (the redelegating child carries its own child registry in context, so the waits are functional for it exactly like `delegate`). The same four names are what `delegationCatalogFor` allows when `DelegationLauncherFrom(ctx) != nil`, so the dispatch catalog (Gate 2c) and the advertised set stay in lockstep on both paths.

**Verifier and E2S.** Both verifier exclusion sets (`verifierExcludedToolNames`, `verifierReDerivationExcludedToolNames` in `core/orchestrator_goal.go`) contain `wait_for_one`/`wait_for_all`: the verifier never launches async work, so a registry wait could only error or park (in `re_derivation` mode, where `delegate` IS granted, the directive therefore mandates a BLOCKING delegation — an async one could never be awaited). `wait` stays available to the verifier (it is a system tool, not a coordination tool). The E2S catalog (`e2sStrippedToolNames` in `core/orchestrator_e2s.go`) strips the two waits with `delegate` and keeps `wait` — E2S has no shell-sleep workaround, the default `core` preset admits `wait` by name (`e2sCorePresetTools`), and the E2S watchdog exempts `wait` from the per-call ceiling. Since [ADR-155](../decisions/155-differential-generator-verifier-cycle.md) the verifier's read-only mandate is additionally enforced **structurally** (verifier-delegated subagent toolsets clamped, verifier shell calls guarded against write intent — see *Goal-Mode Tools* below).

## Data Flow Across Boundary

### `delegate`

```
Conductor (ReAct loop)
  │
  ├─ tool_call: delegate({ tasks: [...] })
  │
  ▼
delegate.Execute(ctx, input)                     [core/tools/delegate.go]
  │
  ├─ Read DelegationRegistry + DelegationLauncher from ctx
  │  (either missing → error result: "not running inside a Conductor")
  ├─ Orthogonality guard: if PlanChecker.HasDeclaredPlan() → reject
  │  (delegate is disabled once a plan is declared; use execute_plan)
  ├─ validateDelegationTasks (IDs, DAG, depth, agent profile existence,
  │  model overrides — task `model` + profile pin — via the source-labeled
  │  ModelOverrideValidator: any failure rejects the whole call, ADR-123)
  ├─ Duplicate guard: an id already settled on the blackboard is replayed
  │  into the Registry via Register + Complete and refused as fresh work
  ├─ RegisterTask each remaining task as "pending"
  │
  ├─ launcher.Launch(ctx, runnable, registry)
  │    │
  │    ▼  conductorLauncher.Launch → runWave      [core/conductor.go]
  │    ├─ async tasks: launchAsync — child context, cancelFunc registered
  │    │  in the Registry, RunSubAgent detached
  │    ├─ blocking, non-redelegating: runRegularBlocking
  │    │    ├─ buildSubAgentTask (task desc + dependency context + tools + prompt)
  │    │    └─ RunSubAgentsParallel → one result channel per task
  │    ├─ blocking, allow_redelegate: runRedelegBlocking
  │    │    ├─ child DelegationRegistry at depth+1 via redelegTaskCtx
  │    │    └─ RunSubAgent with delegate + cancel_delegation + wait_for_one + wait_for_all added back
  │    └─ For each result:
  │         ├─ persistUnitOutcome → blackboard SetStepResult (+ unit ledger)
  │         ├─ Registry.Complete, or CompletePaused on agent.ErrPaused
  │         └─ SubAgentComplete emitted by RunSubAgent (core/subagent) — sole progress
  │            signal; no PlanStepStart/Complete emitted for delegations
  │
  └─ Return tool result (buildDelegateToolResult):
       ├─ blocking tasks: aggregated outputs
       └─ async tasks: { delegation_id, status } list
```

Direction: Conductor → `delegate` tool → `DelegationLauncher.Launch` (`conductorLauncher`) → `RunSubAgent`/`RunSubAgentsParallel` → subagent `Executor.Run`. Results flow back: subagent → `RunSubAgent` channel → `conductorLauncher` → `DelegationResult` → `delegate` tool result → Conductor.

**Input contract:** each task of the `tasks` array carries `id` (unique within the run), `summary`, `task`, optional `acceptance_criteria`, `tools` (`"all"` / `"read-only"` / group-token array), `depends_on` (blocking ids only), `mode` (`blocking` | `async`), `max_steps`, `allow_redelegate`, optional `model`, and optional `agent` (a Subagent Profile name). The `model` field (ADR-123) is a per-delegation override: a full composite `provider/model` id routing THIS subagent to another provider — bare names and `"provider/"` composites are rejected outright (ADR-122's mandatory-composite grammar), the value is validated at delegate time through the source-labeled `ModelOverrideValidator` (sources `"task <id>"` / `"profile <name>"`; provider-name-only, router-backed; any failure rejects the whole call), and it wins over the resolved profile's `model:` pin (which wins over the session's active model): task > profile > session. The resolved chain re-validates defensively at launch (covering mid-run drift and resume relaunches — the durable `DelegationSpec` persists the task's `model`). The full field reference and the resolution/validation funnel live in [../domains/orchestration/delegation.md](../domains/orchestration/delegation.md) (§ Model Override Resolution).

**Cooperative pause and resume:** every subagent Executor receives the session pause checker. When a subagent stops with `agent.ErrPaused`, its partial `[]agent.Step` trajectory is stored on the blackboard as the step result's checkpoint rather than treated as a fresh failure. Rebuilding the same delegation/plan step reads only that cooperative-pause result, seeds the checkpoint into both `conductor.StepSeedable.SeedSteps` on the isolated ContextManager and `agent.WithResumeSteps` on the Executor, and continues step numbering from the checkpoint. Ordinary failed steps re-run from a fresh context. A paused checkpoint with a ContextManager that does not implement `StepSeedable` fails before dispatch; silently restarting and discarding the trajectory is not permitted.

**The caller's side of a pause ([ADR-160](../decisions/160-pause-resume-continuity-execution-tree.md) §2):** a `delegate` call with any paused sub-result returns `agent.ErrPaused` from `Execute` instead of a result — the sentinel is control flow for the executor's pause path and the resume wave, never an observation. The parent executor records the `delegate` call as the last step of its own checkpoint, marked `Pending` (`memory.Step.Pending`: thought, reasoning and action preserved, observation empty), and the completed siblings of the same call are reported in the result substituted on resume — built by `buildDelegateToolResult` over the relaunched delegations' settled outcomes — so no text about the pause ("Delegations paused" and its like) reaches the model's context.

**Duplicate guard:** `delegate` refuses a task id that already carries a successful blackboard `StepResult` (settled by the auto-resume wave or a prior leg of the task). The settled outcome is replayed into the registry via `Register` — never `RegisterTask`, so the unit-ledger spec sink does not re-fire and persisted `created_at` ordering stays stable — so co-launched dependents still resolve, while the caller gets a factual refusal instead of re-running finished work.

### `declare_plan`

```
Conductor
  │
  ├─ tool_call: declare_plan({
  │    "tasks": [{ id, summary, description, depends_on, agent? }, ...],
  │    │              // depends_on is REQUIRED on every task — an explicit
  │    │              // [] declares independence; omitting the field is
  │    │              // rejected at both validation layers
  │    "mode": "present" | "await_approval"   // default present
  │  })
  │
  ▼
declare_plan.Execute(ctx, input)
  │
  ├─ (registry Gate 1, before Execute): structural input validation —
  │    sdktools.ValidateToolInput checks the whole call against the tool's
  │    JSON schema, recursively into tasks[i] objects (a missing or
  │    mistyped id surfaces as a "tasks[2].id" violation with the valid
  │    parameters listed). This gate runs for system-group tools too —
  │    it precedes the system-group bypass in the pipeline.
  ├─ validatePlanTasks(tasks): semantic checks the schema cannot express —
  │    every task needs a non-empty id, summary, description; ids must be
  │    unique; every task must DECLARE depends_on (an absent field or JSON
  │    null is rejected — an explicit [] declares independence); every
  │    depends_on entry must reference a declared id. All
  │    violations are reported at once; on failure returns an ErrorResult
  │    BEFORE any persistence/blackboard/approval side effect.
  ├─ canonicalizePlanDependencies(tasks): publish-time canonicalization —
  │    every entry trimmed, duplicates collapsed to the first occurrence,
  │    transitively implied edges dropped (i→j removed when j is reachable
  │    from another direct dependency of i); nil / explicit-[] shapes and
  │    field values preserved, input never mutated, idempotent. Runs after
  │    validation and the continuation guard, before every consumer (ADR-159)
  ├─ Resolve PlanPublisher from ctx (core's conductorPublisher)
  ├─ publisher.Publish(ctx, tasks):
  │    ├─ Build a Plan from the input tasks (PlanStep incl. optional Agent field)
  │    ├─ SerializePlan(plan) → markdown
  │    ├─ Write to SessionPlansDir as plan_<RandomSuffix>.md
  │    ├─ Emit PlanGenerated event (only after the file is persisted)
  │    ├─ Set plan on the blackboard (bb.SetPlan)
  │    └─ Mark plan declared in planRunState (activates the delegate orthogonality guard)
  │
  ├─ planExecutionWaves(tasks): Kahn-layer the validated depends_on DAG into
  │    execution waves (wave 1 = dependency-free steps; steps inside a wave
  │    keep declaration order). formatExecutionWaves renders the echo:
  │    "Execution waves: 1=[step_1, step_3] · 2=[step_2] · 3=[step_4]"
  │
  ├─ If mode == "await_approval":
  │    ├─ Call ApprovalFunc (wired from BuiltinToolsConfig.PlanApprovalFunc;
  │    │   NOT AskUserFunc) with (planPath, planMarkdown)
  │    ├─ Block until the user responds via the plan_approval_response
  │    │   frontend→backend event (desktop approval resolver)
  │    ├─ On "approve":          return ToolResult{ success content + wave echo }
  │    ├─ On "request_changes":  return ToolResult{ content incl. feedback }
  │    │   (the Conductor revises and calls declare_plan again)
  │    └─ On "abandon":          release this run's plan workflow and settle the
  │        abandoned plan's steps as terminal (optional planAbandoner capability →
  │        AbandonPlan(); normative detail: domains/orchestration/conductor.md),
  │        then return ToolResult{ IsError: true }
  │
  └─ If mode == "present": return ToolResult{ informational content + wave echo;
       plus, when the multi-step plan collapsed into a single wave, a non-blocking
       single-wave hint }
```

Direction: Conductor → `declare_plan` tool → `PlanPublisher` (blackboard + emitter + plan file) + (optionally) `ApprovalFunc`. The plan flows to the UI via the `PlanGenerated` event; when `await_approval`, a `plan_review_ready` pending action is surfaced and the user's decision flows back through the `plan_approval_response` frontend→backend event, resolved by the desktop approval resolver into the `ApprovalFunc` callback.

**Behavioral notes:**

- **Mandatory `depends_on` declaration:** every task must state its `depends_on` explicitly; a task with no dependencies declares an empty array `[]`. An omitted field (or JSON `null`, which unmarshals to the same nil slice) is rejected twice: structurally by registry Gate 1 (`depends_on` is in the schema's task-level `required`, so the violation is named as `tasks[2].depends_on` before dispatch) and semantically by `validatePlanTasks` (1-based task number + the `[]` fix). This makes a flat plan a *deliberate declaration* rather than an omission — a declared-flat plan still produces the single wave below. `execute_plan` and the plan-restore path never re-validate presence, so persisted plans from before this rule resume unaffected. See [ADR-069](../decisions/069-plan-step-dependencies-mandatory.md).
- **Dependency-graph canonicalization (publish-time transitive reduction):** every declared `depends_on` list is canonicalized before publish — `canonicalizePlanDependencies` (`core/tools/plan_dependencies.go`) trims each entry, deduplicates by first occurrence, and transitively reduces the validated DAG (an edge i→j is dropped when j is already reachable from another direct dependency of i — the `step_3→step_1` shortcut of a `step_1→step_2→step_3` chain), preserving exact task reachability and declaration order. Other fields are copied verbatim, the input is never mutated, nil and explicit-empty `depends_on` keep their shape (an explicit `[]` independence declaration stays non-nil), and entries naming no declared task are kept trimmed/deduplicated but never reduced — they are not graph edges (through the tool path that branch is unreachable: `validatePlanTasks` rejects unresolvable entries first). The function is idempotent and runs in `Execute` after `validatePlanTasks` and the PlanContinuation guard (the reducer assumes a validated DAG; a rejected re-declaration must touch nothing), immediately before `publisher.Publish` — so every consumer (the plan file, the `PlanGenerated` event, the blackboard, the approval markdown, the wave echo) sees the reduced list; execution is unaffected, since Kahn layering depends only on reachability and the wave partition is invariant under the reduction (pinned by `TestPlanExecutionWaves_InvariantUnderCanonicalization`). Over-declaring stays safe and now also publish-clean: a declared-but-transitively-implied edge is dropped instead of persisted. The declared wording lives on the tool surfaces and the Conductor guidance: "a spurious (transitively implied) edge is dropped at publish; a missing edge runs the steps in parallel". See [ADR-159](../decisions/159-plan-graph-transitive-reduction.md).
- **Description label contract + publish-time normalization:** every task's `description` is declared on the tool surfaces as review-ready markdown — the labels **What**, **How**, **Where**, **Acceptance Criteria**, one per line; AC: plain unordered list, no checkboxes; no `#`-headers inside (stated identically in the tool description's Inputs section and the `tasks[].description` schema description, so the contract survives the Model Profiles Lite prompt swap, whose prompt carries no `declare_plan` guidance). Conformance is not left to the prompt: `conductorPublisher.Publish` runs every description through `normalizePlanDescription` (`core/plan_description.go`) in the `PlanTaskInput` → `PlanStep` conversion — a fence-aware, idempotent rewrite that demotes `#`-header field labels to the canonical `**Label**:` markers, canonicalizes near-miss label spellings (`AC:` → `**Acceptance Criteria**:`; the accepted name set mirrors `planParser.ts normalizeFieldName` plus the `ac` alias), strips task-list checkbox markers from prose list items and from the inline content carried after a field-label marker (`stripLabelContentCheckboxes`: the `**Acceptance Criteria**: - [ ] foo` shape, bare boxes whose list marker was consumed as the label separator, and gated separator residue runs a doubled label spelling leaves in front of a box — checkboxed ordered items demote to plain `- ` bullets; a label line's inline content can also open a code fence (`**How**: ```md` — the multi-line shape `serializePlanMarkdown` writes), and both the Go scanner (`planInlineFenceContent`) and `planParser.ts` arm their fence state from it with bodies verbatim to the standalone close, so a PlanEditor round-trip does not resurrect checkboxes), collapses runs of 3+ blank lines to one, closes an unclosed trailing fence with its own marker, and leaves code-fence bodies verbatim. All four description consumers — the persisted plan file, the `PlanGenerated` event, the blackboard plan, and the executor's `Task: step.Description` dispatch — receive the canonical form without per-consumer awareness. Legacy persisted plans are not re-normalized: plan-restore reads them as-is and never re-runs the normalizer (re-declaring the plan is the migration path). See [ADR-132](../decisions/132-plan-description-normalization.md).
- **Execution-wave echo:** every successful call (both modes) appends the plan's execution waves to the tool result. Waves are computed by Kahn-layering the validated `depends_on` DAG (`planExecutionWaves`, rendered by `formatExecutionWaves`): wave 1 holds every dependency-free step, wave N+1 holds the steps whose prerequisites all completed in waves ≤ N, and steps inside a wave keep their declaration order. The echo looks like `Execution waves: 1=[step_1, step_3] · 2=[step_2] · 3=[step_4]` and makes an under-specified dependency graph visible to the Conductor *before* `execute_plan` fans the steps into concurrency. Acyclicity is guaranteed upstream by `validatePlanTasks`, so the layering is always total.
- **Single-wave hint (present only):** when a multi-step plan collapses into a single wave (every step declared dependency-free, so all run concurrently) the `present` result additionally carries a **non-blocking** hint (`IsError: false`): *"All N steps are in a single parallel wave — every step will run concurrently. If any step consumes another's output, re-declare with depends_on before executing."* The hint never fires for a one-step plan, and it is suppressed in `await_approval` mode (the user is already reviewing the plan there; only the wave echo is surfaced, on approval). The validation-error, continuation-hint, and `request_changes` paths are unchanged. The `abandon` path returns the same `IsError: true` result as before, but now first releases this run's plan workflow and settles the abandoned plan's steps as terminal (via the optional `planAbandoner` capability → `AbandonPlan()`; see the abandon invariant in [../domains/orchestration/conductor.md](../domains/orchestration/conductor.md)).
- **PlanContinuation guard (resumed tasks):** an optional `PlanChecker` capability (`core/tools.PlanContinuation`, implemented by the core `conductorLauncher`, detected by type assertion) reports that the current run resumed a task whose declared plan still has unreached steps. `declare_plan` then returns a soft, non-error execute_plan hint instead of publishing a replacement plan — re-declaring would replace the approved roadmap and reset step progress.

### `execute_plan`

```
Conductor
  │
  ├─ tool_call: execute_plan({})   // optional {"steps": ["step_2", ...]}; plan read from blackboard
  │
  ▼
execute_plan.Execute(ctx, input)
  │
  ├─ Read PlanStepExecutor from ctx
  ├─ executor.Execute(ctx, input.Steps):
  │    ├─ Read Plan from blackboard (GetPlan)
  │    ├─ Preflight: planStepsWellFormed — every step needs a non-empty,
  │    │  unique id (guards restored/legacy plans that bypassed declare_plan
  │    │  validation). On failure returns an actionable ErrorResult pointing
  │    │  at declare_plan; nothing is registered or dispatched.
  │    ├─ Build a local DelegationRegistry for dependency resolution
  │    ├─ Wave loop (DAG-ordered):
  │    │    ├─ Find ready steps (all DependsOn completed)
  │    │    ├─ For each ready step:
  │    │    │    ├─ Build SubAgentTask with planStepEventTranslator
  │    │    │    │  (translates SubAgentLaunch→PlanStepStart,
  │    │    │    │   SubAgentComplete→PlanStepComplete on root emitter;
  │    │    │    │   child events carry plan_step_id via scoped copy)
  │    │    │    ├─ Task description includes checklist instruction +
  │    │    │    │  dependency results from prior waves
  │    │    │    └─ Each step executor builds its own checklist
  │    │    ├─ RunSubAgentsParallel (independent steps run concurrently)
  │    │    └─ For each result:
  │    │         ├─ Store on blackboard (SetStepResult)
  │    │         ├─ Mark completed in inlineStepLifecycle (no event —
  │    │         │  PlanStepComplete already emitted by translator)
  │    │         └─ Inject output into dependent steps' task descriptions
  │    └─ Return aggregated PlanStepResult[]
  │
  └─ Return tool result: per-step status (completed/failed) + outputs,
     sorted by plan-declaration index — or agent.ErrPaused when any step
     paused (ADR-160 §2: the call becomes the Conductor's pending step)
```

Direction: Conductor → `execute_plan` tool → `PlanStepExecutor.Execute` → `RunSubAgentsParallel` → subagent `Executor.Run` per step. Events flow through the `planStepEventTranslator` (PlanStepStart/Complete on root emitter; child events on scoped copies with `plan_step_id`). Results flow back to the Conductor as the aggregated tool result. The UI renders steps as plan steps (not subagents) because only `plan_step_start`/`plan_step_complete` events are emitted — the underlying `subagent_launch`/`subagent_complete` are intercepted by the translator.

**Behavioral notes:**

- **Resumable (no-arg retry):** a second `execute_plan` call does NOT reject and does NOT re-run everything. Steps that already have a successful result on the blackboard (`StepResult.Error == nil`) are skipped, and only failed or never-started steps re-run. Failed steps have an error result; never-started steps (whose dependencies became unsatisfiable) have no result at all — both are therefore eligible to run again. Skipped steps are replayed into the local `DelegationRegistry` as completed so their dependents can proceed and read their previous output.
- **Explicit step targets:** `{"steps": ["step_2"]}` forces the named steps — plus every step that transitively depends on them, since their inputs are now stale — to re-run even if they previously succeeded. Other already-successful steps are still skipped. Unknown step IDs are rejected before any step is dispatched.
- **Deterministic result ordering:** the aggregated `PlanStepResult[]` is sorted by plan-declaration index. Without this the order would be randomised by map iteration (steps within a parallel wave are dispatched in non-deterministic order).
- **Never-started steps emit a terminal pair:** when a step never launches — because its dependencies became unsatisfiable (an upstream step failed) or because its `SubAgentTask` construction failed — the translator never fired `SubAgentLaunch`/`SubAgentComplete` for it. In that case `Execute` (or `defaultPlanStepWave` for build failures) emits a synthesized `PlanStepStart` + `PlanStepComplete(success=false)` directly on the root emitter, then `markCompleted` records it. This guarantees no plan step is left stuck "pending" in the plan panel after a failure cascade.
- **A paused wave is a sentinel, not a report ([ADR-160](../decisions/160-pause-resume-continuity-execution-tree.md) §2):** when any step of the run settles paused, `execute_plan` returns `agent.ErrPaused` from `Execute` instead of the per-step report — the parent executor records the `execute_plan` call as the last step of its own checkpoint, marked `Pending` (`memory.Step.Pending`), and the per-step status is produced only when the call completes. On resume the pending step's observation is substituted with the plan arm's real result over the relaunched steps (`buildExecutePlanResult`; steps completed before the pause are not re-run), so no text about the pause reaches the model's context. The `plan_step_paused` events and the blackboard `StepResult`s of the paused steps are written by the launcher before the tool returns, independent of the report.

### `reflect`

```
Conductor
  │
  ├─ tool_call: reflect({
  │    "scope": "trajectory" | "delegation",
  │    "delegation_id": "del_3"   // only when scope == "delegation"
  │  })
  │
  ▼
reflect.Execute(ctx, input)                        [core/tools/reflect.go]
  │
  ├─ Validate scope ("trajectory" default) and require delegation_id for
  │  scope == "delegation"; resolve ReflectionRunner from ctx
  │
  ├─ runner.Reflect(ctx, scope, delegationID)
  │    │
  │    ▼  conductorReflectionRunner.Reflect        [core/conductor.go]
  │    ├─ Build the trajectory:
  │    │    ├─ scope == "trajectory": the run's TrajectoryStore steps
  │    │    └─ scope == "delegation": the named delegation's steps from the
  │    │       DelegationRegistry (unknown id → error)
  │    ├─ Reflector.Reflect(ctx, trajectory, bb.GetPlan(), bb.GetReflections())
  │    ├─ Store the Reflection on the blackboard (AddReflection)
  │    └─ Emit core.Emitter.Reflection(reflection, attempt, maxAttempts)
  │
  └─ Return tool result: { summary, suggested_action, root_cause, action_plan }
       (the Conductor decides what to do with SuggestedAction: retry, replan, abort)
```

Direction: Conductor → `reflect` tool → `core/tools.ReflectionRunner` (`conductorReflectionRunner`) → `Reflector.Reflect` → tool result → Conductor. The Reflector is a library, not a pipeline phase; the Conductor invokes it at a point of its own choosing.

### Goal-Mode Tools

Two system-group tools exist ONLY for goal mode (registered in `core/tools/builtin_registration.go`, listed in `goalModeTools` in `core/tools/registry.go`). They are offered to the goal-loop Conductor and the independent verifier only — `HandleMessage`/`Resume` strip them from the Conductor's available-tool list on the non-goal path, and `resolveTaskTools` strips them from EVERY delegated subagent toolset (via `stripSubagentTools`, even when the `system` group is granted explicitly). `subagentCtx` (and the redelegating path) additionally clears the verification sink, so a task subagent can neither see nor reach the verifier's verdict channel; the verifier keeps `declare_verification` because `verifierToolFilter`/`verifierReDerivationToolFilter` build its toolset from the raw registry list, not via `resolveTaskTools`. The agent-side self-evaluation verdict channel (`declare_goal_status` and its `GoalStatusSink`) was removed by [../decisions/139-goal-generator-verifier-cycle.md](../decisions/139-goal-generator-verifier-cycle.md): the working agent ends an iteration with the ordinary `finish` tool, and its report is the met claim the verifier adjudicates.

**Verifier delegation grant rule ([ADR-155](../decisions/155-differential-generator-verifier-cycle.md)).** A `delegate` call made by the verifier — its context carries the `VerificationSink` — or by ANY deeper launch in its tree (the transitive verification-delegation mark `WithVerificationDelegation`, set by the launcher and surviving `subagentCtx`/`redelegTaskCtx` UNLIKE the sink those builders clear) is constrained on two layers:

- **Explicit grant, fail-closed at the `delegate` call** (`validateVerificationGrant` in `core/tools/delegate.go`): a `tools` value explicitly requesting beyond the verify set — an array carrying `local-write`/`remote-write` (both spellings) or the `"all"`/`""` presets — is refused as an `invalid_call` BEFORE any launch. `"read-only"`, write-free arrays, and an omitted field pass. Profile-derived grants are deliberately NOT checked here (a profile's default is `"all"`, and agent-named delegation from a verifier must stay launchable) — the clamp narrows whatever the profile resolves to.
- **Effective grant, clamped at launch resolution** (`clampVerifierGrant` in `core/orchestrator_goal.go`, applied by `resolveTaskTools` when the sink or the mark is in context): a descriptor survives only when its group is in the verification include set (`system + local_read + remote_read + execute + local_mcp + remote_mcp`) and its name is not one of the classic mutating builtins. The clamp binds the grant AFTER task-field and profile resolution, so an omitted `tools` field, the `"all"` default, or a profile preference cannot resurface a write capability into a verifier-delegated subagent.

Together with the verifier-side shell write guard (`verificationReadonlyToolExec`) this makes the verifier's read-only mandate structural — see [../domains/goal-mode.md](../domains/goal-mode.md) § Independent Verification.

| Tool | Input | Purpose |
| ---- | ----- | ------- |
| `propose_goal` | `{condition, verify, verification_mode}` | Submit a candidate `{condition, verify}` goal for user sign-off (derivation phase). Blocks until the user approves (optionally with edits to `condition`/`verify`/`verification_mode`) or cancels. Resolves via the `goal_proposal` event + `goal_proposal_response` frontend→backend event (or the `ConfirmGoal`/`CancelGoal` RPC), funnelled through a single desktop resolver. `verification_mode` is `executable` (default) or `re_derivation` |
| `declare_verification` | `{confirmed, blocked, reason, evidence[], findings?}` | The independent verifier's verdict — the goal loop's single verdict channel (both verification modes and both pass modes). `reason` is REQUIRED non-empty for EVERY verdict kind (ADR-161 — confirmed, rejected and blocked; an empty/whitespace reason is an `invalid_call`); `confirmed: true` requires concrete evidence; `blocked: true` (mutually exclusive with `confirmed`) asserts the goal is unachievable as formulated; `findings` (optional, any verdict kind) is the rejection's structured checklist of `{id, ref, summary, expected?}` — every entry must be complete (non-empty `id`/`ref`/`summary`), and on a delta pass a reject carries the UPDATED findings (still-open findings keep their prior ids, new findings get fresh ids). A pass that ends without a declaration is a TYPED FAILURE, never a reject (ADR-161 §1): the pass's finish guard bounces a verdict-less `finish`, and a pass that still ends without one returns `ErrVerificationNoVerdict` (an errored pass returns its error wrapped in `verificationPassError`) — the gate retries it from its checkpoint (≤ 2) and then halts as a resumable failure. The declaration is also the pass's LAST substantive call ([ADR-179](../decisions/179-verifier-pass-guard.md)): the echo ends with "The pass is complete — call `finish`" for every verdict kind, a reject is worded `REJECTED (confirmed=false)` — a complete verdict, never the unresolved-sounding "could not be verified" — and the pass guard refuses every tool call but `finish` (and the `read_step_output` poll) once the sink holds a verdict, so a second declaration can never overwrite the recorded one |

Both bypass policy and judge (they are internal). They are NOT in `conductorOnlyToolNames` — their availability is gated by goal mode, not by the conductor/subagent split. See [../domains/goal-mode.md](../domains/goal-mode.md).

**`finish` semantics in goal mode ([../decisions/139-goal-generator-verifier-cycle.md](../decisions/139-goal-generator-verifier-cycle.md)).** A goal iteration ends when its Conductor run ends: `finish` terminates the run and its report is the iteration's met claim — the loop synthesizes the claim from the report (`execResultOutput`: `Output` first, `Summary` as fallback) and the independent verifier adjudicates it (confirmed → `met`; rejected → the loop continues with the verdict message in the accumulated trajectory, and the next iteration runs as a **remediation iteration** — its task message is the fix directive built from the rejection's findings, not the original request ([ADR-155](../decisions/155-differential-generator-verifier-cycle.md)); blocked → a resumable `blocked_idle` halt). A step-limit iteration with working tool calls hands control to the next iteration. The goal executor receives the Conductor's standard completion block (plan-context on a fresh iteration, single-step `finish` on a resumed one) — no goal-specific completion directive; a `finish` with zero working tool calls immediately after a rejected claim is the anti-spin `blocked_idle` halt (see [../domains/goal-mode.md](../domains/goal-mode.md)).

## Error Propagation

| Failure | Propagation |
| ------- | ----------- |
| `delegate` validation error (duplicate ID, cycle, unsatisfiable or async `depends_on`, unknown agent, invalid model override) | Tool result `isError: true` with `ErrorKind: invalid_call` (ADR-137); no subagents launch. Conductor continues its loop. |
| `delegate` from a verification context with an explicit write-group grant (the verifier's `VerificationSink` in context or the transitive verification-delegation mark; a `tools` array carrying `local-write`/`remote-write` or the `"all"`/`""` presets) | Tool result `isError: true` with `ErrorKind: invalid_call` (ADR-155's `validateVerificationGrant`); nothing launches. `"read-only"`, write-free arrays, and an omitted field pass — the launch-side clamp (`clampVerifierGrant`) narrows whatever they resolve to. |
| `delegate` while a plan is declared | Tool result `isError: true` with `ErrorKind: invalid_call` — the model must switch to `execute_plan`; nothing launches. |
| `allow_redelegate` depth cap reached | That ONE task fails at dispatch (`Status: failed` with the cap error, reported as text); the rest of the batch still runs. |
| Subagent `Finished: false` | The delegation settles `failed` and is reported as TEXT in the tool result (`Status: failed` + `Error: <reason>`, `isError: false`). Conductor decides retry/reflect/finish. |
| Subagent runtime error | Same as above. |
| Paused subagent checkpoint cannot seed its ContextManager | That task's build fails before dispatch, so nothing launches for it; the failure is reported as TEXT (`Status: failed`) and the checkpoint remains on the blackboard, never replaced by a fresh restart. |
| Subagent cancelled (via `cancel_delegation` or parent cancel) | Registry status "cancelled"; no error to the Conductor (intentional). |
| `declare_plan` contract violation (missing `id`/`summary`/`description`/`depends_on`, unknown dependency, duplicate id, cycle, empty `tasks`, unknown `mode`) | Tool result `isError: true` with `ErrorKind: invalid_call`; nothing is published and no approval flow is reached. |
| `declare_plan` approval callback error | Tool result `isError: true` (zero `ErrorKind`); Conductor may retry or proceed without approval. |
| `declare_plan` write failure (SessionPlansDir) | Tool result `isError: true` with the filesystem error (zero `ErrorKind`). |
| `declare_plan` abandoned by the user | Tool result `isError: true` (zero `ErrorKind` — a user decision, not a malformed call). |
| `execute_plan` with an unknown step id / malformed envelope | Tool result `isError: true` with `ErrorKind: invalid_call` (the Conductor wraps `tools.ErrUnknownPlanStep`; the tool classifies it with `errors.Is`). |
| `execute_plan` with no continuable plan / a malformed restored plan / a launch failure | Tool result `isError: true` (zero `ErrorKind`). |
| `reflect` scope/`delegation_id` contract violation | Tool result `isError: true` with `ErrorKind: invalid_call`. |
| `reflect` LLM call failure | Tool result `isError: true` (zero `ErrorKind`); Conductor may proceed without reflection. |
| `declare_step_complete` without `step_id` | Tool result `isError: true` with `ErrorKind: invalid_call`; the callback is not reached. |
| `declare_verification` contract violation (`confirmed` and `blocked` together, ANY verdict without a non-empty `reason` — confirmed, rejected or blocked (ADR-161), `confirmed` without evidence, incomplete evidence entries, incomplete findings entries — empty/whitespace `id`/`ref`/`summary` on a verdict that carries findings) | Tool result `isError: true` with `ErrorKind: invalid_call`; the sink is not reached, the verdict is discarded, and the pass may declare again. |
| `cancel_delegation` with an empty `id` | Tool result `isError: true` with `ErrorKind: invalid_call`. |
| `cancel_delegation` on unknown ID | Tool result `isError: true` (zero `ErrorKind`; no-op otherwise). |
| `wait_for_one` / `wait_for_all` on an unknown id (or several) | Tool result `isError: true`, **zero** `ErrorKind` (execution class), naming EVERY unknown id in one message; nothing waits. |
| `wait_for_one` / `wait_for_all` with no `DelegationRegistry` in context | Tool result `isError: true` ("no delegation registry in context"); zero `ErrorKind`. |
| `wait_for_one` / `wait_for_all` timeout expiry | Tool result `isError: false` — `Still running after Ns: id (status), …` plus the hint to call again or `cancel_delegation`; the delegations keep running. |
| `wait` ended early by a user action (interrupt) | Tool result `isError: false` — `Waited {elapsed}s of {requested}s. Interrupted by the user. Not an error — proceed.` (the clamp note rides along when the request was clamped). The live-send nudge cause renders `Interrupted: the user sent a message. Not an error — the message follows as the next user message.` instead. The result asserts nothing about the awaited event; main-flow waits only — subagent contexts strip the interrupter ([ADR-136](../decisions/136-wait-tools.md) amendment). |
| `wait_for_one` / `wait_for_all` ended early by a user action (interrupt) | Tool result `isError: false` — `Interrupted by the user after {elapsed}s. Not an error — the delegations keep running.` followed by the same still-running listing the timeout produces; nothing was cancelled, and a list that settled in the render window degrades to the plain settled listing (that path never renders the cause). |
| `wait_for_one` / `wait_for_all` on a failed delegation | Tool result `isError: false` carrying `Status: failed` + `Error: <reason>` for that id (the subagent failed, the wait did not). |
| `wait(seconds <= 0)` / `wait_for_*(timeout <= 0)` / empty `delegates` / malformed input | Tool result `isError: true` with `ErrorKind: invalid_call`; nothing blocks. |
| `wait` / `wait_for_*` on a cancelled run | Go error (`ctx.Err()`) from `Execute`, empty result — never a "Waited" or still-running text for a wait that was interrupted. |
| `wait(seconds > 600)` / `wait_for_*(timeout > 600)` | Clamped to 600 s; `wait` names the clamp in its result text, `wait_for_*` simply uses the cap. |
| `finish` with pending async delegations | Not a tool error — `finish` is handled inline by the Executor (`core/executor`) and never reaches `tools.Execute`. The finish guard the Conductor installs (`core/executor.Executor.SetFinishGuard`, wired in `core/conductor/conductor.go` as `composeFinishGuard` — ONE guard composed of the pending-async check, reading the registry from context as `conductor.PendingDelegations`, and the optional host predicate `conductor.ConductorConfig.FinishGuard`) rejects the finish and injects the pending IDs as a nudge step (`agent.Step.UserNudge`); the loop continues and the Conductor cancels or waits. The goal verifier's pass contributes the no-verdict predicate through the same composition point (ADR-161 §1): once nothing is pending, a `finish` before a recorded verdict is bounced with the declare-first nudge. The verifier's pass guard ([ADR-179](../decisions/179-verifier-pass-guard.md), `verifierPassGuardToolExec` in `core/orchestrator_goal.go` — the OUTERMOST tool-exec decorator, armed by `armVerifierToolExec`) covers the other direction, and because `finish` never reaches a tool executor it is exactly the call the guard cannot refuse: once the pass's sink holds a verdict every tool call but `read_step_output` (the join guard's sanctioned poll, so a verdict over an in-flight async delegation can still let it settle) is refused with the call-finish nudge, and the pass's own `delegate` launches are capped per pass (3, never reset by interleaved calls) with a declare-now refusal — a gate on launching, never a verdict (the verifier still judges). It keys on the `VerificationSink` in the CALL context, so the resume wave's relaunches and delegated children (no sink) pass through. |
| verifier tool call after a recorded verdict (pass guard) | Tool result `isError: true` (zero `ErrorKind`) carrying the call-finish nudge; the inner executor is not reached — no delegate is launched, no evidence is re-gathered, no re-declaration reaches the sink. The model is nudged, not terminated; a model that ignores the nudge is bounded by the step budget, and the recorded verdict still stands. |
| verifier `delegate` past the per-pass cap (pass guard) | Tool result `isError: true` (zero `ErrorKind`) naming the cap and the declare-now recipe; nothing is launched. |

Every row above except the `finish` join guard is tool-level, not a Go error returned from `Execute`. The class follows *who* failed (ADR-137 — the typed `ToolResult.ErrorKind`, see [tool-system/builtins.md](../domains/tool-system/builtins.md) *Error Classes*): a **contract violation on the call** — `delegate` validation or the plan-declared refusal, `declare_plan` validation, `cancel_delegation` with an empty id, `reflect`'s scope contract, `declare_step_complete` without a step id, `execute_plan` naming an unknown step, the waiting tools' malformed input — returns `sdktools.InvalidCallResult` (`IsError: true`, `ErrorKind: invalid_call`) so the executor's breakers read it as the model's own request error rather than a flaky tool and the tool card renders the fix-the-arguments glyph; an **environment or post-launch failure** — a publish/approval/proposer/reflect failure, `cancel_delegation` or `wait_for_*` on an unknown id, a missing registry — returns `sdktools.ErrorResult` (`IsError: true`, zero `ErrorKind`); a **user decision** (`declare_plan` abandoned, `propose_goal` cancelled) is the zero kind too; while a subagent that failed or could not be built returns a normal result whose content carries the per-task `Status: failed`/`Error:` block (`IsError: false`). A **paused** sub-result is the one exception to "observations, not control flow": `delegate` and `execute_plan` return `agent.ErrPaused` as a Go error from `Execute`, which the executor's pause path treats as control flow — the call is checkpointed as the parent's `Pending` step and never rendered ([ADR-160](../decisions/160-pause-resume-continuity-execution-tree.md) §2) — while `wait_for_*` keeps rendering a delegation it awaited as `Status: paused` in exactly that result shape. The Conductor sees those as observations in its ReAct loop and decides how to react. This preserves the ReAct contract: tool failures are observations, not control-flow interruptions. The `finish` guard is an executor-level gate, so it reaches the model as a nudge step instead of an observation.

## Breaking Change Checklist

- If you change the `delegate` input schema, update `core/tools/delegate.go`, the Conductor system-prompt guidance in `core/systemprompt.go`, and [../domains/orchestration/delegation.md](../domains/orchestration/delegation.md).
- If you change the `DelegationRegistry` API, update `delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, every `conductorLauncher` call site in `core/conductor.go`, and the `ListPending` method the Conductor's `finish` join guard calls through `conductor.PendingDelegations`. If you add or remove a settling transition, it must call `notifyLocked()` — the wait tools park on `StateChanged()`, and a transition that does not broadcast leaves a waiter parked until its timeout.
- If you change the wait tools' interrupt contract (result shapes, the nudge-vs-generic reason split, the request-scoped interrupter, or its strip points), update `core/tools/wait.go`, `core/tools/wait_delegation.go`, `core/tools/wait_interrupter.go`, the install/strip sites in `core/orchestrator.go` / `core/conductor.go`, `backend/session/manager_execution.go` (`InterruptWait` + the sendMessage live branch), `backend/frontend_api_session.go`, and [ADR-136](../decisions/136-wait-tools.md).
- If you change paused-subagent checkpoint encoding or resume seeding — including the parent's pending step (`memory.Step.Pending`) or the `agent.ErrPaused` return of `delegate`/`execute_plan` (ADR-160 §2) — update `conductorLauncher.pausedCheckpoint` / `buildSubAgentTask`, the blackboard `StepResult` persistence, [../domains/orchestration/delegation.md](../domains/orchestration/delegation.md), and the executor's pause arm (`appendPendingStep` in `core/executor/executor_run.go`).
- If you add a new Conductor tool, tag it `ToolGroup: sdktools.GroupSystem` on its `BaseTool` (requires security review — it bypasses policy) and register it in `core/tools/builtin_registration.go`; registration alone puts it in the Conductor's tool set. Add its name to `conductorOnlyToolNames` in `core/conductor.go` when a subagent must not receive it, or to `goalModeTools` in `core/tools/registry.go` when it belongs to the goal loop only, then document it in this contract.
- If you change the `declare_plan` event payload, the frontend plan panel ([../domains/frontend/events.md](../domains/frontend/events.md)) must be updated to match.
- If you change the `Plan` / `PlanStep` struct in `github.com/v0lka/c0wrk/core/conductor/types.go`, update `conductorPublisher.Publish` and `planStepsWellFormed` in `core/conductor.go` plus `core/plan_serializer.go` — the `core/tools` layer never imports `conductor`, so `delegate` and `declare_plan` exchange `PlanTaskInput` and reach these types only through the injected `PlanPublisher` / `PlanStepExecutor`.
- If you change the `Reflector.Reflect` signature, update `conductorReflectionRunner` in `core/conductor.go` and the `core/tools.ReflectionRunner` shape the `reflect` tool calls.
- If you remove or rename a system-group tool, update the "always available" invariants in [conductor.md](../domains/orchestration/conductor.md) and [delegation.md](../domains/orchestration/delegation.md).

## Related Specs

- [../domains/orchestration/conductor.md](../domains/orchestration/conductor.md) — Conductor component
- [../domains/orchestration/delegation.md](../domains/orchestration/delegation.md) — delegate tool and Delegation Registry detail
- [../domains/orchestration/executor.md](../domains/orchestration/executor.md) — ReAct loop primitive
- [../domains/tool-system/README.md](../domains/tool-system/README.md) — tool registry and execution pipeline
- [../decisions/012-conductor-orchestration-pipeline.md](../decisions/012-conductor-orchestration-pipeline.md) — architectural decision
- [../decisions/122-subagent-model-provider-override.md](../decisions/122-subagent-model-provider-override.md) — the profile `model:` pin (composite grammar, provider-override caller)
- [../decisions/123-per-task-model-override.md](../decisions/123-per-task-model-override.md) — the per-task `model` override (precedence task > profile > session, source-labeled validation funnel)

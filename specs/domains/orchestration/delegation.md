# Delegation

> **Engine ownership (ADR-142)**: c0wrk owns the execution and orchestration packages (`core/executor`, `core/router`, `core/reflector`, `core/subagent`, `core/conductor`). They consume shared `fl1nt/agent` types.

## Role

The `delegate` tool lets the Conductor launch one or more subagents to execute units of work in isolated ReAct loops, with DAG dependencies between them and a choice of blocking or async execution. It replaces the prior system-driven plan-execute pipeline (removed by [ADR-012](../../decisions/012-conductor-orchestration-pipeline.md)) with an agent-driven invocation.

Delegation is an **execution** mechanism, not a planning one. It has its own UI progress tracking via `SubAgentLaunch`/`SubAgentComplete` events emitted by `core/subagent`'s `RunSubAgent`. The Conductor should NOT call `declare_plan` to display or mirror delegated tasks — `declare_plan` is for user roadmaps and approval gates only.

`delegate` is for **plan-less** tasks only. Once a plan is declared via `declare_plan`, `delegate` is disabled (enforced by the PlanChecker guard) and `execute_plan` must be used to run the plan steps instead. The lock lasts until the plan workflow is released — a plan **abandoned** at the approval prompt re-enables `delegate` (see the abandon invariant in [conductor.md](conductor.md)). The two are orthogonal execution paths — `delegate` optimizes Conductor context; `execute_plan` executes a user-approved roadmap. See [conductor.md](conductor.md) for the `execute_plan` path and the `planStepEventTranslator` that adapts subagent events to plan-step lifecycle.

## Key Files

- `core/tools/delegate.go` — `delegate` tool implementation
- `core/tools/cancel_delegation.go` — `cancel_delegation` tool (async cancellation)
- `core/tools/wait_delegation.go` — `wait_for_one` / `wait_for_all` tools (block on the registry's `StateChanged()` broadcast until async delegations settle; ADR-136)
- `core/tools/delegation_registry.go` — Delegation Registry (active/completed delegations per Conductor run; the per-run in-memory view, not the durable record)
- `core/units/units.go` — the durable per-unit record + `Ledger`/`Store` contract (`UnitRecord`, `UnitKind`, `UnitStatus`, `units.NewLedger`) — see [ADR-048](../../decisions/048-unified-recovery-ledger.md)
- `core/persistent_blackboard.go` — `NewBlackboardLedger`, the mainline ledger constructor over a `PersistableBlackboard` (task from `TaskID()`, store from the optional `UnitStoreProvider`, cached ledger preferred)
- `core/conductor.go` — `conductorLauncher`, the single writer of unit lifecycle (`unitLedger()`, `markUnitRunning`, `persistUnitOutcome` → `recordUnitLedger`, `settleUnit`)
- `core/delegation_retry.go` — the transient auto-retry seam: `IsTransientProviderError` / `IsTransientNetworkClassError` (the ADR-065/ADR-128 class predicates, defined here ONCE and consumed by `backend/session/manager_auto_retry.go`), the fixed backoff, `retryTransientBlockingLeg`, the child-abandonment seam, and the result-note helpers
- `core/unit_sink.go` — the ledger-bound sink for the goal verifier's isolated pass (namespace `goal_verification`, parent-linked under a `goal_verification` container unit)
- `core/orchestrator.go` — `Resume` / `resumePausedWork` / `resumeUnitsForBlackboard` / `resumeUnitsFromLedger`: the ledger-driven settlement funnel
- `core/subagent/subagent.go` — `RunSubAgent` / `RunSubAgentsParallel` (the primitive that runs an isolated executor in a goroutine)
- `core/conductor/types.go` — `Plan` and `PlanStep` types (reused as delegation task descriptors). The wave loops in `core/conductor.go` (`Launch`, `Execute`) select each ready wave themselves, so the engine's `conductor.FindReadySteps` (dag.go) stays unused in c0wrk

## Behavior

### `delegate` Tool

#### Input Schema

```json
{
  "tasks": [
    {
      "id": "del_1",
      "summary": "5-7 word UI label",
      "task": "Full task description with What/How/Where/Acceptance Criteria",
      "acceptance_criteria": ["criterion 1", "criterion 2"],
      "tools": ["local-read", "local-write", "execute"] | "all" | "read-only",
      "depends_on": ["del_0"],
      "mode": "blocking" | "async",
      "max_steps": 50 | 0,
      "allow_redelegate": false,
      "model": "provider/model",
      "agent": "code-reviewer"
    }
  ]
}
```

| Field | Required | Description |
| ----- | -------- | ----------- |
| `tasks` | yes | Array of 1–16 delegation tasks (`maxDelegationBatchSize`; the schema's `maxItems` mirrors the constant). Multiple tasks with no `depends_on` between them form one wave and run concurrently under the shared `agents.max_parallel_subagents` limiter. |
| `tasks[].id` | yes | Unique within this Conductor run. Used by `depends_on`, `read_step_output`, `wait_for_one`, `wait_for_all`, `cancel_delegation`. |
| `tasks[].summary` | yes | Short label emitted to the UI plan panel. |
| `tasks[].task` | yes | Full task description. Convention: What/How/Where/Acceptance Criteria (same format as the prior plan-step description, so existing UI rendering works unchanged). |
| `tasks[].acceptance_criteria` | no | Optional explicit list; if present, the subagent verifies before calling `finish`. |
| `tasks[].tools` | no | Tool subset for the subagent, resolved by **capability group** (ADR-024). `"all"` (default) = full tool set minus Conductor-only tools; `"read-only"` = the `system ∪ local_read ∪ remote_read` groups, no MCP; array = group tokens (kebab-case: `execute`, `local-read`, `local-write`, `remote-read`, `remote-write`, `local-mcp`, `remote-mcp`, `system`) granted on top of the ALWAYS-included `system` group (finish, facts, checklist, meta tools). Unknown tokens fail closed — the delegation never launches. |
| `tasks[].depends_on` | no | IDs of blocking delegations that must complete before this one starts. Used to express a DAG across multiple `delegate` calls within one Conductor run. `depends_on` can only reference **blocking** tasks — async tasks run in the background and cannot be depended upon. |
| `tasks[].mode` | no | `"blocking"` (default): the tool result contains the subagent output. `"async"`: the tool result returns immediately with `delegation_id`; the Conductor waits for the result with `wait_for_one` / `wait_for_all` (or reads it later via `read_step_output(id)`). |
| `tasks[].max_steps` | no | Per-subagent ReAct iteration cap. 0 or absent = derived from routing complexity (`complexity × 30`, same formula as the Conductor via `stepsPerComplexity`). A Subagent Profile's `max-steps` (when > 0) overrides this field and the default. |
| `tasks[].allow_redelegate` | no | `true` grants the subagent the `delegate`, `cancel_delegation`, `wait_for_one` and `wait_for_all` tools (depth-capped by `OrchestratorConfig.MaxRedelegationDepth`, default 2). A Subagent Profile with `allow-redelegate: true` overrides this field to `true` (upgrade-only). Default `false` (flat). The grant reaches **blocking** tasks only: an async task always takes the `launchAsync` path, which runs under `subagentCtx` with no child registry, so `allow_redelegate` on an async task grants nothing. |
| `tasks[].model` | no | Optional per-delegation model override ([ADR-123](../../decisions/123-per-task-model-override.md)): a full composite `provider/model` id (splits on the FIRST `/`, so HF-style model names stay expressible) routing THIS subagent to another provider. A bare name — or a composite with an empty bare part (`"provider/"`) — is rejected and fails the whole delegate call (ADR-122's mandatory-composite grammar). Precedence: an explicit task `model` wins over the resolved profile's `model:` pin, which wins over the session's active model (see [Model Override Resolution](#model-override-resolution)). Omit = the profile's pin, else the session's active model (unchanged legacy behavior). |
| `tasks[].agent` | no | Name of a Subagent Profile (`<workspace>/.agents/agents/<name>/AGENT.md`). When set, the launcher resolves the profile and applies it: the profile body replaces the orchestrator core directive (the shared project-context prefix is preserved via `buildSpecializedSystemPrompt`), the profile's tool preference / `max-steps` / `allow-redelegate` override the task fields (an explicit task-level `model` wins over the profile's pin instead — see `tasks[].model`), and the profile's `skills:` frontmatter (when present) is activated for the subagent (see [Profile Required Skills](#profile-required-skills), [ADR-037](../../decisions/037-agent-profile-skills.md)). The profile's `model` (when set) additionally wraps the subagent caller per [ADR-122](../../decisions/122-subagent-model-provider-override.md) — applying only when the task carries no explicit `model` (ADR-123 precedence): the value MUST be a full composite `provider/model` id — it routes cross-provider via `agent.NewModelProviderOverrideCaller` after fail-closed delegate-time validation (the provider must be configured — `ModelOverrideValidator` — and a bare name, an empty bare part, or an empty provider name, is rejected outright; the subagent's compaction is sized to the honored override model). A dishonorable value reaching launch anyway (nil validator / direct test construction) is ignored with a WARN and the next link in the resolution chain takes over. Unknown name fails fast (delegate validation rejects it before any subagent launches, and `buildSubAgentTask` re-resolves it at launch). A profile whose `capabilities.agents` snapshot is `disabled` is refused at launch (`agentDelegationBlocked`, fail-closed) — see [../capabilities.md](../capabilities.md). Empty = no profile (the legacy behavior). |

#### Execution Flow

```
delegate.Execute(ctx, input)
│
├─ 1. Parse input into a list of DelegationTask structs.
│
├─ 2. Validate (validateDelegationTasks):
│     ├─ batch size <= 16; id / summary / task present
│     ├─ IDs unique within the call AND unregistered in this Conductor run —
│     │   EXCEPT an id the launcher replays from the blackboard (CompletedStep):
│     │   a resumed run's registry is seeded with the wave's settled units
│     │   (SeedSettledDelegations, ADR-160 §2), and such an id must reach the
│     │   duplicate guard (step 3), not fail here as a bare collision
│     ├─ mode is "blocking" | "async"
│     ├─ the tools field parses ("all" / "read-only" / group-token array;
│     │   an empty array or an unknown token fails the whole call)
│     ├─ a named agent resolves via the AgentResolver
│     ├─ model overrides (ADR-122/123) — an explicit task `model` AND a
│     │   profile's `model:` pin — are MANDATORY full "provider/model"
│     │   composites naming a configured provider (the SAME source-labeled
│     │   ModelOverrideValidator, sources "task <id>" / "profile <name>";
│     │   router-backed, provider-name-only; bare names and empty bare
│     │   parts are rejected); any failure rejects the whole call before
│     │   any launch
│     ├─ depends_on references exist (in the Registry or in this batch),
│     │   name no async task, and never the task itself
│     └─ no cycles in the combined DAG (existing + new tasks)
│     The allow_redelegate DEPTH cap is enforced per task at dispatch, not
│     here (see Recursive Delegation).
│
├─ 3. Duplicate guard, then register: an id already settled on the blackboard
│     (an auto-resume wave or a prior leg) is replayed through Register — which
│     fires no spec sink — plus Complete so dependents still resolve, and is
│     refused as fresh work ("already completed earlier in this task" — also the
│     path a re-delegation of a wave-settled id takes on a resumed run, whose
│     registry was seeded with that id; the seeded entry is kept, never
│     re-registered); every
│     other task registers as "pending" via RegisterTask, which fires the
│     durable unit-ledger spec sink.
│
├─ 4. Resolve the ready wave: a task is ready once every depends_on id is
│     terminal AND neither failed nor cancelled in the Registry, so a
│     dependency inside this batch runs in a LATER wave of the same call.
│
├─ 5. For each ready task, build a SubAgentTask:
│     ├─ Task description = buildTaskDescription: header + tool-call budget
│     │   line + scope/checklist/acceptance sections + dependency context
│     │   (tail-truncated to OrchestratorConfig.MaxDependencyContextChars,
│     │   shared across dependencies — see Dependency Context Injection)
│     ├─ Tool set = resolveTaskTools(tools field) — group-based:
│     │   system group always included + granted groups (ADR-024)
│     ├─ System prompt = buildSystemPrompt; when an agent profile with a
│     │   non-empty body is set, buildSpecializedSystemPrompt applies it
│     │   (profile body replaces the core directive, shared project-context
│     │   prefix preserved); the honored model override (task > profile >
│     │   session, ADR-123) rides the caller and the launch event's model key
│     ├─ Skills = when the profile declares `skills:`, resolve each name
│     │   against the skill catalog (fail-closed) and merge with inherited
│     │   active skills → `## Active Skills` in the prompt (each block with
│     │   its Directory line) + a per-subagent ToolExecutor decorator so
│     │   read_skill_resource still resolves them and the skill directories
│     │   stay allowed containment roots for the subagent's reads
│     ├─ ContextManager via contextFactory (isolated per subagent)
│     ├─ Cooperative-pause checkpoint (when the blackboard result for this ID
│     │   has Error == agent.ErrPaused): seed its Steps into both the
│     │   ContextManager (StepSeedable) and Executor (WithResumeSteps)
│     ├─ Executor = agent.NewExecutor with max_steps, circuit breakers, HITL,
│     │   and the session pause checker
│     ├─ Scoped emitter (subagent events flow to UI under the delegation ID)
│     └─ (blocking + allow_redelegate only) runRedelegBlocking wraps the built
│         task: a child Delegation Registry in a per-task context, and
│         delegate/cancel_delegation/wait_for_one/wait_for_all re-added to
│         the tool set (depth-capped)
│
├─ 6. Dispatch (runWave):
│     ├─ async tasks → launchAsync: one goroutine each, based on the
│     │   RUN-scoped asyncBaseCtx, returning { id, status: running } at once
│     └─ blocking tasks → runBlocking, which splits them:
│         ├─ non-redelegating → runRegularBlocking: buildSubAgentTask per
│         │   task, then the shared-slot fan-out (runSubAgentsParallel)
│         └─ allow_redelegate → runRedelegBlocking, one at a time, each with
│             its own per-task context and child registry (depth-capped)
│     Each subagent runs in its own goroutine with its own context (child of
│     the Conductor context, cancellable). A blocking task whose execution
│     error classifies transient (ADR-065/ADR-128 class) is re-launched ONCE
│     before anything settles — see Transient Auto-Retry of Blocking
│     Delegations. Every settled task goes through persistUnitOutcome
│     (blackboard mirror + ledger checkpoint/status) and registry.Complete —
│     or CompletePaused on a cooperative pause.
│
├─ 7. Collect results:
│     ├─ For each completed subagent:
│     │   ├─ Store result on the blackboard (SetStepResult)
│     │   ├─ Update the Registry: status "completed" or "failed"
│     │   └─ SubAgentComplete emitted by RunSubAgent (core/subagent) — the sole
│     │      progress signal for delegations; no PlanStepStart/Complete
│     └─ Newly-satisfied dependents run in the next wave of the SAME call;
│        if no pending task's dependencies can be satisfied, the remainder
│        fail immediately within this call ("dependencies could not be
│        satisfied") and do not run
│
└─ 8. Return one markdown tool result (buildDelegateToolResult); a section
       appears only when non-empty:
       ├─ "## Delegation results" — per blocking task: its id with the
       │   completed output, or the failed status + error
       ├─ "## Async delegations launched" — each running id with a
       │   wait_for_one(delegate_id=…)/wait_for_all pointer first and a
       │   read_step_output pointer as the pull alternative
       └─ a trailing note naming the failed ids alongside a results section
       Exception: any paused sub-result returns agent.ErrPaused instead of a
       result — the call becomes the Conductor's pending step (ADR-160 §2)
```

### Model Override Resolution

Every delegated subagent runs on exactly one model, resolved at launch
(`buildSubAgentTask`) from a fixed candidate chain
([ADR-123](../../decisions/123-per-task-model-override.md), extending
[ADR-122](../../decisions/122-subagent-model-provider-override.md) to the
task level):

```
task <id>.model  →  profile <agent>.model (frontmatter pin)  →  session's active model
```

- **Precedence.** The chain is walked in order and the first HONORED candidate
  wins; once one is honored, later links are skipped (a task override fully
  suppresses the profile's model link — the profile is still resolved for
  persona, tools, steps and skills). No honored candidate leaves the subagent
  on the session's active model (unchanged legacy behavior).
- **Validation funnel.** Both hand-written sources go through the SAME
  injected validator (`ModelOverrideValidator func(source, model string)
  error`; `core/tools/delegate.go`), at two layers:
  - **Delegate-time.** `validateDelegationTasks` validates the task's
    explicit `model` (source `"task <id>"`) when non-empty and the resolved
    profile's pin (source `"profile <name>"`) when present — BEFORE any
    launch. Any failure rejects the WHOLE delegate call (error result, zero
    launches). The validator rides the delegation context beside the agent
    resolver (`WithModelOverrideValidator`, injected in `RunConductor`), and
    like the resolver it is not stripped by `subagentCtx`, so a
    redelegating subagent's `delegate` calls validate as well.
  - **Defensive re-check at launch.** `buildSubAgentTask` re-runs the
    validator on the honored composite before pinning the caller (mirroring
    the agent-name double-check) — covering a mid-run value change and the
    resume relaunch: the durable `DelegationSpec` embeds the task's `model`,
    so the resume funnel relaunches with the same override and re-validates
    it against the CURRENT router. A failure aborts that task's build.
  The validator itself is the router-backed closure built once by the builder
  (`modelOverrideValidator`, `core/builder.go` over the read-only
  `ProviderForModel` / `KnownProviders`): provider-name-only (the exact
  runtime miss predicate; whether the named provider serves the bare model
  stays the caller's responsibility), composite-mandatory
  (a bare name, an empty-bare composite (`"provider/"`), or an empty-provider
  composite (`"/model"`), is rejected with the
  `"provider/model"` guidance), its error naming the source, the model, the
  unknown provider and the sorted known providers. A nil router yields a nil
  validator — delegate-time validation is skipped and the router's
  per-request provider miss remains the backstop on every path.
- **Dishonorable fallback.** A candidate that cannot be honored AS SPECIFIED
  — a bare name, or a half-empty composite (`"provider/"` / `"/model"`) when
  no validator is configured
  (nil validator / direct test construction) — is WARN-ignored
  (`warnDishonorableModelOverride`, keys `source` + `model`) and the NEXT
  link takes over: a dishonorable task `model` falls back to the profile
  pin; a dishonorable profile pin falls back to the session model. The
  validator's own error is returned as-is (it already names the source).
- **Wire + CM + badge.** The honored composite wraps the subagent caller
  with `agent.NewModelProviderOverrideCaller(caller, provider, bare)` —
  every subagent LLM call pins `req.Provider` + the bare `req.Model`
  (see [fl1nt LLM provider contract](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/llm-providers.md#interfaces)), immune to a mid-task `SetModel`. The subagent's
  ContextManager is sized from the HONORED model's bare form
  (`resolveModelMeta`; session model → registry default → static fallback
  on a miss) — never from a WARN-ignored candidate. The composite rides the
  launch event's additive `model` key (`subagent_launch`, or
  `plan_step_start` via the translator) for the UI badge — which renders it
  only when it differs from the conductor's session model (see
  [event-catalog.md](../../contracts/event-catalog.md)).

### Profile Required Skills

A Subagent Profile may declare an optional `skills:` frontmatter field — a comma-separated list of Agent Skill names (`<workspace>/.agents/skills/<name>/SKILL.md`, activated for the main Conductor with `/skill-name`) that the subagent launched under the profile **must** run with. See [ADR-037](../../decisions/037-agent-profile-skills.md) (extends the profile format defined by [ADR-021](../../decisions/021-subagents.md)).

Application at `buildSubAgentTask`:

- **Strict parse.** `agents.Agent.RequiredSkills()` splits/trims and validates the list fail-closed — empty item, duplicate, or invalid name is a parse error, and the malformed profile is skipped from the catalog with a Warn. Absent/empty (whitespace tolerated) returns no requirements.
- **Fail-closed resolution.** Each required name is resolved against the skill catalog via the launcher's `skillResolver` (built from the skill manager). A required name with no matching skill — or a non-empty requirement list when no skill manager is configured — fails the delegation with an error naming both the skill and the profile. The subagent never launches without the skills its profile mandates.
- **Merge with inherited skills.** Resolved skills are merged with any skills already active in the context (inherited from the parent), inherited-first and deduplicated by name (first occurrence wins); the result is attached as the subagent's active skills.
- **Verbatim prompt render.** The merged set renders through the same `formatActiveSkills` path as the main Conductor: an `## Active Skills` section with a `### Skill: <name>` block per skill — `Description:` plus a `Directory:` line naming the skill's on-disk directory (omitted when the skill has no backing directory) — and the **full skill body emitted verbatim** (bodies are never truncated).
- **Tool addressability.** Because the context handed to the subagent runner cannot be mutated by `buildSubAgentTask` (a parallel wave shares one context across subagents), the profile skills also travel on a per-subagent `ToolExecutor` decorator that injects them into every tool call's context — so `read_skill_resource` resolves the profile's skills inside the subagent even when a wave carries several profiles with different skill sets. The decorator injects through `attachActiveSkills`, so every call also re-applies the skill directories as allowed containment roots (idempotently, under the `skills.allow_resource_roots` gate): the subagent reads bundled resources through the ordinary read tools by absolute path without a confirmation card, exactly like the main loop, and inherits the gate decision from the task context.
- **Inheritance on redelegation.** A redelegating subagent's `delegate` calls run through its decorator, so the parent's active skills are present in the context the child reads. The child inherits them, merged ahead of its own profile requirements.
- **No trust-boundary change.** Skills contribute guidance text and a resolvable resource path only; they grant no permissions and never widen the tool budget (see [ADR-024](../../decisions/024-group-policies.md)). The skill directories joining the session's allowed containment roots is the one containment effect — operator-gated (`skills.allow_resource_roots`, default on) and host-side-only; reads and writes inside them follow the same paths as every other session root (a write into a skill directory takes the full `local_write` workspace-write pipeline — carded under the standard posture, silent under `security.auto_approve_workspace_writes`, strict-judged in assisted mode), see [Active-Skill Directories](../../architecture/security-model.md#active-skill-directories).

A profile without `skills:` (and projects without skills) behave exactly as before — no decorator is installed and the exit path is untouched.

### Cooperative Subagent Pause and Resume

Every subagent Executor created by `conductorLauncher.configureExecutor` receives the session-level pause checker. At a step boundary, a flipped pause signal returns `agent.ErrPaused` together with the partial trajectory. The launcher stores that trajectory in the blackboard's `StepResult` for the delegation or plan-step ID, preserving the checkpoint across the outer session pause. A pause that trips while one of the subagent's own tool calls is in flight additionally records that call as the checkpoint's pending tail — the same rule the parent's executor applies to its own interrupted call (see below), so the subagent's model decision survives too.

**The caller's side — the parent's pending step ([ADR-160](../../decisions/160-pause-resume-continuity-execution-tree.md) §2).** A paused sub-result is not rendered to the parent's model: `delegate` (and `execute_plan` for plan steps) returns `agent.ErrPaused` from `Execute` instead of a result, so the parent executor's pause arm ends its run with the same sentinel and records the `delegate`/`execute_plan` call as the last step of the **parent's** checkpoint, marked `Pending` (`memory.Step.Pending` — an additive, wire-compatible field of fl1nt's step type): the thought, reasoning and action of the parent's response are preserved verbatim, the observation is left empty. The completed siblings of the same call are not lost — on resume the wave substitutes the pending step's observation with the real result built from the settled outcomes (`buildDelegateToolResult` over the relaunched delegations, `buildExecutePlanResult` over the relaunched steps), so the parent's next prompt shows the call as returned and no model-visible text about the pause exists anywhere in the trajectory. A legacy checkpoint written before the pending step existed carries none; the wave synthesizes the orchestration step from the ledger specs (the `delegate`/`execute_plan` arguments are rebuildable from the unit `Spec`).

When the same ID is built again after session resume:

1. `pausedCheckpoint(id)` accepts only a prior `StepResult` whose error is `agent.ErrPaused`; failed and never-started steps start fresh.
2. The checkpoint's own pending tail — a re-delegating parent's interrupted `delegate`/wait call — is substituted first with the children the wave settled (`substituteCheckpointPending`, ADR-160 §2; a step without the marker is left untouched, and an id with no settled child fails the build explicitly). The by-parent view the substitution reads is seeded from the terminal replay, so it holds EVERY child the call names — the ones this wave relaunched and the ones already terminal before the pause; without the seed a parent whose `delegate([A, B])` had A completed and B paused failed its reconstruction ("A has no settled outcome") and settled `failed` for a delegation that succeeded; then a defensive copy of `StepResult.Steps` is seeded into the isolated ContextManager via `conductor.StepSeedable.SeedSteps` so prior assistant/tool turns reappear in the prompt.
3. The same steps are passed to the Executor via `agent.WithResumeSteps`, so execution continues at `len(checkpoint)+1` and the returned trajectory contains both checkpoint and new steps.
4. If the ContextManager does not implement `StepSeedable`, task construction fails before dispatch. The launcher never silently discards a cooperative-pause checkpoint.

This behavior is shared by direct `delegate` tasks and the subagents underlying `execute_plan`, because both use `conductorLauncher.buildSubAgentTask`. The resumed subagent retains its isolated ContextManager and tool budget; only its own checkpoint is restored.

### Durable Unit Ledger and Resume Relaunch

The blackboard `StepResult` above is the **in-memory value view** of a delegation. Durable recovery rides a second, purpose-built record: the **unit ledger**. See [ADR-048](../../decisions/048-unified-recovery-ledger.md) for why recovery was unified around it.

**The record.** [`core/units`](../../../core/units/units.go) defines one durable record per execution unit — `UnitRecord{ID, TaskID, Namespace, Kind, ParentID, Depth, Status, Spec, Steps, CreatedAt, UpdatedAt}` — with `Kind` ∈ `task | plan_step | subagent | goal_verification | tool` and `Status` ∈ `pending | running | paused | completed | failed | interrupted`. `Spec` is the opaque **rebuild spec** (enough to relaunch the unit without an LLM decision) and `Steps` is the opaque **resume checkpoint** (a JSON `[]agent.Step`). `UnitStatus.Terminal()` is the single definition of "finished" (`completed`/`failed` only); `interrupted` is a unit left unfinished by a crash/app exit and carries **no** resume intent — unlike `paused` — so it is deliberately **not** terminal and the funnel relaunches it fresh (a task cancellation maps to `interrupted` too, not `failed`, so an abandoned delegation is recovered identically whether the exit was graceful or a kill). `UnitStatus.InFlight()` (`pending`/`running`) is the "abandoned by a crash" predicate, and `UnitKind.Container()` (`task`/`goal_verification`) marks a record that groups other units rather than being relaunchable work. `Begin` is **idempotent for an existing record**: a re-registration preserves the durable `CreatedAt`, `Spec`, `Steps` and status it does not restate, and every by-id lookup is namespace-scoped, so a mainline ledger can never resolve (and settle) an isolated context's same-id row. One write/read API (`Ledger`: `Begin`/`Checkpoint`/`Settle`/`List`) over one store seam (`Store`: `SaveUnit`/`SettleUnitStatusIfInFlight`/`LoadUnits`), persisted to the additive `task_units` table in the session SQLite DB (`TaskStoreAdapter.UnitStore()`, cached on the persistent blackboard). Two constructors share one task scope: `NewBlackboardLedger(bb)` for the mainline and `units.NewLedger(store, taskID, namespace)` for an isolated context (the goal verifier). A store-less run degrades to an in-memory ledger.

**One writer.** The `conductorLauncher` owns every transition: `wireDelegationSpecSink` registers via `ledger.Begin(...)`; `markUnitRunning` → `Settle(running)`; `persistUnitOutcome` writes the blackboard mirror **and** `recordUnitLedger` (`Checkpoint(steps)` + `Settle(paused|failed|completed)`); `settleUnit` records an outcome with no step result (build failure, cancellation, unsatisfiable dependency). Wired at every plan-step, blocking-delegate, redelegation and async-delegate site. A goal-verification pass writes through the ledger-bound [`unitSink`](../../../core/unit_sink.go) in the `goal_verification` namespace, parent-linked under a `goal_verification` container unit; on a pause the pass additionally writes its OWN trajectory as that container's checkpoint and settles the container `paused` (`checkpointPass`/`settlePass`), and a settled pass settles it `completed` — the container is the pass's durable record, never relaunchable work.

**One funnel on Resume.** `Orchestrator.Resume` ([orchestrator.go](../../../core/orchestrator.go)) enumerates the task's durable ledger (merged with legacy delegation specs for pre-ledger tasks; ledger units win by id) and settles every non-terminal **mainline** unit **uniformly**, grouped by `(scope = namespace, depth)` deepest-first:

| Ledger status | Resume action |
| ------------- | ------------- |
| `paused` | relaunch **seeded** from the checkpoint (lifted onto the blackboard so `buildSubAgentTask` seeds the subagent) **and the outcome is substituted into the parent's pending step** — returned by id, never summarised |
| `pending` / `running` / `interrupted` | relaunch **fresh** (the former *"interrupted ⇒ mark failed, never relaunch"* branch is **gone**) |
| `completed` / `failed` | **replay** into the wave registry so dependency resolution sees them — never re-run |

Container kinds (`task`, `goal_verification`), plan-step units (owned by the plan arm) and tool units are skipped. Units recorded in an **isolated namespace** (the goal verifier's) are skipped as well: an isolated pass is **resumed with continuity by the loop that owns it** ([ADR-160](../../decisions/160-pause-resume-continuity-execution-tree.md) §3 — the goal loop's `resumeGoalVerification`), so relaunching it from the mainline funnel would write its outcome onto the **live task blackboard** (inverting the run-time isolation guarantee) and duplicate work nobody consumes. Its durable status is still surfaced through `work_units`. The terminal replay is scope-filtered per group, and a registration collision is logged rather than swallowed. Each group relaunches into its own delegation registry created at the unit's recorded depth (`NewDelegationRegistryWithDepth`), so a relaunched delegation resumes at its real position in the re-delegation hierarchy — a pause/resume cycle never grants extra redelegation levels. The wave settles deterministically before the Conductor's first LLM call: even an originally async delegation relaunches blocking-in-wave (async-ness was a property of the original run), registered and started in its wave registry like any launch, so its outcome is settled — never left `running` — and reported in the pending call's substituted result. `resumeUnits` returns every relaunch's outcome **by id** (the by-id view also carries the terminal replays and the plan arm's per-step results) for the pending-step substitution ([ADR-160](../../decisions/160-pause-resume-continuity-execution-tree.md) §1–§2, `core/orchestrator_pending.go`), and publishes the children's outcomes under each re-delegating parent's id before that parent's group launches, so the parent's OWN pending `delegate`/wait step is substituted (`substituteCheckpointPending`) rather than re-decided. The wave writes no summary text. Before classifying, a unit's ledger status is **reconciled with the other durable evidence**: the blackboard outcome wins when it exists (pause sentinel → `paused`, error → `failed`, success → `completed`) and a stored checkpoint paired with a non-terminal status is treated as `paused` — because `persistUnitOutcome` writes the blackboard first and the ledger second (both best-effort), a crash between the two writes must not make the funnel relaunch completed work fresh or discard a valid checkpoint. A relaunch that pauses again re-checkpoints the wave and preserves the pending step untouched for the next resume (no substitution runs, no LLM call is made).

**The verifier's isolated wave.** The owning loop relaunches a paused verification pass's delegations through the SAME `resumeUnits` funnel (`core/orchestrator_goal_resume.go`: `relaunchVerifierPass`), never through the mainline one: the enumeration is namespace-scoped (`resumeUnitsInNamespace` with the verifier's namespace), the launcher's blackboard is the pass's OWN throwaway one (so the outcomes never reach the live task blackboard) and its ledger is the verifier's isolated ledger (so the relaunched checkpoints and statuses land where the next resume reads them), the context carries the verification-delegation mark (every relaunched grant clamped to the verification set) and the launcher's executor is armed with the verifier's read-only decorators (the shell guard) — a resumed verifier is exactly as read-only as a fresh one. The container itself (`goal_verification`) stays a non-relaunchable grouping record: the pass's own trajectory is its checkpoint, written by the pass on a pause (`unitSink.checkpointPass`) with a `paused` settle, and seeded into the resumed pass's Conductor after the pending-step substitution.

**One read path.** The same ledger is surfaced to the frontend as `GetSessionRuntimeStatus.work_units`: an in-flight unit on a task that is not executing **and is not cooperatively paused** is settled `interrupted` through a column-scoped conditional store write (so it can neither drop a spec/checkpoint nor double-emit under racing pollers), container kinds are excluded exactly as the funnel excludes them, and a paused task settles nothing (its untouched tail units are what `Resume` runs). The session-load reconciliation (`workUnitSnapshot`, folded into the same `GetSessionRuntimeStatus` round-trip) aligns paused/interrupted delegate and plan-step chat blocks so an abandoned unit never stays a misleading `running` block — and the same overlay repairs the execution plan panel. See [session-lifecycle.md](../session-lifecycle.md#unified-recovery-ledger) and the `work_unit_settled` / `work_units` entries in [event-catalog.md](../../contracts/event-catalog.md).

### Transient Auto-Retry of Blocking Delegations

A **blocking** delegation whose execution error classifies **transient** is re-launched exactly ONCE after a fixed backoff, before the outcome settles anything — the failure path inserts one fresh leg between the failed attempt and the settle (`core/delegation_retry.go`: `retryTransientBlockingLeg`, reached from both `runRegularBlocking` and `runRedelegBlocking`). Async delegations and plan-step subagents never auto-retry (their outcomes settle through their own paths unchanged).

**The class** is the ADR-065/ADR-128 transient provider taxonomy, defined once as `core.IsTransientProviderError` (`core/delegation_retry.go`) and consumed by the task-level auto-resend classifier (`backend/session/manager_auto_retry.go`, which adds only the interval resolution — the network-subclass discriminator behind that choice is `core.IsTransientNetworkClassError`): a terminal `*llm.Error` with HTTP 429/529 or the `rate_limit`/`overloaded` `ErrKind`, or — at `StatusCode` 0 — a wrapped chain classifying `dns`/`connect`/`reset`/`timeout` under fl1nt's `llm.TransportKind`. The carve-outs travel with the class: `tls`/`eof`/`other` never qualify, and the llmbudget transport's own-budget-expiry wrapper is excluded explicitly (`llmbudget.IsOwnBudgetExpiry` — ADR-071's ×2 escalation ladder owns that recovery; its chained `context.DeadlineExceeded` would otherwise satisfy a naive timeout predicate), while a provider-side timeout still qualifies.

**The re-launch is a fresh leg, never a resume.** The regular path rebuilds the `SubAgentTask` (a fresh ContextManager — the failed attempt's partial turns are never inherited) and re-enters the shared-slot fan-out; the redeleg path builds a fresh child registry + per-task context (`runRedelegBlocking`'s leg closure), so a retry never inherits the failed attempt's child-registry state. The registry entry stays `running` across legs: `registry.Start` and `markUnitRunning` fire on the first leg only — the retry leg skips both. The abandoned attempt's own child delegations never outlive it either — see the abandonment seam below.

**The ledger never observes failed→running.** The first attempt's OWN outcome is persisted NOWHERE — no blackboard `StepResult`, no registry `Complete`, no ledger settle — so the retried delegation itself shows exactly one `running → terminal` transition (the ADR-048 lifecycle stays one-directional). The abandoned attempt's child delegations are the documented exception, folded BEFORE the re-launch: `abandonAttemptChildren` (`core/delegation_retry.go`) cancels every pending/running entry of the abandoned attempt's child registry and waits for the started ones' goroutines to settle — a fresh generation can never race a non-terminal one, and a child registered but never started has its ledger record settled `interrupted` right there (no goroutine exists to settle it). A retry leg that cooperatively pauses settles as a pause checkpoint (unwrapped sentinel), and a cancellation landing during the backoff aborts the retry (no launch into a dying context) and settles the unit `interrupted` — the wrapped error chains `context.Canceled`, so `unitStatusFor`'s abandonment branch records the abandonment and the resume funnel relaunches it fresh (a cancellation in the window is never a `failed` settle).

**One retry, one cadence, no knob.** The cap is hard (a re-launched leg that fails again — transient or not — settles failed exactly once, its error annotated), and the backoff is a fixed 30s package constant (the ADR-065 rate-limit cadence; `delegate` sits on the executor's per-tool-call exempt set, so the pause never competes with a watchdog ceiling). There is deliberately no config surface — the class taxonomy is already the operational price ADR-065/ADR-128 accepted; a knob here would buy per-run variance for a decision that is always the same.

**The result markdown notes auto-retried legs.** A delegation that completed after a re-launched leg carries a `> [auto-retry]` notice PREPENDED to its output — it rides `sr.Output`, so the blackboard step result, the registry record and the `delegate` tool result markdown all note the leg at once. A delegation whose retry also failed notes the re-launch in its error text (the failed branch of `buildDelegateToolResult` renders only `Status: failed` + `Error:`), with the `%w` wrap preserving every `errors.Is/As` chain.

### `cancel_delegation` Tool

```
cancel_delegation.Execute(ctx, { "id": "del_3" })
│
├─ Look up the delegation in the Registry (an unknown id is an error result)
├─ If already terminal ("completed" | "failed" | "cancelled" | "paused"):
│   return success with "already <status>; no action taken" (no-op)
├─ If "pending" or "running": cancel the subagent context
│   └─ context-tree cancellation propagates to the subagent's Executor.Run
│      and any child delegations
├─ Update the Registry: status "cancelled"
└─ Return success
```

### Delegation Registry

Per-Conductor-run registry tracking all delegations. Injected into the Conductor context; child registries are injected into subagent contexts when `allow_redelegate` is true.

```go
type DelegationRegistry struct {
    mu          sync.Mutex
    delegations map[string]*Delegation
    order       []string // registration order; All() replays it, entries are never removed
    cancelFuncs map[string]context.CancelFunc
    doneChans   map[string]chan struct{} // goroutine SETTLEMENT signals (distinct from the status flip): Start stores one, every Complete/CompletePaused exit closes it exactly once; the auto-retry abandonment seam waits on it
    changed     chan struct{}           // registry-wide wake-up broadcast for wait_for_one/wait_for_all: closed by notifyLocked on every Complete/CompletePaused/Cancel exit and replaced with a fresh open channel
    depth       int
    parentID    string               // stamps child-registry specs with the delegating step ID
    specSink    func(DelegationSpec) // durable unit-ledger writer, fired per RegisterTask
}

type Delegation struct {
    ID          string
    Summary     string
    Status      DelegationStatus  // "pending" | "running" | "completed" | "failed" | "cancelled" | "paused"
    Output      string
    Error       error
    Steps       []agent.Step
    DependsOn   []string
    Mode        string  // "blocking" | "async"
    StartedAt   time.Time
    CompletedAt time.Time
}
```

Operations:

| Operation | Purpose |
| --------- | ------- |
| `SetSpecSink(parentID, sink)` | Wire the durable unit-ledger writer (installed before any registration; must not block) |
| `RegisterTask(t)` / `RegisterTaskKind(kind, t)` | Add a delegation — or a `plan_step` unit — as "pending" AND fire the spec sink; the registration path used by the delegate tool and the plan wave |
| `Register(id, summary, dependsOn, mode)` | Add a new delegation as "pending" with NO spec sink (errors on duplicate ID) — the delegate duplicate-guard replay path |
| `Start(id, cancelFunc)` | Mark "running", store the cancellation handle |
| `Complete(id, output, err, steps)` | Mark "completed" or "failed", store output/error/steps. Every exit path (unknown id, terminal-precedence early return, real completion) notifies the wake-up broadcast first |
| `CompletePaused(id, output, steps)` | Mark "paused" (a cooperative-pause checkpoint distinct from `Complete`), store the partial trajectory/steps. Notifies the wake-up broadcast on every exit path |
| `Done(id)` | Return the goroutine-settlement channel for a delegation (`Start` stores it; every `Complete`/`CompletePaused` exit closes it once) — what the auto-retry abandonment seam waits on |
| `StateChanged() <-chan struct{}` | Return the current wake-up broadcast channel — it closes on the next exit from `Complete`, `CompletePaused`, or `Cancel`, even if state did not change; `wait_for_one` and `wait_for_all` park on it |
| `Cancel(id)` | Cancel via the stored CancelFunc, mark "cancelled". Notifies the wake-up broadcast on every exit path (it is one of the three settling transitions a waiter must observe) |
| `Get(id)` | Read a delegation (used by `read_step_output`) |
| `ListPending()` | Return IDs of all pending/running delegations (used by `finish` join check) |
| `Has(id)` | Report whether a delegation ID is registered |
| `IsCompleted(id)` | Report whether a delegation is in a terminal state (completed/failed/cancelled) |
| `All()` | Snapshot of all delegations in insertion order |
| `Depth()` | Return the registry's delegation depth (0 for the Conductor's root registry) |

Child registries (for `allow_redelegate`) are created at an incremented depth via `NewDelegationRegistryWithDepth(depth)`; the launcher checks `registry.Depth() >= OrchestratorConfig.MaxRedelegationDepth` before building a redelegating subagent.

#### Registry wake-up signal (`StateChanged()`)

The registry owns one broadcast channel, `changed`, created open by both constructors. `StateChanged()` returns it under the lock; `notifyLocked()` — called on **every exit path** of `Complete`, `CompletePaused` and `Cancel` (unknown id and already-terminal early returns included, via `defer` ahead of the unlock) — closes it and installs a fresh open channel. Closing (rather than sending) is what makes it a broadcast: any number of waiters holding the same channel wake on one transition, with no per-waiter registration and no buffering. `Register` and `Start` never signal — neither settles anything a waiter is waiting on.

`wait_for_one`/`wait_for_all` (`core/tools/wait_delegation.go`) consume it with this ordering:

```
for {
    changed := registry.StateChanged()      // take the channel FIRST
    if every awaited id is terminal { break }
    select {
    case <-changed:                          // a transition — loop and re-read
    case <-timer.C:                          // timeout → non-error still-running listing
    case <-ctx.Done():                       // run cancelled → return ctx.Err()
    }
}
```

Taking the channel **before** reading state is the lost-wakeup guard: a transition that lands between a state read (not terminal yet) and a channel grab would close the *previous* channel and leave the waiter parked on the fresh, open one until the next transition or its timeout. With the channel first, the transition either closes the channel the waiter already holds or happened before it was taken — and the state read sees it. A waiter therefore wakes at most once per transition and always re-reads state before blocking again; a spurious wake-up (a transition on an unrelated delegation) is harmless and costs one `Get` per awaited id.

### Finish Guard Semantics

When the Conductor calls `finish`:

1. Before accepting finish, the executor consults its finish guard (`Executor.SetFinishGuard`, installed by the engine Conductor as ONE composed guard — `composeFinishGuard`: the pending-async check below runs first, then the host's `conductor.ConductorConfig.FinishGuard` predicate if any, e.g. the goal verifier's no-verdict gate, [ADR-161](../../decisions/161-guaranteed-verifier-verdict-and-phase-markers.md)), which checks the Delegation Registry for pending async delegations.
2. If any exist and none have been cancelled via `cancel_delegation`:
   - The guard rejects finish with an error naming the pending ids and the two ways out: wait for them with `wait_for_all(ids)` / `wait_for_one(id)` (or read a settled result via `read_step_output`), or call `cancel_delegation` for each one that is no longer wanted.
   - The executor injects a nudge carrying that error and continues the loop — finish is not accepted, and nothing joins or waits.
3. If all async delegations are completed, failed, or cancelled: the host predicate (if any) is consulted; `finish` proceeds normally when it passes (a nil host guard leaves the pre-composition behavior untouched).

This prevents the Conductor from abandoning background work silently. The gate is a guard-level rejection (the executor nudges and retries), not a join/wait and not a pipeline-level structural gate — the *waiting* itself is the model's explicit `wait_for_*` call, never something the guard does on its behalf.

### Recursive Delegation

When `allow_redelegate: true`:

- The subagent receives `delegate`, `cancel_delegation`, `wait_for_one` and `wait_for_all` in its tool set (re-added by `runRedelegBlocking`, with their real registry descriptors, exactly like `delegate`) AND in its advertised set (the leg hands the same descriptors to `buildSubAgentTask` as the advertised extra), so the child's Waiting guidance names the settle waits it can call.
- A child Delegation Registry is injected into the subagent context with `depth = parent_depth + 1`.
- The launcher checks `registry.Depth() >= OrchestratorConfig.MaxRedelegationDepth` (default 2) before building the subagent. At the cap, the delegation fails with a descriptive error.
- Redelegating subagents are launched individually (not through `RunSubAgentsParallel`) because each needs its own per-task context with the child registry.
- The subagent's `delegate` calls use the same `max_steps` budget as regular delegations (configurable per-task via `max_steps`).

### Subagent Context Narrowing

Every non-redelegating launch path runs under `subagentCtx` (`core/conductor.go`), which clears five classes of Conductor-only context values a delegated subagent must never inherit:

1. **Delegation-machinery handles** (DelegationRegistry/Launcher, PlanPublisher, **PlanStepExecutor**, **StepCompleteFunc**, GoalProposer, ReflectionRunner, PlanChecker). `resolveTaskTools` already filters the Conductor-only tools out of the descriptor list, but a descriptor that ever reaches the subagent through an explicit `tools` list must find no live handles behind it — clearing the values keeps those tools inert ("not running inside a Conductor") even then (defense in depth). The PlanStepExecutor strip is load-bearing on its own: `execute_plan` is GroupSystem + `PolicyAlwaysAllow`, so no policy gate ever stops a subagent's call, and the executor value survives context inheritance — without the strip a delegated child could drive the PARENT task's plan waves (force re-running approved steps, unbounded executor recursion through inherited child contexts). The StepCompleteFunc strip is the same class: `declare_step_complete` is GroupSystem + `PolicyAlwaysAllow` and the callback survives context inheritance, so without the strip a delegated child could terminate steps of the PARENT task's plan (skipped waves, a plan finished without its verification steps). GoalProposer mirrors them as defense in depth behind `resolveTaskTools` (`propose_goal` is already excluded from subagent tool sets).
2. **The subagent roster** (available/user agents). Both roster prompt sections are Conductor-only ([ADR-021](../../decisions/021-subagents.md) §4); without clearing, a generic no-profile subagent — whose prompt is built by the normal `buildSystemPrompt` path — would inherit the Conductor's "you MUST delegate" directive while holding no `delegate` tool: a contradictory prompt.
3. **Goal-loop state and the verification sink** (`GoalKey`, the verification sink). Clearing keeps the normal completion semantics (a subagent must not receive a goal-mode directive naming `declare_verification`, a tool it does not hold) and makes it impossible to write verdicts into the loop it serves under; see [conductor-tools.md](../../contracts/conductor-tools.md).
4. **The trajectory store** — detached (see below), not cleared.
5. Subagent plan-step lifecycle: a delegated child receives neither `declare_step_complete` in its advertised set (it is conductor-only) nor a live StepCompleteFunc behind it — plan-step lifecycle for delegated steps is driven host-side by the launcher's `planStepEventTranslator`, never by the child's own calls.

### Subagent Dispatch Catalog

The descriptor strip shapes what the model SEES; the **dispatch catalog** (`core/tools/delegation_catalog.go`, Gate 2c in `ToolRegistry.Execute`) shapes what actually DISPATCHES. Each subagent's tool executor is wrapped in `delegationCatalogToolExec`, which labels every call context with `tools.WithDelegationCatalog` carrying exactly the advertised descriptor set (`resolveTaskTools` output; the redelegating path extends it by `delegate`/`cancel_delegation`/`wait_for_one`/`wait_for_all` — the same four names the leg re-adds to the executor's tool list and passes as the advertised extra to `buildSubAgentTask`, keyed on the delegation launcher's presence in the context — the same signal that makes them functional). The registry refuses any name outside the catalog ahead of the system-group bypass, fail-closed (a carried-but-empty catalog blocks everything), so the smuggled channels — a `batch` sub-call, a conductor-only tool called by bare name, a hallucinated tool — all die at dispatch instead of executing under the session's policy gates. Contexts without a catalog stay unrestricted: the Conductor itself and the E2S loop are self-consistent (the set the prompt advertises IS the registry they dispatch into), each with its own grant/validation mechanism. The goal verifier's own pass is the third labeled conduit: `defaultGoalVerifier` wraps the shared `deps.toolExec` with the same decorator, cataloging the verifier's filtered descriptor set (`verifierToolFilter`/`verifierReDerivationToolFilter` output), so a smuggled mutating call — a hidden `write_file`, or `delegate` in executable mode — is refused at dispatch, not merely absent from the prompt. The verifier's delegations re-wrap per child in `buildSubAgentTask`, and TWO mechanisms keep each child's own grant authoritative at any depth: the launcher's context builders strip an INHERITED label (`subagentCtx`/`redelegTaskCtx` call `tools.ClearDelegationCatalog` — the catalog the verifier's decorator wrote onto its own `delegate` tool call otherwise rides Launch downward into the child's tool-call contexts and would be enforced by Gate 2c as if it were the child's grant), and the decorator is first-writer-wins (it writes only when no catalog is present, so the nested verifier wrap never overwrites the label the child's own wrap already wrote). A verifier-delegated child therefore dispatches under its own grant in both directions: never able to fire verifier-only names, never gated by the narrower verifier set.

`subagentCtx` also detaches the trajectory store: the parent holder backs the task checkpoint and its sync guard is length-monotonic, so a longer foreign sync would REPLACE the parent trajectory and suppress the parent's later syncs — corrupting the checkpoint. Every subagent executor therefore gets a fresh in-memory holder; subagent steps are transient and never enter the parent task checkpoint (see [session-lifecycle.md](../session-lifecycle.md#task-trajectory-persistence)).

The redelegating path bypasses `subagentCtx` (it must keep the delegation machinery the child needs) and therefore re-clears the roster, the goal state/sinks and the trajectory store explicitly (`redelegTaskCtx`) — re-delegation is the one capability the child keeps.

### Async Delegation Lifetime and the Shared Concurrency Cap

An async delegation is based on the RUN-scoped context (`conductorLauncher.asyncBaseCtx`), not the transient tool-call context it was dispatched under: the executor's per-tool watchdog cancels the tool-call context the moment `delegate` returns, which would tear the just-launched background subagent down before it does any work. The run context outlives the call yet is still cancelled with the task, so the delegation survives the `delegate` call and a cooperative pause, and dies with a task cancel or the run.

Every dispatch path — the plan wave, the blocking fan-out (`runSubAgentsParallel`) and the per-task async launches (`launchAsync`) — acquires a slot from the SAME launcher-wide limiter (`subagentSlots`, capacity `agents.max_parallel_subagents`; config load resolves <= 0 to 4, while a negative value reaching the launcher directly leaves the limiter unlimited), so the cap holds across paths running concurrently, not once per call. No slot-holder can itself delegate (plan waves run under `subagentCtx`; blocking dispatch splits redelegating tasks out to the ungated path), so an active slot never waits on a nested launch for a slot it is itself holding — the shared limiter cannot deadlock on nested delegation.

#### Waiting for async delegations (`wait_for_one` / `wait_for_all`) instead of polling

The Conductor's sanctioned way to obtain an async delegation's result is a **blocking wait**, not a poll: `wait_for_one(delegate_id)` parks on the registry's wake-up broadcast until that delegation is terminal and returns its `### id` block (`Status:` + `Output:`/`Error:`); `wait_for_all(delegates)` does the same for every listed id and returns once the LAST one settles. Both are Conductor-only system tools (re-added on the redelegating path together with `delegate`), share a default timeout of 120 s (cap 600 s), and treat a timeout as a **non-error** `Still running after Ns: id (status), …` listing with the hint to call again or `cancel_delegation` — so a long-running delegation costs the Conductor one cheap re-wait, never a failure. Unknown ids are an error that names every one of them before any waiting. Both waits carry `Untrusted: true` exactly like the blocking `delegate` result (ASI07): the settled output is a subagent's verbatim text and gets the same `<untrusted-content>` wrapping, so moving the async lifecycle from `delegate` to `wait_for_*` opened no injection gap. A settle transition that races the timeout reports the settled listing — never an empty `Still running after Ns: .` line naming nothing.

What this replaces: `bash_exec("sleep N")` followed by `read_step_output` in a loop — a shell call per probe, blind to the actual settle time, and a cached/partial read when the probe lands early. `read_step_output` remains the *pull* path for a delegation the Conductor already knows has settled — and on a RESUMED run the Conductor's fresh registry is seeded with the wave's settled units as already-terminal entries (`tools.SeedSettledDelegations`, called from `RunConductor` with `conductorDeps.resumeSettled`), so a `wait_for_one`/`wait_for_all` on a pre-pause async id the checkpoint's launch listing still points at resolves to its settled block instead of the fresh registry's "unknown delegation id" (ADR-160 §2) (a resumed task, an auto-resume wave) and is what the `delegate` result names as the alternative. A `wait(seconds)` is the wall-clock pause for processes outside the delegation registry (a dev server warming up) and must never be used to wait for a delegation — the delegation may settle early or late, and only `wait_for_*` observes the settle. Bounds, status semantics and error classes: [builtins.md](../tool-system/builtins.md#waiting-tools-wait-wait_for_one-wait_for_all).

### Dependency Context Injection

Before a subagent runs, outputs from its `depends_on` delegations are injected into its task description (`conductorLauncher.buildTaskDescription`):

```
subagent task description =
    "[Delegation {id}]" header ("· agent: {name}" when a profile is set) + task field
  + "Tool call budget: {maxSteps} iterations." + the one-delegated-task scope warning
  + "## Checklist" directive (call update_checklist with step_id omitted —
      RunSubAgent puts the delegation id in the subagent context, so the
      update resolves step-scoped — and report progress per item)
  + "## Acceptance Criteria" (only when the task lists any) + "## Pre-Finish Verification"
  + "## Context from previous delegations"
      + for each dep in depends_on (declaration order, non-empty Output only):
          "\n### [{dep.ID}]: {dep.Summary}\n{dep.Output}\n"
      + a read_step_output pointer for the full outputs
  + "Pass your result through the finish tool."
```

Dependencies with an empty output contribute nothing. The **combined** context is tail-truncated to `OrchestratorConfig.MaxDependencyContextChars` (default 8000, also the fallback for a non-positive value), shared across all dependencies (not divided per-dependency), and aligned forward to a UTF-8 rune boundary so the tail does not begin inside a multi-byte sequence.

## Error Handling

- **Subagent returns `ExecutorResult.Finished` false**: `RunSubAgent` converts it into `SubAgentResult.Error` (the executor's `AbortReason`, else its `Output`, else "step execution did not complete within max steps"), so the delegation is stored as `Status: "failed"` with that reason. The `delegate` tool result renders the failure as text — a `Status: failed` + `Error: <reason>` block for the task plus a trailing note naming the failed ids — with `ToolResult.IsError` false and a nil tool error. The Conductor decides whether to retry, reflect, or finish.
- **Subagent returns a transient provider-class error**: first the single auto-retry of [Transient Auto-Retry of Blocking Delegations](#transient-auto-retry-of-blocking-delegations) — the failure never settles if the re-launched leg heals it; a retry that fails again (or a non-transient error) follows the plain failure path above.
- **Subagent returns error**: same as above.
- **Subagent context cancelled** (via `cancel_delegation` or parent cancellation): stored as `Status: "cancelled"`; no error propagated to the Conductor (cancellation is intentional).
- **Paused checkpoint cannot seed the ContextManager**: `buildSubAgentTask` returns a descriptive error before launch; the checkpoint remains intact and is not replaced by a fresh run.
- **Validation failure** (duplicate ID, cycle, unsatisfiable `depends_on`, unknown agent, malformed `tools`, an invalid model override — a bare/unknown-provider task `model` or profile pin, or a half-empty composite): the `delegate` tool call returns `sdktools.InvalidCallResult` (`IsError: true`, `ErrorKind: invalid_call` — the model mis-called the tool, [ADR-137](../../decisions/137-tool-error-classes.md)) with a descriptive message; no subagents launch. The `allow_redelegate` DEPTH cap is enforced later, at dispatch: `runRedelegBlocking` fails that one task (`Status: "failed"` with the cap error, reported as text) while the rest of the batch still runs.
- **Dependency failed**: a task whose `depends_on` includes a failed or cancelled delegation fails immediately within the same `delegate` call (Launch) with reason "delegation del_X: dependencies could not be satisfied"; it is marked "failed" and does not run. There is no later-trigger path — unsatisfiable pending tasks do not linger awaiting a future `delegate` call or `read_step_output`.

## Invariants

- Delegation IDs are unique within a Conductor run (and within each child registry for recursive delegations).
- A model override that fails validation never launches a subagent: delegate-time validation (source-labeled `"task <id>"` / `"profile <name>"`) rejects the whole call, and the launch-time defensive re-check aborts the task build; a dishonorable value — a bare name, or a half-empty composite when no validator is configured — is WARN-ignored and the resolution chain falls to the next link (task → profile → session, ADR-123).
- The combined graph of delegations across all `delegate` calls in a Conductor run is always a valid DAG (no cycles).
- A subagent's context is always a child of the Conductor's context, so cancelling the Conductor cancels all subagents.
- A subagent never shares its `ContextManager` with the Conductor or with other subagents.
- Every subagent Executor receives the session pause checker; a cooperative pause stores the subagent's partial trajectory in its blackboard `StepResult` with `agent.ErrPaused`.
- A resumed paused subagent seeds the same checkpoint into both a `StepSeedable` ContextManager and the Executor; step numbering and the returned trajectory continue from the checkpoint. A non-seedable ContextManager fails task construction before launch.
- The durable **unit ledger** is the recovery source of truth. The `conductorLauncher` is its single writer; `Resume` enumerates it and settles every non-terminal **mainline** unit uniformly (paused → relaunch seeded, pending/running/**interrupted** → relaunch fresh, terminal → replay), reconciling each ledger status against the blackboard outcome and any stored checkpoint first. An ISOLATED context's units (the goal verifier's namespace) are never relaunched by that funnel — the loop that owns them re-derives the pass — so an isolated outcome can never land on the live task blackboard. An `interrupted` unit is never marked failed without a relaunch attempt, and a cancellation is recorded as `interrupted` (not `failed`) so abandoned work is recovered on either kind of exit (see [Durable Unit Ledger and Resume Relaunch](#durable-unit-ledger-and-resume-relaunch)).
- A transient delegation failure settles the unit at most once, after at most one automatic re-launch, and the ledger never observes failed→running: the first attempt's own outcome is persisted nowhere, while its child delegations are cancelled and settle terminal (`interrupted`) before the re-launch (see [Transient Auto-Retry of Blocking Delegations](#transient-auto-retry-of-blocking-delegations)).
- The `system` group (agent-infrastructure/meta tools) is always included in a subagent's toolset regardless of the `tools` field; toolsets resolve from capability groups via `resolveTaskTools` (`core/conductor.go`) — see [ADR-024](../../decisions/024-group-policies.md).
- `delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all` are available to a subagent only when `allow_redelegate` is true; every launch path strips the Conductor-only tools AND the goal-loop actor tools (`stripSubagentTools` = `StripGoalModeTools(stripConductorOnlyTools(...))`), so `declare_plan`, `execute_plan`, `reflect`, `propose_goal` and `declare_verification` never reach a subagent. Plain `wait` is not conductor-only and reaches every agent.
- Every settling registry transition (`Complete`, `CompletePaused`, `Cancel`) closes the `StateChanged()` broadcast on every exit path, and only those three do: a `wait_for_*` call parked on the channel therefore wakes exactly once per transition and always observes the settle of an id it awaits (it takes the channel before reading state). A transition added to the registry without `notifyLocked()` is a defect — it would park a waiter until its timeout.
- `wait_for_*` report every settled delegation as a non-error: completed, failed, cancelled and paused all return `IsError: false` with the delegation's own `Status:` line; only a malformed request (`invalid_call`) or an unknown id / missing registry (zero kind) is an error result. A timeout is a non-error still-running listing, and a cancelled run is `ctx.Err()` from `Execute`.
- The plain `wait` tool reports success only for a wait that happened: `seconds <= 0` is `invalid_call`, a cancelled context returns `ctx.Err()`, and it is never replayed from cache — not on the engine's short-circuit whitelist, and in `coreNonCacheableToolNames` so the eager `tool_result_read` store never hands back "Waited Ns." without the wait.
- Recursive delegation depth never exceeds `OrchestratorConfig.MaxRedelegationDepth`.
- The Delegation Registry is scoped to a single Conductor run (or a single subagent run for child registries); it does not persist across sessions.
- `finish` with pending async delegations is rejected: the executor's finish guard (`Executor.SetFinishGuard`, installed by the engine Conductor) errors while async delegations are pending, and the executor injects a nudge and retries rather than accepting finish. Finish is accepted only once each pending delegation has been cancelled or completed; there is no implicit join — waiting is the model's own explicit call (`wait_for_one` / `wait_for_all`, [ADR-136](../../decisions/136-wait-tools.md)) or a `read_step_output` poll.
- Subagent success requires `result.Finished` with NEITHER `result.Output` NOR `result.Summary` matching `DetectToolCallSyntaxInContent` (a stop-tool termination carries the model's prose in `Summary` while `Output` holds only the tool's confirmation) — defense-in-depth inside `core/subagent`'s `RunSubAgent`.

## Related Specs

- [conductor.md](conductor.md) — the Conductor that invokes `delegate`
- [executor.md](executor.md) — the ReAct loop primitive shared by Conductor and subagents
- [README.md](README.md) — orchestration overview
- [../../contracts/conductor-tools.md](../../contracts/conductor-tools.md) — Conductor tool surface contract
- [../../decisions/136-wait-tools.md](../../decisions/136-wait-tools.md) — the waiting tools (`wait`, `wait_for_one`, `wait_for_all`), the registry's `StateChanged()` wake-up broadcast and why async results are awaited rather than polled
- [../../decisions/128-auto-resend-network-errors.md](../../decisions/128-auto-resend-network-errors.md) — the transient provider class this domain's auto-retry consumes (`core.IsTransientProviderError`, defined once in `core/delegation_retry.go` and consumed by both this auto-retry and the task-level resend in `backend/session/manager_auto_retry.go`); [../../domains/llm-providers.md](../llm-providers.md) § Automatic Resend is the provider-side domain view
- [../../decisions/122-subagent-model-provider-override.md](../../decisions/122-subagent-model-provider-override.md) — the profile `model:` override (composite `provider/model`, delegate-time fail-closed validation, CM calibration) applied by this tool
- [../../decisions/123-per-task-model-override.md](../../decisions/123-per-task-model-override.md) — the per-task `model` override (precedence task > profile > session, the same source-labeled validator, resume-safe defensive re-check, badge visibility rule) resolving on top of the ADR-122 pin — see [Model Override Resolution](#model-override-resolution)

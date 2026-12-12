# ADR-142: Deliberate Engine Fork — c0wrk Owns the Agent Engine Cycle Code

## Status

Accepted

> **Historical scope (2026-12-06):** The prior dependency and publishing topology in Context, the fork source and former package/qualifier names in Decision §§1–2, and the upstream dispositions, dropped pin and optional workspace example in §3 record the fork, not a current c0wrk requirement. The former spec ownership in Consequences, rejected alternatives and old-decision links are provenance. c0wrk still owns the engine cycle and its tests; shared loop types remain in `fl1nt/agent`. [ADR-144](144-workspace-and-fl1nt-dependency-boundary.md) governs current workspace and release practice.

## Context

After the fl1nt extraction (ADR-141, release window №1), c0wrk's dependency on sp4rk collapsed to exactly the engine packages: `sp4rk/agent` (the executor loop with step limits, circuit breakers and the tool-call watchdog, verify-on-edit, the LLM dump/logging/model-override callers, sub-agent launching), `sp4rk/agent/router`, `sp4rk/agent/reflector` and `sp4rk/orchestration` (conductor, blackboard, checkpointer, DAG, persistent blackboard, step dump tracker). 114 c0wrk files import them.

That engine surface was never framework-shaped. It grew through the cross-repo development cycle (ADR-031): c0wrk-specific features were contributed INTO sp4rk because that was where the code lived — `Executor.AddNonCacheableTools`, `WithResumeSteps`, `SetToolCallTimeout`/`SetToolCallTimeoutExempt`, the `ConductorConfig` fields for streaming, stop tools and verify-on-edit. sp4rk's engine API is shaped by one consumer, and that consumer is not an sp4rk user — it is this app.

Two forces make the remaining arrangement wrong:

1. **Release-window cadence.** Every c0wrk-driven engine change requires an sp4rk commit, push, re-publish and a `make bump` pin advance in c0wrk (the ADR-031 cycle). The app's iteration speed on its own core loop is bounded by a publishing ritual that exists for external consumers c0wrk does not have.
2. **Single-owner seam.** The adapter layer (`core/router_adapter.go`, `core/reflector_adapter.go`, the `core/conductor.go` integration wrapping `orchestration.Conductor`) exists only because the engine and the host lived in different modules. Every behavioral question has two documentation homes — the sp4rk spec (canonical, linked from c0wrk's domain specs) and the c0wrk integration spec — and they drift.

Meanwhile the type surface is already shared: since ADR-141 the step/result types, executor-facing interfaces (`LLMCaller`, `ToolExecutor`, `ContextManager`), the `Events` contract, HITL hooks and the finish tool all live in `fl1nt/agent`, and sp4rk's engine consumes them through a thin alias layer. A copy of the engine code into c0wrk preserves type identity with both fl1nt and (temporarily) sp4rk — nothing needs to be re-typed.

## Decision

**The agent engine cycle code is forked from sp4rk into c0wrk. The fork is deliberate and permanent: the copies are c0wrk's engine, and sp4rk keeps its own engine for external consumers. Both stand on the same fl1nt primitives.**

### 1. Package layout

| c0wrk package (new) | Forked from | Contents |
| ------------------- | ----------- | -------- |
| `core/executor` (`package executor`) | `sp4rk/agent` | the ReAct executor loop (`executor.go`, `executor_run.go`), short-circuit cache, verify-on-edit, LLM dump/logging/model-override callers, tool-call watchdog, events emit, and `fl1nt.go` — the alias layer over `fl1nt/agent` that the engine consumes (a strangler bridge in sp4rk, the permanent type layer here) |
| `core/router` (`package router`) | `sp4rk/agent/router` + the former `core/router_adapter.go` | the routing engine plus `NewCore` — the merged c0wrk constructor (c0wrk routing prompt; the host context-sections callback stays host-side and is injected as a parameter) |
| `core/reflector` (`package reflector`) | `sp4rk/agent/reflector` + the former `core/reflector_adapter.go` | the reflection engine plus `NewCore` — the merged c0wrk constructor |
| `core/subagent` (`package subagent`) | `sp4rk/agent/subagent.go` | `RunSubAgent`/`RunSubAgentsParallel`/`SubAgentTask`; one exported seam added to the executor (`Executor.Log`) because the panic guard needs the executor's logger |
| `core/conductor` (`package conductor`) | `sp4rk/orchestration` | conductor, blackboard, map/persistent blackboard, checkpointer, DAG, step-output/fact/attachment/final-result adapters, `StepDumpTracker`, execution-result surface |

c0wrk's host integration stays in package `core`: `core/conductor.go` (plan waves, delegation launcher, sub-agent task building) and `core/persistent_blackboard.go` (the `TaskPersistence`/`TaskState`/`PersistableBlackboard` contracts) now import the forked `core/conductor` package directly. The duplicated adapter files are deleted — their content merged into the forked packages as `NewCore` constructors. **The canonical owner of engine behavior is now c0wrk**; `specs/domains/orchestration/*.md` are updated accordingly.

### 2. Import conventions

- At c0wrk import sites the executor package keeps the historical `sdkagent` alias (`sdkagent "github.com/v0lka/c0wrk/core/executor"`): an alias-only path swap — the natural qualifier `executor` is unsafe there because test code holds local variables named `executor`.
- Inside the copied engine packages the executor import is aliased `agent`, preserving sp4rk's historical in-engine qualifier (the orchestration engine refers to `agent.LLMCaller` etc.); fl1nt/agent is not imported by those files, so the name is free.

### 3. Fork rules

- **Divergence is by design.** The copies are c0wrk's engine; changes land in c0wrk alone. sp4rk's engine remains for its external consumers and evolves independently. There is no mechanical sync obligation in either direction; a bug fix relevant to both is cross-posted by human judgement, like any inter-repo port.
- **fl1nt remains the shared floor.** Both engines consume `fl1nt/agent`'s types (Step, `LLMCaller`, `Events`, finish tool, sentinels), so the fork does not fork the type system. Engine changes that want to touch shared types still go to fl1nt first.
- **sp4rk is not modified by this decision.** The fork is a copy, not a move: sp4rk keeps its executor/conductor/router/reflector/orchestration packages and its `agent/fl1nt.go` bridge.
- The engine tests moved with the code and now run in c0wrk's suite (adapted only where the new package boundaries required it: the subagent tests carry a duplicated mock-helper set, and one exported `Log` seam).
- **`go.mod`: sp4rk is dropped as a dependency** — after this fork (and the parallel embedding move) no c0wrk file imports it. The gitignored development `go.work` may still list sp4rk for cross-repo cycles that don't involve c0wrk's module graph.

## Consequences

Positive:

- Engine iteration rides the app's own cadence — no publish/bump window for executor, conductor, router, reflector or delegation changes.
- One documentation home per behavior: the c0wrk domain specs become canonical, the sp4rk spec links become historical origin notes.
- The adapter layer dies with the module boundary; wiring is direct and greppable.
- The engine tests enforce engine behavior inside the repo that changes it.

Negative (accepted):

- Code duplication across two repositories; the same bug can live in both.
- c0wrk-specific engine features (the ones listed in Context) are now permanent c0wrk assets and will never flow back as "contributions" — sp4rk's copy keeps whatever it already has.
- Reviewers must know which repo's engine they are reading; the `sdkagent`/`agent` qualifiers now denote c0wrk packages.

## Alternatives Considered

- **Keep consuming the published sp4rk engine.** Rejected: the ADR-031 release window was the bottleneck being removed; nothing else in this decision is unachievable under it, but everything is slower.
- **Move the engine down into fl1nt.** Rejected: ADR-141's own boundary rule — a package that needs a router, a tool registry or an executor loop is engine material, not leaf material. fl1nt stays the floor, not the middle.
- **Delete the engine from sp4rk and make c0wrk the only home.** Rejected: sp4rk's mission is a framework for external consumers; its engine stays published. This fork copies; it does not take.
- **Re-export the forked packages from sp4rk (shared root).** Rejected: re-creates exactly the versioned-seam problem the fork removes, with an extra repository in the loop.

Related: [ADR-141](./141-fl1nt-extraction.md) (the primitives floor both engines stand on), [ADR-031](./031-gowork-repo-root.md) (the cycle this fork retires for the engine), [ADR-008](./008-backend-sp4rk-direct-import.md) (no re-export layers — honored by wiring imports directly at the forked packages).

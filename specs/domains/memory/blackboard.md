# Blackboard

## Role

c0wrk persists and restores task state — plan, step results, reflections, facts, and attachments — across sessions on top of the engine’s `Blackboard` abstraction. `core/conductor` owns the interface, the in-memory `MapBlackboard`, and the step-output, fact, final-result, and attachment store adapters; the backend adds SQLite-backed persistence and restore.

## Key Files

- `backend/session/persistent_blackboard.go` — `PersistentBlackboard` (wraps the forked `core/conductor` `MapBlackboard` + SQLite store; auto-saves on writes, supports restore)
- `core/persistent_blackboard.go` — `PersistableBlackboard` interface + `TaskPersistence` store interface (persistence contract types the orchestrator uses for BB restoration)
- `core/orchestrator.go` / `core/orchestrator_handle.go` — Blackboard lifecycle: create per first message, restore for continuations (`opts.TaskID != ""`)

- `core/conductor/interfaces.go` and `core/conductor/blackboard.go` — `Blackboard` and its in-memory `MapBlackboard` implementation
- `core/conductor/stepoutput_adapter.go`, `core/conductor/factstore_adapter.go`, `core/conductor/finalresult_adapter.go`, `core/conductor/attachmentstore_adapter.go` — engine-side store adapters

## c0wrk Persistence & Restore

### PersistentBlackboard

Wraps the engine (`core/conductor`) `MapBlackboard` with SQLite persistence:

- Non-finalizing write methods are serialized through a single background worker goroutine (`persistSafe`, with a timeout and per-op panic recovery): `SetOriginalRequest`, `SetPlan`, `SetStepResult`, `AddReflection`, `StoreFact`, `AddAttachment`, `RemoveAttachment`, `SetRouting`, `ReactivateTask`
- Finalizing writes (`CompleteTask`, `FailTask`, `CancelTask`) run synchronously (`persistSynchronously`) so the status change is guaranteed persisted before the method returns; they also shut down the background worker. Writes that arrive AFTER the worker was shut down (an async delegation or background task storing findings once the task already settled) are not dropped: `persistSafe` waits for the worker to drain (bounded by the persistence timeout) and runs the write synchronously on the caller, so it still lands and still notifies the panel
- `PauseTask` also writes synchronously (`persistSynchronously`) and keeps the worker alive — a paused task is still live and may still write (e.g. a final trajectory flush)
- `SetFinalResult` does NOT persist — it only sets the in-memory value; the final result is persisted to the `final_output` column later by `CompleteTask`
- Supports `RestoreBlackboard()` for task resumption — recreates the full in-memory state from SQLite
- Tracks task lifecycle: `ReactivateTask()`, `CompleteTask()`, `FailTask()`, `CancelTask()`, `PauseTask()`
- Emits warnings via `Emitter` if persistence fails (non-fatal)

### Restore Flow

```
HandleMessage(ctx, message, opts)
│
├─ opts.TaskID == "" → create new Blackboard via bbFactory (fresh PersistentBlackboard)
└─ opts.TaskID != "" → restore Blackboard from persistence
   ├─ RestoreBlackboard() → in-memory MapBlackboard populated from SQLite
   ├─ existing routing decision reused (continuation fast-path; see ../orchestration/router.md)
   └─ ReactivateTask() → mark task in_progress at the continuation's commit
      point (after routing succeeded, or the goal loop was entered), so a
      continuation that fails before execution keeps its prior status
```

### Persistence Contract (core)

`core/persistent_blackboard.go` defines the contract types the orchestrator relies on for restoration:

- `PersistableBlackboard` — the persistence-capable Blackboard interface
- `TaskPersistence` — the store interface (SQLite-backed) for task lifecycle + blackboard state (including `PersistAttachments`, `SaveTrajectory`/`LoadTrajectory`, and `PersistGoalState`/`LoadGoalState` for goal-mode state)
- `BlackboardRestoreFunc` — the restore seam injected into the orchestrator at build time; its fresh-task sibling `BlackboardFactory` is declared in `core/orchestrator.go`

### Goal State (goal mode)

A task running in goal mode carries a `goal.GoalState` (condition, verify clause, verification mode, turn-only budget, turn count, lifecycle status, last verdict, last error, and the independent-verifier markers). It is persisted separately from the trajectory so a paused/active goal survives app restart and resumes into the loop:

- `PersistGoalState(taskID, gs)` / `LoadGoalState(taskID)` — added to `TaskPersistence`. The goal state is persisted separately from the blackboard and restored SEPARATELY from `RestoreBlackboard`: the resume path loads it via `adapter.LoadGoalState(taskID)` and passes it to `Orchestrator.Resume`. The blackboard itself carries no goal state (`MapBlackboard` has no goal concept). `nil` for non-goal tasks.
- Persistence is **best-effort**: a missing store/task ID is a no-op, and a persistence failure is logged but never propagates — losing the checkpoint degrades only resumability, not the current run.
- `Orchestrator.Resume` checks `goalState != nil && !goalState.Status.IsTerminal()` and re-enters the goal loop (`resumeGoalLoop`) with the prior trajectory seeded; terminal goals fall through to the normal resume path.

See [../goal-mode.md](../goal-mode.md) for the full goal-mode lifecycle.

## c0wrk Usage of Blackboard State

c0wrk exposes Blackboard state to the agent through built-in tools — fl1nt builtins (`github.com/v0lka/fl1nt/tools/builtins`) registered by `core/tools/builtin_registration.go` (`RegisterBuiltinTools`), each backed by a c0wrk store adapter (`core/conductor`):

| Tool | Backing adapter (`core/conductor`) | Purpose |
| ---- | ----------------------- | ------- |
| `store_fact` / `search_facts` | `FactStore` | Inter-step/inter-delegation fact memory |
| `read_step_output` / `list_step_outputs` | `StepOutputStore` | Read completed delegation outputs |
| `read_final_result` | `FinalResultStore` | Recover a prior task's outcome (e.g. after restart, or when too large to inject verbatim) |
| `read_attachment` | `AttachmentStore` | Read the markdown content of a user-attached file by ID |

### Fact Memory

Facts are the primary inter-step communication mechanism. A researcher delegation discovers an insight and calls `store_fact`; a dependent coder delegation calls `search_facts` to retrieve it. Facts accumulate monotonically (no deletion during a task).

### Final Result

The final result is set via `SetFinalResult(output)` after the Conductor finishes, then persisted to the `tasks.final_output` column by `CompleteTask` (called separately from `SetFinalResult`). For inline tasks (no delegations), the final result is the only blackboard state besides the plan and facts.

### Attachments

**Document** attachments are user-attached files converted to markdown and made available to the agent as read-only context. The lifecycle has two phases:

1. **Pending** (session-owned, not yet on the blackboard): staged by `Manager.AttachFiles` (see [../session-lifecycle.md](../session-lifecycle.md)) on `Session.pendingAttachments` as the user picks files. Pending attachments are metadata-only in the UI (the converted markdown never leaves the backend). Removing or sending the message clears the pending list.
2. **Committed** (blackboard-owned): on `SendMessage` the session manager snapshots `pendingAttachments`, clears them, and passes them via `HandleOptions.PendingAttachments`. `Orchestrator.setupBlackboard` flushes them into the blackboard (`bb.AddAttachment`) in both the fresh and restored paths, so they are available to the task and persisted alongside the rest of the blackboard state.

**Image** attachments (png/jpg/jpeg/gif/webp) are a separate kind: they are staged on `Session.pendingImageAttachments`, passed to the LLM as image content blocks via `HandleOptions.PendingImages`, and **do not flow through the blackboard** (the blackboard is markdown/text-only). See [../session-lifecycle.md](../session-lifecycle.md) for the image attach/restore lifecycle.

The Conductor's task message is augmented with an "Attached files" section listing attachment IDs (`Orchestrator.augmentWithAttachments`) so the model knows which files are available and can request their content via the `read_attachment` tool. Only the Conductor sees this section — the router and conversation history keep the clean message, so prior turns don't accumulate repeated attachment listings. On continuation turns the restored blackboard already carries all session attachments, so every turn sees the full current set.

Committed attachments survive app restart: `PersistentBlackboard.AddAttachment` / `RemoveAttachment` persist the full list via `TaskPersistence.PersistAttachments`, and `RestoreBlackboard` rehydrates them from `TaskState.Attachments`.

## Error Handling

- Persistence failure → logged + emitted as service warning, execution continues
- Missing step result for a dependency → empty context (not an error)
- Fact search with no matches → empty slice returned

## Invariants

- A Blackboard is created once per task (first message) and restored for continuations; it is never shared across tasks
- All Blackboard methods are safe for concurrent use (the engine `MapBlackboard` uses `sync.RWMutex`)
- Step results use replace semantics: writing a step ID that already has a result overwrites it (summary regenerated, trajectory replaced), and persistence upserts in lockstep (`SaveTaskStep` → `INSERT OR REPLACE INTO task_steps`). Re-execution paths — retry after failure, resume from a paused checkpoint or restart, re-run plan waves — rely on the latest execution's result winning
- Facts accumulate monotonically (no deletion during a task)
- Non-finalizing writes are serialized through a single background worker goroutine (with timeout + panic recovery); finalizing writes (`CompleteTask`/`FailTask`/`CancelTask`) run synchronously so the status change is persisted before returning, then stop the worker, and `PauseTask` writes synchronously while keeping the worker running. A write that arrives after the terminal finalizer already stopped the worker waits for it to drain and then runs synchronously on the caller (serialized by a dedicated mutex) — it is never silently dropped, even though the worker is gone
- The worker's enqueue is lossless: when the channel buffer is full, `persistSafe` waits for queue space (bounded by the persistence timeout) instead of dropping the write, and a write landing after the worker was shut down falls back to synchronous persistence — a dropped fact/step write has no later re-flush, so it would stay missing from the database (and the Blackboard panel) until the next full-list rewrite
- `blackboard_updated` change notifications fire only after the write has landed in SQLite (gated on persistence success): the frontend panel refetches the database, so announcing un-persisted state would fetch state without the just-stored fact right after `store_fact` reported success
- `RestoreBlackboard` recreates the full in-memory state from SQLite
- Attachments are staged as pending on the session and flushed into the blackboard exactly once on the next `SendMessage` (the pending list is cleared after the snapshot)
- `GoalState` persistence is best-effort: a missing store/task ID is a no-op and a failure is logged but never propagates (degrades only resumability); a non-terminal restored goal re-enters the goal loop on `Resume`

## Related Specs

- [README.md](README.md) — memory overview
- [../orchestration/conductor.md](../orchestration/conductor.md) — how the Conductor reads blackboard state
- [../orchestration/delegation.md](../orchestration/delegation.md) — how `delegate` writes subagent results
- [../goal-mode.md](../goal-mode.md) — goal-mode state persistence and resume
- [../../architecture/data-flow.md](../../architecture/data-flow.md) — blackboard flow diagram

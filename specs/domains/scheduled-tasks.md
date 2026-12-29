# Scheduled Tasks

## Purpose

A scheduled task stores a project-scoped message for one or more future sends, in either CODE or No Project (CHAT). While the desktop app runs, the scheduler dispatches due messages through the ordinary session API. The task's history describes **dispatch attempts**; the linked sessions own execution progress and results.

## Key Files

- `backend/session/persistence.go` - SQLite session schema and `SessionInfo` snapshots.
- `backend/session/persistence_scheduled.go` - task store, due query, run ledger, session lookup and marker migrations.
- `backend/frontend_api_scheduled.go` - authoring RPCs, validation, attachment freeze and public DTOs.
- `backend/frontend_api_unschedule.go` - prepare an ordinary draft without deleting the task.
- `backend/scheduledtasks/params.go` - durable send parameters and workspace choice.
- `backend/scheduledtasks/recurrence.go` - local calendar validation and advancement.
- `backend/scheduledtasks/manager.go` - ticker, target selection, dispatch and bookkeeping.
- `backend/scheduledtasks_bridge.go` - adapter to `FrontendAPI`, lifecycle helpers and event emission.
- `desktop/startup.go` - scheduler start and bounded shutdown join.
- `frontend/src/components/chat/ScheduleTaskDialog.tsx` - schedule authoring.
- `frontend/src/hooks/useChatInputController.ts` - route armed submissions to save and snapshot the origin session.
- `frontend/src/stores/scheduledStore.ts` - list refresh, selection and on-demand history.
- `frontend/src/components/chat/ScheduledTaskPanel.tsx` - selected task, summary and links to sessions.
- `frontend/src/hooks/useScheduledTaskController.ts` - edit the selected task or restore it as an unsent draft.

## Core Types

`session.ScheduledTaskStore` treats `Recurrence` and `Params` as opaque JSON. The scheduler decodes them as `scheduledtasks.Recurrence` and `scheduledtasks.FrozenSend`. The store types below omit JSON tags.

```go
type ScheduledTask struct {
    ID, ProjectID, Name, MessageText string
    NextRunAt *time.Time
    Recurrence json.RawMessage
    SingleSession bool
    Params json.RawMessage
    Pinned bool
    CreatedAt time.Time
    LastRunAt *time.Time
}

type ScheduledTaskRun struct {
    ID, TaskID, SessionID string
    StartedAt time.Time
    Status, Error string
}
```

```text
scheduled_tasks.id
    |<--- scheduled_task_runs.task_id    FK, ON DELETE CASCADE
    |<--- sessions.scheduled_task_id     historical ID, not a foreign key
          sessions.scheduled_task_recurring  kind at session creation

scheduled_task_runs.session_id --------> session if available (may be empty)
```

`NextRunAt` is the next due instant; nil parks the task. `LastRunAt` records the tick that attempted it. `ScheduledTaskRunSummary` groups counts by outcome and includes the newest attempt. A run can retain its session ID after the session disappears.

`SessionInfo` carries this provenance independently of the current task. With a nonempty `scheduled_task_id`, `scheduled_task_recurring` selects Repeat (true) or Clock (false or omitted). Session lists, including archived rows, the cross-project radar and the [tray](tray.md) use the session snapshot alone. A later schedule edit or deletion leaves the original kind intact.

## Flow

```text
Chat draft -> confirm schedule -> armed draft -> clock or Enter
Selected task -> isolated editor -------------> clock action
                                                     |
                                    CreateScheduledTask / UpdateScheduledTask
                                                     |
                                      validate -> freeze -> save
                                                     |
                                            scheduled:changed
                                                     |
                                 GetScheduledTasks(active project)
```

1. Confirming the dialog arms a schedule; it does not persist or send it. For an unnamed new draft, the dialog requests `SuggestScheduledTaskTitle(text, requestID)`. Editing the name or closing the dialog cancels the in-flight Go context via `CancelScheduledTaskTitle(requestID)`; the dialog also ignores late replies.
2. While armed, `useChatInputController` routes Enter and the clock to `handleScheduleSave`, bypassing immediate send and session creation. The first firing is an explicit future RFC3339 instant. Freeze text, skill/agent/MCP mentions, model and reasoning overrides. In CODE, prefer the bound managed-worktree branch (as an existing branch), otherwise the pending workspace choice. CHAT omits the workspace. Snapshot only the origin session's workdirs (path and description); project directories remain live.
3. Merge retained attachments, a read-only snapshot of the origin session's pending files and newly converted files by ID. Converted documents and image seeds live in `Params`; replay reads those seeds even if the original files disappear. The editor receives attachment metadata and retains items by ID. A failed file conversion is reported alongside the saved task.

The task list and each task's history report fetch failures separately, retaining previously loaded data. A project reset invalidates both kinds of in-flight reads. A failed history load is not an empty history.

**Remove schedule** on a new armed draft simply disarms it. In the selected task editor, `PrepareScheduledTaskDraft` creates a fresh ordinary session with the retained and new attachments and edited session workdirs. The controller verifies the files and edit context, installs the unsent text, attachment list and pending workspace, then calls `DeleteScheduledTask`. If still current, it selects that session in chat mode with the edited model and reasoning. Preparation failure leaves the task intact; a failed delete preserves the populated draft. Neither path sends a message.

```text
Start -> immediate Tick -> Tick every minute
            |
            v
  due rows across projects (next_run_at <= now), earliest first
            |
      parse recurrence --- invalid ---> record failed -> park
            |
      resolve target ----- busy dedicated session ---------> skipped
            |              lookup or creation error -------> failed
            v
  seed attachments -> try workdirs -> SendMessage -> dispatched / failed
            |
  record outcome -> advance / delete / park -> scheduled:changed
```

1. `Manager.Tick` processes due rows serially, rechecking each occurrence before dispatch to skip tasks deleted or rescheduled during catch-up. Stored instants and due comparisons use UTC; calendar advancement uses local time. Cancellation stops new dispatches but an in-flight attempt finishes its bounded bookkeeping. A dispatch panic counts as a failed attempt and does not stop later tasks or ticks.
2. By default, create a session named after the task with both provenance fields. With `single_session`, scan `ListSessionsByScheduledTask` in session-list order (pinned first, then effective activity descending). Pass over archived sessions and project mismatches, including CHAT sessions promoted into another project. Create a session if none qualifies. On the first eligible candidate, runtime `Active` or `Compacting`, or `HasUnfinishedTask` in either runtime or persisted state, yields `skipped` with the target ID and reason before staging. A busy candidate ends the search; a lookup error yields `failed`.
3. Decode the frozen send before creating a session. Reject archived projects before creation. For a fresh session with a workspace choice, resolve the Git workspace before inserting or announcing the session. A binding failure leaves no session marker; the next occurrence retries creation. The normal send gates run on the resolved target. Stage attachments with per-attempt IDs and roll back only those IDs on failure. Try each workdir through normal validation. A stale workdir produces a warning and the send continues. The adapter sends a plain message with goal, E2S and review modes off. Parameter decoding, seeding or send errors yield `failed`; acceptance yields `dispatched`.
4. Record the attempt using the tick time. For a recurrence, advance from the due instant to the first occurrence **strictly after** that time, even on failure or skip. For example, reopening Wednesday at noon with a daily 09:00 task due Monday produces one attempt and schedules Thursday 09:00. An invalid rule parks with a failed attempt; an advancement error parks after the recorded outcome. A new future time on update reactivates a parked task.
5. A one-shot ends after its single attempt, including a failure or skip. Deleting the task cascades to its ledger only. Created sessions retain both historical fields. Both deletion paths remove the task's image directory best-effort. Authoring reconciles these copies only after a successful save. Renames change only the name; edits never recreate a deleted task or overwrite run history. The engine advances, parks or deletes a task only if its scheduled instant still matches the attempted occurrence.

Store errors are logged. Session persistence, dispatch, run insertion and schedule updates are separate operations: an accepted send can lack a ledger entry, and an unsuccessful schedule write can leave a row due on another tick.

## Invariants

- A task retains its project identity across edits. Pinning affects list order only.
- Each due row receives at most one dispatch attempt per tick, including startup catch-up.
- An active or compacting dedicated session, or one with unfinished work, consumes the occurrence as `skipped` and keeps its current work intact.
- Every scheduled send uses the ordinary `SendMessage` gates and applies a workspace choice only to a newly created session.
- Run status describes dispatch. The session remains authoritative for execution status.
- A successful recurring advance places `next_run_at` strictly after the tick time. A parked row has `next_run_at = NULL`.
- Task deletion preserves spawned sessions and their provenance.

## Configuration

The schedule lives on the task. `config.yaml` has no scheduler-specific keys. The desktop uses `time.Local`, a one-minute tick, a 15-second store operation timeout and a 10-second shutdown join budget.

| Task setting | Meaning |
| --- | --- |
| Absent recurrence or empty `kind` | One-shot at `next_run_at` (default). |
| `interval` | Recurring rules only: integer `1..365` (omitted means `1`). Step in calendar days, weeks or months, according to `kind`. |
| `daily` | Local `time` (`HH:MM`, 24-hour clock). |
| `weekly` | Local `time` and at least one weekday, Sunday `0` through Saturday `6` on the wire. Active weeks start on Monday. Use all remaining selected days in the current week before advancing by `interval` weeks from that Monday. |
| `monthly` | Local `time` and `day_of_month` in `1..31`, clamped to each month's last day. |
| `single_session` | `false` creates a session per firing; `true` reuses a dedicated session. The dialog offers reuse for recurring tasks. |

`NextAfter` first checks for a later match in the current calendar period, then steps by `interval`. For example, every two weeks on Friday and Sunday fires on Sunday after Friday, then skips the intervening Monday–Sunday week. Calendar calculations rebuild the local wall time with `time.Date` across offset changes, including its normalization of DST gaps. `Advance` bounds the walk to 100,000 steps.

## Extension Points

- For a new cadence, extend `Recurrence.Validate` and `NextAfter`, the RPC DTO and guards, and the draft helpers and dialog together. Exercise month ends, DST and missed intervals in `backend/scheduledtasks/recurrence_test.go`.
- For a new send option, define a backward-compatible zero value in `FrozenSend`, round-trip it through save and edit, then forward it through `SendRequest` and the adapter. Test fresh and reused targets in `backend/scheduledtasks/manager_test.go`.
- A new outcome requires changes to the SQLite status constraint, summary aggregation, RPC types, frontend guards and history display together.

## Related Specs

- [ADR-178](../decisions/178-scheduled-tasks.md) - persistence, snapshot and dispatch trade-offs.
- [Desktop and frontend](../contracts/desktop-frontend.md#scheduled-tasks) - Scheduled Tasks RPC inputs, outputs and editor behavior.
- [Global events](../contracts/event-catalog.md#global-events) - `scheduled:changed` invalidation.
- [Session lifecycle](session-lifecycle.md) - ordinary sends and unfinished work.
- [Session worktrees](session-worktrees.md) - workspace binding on the first send.

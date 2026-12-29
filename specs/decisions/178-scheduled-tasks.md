# ADR-178: Persist scheduled sends independently of sessions

## Status

Accepted

## Context

A user can schedule a message today, close the app and reopen it after several occurrences. The original draft, attachment staging and active project may all have changed. The user may want an independent conversation for each run or one continuous conversation. A scheduled message sent into unfinished work could be interpreted as input to that work.

## Decision

**Store the intent separately from execution.** Keep one project-scoped `scheduled_tasks` row in the session SQLite database with the message, JSON parameters and recurrence, next and last firing times, reuse policy, name and pin. Stamp each session at creation with `scheduled_task_id` and `scheduled_task_recurring`. These historical fields on `SessionInfo` let lists, radar and tray show the original kind without looking up a task. Deleting a task cascades to its `scheduled_task_runs` ledger, preserving sessions and both fields.

**Freeze send arguments at save time.** Persist the user's text, resolved mention lists, model and reasoning overrides, bound managed branch or pending CODE workspace choice, session workdirs, converted attachments and processed image seeds. Project directories stay live. Copy pending attachments from the origin session without consuming them. Edits replace the snapshot and retain attachments by ID. Replay the stored data through the usual session staging and `SendMessage` path; the snapshot captures choices, not permissions or a copy of the workspace. Apply the workspace choice only at a fresh session's first binding.

**Separate save, send and removal.** Confirm arms the schedule; Enter and the clock save it without sending. Cancel an outstanding title suggestion by request ID when the name changes or the dialog closes, and discard late replies. Removing a new schedule disarms it. For a saved task, prepare a fresh ordinary session and install the edited draft before deleting the task. Keeping these steps separate preserves the draft if deletion fails.

**Dispatch once per due row per tick.** Run immediately at desktop startup and then every minute. Process due rows serially, earliest first, and let accepted sessions execute asynchronously. Record `dispatched`, `failed` or `skipped` at the dispatch boundary. Consume a one-shot after one attempt. For a recurring task, collapse missed occurrences into that attempt and advance the local calendar rule past the tick time, including on failure or skip. Use an interval of `1..365` calendar units (default `1`); a weekly rule uses all selected days within each active Monday-based week. Park an invalid or unadvanceable rule by clearing its next firing.

**Respect unfinished work.** Default to a fresh session per occurrence. In single-session mode take the first marked session in session-list order that is unarchived and still in the task’s project, passing over promoted CHAT sessions. Create one if none qualifies. If the chosen session is active, compacting or has unfinished work (runtime or persisted), record a skip against it before staging anything rather than seeking a different target. The next opportunity is the next scheduled occurrence.

## Consequences

- Restarts preserve the send and its inputs. Session lists contain real conversations, and normal send-time validation and tool policies still apply.
- Catch-up bounds dispatch volume by due tasks. Missed intervals and busy-session skips are consumed, so this is unsuitable for jobs that require every interval to execute.
- The ledger measures acceptance, not eventual completion. Deleting a one-shot also deletes its attempt row; any created session and application logs are the remaining evidence.
- Frozen content costs storage. Workdirs and provider availability can change between authoring and dispatch.
- Dispatch and bookkeeping are separate operations. A crash or write failure after acceptance may leave a due row eligible again. This design offers no exactly-once delivery guarantee.

## Alternatives Considered

- **Draft session per schedule.** This would create visible conversations before any send, tie task editing and deletion to session lifecycle, and still require separate state for recurring fresh sessions.
- **Task-keyed in-memory staging.** A second staging map would lose pending content on restart and duplicate the session staging lifecycle. Persisting self-contained seeds allows each firing to use the ordinary send path.
- **N-fold catch-up.** Dispatching every missed occurrence after downtime would replay stale work in a burst, multiply model and tool costs, and compete for the same dedicated session.

## Related

- [Scheduled tasks](../domains/scheduled-tasks.md) - data flow, lifecycle and invariants.
- [Scheduled Tasks RPCs](../contracts/desktop-frontend.md#scheduled-tasks) - authoring, cancellation and draft restoration.
- [Session lifecycle](../domains/session-lifecycle.md) - execution ownership after dispatch.
- [Session worktrees](../domains/session-worktrees.md) - first-send binding.

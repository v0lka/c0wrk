# ADR-156: Answer presentation — manual-only trigger, per-answer identity, viewer-only surface

## Status

Accepted — amends [ADR-154](154-answer-presentation.md).

## Context

ADR-154 shipped the answer presenter with a hybrid trigger (a deterministic pre-gate plus an
automatic fail-open pass on task completion), a single presentation row per `(session, task)`,
and an inline Original / Formatted toggle inside the final assistant message. Three problems
surfaced in use:

1. **The chat was carrying a second reading surface.** The inline toggle, category chips and
   sandboxed iframe competed with the original answer and added controls the user did not want
   there. The artifact belongs in the File Viewer, not inside the message.
2. **A continuation collapsed answers together.** A session's follow-up messages reuse one
   task row (`ReactivateTask` + `CompleteTask` overwrite `final_output`), so a second final
   answer replaced the first one's presentation row and asked the formatter for the latest
   output only. Older final answers could neither be formatted nor reopened.
3. **Artifact text rendered larger than the UI.** The wrapper applied its own `zoom` from the
   `?zoom=` query parameter on top of the app-wide CSS `zoom` on `<html>`. Both Blink and
   WebKit already propagate the parent zoom into the iframe (the child frame's
   `devicePixelRatio` becomes `baseDPR × zoom` — measured 1.25 in Chrome and 2.5 on a Retina
   WKWebView at 125%), so the in-frame bootstrap double-applied the UI scale.

## Decision

**D1 — manual-only.** The automatic post-finish pass and the free pre-gate heuristic are
removed (`answer_presentation.min_chars` goes with them). A presentation runs only on the
user's explicit Format / Reformat action. The finish hook no longer touches the presentation
subsystem.

**D2 — the final answer is the unit.** Each task completion mints a durable `answer_id` (UUID)
and emits it on `task_complete`. The event persister stores it on the final assistant row
(`session_messages.answer_id`, and stamps it onto the already-streamed row through an ordered
annotation write in the dedup path); the `answer_presentation` notification event itself is
transient and never persisted as a chat row. `answer_presentations` is keyed by
`(session_id, answer_id)`; a pre-keying table is rebuilt (presentations are regenerable
derivatives). A **one-shot startup migration** (`persistence_answer_backfill.go`, marker
`answer_id_backfill_v1` in `session_migrations`) backfills `answer_id` onto every historical
turn's final assistant row — the last assistant row before the next user message, or before
the end of the session — so rows persisted before this change expose the controls too. The
manual pass reads the answer text from the persisted answer row — the renderer never supplies
the content — and the artifact route serves `/c0wrk-artifact/<answer_id>`.

**D3 — the chat renders no formatted HTML.** The final answer card keeps only the original
markdown plus its controls:

- no presentation row (or a declined one) → a single **Format** button;
- a generated row → **Reformat** and **View** (with icons).

The category chips, the Original / Formatted toggle and the in-chat hide action are removed.
Format persists the HTML and opens the answer's `c0wrk:answer:<answer_id>` tab in the File
Viewer; View reopens it. Reformat replaces the answer's own row (an open tab reloads). The
File Viewer tab is the only surface that renders the sandboxed iframe.

**D4 — Save HTML.** The artifact chrome in the viewer gains a **Save HTML** action:
`SaveAnswerArtifactHTML(answerID, themeID)` composes the same standalone document the route
serves (wrapper + fragment + active theme) and writes it through the native save dialog as
`.html`.

**D5 — no in-frame zoom.** The wrapper's zoom bootstrap and the `?zoom=` parameter are removed.
The app-level CSS zoom propagates into the iframe on both engines, so the artifact renders at
the same size as the UI chrome at every scale. The document root stays pinned at 14px with the
app's prose-sm scale, drift-pinned by `TestArtifactRootFontSizeMatchesFrontend`.

## Consequences

- The persisted answer id survives restarts (history rows expose `answer_id`), so every final
  answer keeps its Format / Reformat + View controls and its own artifact after a reload. The
  one-shot backfill gives pre-existing sessions the same controls; a session's continuations
  each own their turn's final answer id.
- The `answer_presentation` event is a refetch notification only; persisting it would add a
  dead `event_unknown` chat row.
- `GetAnswerPresentations(sessionId)` returns the session's rows newest-first; the store keys
  them by `answer_id` and each card reads its own row / generating flag / error.
- The containment model of ADR-154 is unchanged: opaque-origin sandbox, no-egress CSP, byte
  cap + URL lint, closed postMessage set. The only iframe remains the artifact frame.
- `answer_presentation.min_chars` is gone; a config carrying it is ignored at load. The
  `answer_present` service-model key of ADR-131 is unchanged.

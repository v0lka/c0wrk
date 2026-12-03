# ADR-140: Session Export/Import (Experimental)

## Status

Accepted

## Context

Session data lives entirely on one machine: SQLite rows (`sessions`, `session_messages`, `tasks` plus the `task_*` family, `terminal_commands`, `session_work_directories`, `session_bookmarks`, `prompt_suggestions`, and the review store's `review_state`/`review_comments`) and per-session disk artifacts (the images store under `~/.c0wrk/projects/<projectID>/<sessionID>/images/` holding processed attachment images, agent-read images and externalized step images, plus DEBUG-mode LLM dumps). There is no way to move a session to another machine (workstation switch, new laptop) or to snapshot one as a transferable debugging artifact.

The in-machine precedent — `SessionStore.ForkSession` ([domains/session-lifecycle.md](../domains/session-lifecycle.md#session-forking)) — already answers "what is a session's full content set", but it assumes the same database, the same project row, the same workspace paths, and refuses unfinished tasks. A cross-machine transfer needs its own answers for identity, workspace binding, and unfinished state — and the archive it travels in is untrusted input arriving from outside the machine (USB stick, chat file, download).

## Decision

Session export/import ships as an **experimental** feature behind the all-or-nothing `experimental.enabled` gate: the frontend surfaces are hidden while the gate is off, and the backend RPCs additionally refuse fail-closed when the gate is off. Ten decisions:

### 1. Archive scope = fork parity + opt-in extras

The default snapshot copies exactly the table set `ForkSession` copies — `session_messages`, `tasks` (+ `task_steps`, `task_facts`, `task_attachments`, `task_trajectory`, `task_goal_state`, `task_e2s_state`, `task_delegations`, `task_mcp_mentions`), `session_work_directories`, and the review clone (`review_state`, `review_comments`) — plus the session's on-disk `images/` store behind an opt-in checkbox, **on by default** (without it every externalized image reference degrades to a placeholder). `terminal_commands`, `session_bookmarks`, `prompt_suggestions`, and the LLM dumps directory are each behind their own opt-in checkbox, off by default (dumps are a debugging transfer; they exist only under DEBUG and copy verbatim). The v1.1 archive adds four mirrored subtrees behind their own checkboxes: the session scratch directory (`temp/`) and the session log (`logs/`) are machine-local debugging artifacts, **off by default**; the orchestrator's plan dumps (`plans/`) are continuation-relevant, **on by default**. The isolated per-session workspace (`workspace/`, **on by default**) exists only on the CHAT surface — a CODE session's workspace IS the real project tree and is never mirrored, so the option is a CODE-source no-op (the CODE export dialog hides the checkbox and the payload carries the flag forced off). Every subtree mirrors byte-for-byte (compressed log/dump artifacts are never re-encoded) and, when selected, its mirrored file count lands in the manifest. `task_units` is never exported — it is the runtime recovery ledger, excluded by fork for the same reason.

### 2. Format = plain ZIP

One `.zip` archive: `manifest.json` (schema version + forward-compatible minor schema version, app version, exported-at timestamp, source project name, session metadata, per-table row counts and per-subtree file counts, options used) + one JSON/JSONL file per table + optional mirrored subtrees — `images/`, `dumps/`, and the §1 extras `temp/`, `plans/`, `logs/` and CHAT-only `workspace/` — mirrored byte-for-byte (dump `.zst` files are never recompressed). No custom extension, no tar.zst — the archive must open in the target machine's default OS archiver for inspection and rescue.

### 3. Unfinished tasks export

Unlike fork, export is allowed for any session regardless of task status. At import, an `in_progress` task normalizes to `paused` (resumable through the ordinary resume flow once the target machine has provider configuration); `failed` stays `failed` (resume-after-failure is a supported flow); terminal `completed` is untouched. The fork guard exists to avoid duplicating a half-completed execution inside one database — an archive has no such duplication problem, and export doubles as backup/migration.

### 4. Import mints fresh identity

The session and every task get fresh UUIDs at import; `created_at`/`last_active_at` are preserved; re-importing the same archive produces a second independent copy. Message tool-call correlation copies verbatim — fork already proves message metadata carries no task ids, since fork assigns fresh task ids without rewriting any message row.

### 5. Workspace binding rebinds to the target; a CHAT target keeps none

The imported session's `workspace_binding` is rewritten to `{kind: local, workspace_path: <target project workspace>}`; a source `managed_worktree` binding (a machine-local git worktree) degrades to the same local binding. A CHAT (`__no_project__`) source imports as a project-bound session — the session-promotion direction ([domains/session-lifecycle.md](../domains/session-lifecycle.md#session-promotion-chat--code-project)) already supports. The CHAT side is also a legal TARGET: a No Project session carries no workspace binding at all ([domains/session-worktrees.md](../domains/session-worktrees.md) — a local binding there fails closed in `NormalizeWorkspaceBinding`), so an import into `__no_project__` stores the empty binding (any source `local`/`managed_worktree` binding degrades to nil) and never persists a workspace path — the CHAT workspace is derived per-session (`~/.c0wrk/projects/__no_project__/<sessionID>/workspace/`). The store-direct import bypasses `Manager.CreateSession`, which is what eagerly creates a CHAT workspace, so the import RPC creates the directory itself (same real-directory discipline as `CreateSession`, `safeio.MkdirAllReal`) after the file restore and before the sessions-changed event makes the session visible — idempotent, because a selected `workspace/` subtree may already have restored into the same real directory (EEXIST on a real directory is tolerated, a swapped-in symlink is still refused); failure is fail-soft — the session row is already committed and the restore-time ensurer recreates the workspace on the next access.

Binding aside, workspace CONTENT moves under the §1 checkbox: a CHAT source's isolated workspace is exported (opt-in, on by default) and, on a CHAT target, restores into the fresh session's derived workspace — the files the agent created for the user travel with the session (CHAT→CHAT). Imported into a CODE target the same `workspace/` subtree is skipped — never materialized inside the real project tree — with a warning appended to the import result's aggregated warnings when the archive actually carried workspace entries (`HasSubtree`, so an empty selection never warns). This is a documented deviation from "nothing machine-local travels": the content travels, but only ever into a target-derived per-session workspace; no source path, binding or destination does.

### 6. Import target follows the invocation surface

From a CODE/project surface the target is an existing project, resolved once per picked archive in a fixed order — the project whose name matches the archive's source project name wins; when none matches, an import invoked on a project row preselects that clicked project (the caller's prefill), and a prefill-less entry point (the session-selector toolbar button) falls through to creating a project inline through the existing `CreateProject(name, "")` (internal workspace, name prefilled from the archive). The resolution runs exactly once per picked archive, so a projects-list refresh while the dialog is open cannot override a target the user already changed, and a project created inline survives a failed import attempt as the review phase's selected target — it is registered in the project list, so a retry imports into the same project instead of stacking empty same-named ones; closing the dialog discards the created-but-unimported-into reference like the rest of the dialog state. Switching the picker back to "Create new project…" after a failed attempt abandons that reference instead — the retry then creates under the name field's current value (the empty leftover from the failed attempt stays; it is empty and removable), because reusing the stale project while ignoring an edited name would silently import into a project the user just rejected. A failed inline create leaves no reference at all, so the retry simply re-creates. From the CHAT session list the target is fixed to No Project: the dialog runs in fixed-target mode — no project step at all (no picker, no inline create, and the name-match preselect can never override the caller's target), importing straight into `__no_project__` under the §5 no-binding rules.

### 7. UI entry points

Export: the session row's hover action — in the CODE session selector, and on every row (active and archived) of the flat CHAT session list. Import: the CODE selector's toolbar button, the project row's hover action, and a header button in the CHAT session list whose dialog is fixed to the No Project target (§6). All surfaces are gated on `experimental.enabled`.

### 8. The archive is untrusted input

Import extraction carries the traversal / escaping-symlink / oversized-over-total entry guards of the existing archive consumers (the embedded-LLM install extraction and the self-update pipeline); entry paths are validated through the centralized path API (`pathutil.IsWithinPath`, `config.SessionImagesDir`), never inline prefix checks. Manifest validation is fail-closed: an unknown major `schema_version` refuses the import; a higher minor version warns. Image entries copy no-follow and are never decoded at import time — they render through the existing bounded decoder only when the imported session is viewed. Mirrored-subtree files STREAM in bounded chunks on both sides — the write side opens each source no-follow and copies it into its zip entry through a limit reader, the read side copies each entry straight to its destination file — so a mirrored file is never buffered whole and peak memory stays chunk-sized; the explicit `MaxMirrorFileSize` per-file cap (write and read) keeps the archive able to carry only what it can restore, and a cap breach fails the write / skips the entry as before. Import never executes archive content (SECURITY.md ASI05), and imported chat content enters the model context through the existing untrusted-content wrapping (ASI06).

### 9. Export dialog native, RPCs synchronous

Export runs the native save dialog on `desktop.App` under the `SaveMessageAsMarkdown` contract shape (`savedialog.PickSaveDialogDir` default directory, overwrite guard, `""` on cancel) followed by one synchronous RPC that writes the archive; no progress events in v1. The chosen path resolves through `savedialog.ResolveZipWritePath` — the `.zip` normalization guarantee (`name.zip` kept verbatim, a bare name gains `.zip`), not the markdown `.md` guarantee the dialog originally reused via `ResolveWritePath`; that reuse was a bug — the markdown resolver would have normalized the archive name under the `.md` guarantee (a `name.zip` choice gaining `name.zip.md`, a bare name becoming `name.md`) — fixed by giving the archive save path its own zip resolver beside the markdown one, under the same normalization/overwrite discipline. The dialog-bearing methods live on `desktop.App` — outside the web-access reflection surface — while the path-taking backend methods (`InspectSessionArchive`, `ImportSessionArchive`) live on `backend.FrontendAPI`.

Implementation lands in `backend/sessionexport/` (snapshot, archive writer, guarded import with one-transaction store writes through the session and review stores) and `desktop/session_transfer.go` (dialog-bearing App methods).

### 10. Import is selective — the export `Options` mask applies again

The same `sessionexport.Options` structure travels a second time as the import mask (a third time counting the manifest's own copy, which seeds the import dialog's pre-checked state — the user then unchecks from there): the fork-parity core (messages, tasks + children, `work_dirs`, review) always imports and carries no checkbox; every optional part of §1 is individually deselectable. Unchecked optional tables (`terminal_commands`, `session_bookmarks`, `prompt_suggestions`) are dropped from the decoded snapshot BEFORE the transaction — the store writes exactly the slices it is handed, so a nil slice lands zero rows — and core tables are never filterable. Unchecked subtrees simply get no restore destination, and `RestoreFiles` skips any subtree without one, so nothing unchecked is ever written to disk; checked subtrees restore no-follow byte-for-byte as in §8. The workspace flag degrades per §5 against a CODE target (skip + warning). Forward compatibility rides the manifest's `schema_minor` (§2, §8): the §1 subtree mirrors and their manifest file counts are minor 1; older archives carry no minor (0) and open silently, a build that does not know an addition ignores it, and a minor NEWER than this build understands warns without refusing.

## Consequences

Positive:

- A session moves machines with its full continuation-relevant history: conversation, tasks, facts, trajectories, goal/E2S state, delegation specs, review buffers, and (opt-in) images and LLM dumps for debugging.
- Fork parity keeps the snapshot definition maintainable: the table set has one authoritative precedent, and a future `task_*` table extends fork and export together or explicitly.
- Fresh identity + target-side binding keep import side-effect-free on the target machine: no id collision, no machine-local path can break the imported session's chat continuation, and a No Project target persists no binding at all — its workspace is derived per-session. Nothing machine-local travels in either direction: the only content that moves is what the export options opted into (§1), and the CHAT workspace rides CHAT→CHAT into a target-derived workspace (§5).
- The ZIP + per-table JSON format is inspectable without c0wrk and forward-migratable through the manifest's schema version.
- Cross-machine import invoked on a project lands in that project by default — the caller prefill applies whenever the name match finds nothing — instead of demanding a fresh project per import, and a failed import is retryable without side-effect debt: one attempt creates at most one project, and no empty same-named projects accumulate.

Negative / accepted trade-offs:

- `ImportSessionArchive(path, projectID, selection)` takes an archive path argument and is reachable from the web-access reflection surface while the experimental gate is on; the operation only appends local data and executes nothing — accepted here rather than denylisted, and revisit-able if the sidecar surface grows. `InspectSessionArchive` shares the surface for the same reason: path-taking but read-only, it leaks only "is this path a valid session archive" — a low-value oracle the import dialog needs over the web surface too.
- Fork-copied but machine-dependent state travels with known-invalid references: `session_work_directories` rows and the original attachment absolute paths inside user-message metadata point at the source machine; they are inert metadata the user can delete.
- Exported LLM dumps are large compressed DEBUG artifacts; they are off by default and bounded by the archive size caps.
- Synchronous RPCs hold one Wails call open for the duration of a large export/import; v1 accepts this (bounded by DB read + zip write), progress events deferred.
- The import dialog owns one extra piece of state — the id of the project it created inline — that lives only for the dialog's lifetime; the backend import RPC is unchanged.

## Alternatives Considered

- **Custom `.c0wrksession` extension over the same ZIP.** Rejected for v1: file associations are a desktop-packaging topic, the extension adds no validation value, and plain `.zip` opens in any OS archiver when a user needs to inspect or rescue an archive on the target machine.
- **tar.zst.** Rejected: smaller and zstd is already used for session artifacts, but not openable by the default archivers on Windows/macOS — the primary failure mode for a cross-machine format.
- **Preserve source IDs, refuse on conflict.** Rejected: exact-identity import breaks on re-import and on any machine that has seen the session before; fresh identity with preserved timestamps keeps the historical fidelity without a conflict mode.
- **Refuse export with unfinished tasks (fork's guard).** Rejected: export doubles as backup/migration; requiring an idle session would block moving work in the middle of a long task, and the import-side normalization to `paused` makes the carried state safe.
- **Keep the source workspace binding.** Rejected: a `local`/`managed_worktree` binding naming the source machine's paths leaves the imported CODE session unrunnable; rebinding to the target project is the only shape that continues to work, and asking per import would add a dialog for a decision that has exactly one valid answer.
- **Raw SQLite restore (ship rows in a detached DB and ATTACH).** Rejected: schema drift between machines' `database.db` makes ATTACH-based copying fragile, and row-level JSON behind a validated manifest keeps the format inspectable and independently versioned.
- **Keep the import target rule prefill-free (drop the project-row prefill wiring).** Rejected: an import invoked on a project that silently ignores the clicked project reads as a bug to the user, and the same-name-must-recreate flow stacked an empty same-named project on every retry.
- **Confirm before reusing a project created by a failed attempt.** Rejected: reuse needs no question — the user already chose that name once, and the review phase shows the selected target before Import is pressed again.

## Related

- [domains/session-lifecycle.md](../domains/session-lifecycle.md) — session persistence, `SessionStore`, § Session Forking (the parity precedent), § Session Promotion, workspace binding
- [domains/session-worktrees.md](../domains/session-worktrees.md) — managed worktree bindings that import degrades to local
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the export/import RPC surface (registered with the implementation)
- [decisions/138-read-file-image-branch.md](./138-read-file-image-branch.md) — the images store layout and bounded image decode the import preserves
- SECURITY.md — ASI04/ASI05 rules and the archive-extraction guard precedent
- `backend/sessionexport/`, `desktop/session_transfer.go` — the implementation packages
- `frontend/src/components/layout/SessionImportDialog.tsx`, `frontend/src/components/layout/ProjectSelector.tsx` — the import dialog surfaces and the project-row prefill

# ADR-175: macOS privacy-scope escalation for recursive search

## Status

Accepted

## Context

On macOS the TCC privacy subsystem attributes a child process's file access
to the app that spawned it. The model-facing search tools shell out (`ripgrep`
runs the managed `rg`) or walk in-process (`glob`), so a single call rooted at
the home directory traverses every protected folder under it, and macOS shows
one "c0wrk-desktop.app requests access to files in your Desktop / Documents /
…" prompt per folder. One observed `ripgrep path=~` produced about 900 TCC
requests in 40 seconds (Desktop, Documents, Downloads, Photos, Calendar,
Contacts, app data under `~/Library`). A local build is re-signed on every
rebuild, so TCC forgets the previous answers and the storm returns.

The model rarely needs such a sweep — it is usually a guess at where a file
lives — but real tasks do need these folders, often implicitly ("process the
local downloads and the Dropbox inbox"). Cloud storage (Dropbox, Google Drive)
mounts under `~/Library/CloudStorage/` and raises the same prompts.

A first iteration refused such calls inside the wrapper's `Execute`. That runs
below the registry's whole policy funnel: in `standard` mode the out-of-root
`ripgrep path=~` had already escalated, the user approved the card, and the
refusal then discarded the approval; in silent mode it vetoed the operator's
`tool_confirm: allow`; in `assisted` mode the strict judge never saw the signal
and could not weigh a task that genuinely needs the folder.

## Decision

1. **Escalate, don't refuse.** `glob` and `ripgrep` are registered as c0wrk
   wrappers (`core/tools/privacy_scope.go`) that embed the fl1nt tools and
   override `Judge`, never `Execute`. When a call's walk root contains a
   protected location on darwin, the judge returns `Allow=false`, severity
   soft, host-local reason code `macos_privacy_scope`, with the contained
   folders and the narrowing advice in the reason. The existing autonomy
   funnel ([ADR-026](026-smart-approve-unified-funnel.md)) decides: a card in
   `standard` mode, the strict judge in `assisted`, the `silent_mode`
   sub-policies with the `autonomy_decision` audit unattended. No new
   configuration exists.
2. **Consent folders vs. trees.** `~/Desktop`, `~/Documents`, `~/Downloads`,
   `~/Pictures`, `~/Movies` and `~/Music` are consent folders: a root inside
   one, the folder itself included, raises nothing, because the call names the
   folder and the macOS prompt is the expected consent step. `~/Library` and
   `/Volumes` are trees that only hold protected children: their own root
   escalates, a root strictly below them (`~/Library/Logs`,
   `~/Library/CloudStorage/Dropbox`) raises nothing. Off darwin the list is
   empty and nothing changes.
3. **Same root as the walk.** The guard resolves `path` exactly as the inner
   tool does (`builtins.ResolvePath`, empty `path` = workspace) and never
   lexically cleans it, so a `symlink/..` spelling resolves the way the walk
   does. `glob` adds the pattern's literal prefix and is checked only when the
   rest of the pattern descends.
4. **Merge with the inner judge.** An inner `Deny` (the `.aiignore` boundary,
   [ADR-162](162-aiignore-access-boundary-and-lazy-ignore-resolution.md)) and
   an inner hard escalation keep their verdict and code; otherwise the privacy
   escalation replaces the inner soft outcome and carries its text.
5. **Non-canonical.** `macos_privacy_scope` is a scope question, not a fired
   control, so it is outside the canonical hard set and a strict judge may
   clear it.
6. **Tell the model up front.** On darwin both tools carry a description with
   a `macOS:` line, so the model narrows `path` before spending a call; off
   darwin the description is fl1nt's byte for byte.
7. **Non-goals.** The shell tools (`find ~` through `bash_exec`), MCP search
   tools and external-runtime subagents (Claude Code, ACP) walk outside this
   signal. The model-profile compact descriptions do not carry the `macOS:`
   line. The app bundle's usage-description strings, which shape the macOS
   prompt text, are a separate change.

## Consequences

- An incidental sweep from `~` costs one c0wrk card (or one strict-judge call)
  instead of a storm of system prompts; an approved sweep still runs and still
  triggers the macOS prompts, now as an informed choice.
- Tasks that need a protected folder keep working: a narrowed `path` raises
  nothing, and the reason text tells the model how to narrow.
- In silent mode with `tool_confirm: allow`, a wide sweep runs unattended and
  the macOS prompts appear; that is the operator's chosen posture.
- The darwin descriptions restate fl1nt's text and can drift from it; a test
  pins that they mention every input of the tool's schema, the rubric labels
  and the 1200-byte guard.
- A second host-local reason code exists beside `managed_worktree_traversal`;
  it is documented in the security model and pinned by the classification
  test.

## Alternatives Considered

- **Refuse in `Execute` (the first iteration).** Overrides an explicit user
  approval and the silent-mode policy, and hides the signal from the strict
  judge. Rejected.
- **Refuse behind a config flag.** Adds a knob that duplicates
  `security.groups` and the autonomy posture, and keeps the override problem in
  every mode. Rejected.
- **Judge `Deny`.** fl1nt reserves `Deny` for the `.aiignore` access boundary;
  it never enters a confirmation flow, so the user could not override it.
  Rejected.
- **Exclude the protected folders and search the rest.** Needs exclusion
  support in fl1nt's `rg` invocation and `glob` walk, silently drops results a
  task may need, and still gives the user no say. Rejected for now.
- **Append the hint to fl1nt's description.** Both fl1nt descriptions already
  sit near the 1200-byte guard, so an appended line exceeds it. Rejected in
  favor of a restated darwin text.
- **Put the hint in the system prompt.** Costs context on every turn whether
  or not the tools are used. Rejected.

## Related

- [specs/domains/tool-system/builtins.md](../domains/tool-system/builtins.md#macos-privacy-protected-folders-glob--ripgrep) — behavior of the wrappers
- [specs/architecture/security-model.md](../architecture/security-model.md#macos-privacy-scope-host-local-soft-code) — the host-local soft code
- [ADR-026](026-smart-approve-unified-funnel.md) — the autonomy funnel that routes the escalation
- [specs/domains/session-worktrees.md](../domains/session-worktrees.md) — defines `managed_worktree_traversal`, the other host-local reason code
- [ADR-162](162-aiignore-access-boundary-and-lazy-ignore-resolution.md) — the `.aiignore` `Deny` the merge preserves
- `core/tools/privacy_scope.go`, `core/tools/privacy_scope_test.go`

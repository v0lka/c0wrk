# ADR-146: Select SDD frameworks compatible with the current workspace format

## Status

Accepted

## Context

[ADR-126](./126-sdd-framework-dsl.md) made installed skills the signal for showing Specs and allowed any detected framework to be active. A shared root such as `specs/` or a globally installed skill set can rank a framework that does not own the current tree. A saved project-wide choice can also conflict with the artifacts in the active session's worktree.

## Decision

This adds an optional field to ADR-126 decision 1 and amends the selection parts of decisions 3 and 4. Skill recognition, the `specs.enabled` visibility gate, and the separation between workspace and checkout are unchanged.

1. Probe each merged definition's optional `detect.signature` for its declared regular-file artifacts, independently of skills and including definitions that are not detected. Probe in the supplied session's validated workspace, or in the project checkout only when `sessionID` is explicitly empty. An unresolved non-empty `sessionID` returns an error. Read the operator DSL from the checkout as before. Root and marker presence alone do not confirm a format.
2. Use the same ordered `selectable_ids` for automatic selection, the selector, and validation of non-empty `SetActiveSDD` requests. If at least one signature confirms a format, keep only the skill-detected IDs whose formats are confirmed. If none confirms, retain the full detected list in legacy order: tree root or marker present, strongest skill tier, then catalog `priority` and `id`. The full `detected` list is always returned separately; `present` still means `specs.enabled` and nonempty `detected`.
3. Prefer `project_ui_state.active_sdd` only if its ID is selectable; otherwise choose the first selectable ID if any. Warn about an ineligible saved ID and leave it stored for a workspace where it is eligible again. `SetActiveSDD` rejects an ineligible non-empty ID without saving; an empty ID clears the preference. `selector_needed` is true exactly when multiple IDs are selectable and the saved ID is not among them.
4. Warn for each confirmed format that lacks its detection skills. If no ID is selectable, return no active framework (`active_id` empty, `active` omitted) and no parse or actions. If the tab is visible, explain that no compatible framework is installed; do not offer a foreign workflow or a bootstrap action. If nothing is skill-detected, the tab stays hidden even when a format is confirmed.

## Consequences

- A workspace with several confirmed formats can choose among the ones with skills. Switching session worktrees can change what is selectable without changing the saved preference or the checkout-local DSL.
- Existing definitions without signatures retain the legacy behavior when no format is confirmed. A confirmed format missing its skills can leave a visible but non-actionable Specs panel until a compatible framework is detected.
- The backend adds a non-null `selectable_ids` collection. The frontend consumes it without treating the full `detected` list as selectable. Signature probes are read-only, workspace-contained metadata checks.

## Alternatives Considered

- **Treat artifacts as skill detection.** Rejected: this would show Specs for a format whose skills are not installed and could hide the bootstrap workflow for an installed framework in an empty repository.
- **Only rank confirmed formats higher, or always honor the saved ID.** Rejected: either permits a known incompatible workflow, including when a confirmed format's skills are absent.
- **Overwrite the persisted choice when it becomes incompatible.** Rejected: a valid preference in another session worktree would be lost merely by viewing this one.

## Related

- [ADR-126](./126-sdd-framework-dsl.md) — original framework, visibility, and selection policy.
- [ADR-116](./116-specs-root-follows-active-session.md) — active session workspace resolution.
- [SDD DSL](../domains/sdd-dsl.md) — artifact signature schema and probe rules.
- [Specs subsystem](../domains/specs.md) — selection and panel behavior.
- [Desktop/frontend contract](../contracts/desktop-frontend.md) — `GetSpecsStatus`, `SetActiveSDD`, and the wire shape.

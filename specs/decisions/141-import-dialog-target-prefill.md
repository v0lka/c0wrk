# ADR-141: Import Dialog Target Prefill and Created-Project Reuse

## Status

Accepted

## Context

[ADR-140](./140-session-export-import.md) Decision 6 fixed the import dialog's target-project rule: preselect the project whose NAME matches the archive's source project name, otherwise create a project inline with the source name prefilled. Two review findings against the implementation showed the rule as written produces poor behavior at the two ends of that flow:

- The project-selector's **Import session** context-menu item passed a project prefill with `prefillAsNew=false`, so the clicked project was never used — the wiring was dead, and an import invoked on a specific project always fell through to the create-new choice whenever the archive's source project name matched nothing on the target machine (the common cross-machine case).
- When the inline `CreateProject` succeeded but the import then failed, the dialog returned to review still pointing at "Create new project…" with the same name; a retry created a **second** same-named project while the first stayed empty.

## Decision

This **amends [ADR-140](./140-session-export-import.md) Decision 6**. Its name-match default is unchanged and ADR-140 stays the authority for the archive format, identity minting, and every other decision; the two flow rules below are superseded by this decision.

1. **A caller prefill preselects the clicked project.** An import invoked on a project row passes that project as the prefill, and the dialog applies it whenever the archive's source project name matches no existing project (the name match still wins). A prefill-less entry point (the session-selector toolbar button) keeps the create-new fallback.
2. **A created project survives a failed attempt.** The dialog keeps the project created by a failed import attempt as the review phase's selected target — registered in the project list — so a retry imports into the same project instead of creating another one. Closing the dialog discards the created-but-unimported-into project reference like the rest of the dialog state.

## Consequences

- Cross-machine import invoked on a project lands in that project by default instead of demanding a new project per import; the name-match rule keeps dominating when the archive's own project exists locally.
- A failed import is retryable without side-effect debt: one attempt creates at most one project, and no empty same-named projects accumulate.
- The dialog owns one extra piece of state (the created project id) that lives only for the dialog's lifetime; the backend import RPC is unchanged.

## Alternatives Considered

- **Keep Decision 6 verbatim and remove the dead prefill wiring.** Rejected: an import invoked on a project that silently ignores the clicked project reads as a bug to the user, and the same-name-must-recreate flow stacked empty projects on every retry.
- **Confirm before creating a second project on retry.** Rejected: reuse needs no question — the user already chose that name once, and the review phase shows the selected target before Import is pressed again.

## Related

- [ADR-140](./140-session-export-import.md) — the amended decision record (Decision 6)
- `frontend/src/components/layout/SessionImportDialog.tsx`, `frontend/src/components/layout/ProjectSelector.tsx` — the implementation

# Specs Subsystem

## Purpose

The Specs subsystem answers one question per workspace: WHICH spec-driven-development framework is installed here, and what does its tree look like? It recognises frameworks from the agent skills their own `init` installs, renders the active one through its declarative DSL ([sdd-dsl.md](sdd-dsl.md)) and shows the result in the single Specs sidebar panel — a header with the integrity badge and framework-neutral counts, a framework selector when several frameworks are eligible for the current workspace, the quick-actions row, the declared view sections and the findings list — where every enabled task gesture submits its framework-declared prompt and activates its DECLARED skill in the chat on click — and nothing is ever written by c0wrk. c0wrk ships no skillset of its own: a workspace's SDD skills are ordinary agent-skill data ([ADR-126](../decisions/126-sdd-framework-dsl.md)).

## Key Files

- `core/sdd/framework.go` - the framework document model and its strict parser (`sdd-framework/v1`)
- `core/sdd/dsl.go` - the operator layer over the built-ins: `Load` (global `~/.c0wrk/specs.yaml` then checkout `<workspace>/.c0wrk/specs.yaml`), `ParseDefinitions` (fail-soft per document) and `Merge` (by ID, whole-document, `priority` then `id` order)
- `core/sdd/builtin.go` + `core/sdd/frameworks/{vibespec,openspec,spec-kit}.yaml` - the embedded catalog; `vibespec` (VibeSpec) describes c0wrk's own tree, its eight checks and its `vibespec-*` lifecycle actions (including `fix-findings`)
- `core/sdd/detect.go` - the pure detector: recognised frameworks (skill evidence only), the default selection order, exact skill-name matching, the three skill tiers
- `core/sdd/signature.go` - `ProbeSignatures`: workspace format confirmation across the merged catalog, independent of skills
- `core/sdd/parse.go`, `core/sdd/model.go` - `ParseTree` (the selected-tree reader, containment-checked and read-only) and the parsed model (`Tree`, `Document`, `Node`, `View`, `Finding`, `Counts`); the model itself does no I/O and carries no environment metadata
- `core/specs/model.go`, `core/specs/parse.go` - the RETIRED hand-written `specs/` reader, kept only as the parity oracle `core/sdd/tree_test.go` compares the DSL parse against; no production package imports it
- `backend/frontend_api_sdd.go` - the whole RPC surface: `SpecsStatusDTO` and its element DTOs, `GetSpecsStatus`, `SetActiveSDD`, the detection-evidence collection (installed skills with tiers, present markers, present roots), the model→DTO mapping and the action availability evaluation
- `backend/frontend_api_specs.go` - the two roots of the subsystem: `sddWorkspace` (the tree — the supplied session's workspace, or checkout for an empty ID) and `sddCheckout` (the operator DSL file — always the checkout), plus `sddRootPath`
- `backend/frontend_api_specs_adrdates.go` - the fail-soft git-derived add date for decision documents (`specsADRDates`, `enrichSpecsDocumentDates`; ONE bounded `git log --diff-filter=A` per call under `gitCmdTimeout`, Debug-only failures)
- `backend/frontend_api_specs_adrdates_test.go`, `backend/frontend_api_sdd_test.go`, `backend/frontend_api_specs_session_root_test.go` - the date-enrichment, DTO/detection and session-root contracts
- `backend/frontend_api_packgates.go` - `SetSpecsEnabled`: the pure visibility gate (persist + `config:updated`, no pack side-effect); `SetResearchEnabled` in the same file keeps the research pack lifecycle
- `backend/config/sdd_store.go` - `SDDPath` / `ProjectSDDPath` (+ `ProjectMetaDirName`), read-only derivations that never materialize a file
- `backend/project/persistence.go` - `project_ui_state.active_sdd` (the per-project selection) with `SaveActiveSDD` / `LoadActiveSDD`
- `frontend/src/api/specs.ts` - the RPC wrappers (`getSpecsStatus`, `setActiveSDD`) with fail-closed outer validation, per-entry fail-soft normalization and non-nil collections
- `frontend/src/stores/specsStore.ts` - the parse: fetch state under a monotonic LWW ticket, stamped with the (project, session) pair, plus the ONLY persisted slice (`treeExpandedNodes`, zustand key `c0wrk-specs-view`)
- `frontend/src/stores/sddStore.ts` - the framework projection the tab strip and the selector read: detected frameworks, the rendered vs confirmed selection, `selectorNeeded`, `present`, `warnings`, and the tri-state `known`; fed by `specsStore` (one direction, no second fetch)
- `frontend/src/components/specs/` - the panel: `SpecsPanel.tsx` (section orchestration, mount and manual refresh), `SpecsHeader.tsx` (integrity badge, counts, selector), `SpecsFrameworkSelector.tsx`, `SpecsQuickActions.tsx`, `SpecsSectionTree.tsx`, `SpecsFindings.tsx`, `SpecsEmptyState.tsx`, plus `specsActions.ts` (declared-action → dispatch helpers, `{path}`/`{name}` substitution, `findingLine`), `specsPaths.ts` (workspace-path joining, change relevance, dates, labels) and `useSpecsDispatch.ts` (the single `sendMessage` path)
- `frontend/src/components/layout/WorkspacePanel.tsx` - the tab strip: `specsVisible = specsEnabled && (known ? present : true)`, project/session detection probes, Specs event invalidation, and the remembered-tab fallback
- `frontend/src/types/models.ts` - the `SpecsStatus` / `SDDFramework` / `SDDRoot` / `SDDDocument` / `SDDNode` / `SDDView` / `SDDFinding` / `SDDAction` / `SDDCounts` wire types

## Core Types

The DSL's own types (`Framework`, `Definition`, `Detection`, `Tree`) live in [sdd-dsl.md](sdd-dsl.md). The wire shape is:

```go
type SpecsStatusDTO struct {
    Present        bool               // gate && len(detected) > 0 — the VISIBILITY answer
    TreePresent    bool               // the active framework's roots exist in the parsed workspace
    Root           string             // absolute path of the first PRESENT declared root (else the first declared one)
    Workspace      string             // absolute workspace the tree was parsed in
    Detected       []SDDFrameworkDTO  // every recognised framework, detection default order
    SelectableIDs  []string           // ordered eligible subset of Detected (`selectable_ids`)
    ActiveID       string             // "" when none is active
    Active         *SDDFrameworkDTO   // the selected element of Detected, nil when none
    SelectorNeeded bool               // >1 selectable and no eligible persisted choice
    Roots          []SDDRootDTO       // declared roots of the active framework + presence
    Documents      []SDDDocumentDTO   // concept instances that are files
    Nodes          []SDDNodeDTO       // the flat forest the tree views index into
    Views          []SDDViewDTO       // declared view sections, in order
    Findings       []SDDFindingDTO    // declared-check failures
    Actions        []SDDActionDTO     // declared gestures + the `available` / `skill_available` facts
    Counts         SDDCountsDTO       // documents, findings, per-concept, per-finding-kind
    Warnings       []string           // operator DSL faults, parse warnings — never errors
}
```

`SDDFrameworkDTO` carries the definition's identity (id, label, description, docs URL), its `origin` (`builtin` | `global` | `project`), the strongest matched `scope` (`project` | `global` | `user`), the three tree fields (`tree_present` aggregate plus the two signals `root_present`/`marker_present`) and the matched `skills`. `SDDDocumentDTO` carries the concept, section, `number`/`slug`, the extracted metadata the concept declared (title, headings, key files, cross-refs, frontmatter, status/superseded_by, purpose, requirements, scenarios, deltas, principles, user stories, task items, index tasks, `missing` companions) and the optional git-derived `date`. `SDDNodeDTO` is `{id, kind, path, label, concept, name, parent, children, missing}`; `SDDFindingDTO` is `{kind, file, detail, message, severity}`; `SDDActionDTO` is `{kind, label, skill, prompt, concept, requires, available, skill_available, unavailable_at}`.

## Flow

```
Workspace with an installed SDD framework
  -> the framework's own `init` installed its skills somewhere in the
     discovery tiers: <workspace>/.agents/skills, a framework-declared
     project directory (.claude/skills), ~/.c0wrk/.agents/skills, ~/.agents/skills

Workspace tab strip (before any panel mounts)
  -> specsVisible = specs.enabled ∧ (sddStore.known ? sddStore.present : true)
     — one probe per project switch, through the SAME GetSpecsStatus the
     panel uses (skipped when this project already has a parse)

Specs tab mounted (a real project)
  -> SpecsPanel fetches GetSpecsStatus(projectId, sessionId):
       sdd.Load(global, project)
                    -> embedded vibespec/openspec/spec-kit documents merged with
                       ~/.c0wrk/specs.yaml and <checkout>/.c0wrk/specs.yaml
       detect       -> installed skills (tiers) + present markers/roots
       confirm      -> probe artifact signatures of all merged definitions
       selection    -> saved eligible ID, else first selectable ID if any
       parse        -> sdd.ParseTree(workspace, active framework), only if active
       enrich       -> git add dates for decision documents (fail-soft)
  -> specsStore applies the payload under its fetch ticket (LWW by
     initiation order, stamped by (project, session)); sddStore.applyStatus
     projects the framework context for the tab strip and the selector

Workspace or installed skill changes
  -> workspace:tree_changed or skills:changed
  -> WorkspacePanel debounces one shared status refresh, even if SpecsPanel
     is not mounted — no dedicated event

Human gestures
  -> Framework selector (only when >1 selectable) -> sddStore.beginSwitch
     renders the choice at once; setActiveSDD persists it, then fetchStatus
     re-parses; a failed switch reverts to the confirmed selection and
     surfaces the panel's own error banner
  -> Open a document -> fileViewerStore.openFile with
     joinWorkspacePath(status.workspace, node.path). (`key_files` is CHECK
     DATA — the `required_files {from: key_files}` input — not navigation:
     the panel renders no key-file links; a viewer-side markdown preview
     resolves such links when the document itself is open.)
  -> Quick actions -> one declared panel-level action's skill + prompt via
     sendMessage's activeSkills slot (Shift = new session)
  -> A node action -> the action declared for that node's concept, with
     {path}/{name} substituted
  -> The findings badge -> ONE dispatch of the framework's declared
     `fix-findings` action; each finding card's fix badge -> the same action
     scoped to that single finding; a framework declaring no such action
     keeps both badges INERT (never a button)
  -> Every enabled task gesture submits immediately through
     `useSpecsDispatch`, without a prompt preview or confirmation dialog
  -> The findings copy button (the shared CopyIconButton -> useCopyFlash ->
     clipboardSetText path) -> the card's findingLine verbatim, the exact
     bullet the single-finding fix prompt carries
  -> The empty state's CTA -> the framework's declared bootstrap action with
     no unmet requirement; no such action means no CTA
  -> Header refresh (specs-refresh) -> the same refetch as mount/tree_changed
     (no new RPC, no event)
```

## Invariants

- The Specs surface is framework-aware and ships no workflow of its own: what it shows is decided by the recognised frameworks and their documents, and c0wrk neither embeds nor installs SDD skills — a workspace's SDD skills are ordinary agent-skill data that detection recognises wherever they are installed ([ADR-126](../decisions/126-sdd-framework-dsl.md)).
- Visibility is `specs.enabled ∧ at least one framework detected`. Detection is decided by installed-skill evidence alone; markers and roots only order the default selection and feed the empty state. Zero recognised frameworks means the Specs tab does not exist.
- `present` is the VISIBILITY answer, not the tree state: with the gate on, an active framework whose declared roots are absent reports `tree_present=false` while `present` stays `true` (the empty state, with a bootstrap action if declared and available).
- `tree_present` is a FILESYSTEM predicate (a declared root exists), so a root directory that exists before its first document reports `tree_present=true` with zero documents: the panel then renders the SAME empty-state surface as the absent case, with the empty-tree reason naming the root and the bootstrap CTA, instead of a header claiming a result over an empty body — and the integrity badge says the tree had nothing to check rather than "Integrity OK".
- `WorkspacePanel` is the sole event-driven invalidation owner for Specs status, whether or not `SpecsPanel` is mounted. `workspace:tree_changed` and `skills:changed` share one trailing debounce and refresh both the rendered tree and the detection projection. Tree events are not filtered to the active root: changes outside it can affect format confirmation or selection. If the debounce expires during a fetch, one trailing refresh runs after it settles, provided the project and session are still current and Specs remains enabled. A removed artifact can change selection without hiding the tab; loss of the last skill detection retires it. Switching the active project or session starts a probe for the new pair unless that pair already has one, without waiting for a previous pair's request.
- [ADR-146](../decisions/146-sdd-workspace-format-selection.md) separates skill detection from format confirmation. `GetSpecsStatus` and `SetActiveSDD` use the same selection policy in the explicit session workspace (checkout for an empty ID), probing signatures from all merged definitions, even those without installed skills. If a format is confirmed, `selectable_ids` contains only confirmed IDs also in `detected`, in detection order; otherwise it contains all detected IDs in legacy order (tree root or marker present, strongest skill tier, then catalog `priority`/`id`). The full skill-detected list is retained.
- The backend chooses `project_ui_state.active_sdd` if eligible, else the first selectable ID. It warns about an ineligible saved ID and ignores it without rewriting or deleting it. `SetActiveSDD` accepts only selectable non-empty IDs, clears the preference on an empty ID, and refuses No Project. The preference survives restarts and never affects another project.
- The selector offers only `selectable_ids` and appears when there is more than one; `selector_needed` is true exactly when there is more than one and the saved ID is not in the set. The selector renders an eligible pending choice immediately while the previous parse stays on screen until the re-parse lands. After a successful save, refresh the active session if it still belongs to the project, even if it is not the initiating session. Only the current switch in its original context may surface a save error or settle its optimistic state.
- Within one frontend client, `selectFramework` serializes preference writes per project, including clears. A queued choice dispatches only if its project, session, and switch ticket are still current. Rejected saves release the queue. A successful dispatched save still refreshes the same project's current session; the refresh does not hold the write queue.
- Both Specs RPCs send the frontend’s active session ID captured for the request. An empty ID means checkout, independent of any persisted session pointer. For a real project a non-empty ID requires a stored, non-archived session owned by that project and a valid workspace binding; a bad ID or binding fails without scanning any other workspace or saving a preference.
- Each confirmed format that lacks its detection skills contributes a warning. If no ID is selectable, `active_id` is empty, `active` is nil, and there is no tree parse or action (including bootstrap). With `present=true`, the panel explains that no compatible framework is installed instead of offering a foreign workflow; with no detections, the tab stays hidden.
- The tree follows the validated workspace of the supplied active session ([ADR-116](../decisions/116-specs-root-follows-active-session.md)). Only an explicit empty `sessionID` selects the checkout directly; an unresolved non-empty `sessionID` returns an error. The root itself is the active framework's first declared root, not a fixed path.
- The checkout-local operator DSL file is read from the project CHECKOUT, never from the session workspace: it is repository data travelling with the clone, not agent output (`sddCheckout` vs `sddWorkspace`).
- The skill-discovery catalog merges the SAME checkout-local operator DSL detection reads: the session factory threads the project checkout through the builder (`OrchestratorFactory` → `Build` → the `SetSDDCatalog` seam), so the catalog provider is keyed on the project CHECKOUT — repository data — and never on a managed worktree's session tree (an empty checkout value falls back to the session workspace, the CHAT/No Project shape that has no checkout-local DSL). This closes ADR-126's former Known residual: the worktree window where a detected framework's declared custom skill directories did not reach session discovery while its actions stayed visible but inert.
- The subsystem is strictly read-only: neither the parser nor the panel creates, modifies or deletes anything under a root. Every mutation is dispatched to a skill the active framework declares, and a framework declaring no action renders no gesture.
- Every DTO collection and every counts map is non-nil on the wire (empty `[]`/`{}`, never `null`); `SpecsStatus` normalizes `[]`, `null` and missing alike, drops malformed entries per-entry and recomputes the counts from the normalized collections, so badges always agree with the rendered lists.
- Findings exist only because a DECLARED check failed; the set, the keys, the messages and the severities belong to the active framework's document. A finding's `kind` and `severity` travel as open strings — an unknown kind keeps its own humanized label (rendered from the declared `message` when the document carries one) and no finding is dropped for a value the frontend does not recognise.
- A mutating gesture is a declared action with a `skill`; the panel never invents one, never writes the tree, and an action whose `requires` are unmet renders inert with a reason instead of disappearing (an unknown requirement token fails closed to unavailable).
- Every enabled task gesture uses the single send path (`useSpecsDispatch` → `sendMessage` with the skill in the `activeSkills` slot) on click, without a preview or confirmation. A dispatch failure lands on the panel's own error banner, not a global toast, and Shift dispatches into a new session.
- The tab strip's answer precedes the panel: `sddStore` holds the framework projection fed by the panel's parse (no second fetch, no second parse), and before a project's first answer the tab stays visible — unknown is not absent. A remembered Specs tab falls back to the layout's primary tab when the gate is off or nothing is detected (the indexing and research gates' contract).
- Frontend Specs context is the project, active session ID, and effective workspace identity: the checkout and, for an owned managed session, its worktree path (or legacy name when no path is recorded). Local bindings use the checkout. A send can change the binding without changing either ID. The identity only invalidates frontend state; the backend still resolves and validates the workspace.
- `specsStore` stamps each fetch with that context and a last-write-wins ticket. A context change immediately clears the old parse and invalidates detection and pending framework selection, so old responses cannot repopulate them. Refetches in the same context keep the previous status rendered, including on failure. File opens, skill actions, and framework choices from an old context are ignored.
- `SpecsPanel` fetches on mount (tab activation), on context changes while mounted, and on the header's manual refresh. `WorkspacePanel` probes a new context even if the Specs tab is hidden or the old request is still in flight. Its pending event-driven refreshes also belong to the context that scheduled them. All refreshes use the same fetch funnel; there is no `specs:*` event or refresh-specific RPC.
- Decision documents' `date` is derived from git history in the backend AFTER the pure parse (one bounded `git log --diff-filter=A` call, skipped when no document's declared concept classifies it as a decision (concept kind `decision`)), in the workspace the tree was parsed in; it is never written into the documents, and a non-git workspace, a missing git binary, an unborn HEAD or any git error leaves dates absent while the RPC still succeeds (Debug-only logging).
- `GetSpecsStatus` requires a real project: the No Project pseudo-project returns the neutral `present=false` DTO (the defensive contract — the tab strip and the panel are not rendered in CHAT mode), and only a transport-level problem (unknown project, uninitialized subsystem) is a Go error. An unparseable workspace degrades to detected-but-empty with a warning.
- The project-scoped DSL file is untrusted-adjacent input: strict validation, workspace-contained reads, no execution — an enabled action's prompt reaches the model only after an explicit user click. The dispatched task still runs through the ordinary policy/judge/confirmation pipeline ([sdd-dsl.md](sdd-dsl.md) § Security Model; [SECURITY.md](../../SECURITY.md) § Known Risks & Accepted Trade-offs).
- `specs.enabled` is a PURE visibility gate: `SetSpecsEnabled` persists (a failed write rolls the in-memory value back; a same-value request is a no-op), announces `config:updated`, and touches nothing on disk. Recognition, the DSL files, the roots and the read RPCs are unaffected by the toggle.
- This repository's own `specs/decisions/` tree carries a hard version of three of its own declared checks: `internal/specslint`'s `TestADRNumberingContract` runs in the default Go suite and fails on a file that is neither `NNN-slug.md` nor `_template.md`, on a missing `_template.md`, on a first line that is not an `# ADR-NNN:` heading, on an H1 number disagreeing with the file name's, and on one NNN claimed by two files.

## Tests

- `WorkspacePanel.test.tsx` mounts the real `SpecsPanel` and sends one `workspace:tree_changed` event. With the RPC idle, exactly one refresh runs after the debounce. With a slow manual status RPC, no refresh starts before it settles, then exactly one trailing refresh runs. Both cases verify that the mounted panel renders the new status.
- `SpecsPanel.test.tsx` covers mount and manual fetches and verifies that the panel does not subscribe to `workspace:tree_changed` itself.

## Configuration

| Parameter | Default | Description |
| --------- | ------- | ----------- |
| Surface gate | `specs.enabled: true` | Settings → General toggle ([ADR-115](../decisions/115-sidebar-pack-gates-reconcile-and-serialization.md), specs half amended by [ADR-126](../decisions/126-sdd-framework-dsl.md)): off hides the Specs tab and the panel; no pack side-effect |
| Global definitions file | `~/.c0wrk/specs.yaml` (`config.SDDPath`) | Optional operator DSL stream, merged after the built-ins, never created |
| Project definitions file | `<checkout>/.c0wrk/specs.yaml` (`config.ProjectSDDPath`) | Optional operator DSL stream travelling with the repository, merged last, never created |
| Active framework | first selectable ID, if any | Per-project `project_ui_state.active_sdd`; `SetActiveSDD` accepts an eligible ID or an empty value to clear the preference |
| Document size cap | 8 MiB | One oversized document is skipped with a warning |

There is no per-project toggle and no experimental gate: the surface is available wherever a framework is recognised and the gate is on. The framework definitions themselves are the configuration surface ([sdd-dsl.md](sdd-dsl.md) § Configuration).

## Extension Points

- **Support another SDD framework** by adding a `sdd-framework/v1` document to `~/.c0wrk/specs.yaml` or `<checkout>/.c0wrk/specs.yaml` (or embedding it in `core/sdd/frameworks/`) — no Go and no frontend change ([sdd-dsl.md](sdd-dsl.md) § Extension Points).
- **Change what a gesture does** by editing the declaring action's `skill`/`prompt` in the framework document; the panel renders whatever is declared and has no gesture vocabulary of its own.
- **Add a view** by declaring a `views.sections` entry; the panel renders `tree` sections as nested trees and `findings`/`checks` sections as the findings list, in declaration order.
- **Add a check** as a new DSL kind (a reviewed code change in `core/sdd`), then reference it from the framework documents.
- **Add a framework-neutral field to the status** by extending the DTO, `applySDDTree` and the frontend boundary guard together — additive only, so an older payload still validates.

## Related Specs

- [sdd-dsl.md](sdd-dsl.md) - the declarative framework description this subsystem renders: format, primitives, merge rules, security.
- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) - `GetSpecsStatus` / `SetActiveSDD` and the `SpecsStatusDTO` wire shape.
- [../decisions/126-sdd-framework-dsl.md](../decisions/126-sdd-framework-dsl.md) - the decision that replaced the fixed layout and the shipped skillset with detection + DSL.
- [ADR-146](../decisions/146-sdd-workspace-format-selection.md) - workspace format confirmation and the shared automatic/manual selection policy.
- [../decisions/106-specs-sidebar-panel.md](../decisions/106-specs-sidebar-panel.md), [../decisions/108-specs-panel-usability-redesign.md](../decisions/108-specs-panel-usability-redesign.md), [../decisions/109-specs-panel-simplification.md](../decisions/109-specs-panel-simplification.md) - the panel's shape: one read RPC, the sidebar-only surface, the findings gesture.
- [../decisions/116-specs-root-follows-active-session.md](../decisions/116-specs-root-follows-active-session.md) - the session-following root protocol this subsystem reuses.
- [../decisions/115-sidebar-pack-gates-reconcile-and-serialization.md](../decisions/115-sidebar-pack-gates-reconcile-and-serialization.md) - the sidebar gate contract (research half authoritative; specs half amended).
- [research.md](research.md) - the sibling always-on research surface, for the contrast in how the two sidebar gates behave.
- [../architecture/security-model.md](../architecture/security-model.md) - the policy pipeline a dispatched action's task runs under.

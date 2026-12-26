# ADR-159: Plan graph canonicalization — declare_plan publishes the transitively reduced dependency DAG

## Status

Accepted (renumbered twice before landing: upstream took 157 for viewer-limits-owned-by-renderers, then took 158 for canonical-path-identity-on-disk-case; this ADR lands as 159)

Amended: the model-facing plan render (the reflector's `## Plan` prompt)
expands the published graph back to its transitive closure — redundancy lives
only in prompts; see "Model-facing renders expand the closure" below.

## Context

[ADR-047](047-plan-step-dependencies.md) priced an over-declared edge as "a
spurious edge only serializes (a benign cost)" to bias models toward declaring
`depends_on`, and [ADR-069](069-plan-step-dependencies-mandatory.md) made the
declaration mandatory. Models obeying that bias tend to list every transitive
prerequisite — `step_3` declared as `[step_1, step_2]` where only `step_2`
feeds it directly — so the published plan carried transitively implied edges
verbatim to every consumer: the persisted plan file, the `PlanGenerated`
event, the blackboard plan, the approve-markdown's `Depends on:` lines, and
the executor's dependency context.

A transitively implied edge misrepresents the declared data flow: it states a
direct producer→consumer relationship that the author never claimed, and the
redundancy accumulates in exactly the artifact the human reviews and approves.
Scheduling, however, is untouched — `execute_plan`'s Kahn-layered waves depend
only on reachability, so the redundant edge changes neither the wave partition
nor the step order (pinned by `TestPlanExecutionWaves_InvariantUnderCanonicalization`).
The cost is purely representational, but it sits in the plan contract's
published form, and nothing downstream cleaned it: dependencies had no
canonical shape, while descriptions already did — [ADR-132](132-plan-description-normalization.md)
established the publish-boundary precedent (the contract declared on the tool
surfaces, conformance produced deterministically at the single choke point
every plan passes through, `conductorPublisher.Publish`).

## Decision

`declare_plan` publishes the **canonical (transitively reduced)** dependency
DAG. In `Execute`, after `validatePlanTasks` and the PlanContinuation guard
and immediately before `publisher.Publish`, `canonicalizePlanDependencies`
(`core/tools/plan_dependencies.go`) canonicalizes every task's `depends_on`:

1. **Trim and deduplicate** — each entry is whitespace-trimmed; duplicates
   collapse to the first occurrence.
2. **Transitively reduce** — an edge i→j is dropped when j is already
   reachable from another direct dependency of i (the `step_3→step_1` shortcut
   of a `step_1→step_2→step_3` chain), computed per task by a cycle-safe DFS
   over the direct-edge adjacency of the validated DAG. Survivors keep
   declaration order. The result is the minimal edge set with the same
   transitive closure, and the function is idempotent.
3. **Preserve everything else** — other fields are copied verbatim, the input
   is never mutated, nil vs explicit-empty `depends_on` keep their shape (an
   explicit `[]` independence declaration stays non-nil), and entries naming
   no declared task are kept trimmed and deduplicated but never reduced —
   they are not graph edges, so dropping them would lose information
   downstream validation needs. Through the tool path that branch is
   unreachable (`validatePlanTasks` already rejects unresolvable entries); it
   is a documented invariant of the pure function.

Placement is deliberate: after validation (the reducer assumes a validated
DAG) and after the continuation guard (a rejected re-declaration must touch
nothing), before **every** consumer — plan file, `PlanGenerated` event,
blackboard, approval markdown (`LastPlanMarkdown`), wave echo
(`planExecutionWaves`) — so all of them see the reduced list without
per-consumer awareness or per-consumer change.

The declared contract moves to the tool surfaces and the Conductor guidance,
per the ADR-132 pattern: *"a spurious (transitively implied) edge is dropped
at publish; a missing edge runs the steps in parallel"* — stated identically
in `toolDeclarePlanDescription`, the `depends_on` JSON-schema description, and
the planning section of the Conductor system prompt (`core/conductor.go`).
The over-declaring bias stands unchanged: declare `depends_on` whenever a
step consumes another's output, artifacts, or decisions. What changes is the
price of over-declaration — from "only serializes" to "dropped at publish".

Edit sites:

- `core/tools/plan_dependencies.go` — `canonicalizePlanDependencies`
  (+ `plan_dependencies_test.go`: reduction, trim/dedup, idempotency,
  closure preservation, shape/field preservation, non-mutation, unresolvable
  entries kept, empty input).
- `core/tools/declare_plan.go` — the `Execute` wiring, the tool description,
  the schema description (+ `declare_plan_test.go`:
  `TestDeclarePlan_PublishesReducedDependencies` in both modes,
  `TestPlanExecutionWaves_InvariantUnderCanonicalization`).
- `core/conductor.go` — the Conductor planning-guidance line.
- Specs: [conductor-tools.md](../contracts/conductor-tools.md) (flow diagram
  + behavioral notes), [conductor.md](../domains/orchestration/conductor.md)
  and [router.md](../domains/orchestration/router.md) (the `depends_on`
  contract rows), [INDEX.md](../INDEX.md); amendment pointers in
  [ADR-047](047-plan-step-dependencies.md) and
  [ADR-069](069-plan-step-dependencies-mandatory.md). Explicitly unchanged:
  [event-catalog.md](../contracts/event-catalog.md) (`plan_generated` carries
  the same `depends_on` field; only its content is now reduced) and
  [plan-dag-graph.md](../domains/frontend/plan-dag-graph.md) (the layout
  normalizes contract-valid input and is agnostic to reduction).
- `core/conductor/plan_dependencies.go` — `ExpandStepDependencies`
  (+ `plan_dependencies_test.go`: closure, diamond, idempotency,
  shape/no-mutation, cycle termination, empty input);
  `core/reflector/reflector.go` — the model-facing render site that applies
  it.

## Model-facing renders expand the closure

The reduced form is the human-facing contract; model-facing renders take the
opposite shape. Weak models do not reliably infer transitive dependencies, so
a minimal render hides constraints the model must reason about. The one live
model-facing plan render expands the published graph to its full transitive
closure through one deliberately isolated method,
`conductor.ExpandStepDependencies` (`core/conductor/plan_dependencies.go`;
the closure of the reduced graph equals the closure of the declared graph, so
the expansion is lossless):

- the reflector's `## Plan` section (`core/reflector/reflector.go`) — the
  reflection prompt lists every implied edge explicitly in its `Depends on:`
  lines.

The context manager's `CoreContextManager.SetPlanFromPlan` formatter
(`core/context_wrapper.go`) is deliberately left untouched: it has no caller
today, and wiring it would add an `Execution Plan:` system message the main
loop does not carry — a behavior decision of its own, to be made if a
Conductor-side render is ever wanted (adopting `ExpandStepDependencies` there
is a one-line change by design).

Redundancy is the point and lives only in prompts: the persisted plan, the
`PlanGenerated` event, the blackboard, the approve-markdown, the DAG gutter
and the wave echo keep the reduced form, and no execution path consumes the
expansion. Closure members render in plan declaration order, non-edge entries
(ghosts, self-references) survive after them, nil vs explicit-empty
`depends_on` keep their shape, and the method is idempotent — a continuation
that lists expanded deps reduces back to the same canonical graph at publish.
Removal is designed to be trivial: delete the method and its tests, unwrap
the one render loop.

## Consequences

**Positive:**

- The published plan — the artifact the human reviews and approves — carries
  only direct data-flow edges: `Depends on:` lines and the plan graph show
  the declared producer→consumer relations, not transitive echoes.
- Over-declaration is publish-clean: the bias ADR-047/069 cultivate can stay
  aggressive without polluting the persisted plan, the blackboard, or the
  event payload.
- One canonical form: idempotent, so a re-declaration converges; the
  transitive closure is preserved, so execution is bit-identical (the wave
  partition is provably invariant under the reduction).
- No downstream change: every consumer already receives the published task
  list through `Publish`; the reduction is invisible to them by construction.
- The model-facing plan render states every dependency constraint explicitly:
  the reflector sees the full closure without transitive inference, which
  weak models perform unreliably.

**Negative / residual:**

- The plan the model declared is not byte-identical to the plan published: a
  reviewer comparing the tool-call input to the persisted file must know the
  reduction is intentional and lossless for reachability. What is reviewed is
  what executes — the echo and the approve-markdown render the reduced form.
- The reducer assumes a validated DAG. A future call site that skips
  `validatePlanTasks` and passes a cyclic graph still terminates (cycle-safe
  DFS with a visited set) but must not expect a meaningful reduction.
- One more publish-boundary transformation to keep honest: like
  `normalizePlanDescription`, the reducer is covered by tests pinning
  idempotency and closure preservation, and drift there is a contract break,
  not a cosmetic bug.
- The model's prompt view of the plan differs from the published form the
  user reviews: prompts carry implied edges the plan file drops. Both are
  closures over the same reachability; the divergence is intentional.
- The expanded render costs tokens proportional to the closure, not to the
  declared (reduced) edge count.

## Alternatives Considered

- **Reduce at the consumers** (serializer, event mapper, frontend DAG each
  dropping implied edges). Rejected: N implementations of one rule and N
  chances to drift, and the blackboard would still carry the noisy form —
  ADR-132's per-consumer rejection, applied to edges.
- **Reject over-declared edges at validation** (a hard gate in
  `validatePlanTasks`). Rejected: over-declaration is the bias ADR-047/069
  deliberately cultivate; punishing it would push models toward minimal
  graphs and re-introduce the missing-edge failure mode the levers exist to
  prevent. Transitive implication is mechanical and cheap — no reason to make
  the model compute it perfectly when code can.
- **Infer missing edges from step order** (serialize the declaration order).
  Still rejected, per ADR-047/ADR-069: declaration order is a presentation
  choice, not a statement of data flow.
- **Keep publishing declared edges verbatim** (status quo). Rejected: the
  reviewed artifact misstated the data flow, and the "only serializes" price
  ignored the representational cost entirely.

## Related

- [ADR-047](047-plan-step-dependencies.md) — the over-declaring bias, the wave
  echo and the approve-markdown rendering this decision preserves; Lever A's
  "a spurious edge only serializes" pricing is superseded by this record.
- [ADR-069](069-plan-step-dependencies-mandatory.md) — the mandatory
  `depends_on` gate (schema + semantics) that stands unchanged; its Context's
  "a spurious edge only serializes" parenthetical is amended by this record.
- [ADR-132](132-plan-description-normalization.md) — the publish-boundary
  canonicalization precedent this decision follows for the dependency graph.
- [conductor-tools.md](../contracts/conductor-tools.md) — the `declare_plan`
  contract carrying the canonicalization in its flow diagram and behavioral
  notes.
- `core/tools/plan_dependencies.go`, `core/tools/declare_plan.go`,
  `core/conductor.go` — the implementation and its prompt surfaces.
- `core/conductor/plan_dependencies.go`, `core/reflector/reflector.go` — the
  closure-expansion method and the prompt surface that applies it.

# ADR-137: Typed tool error classes carried to the host — `invalid_call` vs `execution`

## Status

Accepted

> **Historical scope (2026-12-06):** The `ToolResult.ErrorKind` owner in Context is historical. The primitive now lives in `fl1nt/tools`; the host’s classification rules stand.

## Context

sp4rk types every error `ToolResult` with `ErrorKind` (`tools.ToolErrorInvalidCall` — the call violated its argument contract, so the model must fix the arguments: registry schema rejection, parse failure, unknown tool, batch pre-flight, a builtin's own argument contract via `InvalidCallResult`, possibly after a cheap look at the argument's referent — a path of the wrong kind, a non-matching `old_string`; `tools.ToolErrorExecution` — the arguments were acceptable and the work failed, or an executor-synthesised error), routes every tool-result emission through the optional `agent.ToolResultKindEvents` seam (`ToolResultWithKind`) and mirrors the class on `Step.ErrorKind`. c0wrk consumed none of it:

- c0wrk's own `ToolRegistry.Execute` returned its schema rejection (Gate 1) and the disabled-tool / MCP-gating / delegation-catalog gates (2, 2b, 2c) as bare `ToolResult{IsError: true}` — no class — so a hallucinated call to a gated tool was indistinguishable, to the host, from a tool that had run and failed.
- Every c0wrk conductor tool reported its argument-contract refusals (`validation error: …`) through plain `ErrorResult`, which keeps the zero kind by design.
- `backend/session`'s emitter implemented only the base `ToolResult`, so the executor always fell back to the class-less call; the `core` `loggingEmitter` wrapper did not forward the seam either. The quality metrics (`agent_metrics.invalid_tool_calls`, the execution window) classified by **parsing the preview text** with a prefix heuristic — right most of the time, wrong for every message shape it did not know.
- The E2S loop built its own `agent.Step` and emitted `ToolResult` directly; its own pre-dispatch schema rejection (`action arguments rejected: …`) carried no class.
- The frontend tool card rendered the same red `X` for "you passed the wrong arguments" and "the file does not exist", leaving the model's most common self-inflicted error without a distinct affordance.

## Decision

**Carry the typed class end to end; never parse prose when a class is present.**

1. **Registry gates** (`core/tools/registry.go`): Gate 1 (schema validation) and Gates 2 / 2b / 2c return `sdktools.InvalidCallResult`. Every post-bypass refusal — pre-execute hook failure, group policy deny, judge block, silent/assisted automatic denial, confirmation unavailable or timed out, user denial — stays a plain result with the zero kind (the request was well-formed; the environment or a human refused it). `ToolNotFoundResult` already carries the class. `ExecuteUnattended` (verify-on-edit only, never model-facing) types its own schema rejection the same way (`InvalidCallResult`) for consistency; the verify-on-edit runner consumes only the result's content, so no card ever renders that class.
2. **c0wrk tools**: every argument-contract check returns `InvalidCallResult` — `ask_user` (every argument check), `declare_plan` (empty tasks, bad mode, `validatePlanTasks`), `delegate` (empty tasks, the plan-declared refusal, every `validateDelegationTasks` failure — all before launch), `cancel_delegation` (empty id only; an unknown id is an execution-class lookup miss), `declare_step_complete`, `reflect` (scope), `propose_goal`, `declare_goal_status`, `declare_verification`, the `read_file` document wrapper's range checks, and `execute_plan` (malformed envelope; unknown step id — the Conductor wraps a new `tools.ErrUnknownPlanStep` sentinel, classified with `errors.Is`). Environment failures ("not running inside a Conductor", publish/launch failures) and user decisions (plan abandoned, goal cancelled) keep `ErrorResult`. A `go/parser` guard test (`TestNoValidationErrorOnPlainErrorResult`) fails the build on a `validation error:` text through a plain `ErrorResult`/`ToolResult{IsError: true}`.
3. **Emitter** (`backend/session/emitter.go`): `ToolResultWithKind` implements the SDK seam; it and the base `ToolResult` funnel into one internal emit that adds `error_kind` to the event data **only when `isError`**, rendering a zero kind as `execution` (so an error result never carries an empty class) and omitting it on success. `core`'s `loggingEmitter` implements and forwards the seam — the executor checks the outermost emitter, so a class-less wrapper would have silently dropped the class for every session. The E2S host wrapper `e2sStatePersistingEmitter` (`core/orchestrator_e2s.go`) forwards it the same way for the same reason: the E2S loop type-asserts the OUTERMOST emitter it was handed, and `core.Emitter` embeds only `agent.Events`, so the method is not promoted through the embedded interface.
4. **Metrics** (`classifyInvalidToolCall`): typed first — `invalid_call` counts, `execution` does not, the text is never consulted; the string heuristic (`isInvalidToolCall`) is only the fallback for an unclassified (zero-kind) result. `metricsState.observeToolResult` and `executionWindow.recordToolResult` both take the kind and both guard the counter with `isError` — a SUCCESS payload whose preview merely begins with a heuristic prefix never counts in either consumer, so the judge's evidence and the finish report cannot disagree.
5. **E2S** (`core/e2s/loop.go`): an optional `ToolResultKindEmitter` seam (`ToolResultWithKind`, degrading to the base call); the loop's own schema rejection and envelope guards are `invalid_call`, a dispatched result carries the registry's class, a loop-synthesised failure is `execution`, a batch joins its sub-results (`invalid_call` only while every failing sub-result was itself invalid), and `Step.ErrorKind` is stamped with the same value the emission carried (through the production wrapper — see **Emitter** above).
6. **Frontend**: `ToolResultData.error_kind?: 'invalid_call' | 'execution'` with a tolerant PURE guard (any value accepted, the payload never mutated); `toolResultErrorKind` is the single sanctioned read — a documented value on an error result, `undefined` otherwise — and `useToolEvents` persists exactly that into the tool message metadata (omitted on success and for any unknown value); the grouping handlers surface only the `invalid_call` discriminant as `DisplayItem.errorKind` (live pair, pending-before-call and reloaded-history row alike); `ToolCard`'s `StatusIcon` renders lucide `AlertCircle` (`text-destructive`, `aria-label` "Invalid tool call — fix the arguments") for `status === 'error' && errorKind === 'invalid_call'` and the red `X` otherwise. Header tint, collapse and bodies unchanged.

## Consequences

- The host sorts tool failures by **stage**, not prose: a gated/schema/argument failure counts as the model's own request error and renders the fix-the-arguments glyph; a tool that ran and failed keeps the X. The metrics become exact for every typed result and keep their previous heuristic only where no class exists.
- A reloaded history row groups to the same glyph as the live event — the class is persisted in the message metadata.
- `ErrorResult` stays the documented "unspecified" class; the class is decided by the REMEDY, not by whether a syscall ran — `invalid_call` only where the model fixes the call by changing its arguments (a builtin's referent check — a path of the wrong kind, a non-matching `old_string` — qualifies), never for an environmental failure past the argument contract (a missing path, permission denied, a timeout, a failed write).
- Every future emitter wrapper must forward `ToolResultWithKind` (asserted by a compile-time `agent.ToolResultKindEvents` check on `loggingEmitter`); a wrapper that forgets it degrades silently to the class-less base call.
- A future third class needs: the SDK constructor, the c0wrk emitter's `wireErrorKind` passthrough, the frontend read's accepted set, and a glyph decision — `toolResultErrorKind` ignores unknown values until then, so an older frontend never trusts an unknown class.
- `core/tools` gains one sentinel (`ErrUnknownPlanStep`) that couples the Conductor's plan executor to the tool's classification; the rendered error text is unchanged.

## Alternatives Considered

- **Keep classifying by text in the host.** Rejected: the heuristic is wrong exactly where it matters — a tool echoing `validation error:` from untrusted content counts, a gated-tool refusal whose text does not match does not, and every new message shape is a silent regression. The engine already knows the stage; parsing its prose is a lossy re-derivation.
- **Change `ToolResult`'s zero kind to mean `execution`.** Rejected: the SDK documents zero as "unspecified" and `ErrorResult` as its constructor; re-meaning it would break every SDK consumer that reads `ErrorKind == ""` as "legacy/unclassified". The wire-level default (`wireErrorKind`) gives the frontend its closed set without touching the type.
- **Stamp `invalid_call` on policy denials and user denials too ("the model should not have called it").** Rejected: the class answers *what should the model do next*. A policy-denied call may be perfectly well-formed; retrying with different arguments is not the fix, and rendering "fix the arguments" on a user's denial is misleading.
- **Classify `cancel_delegation`/`wait_for_*` unknown ids as `invalid_call`.** Rejected (kept consistent with ADR-136): the id is well-formed; the registry simply has no such delegation — an execution-class lookup miss.
- **Add `errorKind` only on the `ToolLike` intersection in the grouping handlers.** Rejected: `ToolCard` reads `Extract<DisplayItem, {kind:'tool'}>`, so the field belongs on the `DisplayItem` tool variant; an intersection-only field would make the renderer's prop type lie about the runtime shape.
- **Have the guard reject unknown `error_kind` values.** Rejected: a newer backend emitting a third class would make every tool result of an older frontend disappear from the chat; the pure guard accepts the value's shape and the single sanctioned read (`toolResultErrorKind`) ignores an unknown value, so the card degrades to the generic X.

## Related

- [Tool system](../domains/tool-system/README.md) — *Result classes at the pipeline's exits* and the typed-class invariant.
- [Built-in tools](../domains/tool-system/builtins.md#error-classes-c0wrk-tools-adr-137) — which c0wrk tool path emits which class; the `go/parser` guard.
- [Conductor tools contract](../contracts/conductor-tools.md) — the Error Propagation table.
- [Event catalog](../contracts/event-catalog.md) — `tool_result.error_kind`, `agent_metrics.invalid_tool_calls` typed-first.
- [Frontend rendering](../domains/frontend/rendering.md) — the tool card's error glyph distinction.
- [E2S](../domains/e2s.md) — kind propagation and the batch join.
- [ADR-136](136-wait-tools.md) — the first c0wrk tools classified with `invalid_call`; this ADR generalises the rule.
- [ADR-024](024-group-policies.md) — the gate pipeline whose exits this ADR classifies.

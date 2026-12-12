# Reflector

> **Engine ownership (ADR-142)**: c0wrk owns the execution and orchestration packages (`core/executor`, `core/router`, `core/reflector`, `core/subagent`, `core/conductor`). They consume shared `fl1nt/agent` types.

## Role

The Reflector analyzes an execution trajectory (`[]agent.Step`) and produces a structured self-correction insight — the `Reflection` (summary, root cause, suggested action: retry / replan / abort) that drives the Conductor's retry policy and the `reflect` tool. It is an engine primitive living in `core/reflector`; the package-level compile-time check asserts `*Reflector` implements `conductor.Reflector` (the interface in `core/conductor/interfaces.go`).

## Key Files

- `core/reflector/reflector.go` — the engine: `New(caller, Config)`, `Reflect(ctx, trajectory, plan, prevReflections)` → `(*conductor.Reflection, error)`, the structured-JSON output contract with its two-nudge repair policy (`errReflectionUnparseable` / `reflectionParseError`), `SetReasoningEffort`
- `core/reflector/core.go` — `NewCore`: the merged c0wrk constructor with `prompts.ReflectorSystem` (the former `core/reflector_adapter.go`, deleted — ADR-142)
- `core/conductor/interfaces.go` — the `Reflector` interface; `core/conductor/types.go` — the `Reflection` types the engine implements

## Config

`Config` carries: `SystemPrompt` (c0wrk sets `prompts.ReflectorSystem` via `NewCore`), `AnalyzeFooter` (defaults to a standard analysis request), `ReasoningEffort` (initial tier, runtime-mutable via `SetReasoningEffort`; empty resolves the one-shot tier-Off policy via `llm.ReasoningForCall` from the optional `Family`/`Model` identity).

## c0wrk Integration

- The builder wires `reflector.NewCore(overrideWrap(loggedCaller, serviceModels, ServiceModelKeyReflector))` — the service-model pin for the `reflector` key ([ADR-131](../../decisions/131-per-purpose-model-overrides.md)) rides the same logging/dump wrapper chain as every other service caller; the session effort is applied through `SetReasoningEffort`.
- The Conductor invokes reflection on failed steps per the retry policy ([conductor.md](conductor.md)); the `reflect` tool exposes the same primitive to the model mid-loop.
- The reflection caller is model-override-aware: a per-request or per-service pin applies without re-wiring (see [../llm-providers.md](../llm-providers.md), Model Override).

## Engine Behavior

The reflector issues one `oneshot`-style structured call: the trajectory is rendered into the user message (`buildUserMessage`), the response must be a single JSON object matching the `Reflection` fields, and a failed parse gets the `reflectionRetryHint` nudge before the final `errReflectionUnparseable` failure (fail-closed: no fabricated reflection).

# ADR-145: Direct Sidebar Task Dispatch

## Status

Accepted

## Context

The Specs panel required a second click after previewing a framework-declared prompt, including prompts supplied by the checkout's `.c0wrk/specs.yaml`. Research task actions already dispatched directly.

## Decision

An explicit click on an enabled Research (including Papers) or Specs task action submits its prompt without a separate preview or confirmation. Keep existing session targeting, including Shift-click to start a new session where supported. This changes neither action eligibility nor the tool-policy pipeline. See [SECURITY.md](../../SECURITY.md) for the threat-model rationale.

## Consequences

Specs no longer gives the operator a chance to inspect repository-authored prompts before they are sent. Loading a framework does not trigger a task, and a task-launch click does not approve any tool call or destructive UI operation.

## Alternatives Considered

Keep the prompt preview for repository-defined actions: rejected in favor of a consistent single-click task launch without changing the execution security boundary.

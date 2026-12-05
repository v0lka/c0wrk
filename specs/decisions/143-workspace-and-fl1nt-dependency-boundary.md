# ADR-143: Current Workspace and fl1nt Dependency Boundary

## Status

Accepted

## Context

After the engine fork in [ADR-142](142-engine-fork-c0wrk-sp4rk.md), c0wrk no longer needs sp4rk to build. The standard cross-repository cycle is c0wrk plus fl1nt. Also, the published fl1nt v0.1.0 module pins Flowsh v0.9.1 and imports it for shell analysis, contrary to [ADR-141](141-fl1nt-extraction.md)'s original Flowsh prohibition.

## Decision

1. Keep the local, gitignored workspace at the c0wrk root. For a fresh c0wrk/fl1nt workspace run `go work init . ../fl1nt` there. Add `../flowsh` or `../sp4rk` with `go work use` only for a cycle involving that checkout. Do not commit `go.work`, `go.work.sum`, or a `replace` directive.
2. For the c0wrk/fl1nt release cycle, publish Flowsh first only if it changed; update fl1nt's Flowsh pin if needed, publish fl1nt, then run `make bump` in c0wrk and verify the standalone build with `GOWORK=off`. ADR-031's sp4rk recipe and publish order describe the historical engine dependency, not the current default.
3. The dependency direction for shell analysis is **c0wrk → fl1nt → Flowsh**. The standing dependency criterion in ADR-141 §5 is replaced: `GOWORK=off go build ./...` in fl1nt must pass; fl1nt's `go.mod` and standalone `go mod graph` must have no `github.com/v0lka/sp4rk` or `github.com/v0lka/c0wrk` dependency. The reviewed, pinned `github.com/v0lka/flowsh` edge is allowed. Other review and security criteria in ADR-141 still apply.

## Consequences

The default local recipe requires no checkout beyond c0wrk and fl1nt. Published builds keep using the module pins, and the standalone dependency check still guards against upstream references to either engine.

## Alternatives Considered

- Require all sibling checkouts: unnecessary for ordinary c0wrk/fl1nt work and breaks the recipe if a checkout is absent.
- Keep Flowsh prohibited: contradicts the released shell-analysis dependency and is not a valid acceptance criterion for the pinned module.

## Related

- Partially supersedes [ADR-031](031-gowork-repo-root.md) (default workspace membership and publishing recipe) and [ADR-141](141-fl1nt-extraction.md) (default workspace cycle and Flowsh dependency clauses in §§1 and 5).
- [Core ↔ fl1nt contract](../contracts/core-fl1nt.md) documents the live boundary.

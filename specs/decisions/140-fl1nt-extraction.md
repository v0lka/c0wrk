# ADR-140: fl1nt Extraction — Low-Level Primitives in a Standalone Module

## Status

Accepted

## Context

sp4rk hosts two kinds of code. The engine: executor, conductor, router, planner, tool registry, LLM providers, MCP gateway. And beneath it a growing set of leaf primitives that are not engine-specific at all: `pathutil`, `safeio`, `strutil`, `sysproc`, `appendcodec`, `ignore`, the prompt-injection helpers in `security`, the response-parsing half of `oneshot`. c0wrk already reaches across the engine boundary to consume some of them directly — eight files import `github.com/v0lka/sp4rk/pathutil`, including `backend/config/paths.go` — and every future "shared algorithm" would land in sp4rk by default, because there is no lower home.

Three forces make that default wrong:

1. **Dependency gravity.** A primitive that only needs the standard library lives one import away from provider SDKs, cgo and `golang.org/x/...`. The cheapest place to add a dependency becomes the place everything else depends on.
2. **Security blast radius.** The primitives are the security floor — path containment, symlink-refusing I/O, process containment, untrusted-content wrapping. Their review standard (stdlib-only, fail-closed, tests-mandatory) is stricter than the engine's, and keeping the two standards in one repository requires constant vigilance.
3. **Versioning cadence.** sp4rk publishes engine changes; a pure bug fix in a path helper should not have to ride an engine release, and the engine should not churn its published pin because a leaf package moved.

Meanwhile the local development topology already cycles sibling repositories through the c0wrk-root gitignored `go.work` (ADR-031: c0wrk + sp4rk + flowsh), and the same mechanism extends to a third module with no new machinery. An empty sibling repository (`Repositories/fl1nt`, a single empty initial commit, no remote yet) exists to become that module.

## Decision

**fl1nt becomes a third standalone module — `github.com/v0lka/fl1nt` (Go 1.27.4) — the low-level primitives library of the v0lka agent stack: LLM/agent-loop primitives and security primitives, nothing above the leaf level.**

### 1. Target model (dependency direction)

```
c0wrk (desktop host) ──imports──▶ sp4rk (agent engine) ──imports──▶ fl1nt (leaf primitives)
        └───────────────────────────────────────────────────────imports──▶ fl1nt
```

- fl1nt imports the Go standard library, plus only deliberately reviewed, pinned third-party dependencies — each addition is its own reviewed decision (ADR-worthy in fl1nt). fl1nt **never** imports `github.com/v0lka/sp4rk`, `github.com/v0lka/flowsh` or `github.com/v0lka/c0wrk`.
- sp4rk may import fl1nt. c0wrk's `core/`, `backend/` and `desktop/` layers import fl1nt packages **directly**, following the ADR-008 rule: no alias or re-export layer is ever created for fl1nt symbols.
- fl1nt holds no knowledge of orchestration, providers, persistence or UI: if a package needs a router, a tool registry, a session concept or a provider client, it is engine material and belongs in sp4rk, not fl1nt.

### 2. Responsibility split

| Repository | Owns                                                              |
| ---------- | ----------------------------------------------------------------- |
| c0wrk      | desktop app lifecycle, sessions, config, persistence, frontend, host-side policy wiring |
| sp4rk      | the agent engine: executor/conductor/planner/reflector/router, tool registry, LLM providers, MCP gateway, skills |
| fl1nt      | leaf primitives: algorithms and hardened floors that LLM/agent systems need but that do not know they are used by one |

### 3. Strangler migration strategy

Packages move from sp4rk to fl1nt in **reviewed waves** (the Ф-series), never in one big-bang cutover:

1. A wave picks one cohesive primitive set; code and tests move together.
2. The code lands in fl1nt; `GOWORK=off go build ./...` is green inside the fl1nt checkout (the "no sp4rk dependencies" criterion below).
3. sp4rk switches its internal imports to fl1nt and re-publishes; its own public API stays source-compatible during the wave (a temporary thin re-export may bridge one release and is deleted in the next breaking one).
4. c0wrk switches its direct imports where applicable and advances pins.
5. The wave is complete only when the sp4rk and c0wrk suites are both green — the "security does not drop" criterion below.

### 4. Three-repository go.work cycle (extends ADR-031)

During cross-repo development cycles the local workspace at the c0wrk repository root gains the third `use` entry:

```go
go 1.27.4

use (
	.
	../fl1nt
	../flowsh
	../sp4rk
)
```

ADR-031's rules carry over unchanged and now cover three modules: the file stays gitignored (`go.work`, `go.work.sum`), `go.mod` pins remain the published truth for every consumer, no `replace` directive is ever committed, and the publishing order is **fl1nt → sp4rk → c0wrk** — sp4rk's pin advance consumes the fresh fl1nt, c0wrk's consumes the fresh sp4rk. CI on every repository's `main` stays green only at published-pin points, as before. fl1nt's own checkout never carries a `go.work`: it always builds standalone.

### 5. Standing acceptance criteria for every wave

- **"No sp4rk dependencies"**: `GOWORK=off go build ./...` inside the fl1nt checkout stays green, and fl1nt's `go.mod` / `go mod graph` shows no `github.com/v0lka/sp4rk`, `.../flowsh` or `.../c0wrk` edge. The bootstrap state (wave 0, this decision) establishes the floor; fl1nt's CI runs build + lint + test against the standalone module, so a violation fails a PR.
- **"Security does not drop"**: a security-relevant primitive migrates only together with its tests, with its fail-closed semantics preserved verbatim. The regression surface is the combined sp4rk + c0wrk suite — the capability-group floor of ADR-024, the flowsh criteria contract (ADR-052, amended by 057/061) and the judge funnel (ADR-026, ADR-028) all sit on top of these primitives. A wave that changes observable security behavior is rejected, or requires its own ADR before it lands.

### 6. Repository bootstrap (wave 0 — this decision)

fl1nt starts as: `go mod init github.com/v0lka/fl1nt` (Go 1.27.4); `.golangci.yml`, `Makefile` and `.github/workflows/ci.yml` (build + lint + test on linux, macOS and Windows, golangci-lint v2.14.0, toolchain pinned in lockstep with `go.mod`) modeled on sp4rk; a root `doc.go` package carrying the module's mission; a `README.md` (mission: low-level LLM/agent-loop and security primitives, dependency direction, wave criteria); an `AGENTS.md` (project shape, dependency floor, commands, conventions); a `SECURITY.md` skeleton (threat model sketch, hard constraints, reporting); and a spec system — `specs/META.md` + `specs/INDEX.md` using the same format rules as c0wrk's `specs/META.md`. ADRs for fl1nt-internal decisions live in fl1nt's own `specs/decisions/` (numbering restarts at `001` there); cross-repository decisions like this one stay in c0wrk, where the go.work cycle is owned. The go.work change (adding `../fl1nt`) is local-only and never committed, per ADR-031.

## Consequences

**Positive:**

- The dependency-gravity problem disappears: the lowest layer of the stack is stdlib-only by construction, and adding a dependency there becomes a loud, reviewed event.
- Security primitives get a minimal-blast-radius home whose stricter review standard is expressed in its own SECURITY.md.
- sp4rk slims toward being an engine; primitives version independently of engine releases.
- c0wrk gains a legitimate direct-import target for shared algorithms below the engine, instead of growing `core/` utility packages or reaching deeper into sp4rk internals.

**Negative:**

- Three-repository publishing ceremony for every wave: fl1nt publish → sp4rk pin + publish → c0wrk pin. Mid-cycle pushes are red on all three, as with ADR-025/031.
- Fresh local cycles need the sibling checkouts side by side (`Repositories/{c0wrk,sp4rk,flowsh,fl1nt}`) for the c0wrk-root workspace to resolve.
- Temporary re-export bridges inside sp4rk during waves are deliberate debt, retired only at a next breaking release.
- One more repository to search and clone; mitigated by strict leaf-package boundaries.

## Alternatives Considered

**Keep the primitives in sp4rk (status quo)**: rejected — the dependency-gravity, blast-radius and versioning forces above; the status quo only holds while vigilance holds, and every shared algorithm added to sp4rk deepens the problem.

**New shared-utility packages inside c0wrk `core/`**: rejected — c0wrk is the host application, the import direction runs engine → host (ADR-008), and sp4rk cannot import c0wrk, so the primitives would fork instead of being shared.

**A multi-module in-repo layout inside sp4rk (per-package modules behind `replace`)**: rejected — ADR-014 → ADR-015 already walked the in-repo separate-module path and rejected it (replace-directive breakage, CI complexity); the external published module is the proven shape.

**Copy/fork the primitives into fl1nt without a strangler plan**: rejected — immediate duplication drift between two live copies of security-critical code; the wave discipline exists precisely to prevent that.

## Related

- Extends [ADR-031](031-gowork-repo-root.md) — the repo-root gitignored `go.work` gains `../fl1nt` as a third `use` entry; the publishing order and pin rules apply unchanged to the longer chain.
- [ADR-015](015-sp4rk-external-module-dependency.md) — repository-content rules (pinned `require`, no `replace`, no committed `go.work`); fl1nt, as an external module, inherits them.
- [ADR-008](008-backend-sp4rk-direct-import.md) — direct imports with no alias/re-export layers; applies to fl1nt symbols consumed by sp4rk and by every c0wrk layer from day one.
- [ADR-024](024-group-policies.md) — the capability-group security floor whose underlying primitives (containment, hardened I/O, fail-closed gates) are the primary fl1nt extraction candidates; the "security does not drop" criterion protects it.
- [ADR-028](028-session-pinned-judge.md) — the judge provisioning funnel stays c0wrk-side; the extraction boundary must never move judge/policy semantics, and wave verification uses the full funnel as regression surface.

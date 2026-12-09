# ADR-141: fl1nt Extraction — Low-Level Primitives in a Standalone Module

## Status

Accepted — amended 2026-12-03 by the descend wave (release window №2): c0wrk's own transport primitives — `core/llmbudget` (c0wrk ADR-071), `core/llmtls` (c0wrk ADR-054) and `core/proxy` — descended into fl1nt as `fl1nt/llmbudget`, `fl1nt/llmtls` and `fl1nt/proxy` (see "Descend waves" below). Amended again 2026-12-03 by the spec split (release window №3, Ф5): the canonical specs for every primitive domain moved into fl1nt's spec system (see "Spec split" below). [ADR-144](144-workspace-and-fl1nt-dependency-boundary.md) supersedes the default workspace cycle in §4 and amends the Flowsh dependency boundary reflected in §§1 and 5.

> **Historical scope (2026-12-06):** Context, the pre-fork diagram in §1, the ownership table in §2, the migration and bootstrap in §§3 and 6, and the workspace and publish recipe in §4 record the extraction era. In §§7–8, the former engine’s optional adoption, the release-window sequence and the old spec inventory are historical records, not current c0wrk instructions. Consequences, Alternatives and Related record the rationale and links at the time of extraction. The leaf-module rules in §1, the checks in §5, the transport descents and the canonical fl1nt primitive specs still apply. [ADR-144](144-workspace-and-fl1nt-dependency-boundary.md) governs current workspace membership, release order and the reviewed Flowsh edge. c0wrk owns its engine.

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

- fl1nt imports the Go standard library and deliberately reviewed, pinned third-party dependencies. Each addition requires its own review. fl1nt stays below application and agent-engine modules. For shell analysis, the reviewed dependency direction is **c0wrk → fl1nt → Flowsh** ([ADR-144](144-workspace-and-fl1nt-dependency-boundary.md)).
- c0wrk's `core/`, `backend/` and `desktop/` layers import fl1nt packages **directly**, without aliases or re-exports (ADR-008).
- Orchestration, provider clients, application persistence and UI belong in the consumer, outside the fl1nt primitive layer.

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

- **Standalone leaf module**: `GOWORK=off go build ./...` inside the fl1nt checkout stays green. The manifest and standalone graph satisfy the dependency boundary in [ADR-144](144-workspace-and-fl1nt-dependency-boundary.md). fl1nt's CI runs build + lint + test against the standalone module.
- **"Security does not drop"**: a security-relevant primitive migrates together with its tests and preserves its fail-closed semantics. Regression coverage includes fl1nt's tests and c0wrk's capability-group floor (ADR-024), Flowsh criteria contract (ADR-052, amended by 057/061) and judge funnel (ADR-026, ADR-028). A wave that changes observable security behavior is rejected or requires its own ADR before it lands.

### 6. Repository bootstrap (wave 0 — this decision)

fl1nt starts as: `go mod init github.com/v0lka/fl1nt` (Go 1.27.4); `.golangci.yml`, `Makefile` and `.github/workflows/ci.yml` (build + lint + test on linux, macOS and Windows, golangci-lint v2.14.0, toolchain pinned in lockstep with `go.mod`) modeled on sp4rk; a root `doc.go` package carrying the module's mission; a `README.md` (mission: low-level LLM/agent-loop and security primitives, dependency direction, wave criteria); an `AGENTS.md` (project shape, dependency floor, commands, conventions); a `SECURITY.md` skeleton (threat model sketch, hard constraints, reporting); and a spec system — `specs/META.md` + `specs/INDEX.md` using the same format rules as c0wrk's `specs/META.md`. ADRs for fl1nt-internal decisions live in fl1nt's own `specs/decisions/` (numbering restarts at `001` there); cross-repository decisions like this one stay in c0wrk, where the go.work cycle is owned. The go.work change (adding `../fl1nt`) is local-only and never committed, per ADR-031.

### 7. Descend waves (c0wrk → fl1nt) — the reverse direction

The extraction waves above flow sp4rk → fl1nt. A second, reverse direction exists by the same leaf-level criteria: a c0wrk `core/` package that is a reusable **transport** primitive — no router, no tool registry, no session or UI knowledge — may **descend** into fl1nt, so any host (and optionally sp4rk) can stand on it. The descend set executed in release window №2:

| c0wrk package (former) | fl1nt package   | Contents                                                                                                    |
| ---------------------- | --------------- | ----------------------------------------------------------------------------------------------------------- |
| `core/llmbudget`       | `fl1nt/llmbudget` | adaptive per-model LLM request budgets (c0wrk ADR-071): the sample table, the estimator, the classes and the arming `Transport` |
| `core/llmtls`          | `fl1nt/llmtls`  | per-provider TLS pinning (c0wrk ADR-054): `DialPolicy`, the resolvers, SPKI fingerprints, the probe         |
| `core/proxy`           | `fl1nt/proxy`   | HTTP proxy infrastructure: transport/client builders, the bypass matcher, the CA pool, the env export, URL masking |

Descend rules, mirroring §3's wave rules in the reverse direction:

1. The code lands in fl1nt with c0wrk-specifics cleaned into parameters and interfaces: the host's config keys (`timeouts.*`, `llm.models.*`, `proxy.*`) stay host-side and are fed in through `llmbudget.TransportOptions`, `llmtls.DialPolicy` and `proxy.Config`; doc comments keep design-record provenance only ("c0wrk ADR-NNN"), never live spec paths.
2. Code and tests move together, behavior verbatim — the host's suite is the regression surface (the embedded-LLM seam of ADR-066 D13 and the ADR-071 kill-switch included).
3. c0wrk switches its imports to fl1nt and deletes the core copies. sp4rk may adopt the descended packages at its own discretion — it is not obliged; its engine keeps its own transport wiring.
4. The publishing order shortens to **fl1nt → c0wrk** (no sp4rk step): fl1nt publishes, c0wrk advances its `go.mod` pin. Mid-cycle, the gitignored go.work keeps local builds green exactly as in §4.

### 8. Spec split (release window №3 — Ф5)

The waves above moved code; the spec systems lagged behind them, and Ф1 deliberately left a drift-ledger: every sp4rk spec of a moved primitive domain carried a "retained as a pointer; the full transfer to fl1nt's spec system is Phase 5 (Ф5)" banner, and c0wrk's integration specs kept linking the sp4rk copies as the reference. Ф5 closes that ledger:

1. **fl1nt/specs becomes the canonical documentation of every primitive domain.** The 19 sp4rk specs of the moved domains (llm-providers domain + contract, tools contract, agents, appendcodec, ignore, memory README + compaction, oneshot, pathutil, prompt-building, safeio, skills, strutil, sysproc, tool-system README/builtins/mcp-gateway/websearch) were transferred into fl1nt's spec system — same formats (fl1nt's `specs/META.md` mirrors c0wrk's), package paths rewritten to the fl1nt layout, engine references reworded to consumer-neutral provenance — and five new specs were created: `domains/llmbudget.md`, `domains/llmtls.md`, `domains/proxy.md` (the descended trio, provenance c0wrk ADR-071/054), `domains/agent.md` (the shared loop-type floor both engines stand on, per ADR-142) and `domains/security.md` (the untrusted-content wrapping primitive).
2. **sp4rk's copies are retained as historical origin.** Each banner flipped from "full transfer is Ф5" to a link to the canonical fl1nt file; sp4rk's `specs/INDEX.md` marks the moved entries. The engine domains (orchestration, framework, embedding, the agent-execution contract, architecture) remain in sp4rk for its external consumers — c0wrk's engine-fork documentation (ADR-142) is canonical for its own copies.
3. **c0wrk's integration specs retarget their canon links** for primitive domains from sp4rk to fl1nt (the drift-ledger's "0 broken canon links" criterion), and their prose names fl1nt as the primitive owner. `make bump` resolves the fl1nt remote (the descend-window change recorded here); the SECURITY.md responsibilities are re-split across the three repositories — fl1nt's fleshed out from the bootstrap skeleton to the floor's policy, sp4rk's created for the engine side, c0wrk's Mechanism Ownership table unchanged (it was already correct).
4. No code moved in this wave: it is documentation and navigation only. The "security does not drop" and "no sp4rk dependencies" criteria are untouched by construction.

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

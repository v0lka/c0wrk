# ADR-147: Layered adoption of the 2026-07-28 MCP protocol era

## Status

Accepted

## Context

MCP protocol revision `2026-07-28` introduced the stateless core — negotiation through `server/discover`, every request carrying the negotiated revision and a client-capability declaration in `_meta`, `Mcp-Method`/`Mcp-Name` headers on the wire — alongside server-initiated round-trips (MRTR — elicitation, where a tool answers `input_required` and the server asks the client a question), tasks, and cache hints. The ecosystem is migrating onto the stateless era, and the protocol's announced deprecation horizon for the SSE transport is ~2027-07.

fl1nt bumped its `mark3labs/mcp-go` pin `v0.45.0 → v1.8.0` ([fl1nt ADR-018](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/018-mcp-go-v1-protocol-2026-07-28.md)): era negotiation is automatic and per connection, the raw `tools/list` path is decorated for the modern era, `ServerStatus.ProtocolVersion` mirrors the negotiated revision, an `input_required` result fails cleanly because no elicitation handler is registered, and GO-2026-6911 is closed upstream while the origin-pinned redirect policy stays defense-in-depth. Everything c0wrk needs to speak the new wire is a fl1nt primitive it already embeds.

What the engine deliberately leaves to the host is the interaction half. c0wrk owns the human-in-the-loop pipeline — the Pending Actions Bar, the pending-confirmation funnel, the ask-user forms — that server-initiated elicitation would have to join. Wiring a round-trip is a pipeline and UX design problem, not a dependency bump, and the fl1nt decision explicitly leaves that design to embedding hosts.

## Decision

Adopt the era in layers: the wire now, the host-facing features as separate future waves.

1. **Layer 1 — the wire, now.** c0wrk rides the engine's era negotiation with no per-era configuration and no c0wrk-side protocol code. The negotiated revision surfaces to the frontend through the embedding: `MCPServerStatusInfo` embeds `mcp.ServerStatus`, so `GetMCPStatus` carries the optional `protocol_version` field (`omitempty` — filled from the live connection, reset on every close, omitted for a server that never completed its handshake). The frontend type and the `isMCPServerStatus` boundary guard admit it as an optional string, and the MCP settings card renders it as a secondary badge (`MCPServerCard.tsx`) when the field is present — the render rides the first Layer 2 wave, which lands in the same change set (see the Historical Note), rather than being a Layer 1 deliverable of its own. The GO-2026-6911 allowlist exception is deleted (the upstream fix shipped in mcp-go `v1.6.0`, carried by fl1nt's pin); fl1nt's origin-pinned redirect policy stays defense-in-depth.
2. **MRTR/elicitation stays unwired in Layer 1.** Server-initiated elicitation requests are not connected to c0wrk's HITL pipeline: no elicitation capability is declared to servers and no handler is installed, so a tool answering `input_required` fails as a tool error naming the missing round-trip handler — no hang, no unhealthy mark, no prompt surfaced to the user.
3. **Layer 2 — host-facing features, later, as separate waves.** Wiring elicitation into the HITL pipeline, MCP tasks, and cache hints each require their own design and ADR. The constraint set a Layer 2 elicitation wave inherits: the Pending Actions Bar surface for a server-initiated question (a new HITL shape beside tool confirmations and ask-user forms), the fl1nt handler seam a host installs (a `WithManualInputRoundTrips`-style option on the gateway), and the per-call timeout bounds ([ADR-063](./063-mcp-tool-timeouts.md)) a mid-task round-trip must live inside. The clean `input_required` error keeps the seam open without freezing any of those decisions.
4. **The SSE fallback stays until its deprecation horizon (~2027-07).** Dropping the SSE leg is future work with its own decision when the ecosystem sunset materializes; the era adoption removes nothing.

## Consequences

- Servers of both wire eras connect through the same configuration with no new knobs; the wire layer itself is invisible to the user, and the `protocol_version` badge on each server card (filled from the live connection, absent for a server that never completed its handshake) is the field's one settings-UI surface.
- The frontend boundary gains an optional field validated permissively (string when present, absent otherwise), so older backends and newer payloads interoperate — additive-only, like the other `MCPServerStatusInfo` fields.
- `make vulncheck` runs green in both graph shapes — the local `go.work` workspace and the standalone `GOWORK=off` module graph — because the module pin is the released fl1nt `v0.4.0`, which carries mcp-go `v1.8.0` and the GO-2026-6911 fix; the dated allowlist exception is deleted (the gate's stale-entry discipline — an entry that no longer covers a real finding fails).
- Server features that depend on a client-declared elicitation capability stay invisible to users until Layer 2: a tool that hard-requires a round-trip degrades to the clean error instead of hanging, and c0wrk never blocks a task on a server question it never asked for.
- Layer 2 arrives as separate ADRs; this decision records the sequencing and the constraint set each wave inherits, not the Layer 2 designs themselves.

## Alternatives Considered

- **Full Layer 2 immediately (wire MRTR→HITL and tasks with the bump):** Rejected because the HITL pipeline requires separate design and UX decisions — a server-initiated question surfacing in the Pending Actions Bar needs its own interaction shape, capability declaration, timeout policy and failure semantics — and freezing those into a dependency-bump change couples host UX to engine timing. The layered split lands the wire transparently while the UX work is designed deliberately.
- **Refuse the upgrade (stay on mcp-go `v0.45.0` through fl1nt):** Rejected because the ecosystem is migrating onto the stateless era and the SSE deprecation horizon (~2027-07) is ticking — a pre-stateless client progressively loses the servers worth connecting to — and the old pin carries GO-2026-6911, forcing the dated allowlist exception to be carried and re-reviewed indefinitely.
- **Admit `protocol_version` at the type/guard boundary without rendering it anywhere:** Rejected — a secondary badge beside the transport badge is one line of card UI, and the negotiated revision is exactly the connectivity-level diagnostic a settings card exists to show; the render shipped with the first Layer 2 wave in the same change set instead of waiting for a fuller Layer 2 surface to spend the UI real estate on.

## Related

- [fl1nt ADR-018](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/018-mcp-go-v1-protocol-2026-07-28.md) — the engine-side decision this layers on: the mcp-go v1.8.0 bump, era negotiation, wire decoration, the unwired MRTR seam.
- [MCP gateway](../domains/tool-system/mcp-gateway.md) — the c0wrk wiring spec: the era-negotiation section and the Layer 1 invariants.
- [Desktop/frontend contract](../contracts/desktop-frontend.md) — the `MCPServerStatusInfo` / `GetMCPStatus` payload carrying `protocol_version`.
- [ADR-063](./063-mcp-tool-timeouts.md) — the per-server `timeout` / `call_timeout` bounds a Layer 2 round-trip must live inside.
- [SECURITY.md](../../SECURITY.md) — the GO-2026-6911 closure and the retained origin-pinning defense-in-depth.

## Historical Note

2026-12-10: The first Layer 2 wave named in decision 3 landed as
[ADR-148](./148-mrtr-elicitation-hitl.md) — the elicitation→HITL wiring
(the `mcp_input` action behind `mcp.mrtr`), built on fl1nt ADR-019's raw
`tools/call` round-trip loop rather than a `WithManualInputRoundTrips`-style
option. MCP tasks landed alongside as [ADR-149](./149-mcp-tasks.md) (the
`mcp.tasks` channel, same change set), and the `protocol_version` badge
named in decision 1 shipped in the same change set as this wave's
settings-UI render of the Layer 1 wire field; the remaining wave (cache
hints) and the SSE-fallback removal are still future work. Decision 2's
"MRTR/elicitation stays unwired" statement describes the Layer 1 state at
decision time; it is superseded by ADR-148 whenever `mcp.mrtr.enabled` is on
(the default).

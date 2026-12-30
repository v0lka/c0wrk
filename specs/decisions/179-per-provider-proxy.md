# ADR-179: Per-Provider Proxy URLs and Pin-Through-Proxy

## Status

Accepted — supersedes in part [ADR-054](./054-per-provider-tls-pinning.md) Decision §2 ("Proxy wins, on every dial path"): a compatible family's SPKI pin is no longer ignored when a proxy dials; it is enforced on the effective dial path.

## Context

Provider networking had exactly one routing mechanism: the global HTTP proxy
(`proxy.enabled` + `proxy.url`, exempted per host by `proxy.bypass_list`).
ADR-054's Alternatives explicitly rejected a per-provider proxy opt-out —
"routing policy is global and operator-owned" — and, for the same transport
reason, ruled that when the proxy dials for a host, a compatible family's SPKI
pin is **ignored**: an inspecting proxy re-encrypts with its own certificate,
so an origin pin layered on top would reject a legitimately configured setup.

Real setups keep paying for both rulings:

- An operator who needs **one** provider on a different route — a direct line
  for a self-hosted gateway while everything else rides the corporate proxy, a
  SOCKS5 tunnel for a region-blocked vendor endpoint — has no in-config
  expression for it and falls back to environment-level proxying outside
  c0wrk, which is invisible to the config, the settings UI and validation.
- A pin plus an effective global proxy silently means "no pin": the field
  renders disabled (ADR-054 §8), the probe refuses (§5), and the operator's
  trust decision is set aside whenever the proxy is on. Yet the pin exists
  precisely because the operator does not trust the path — an inspecting
  proxy is the case a pin should constrain, not excuse.

Five provider families exist since ADR-171 — the typed `anthropic` / `chatgpt`
/ `kimi` maps and the compatible `openai_compatible` / `anthropic_compatible`
maps — enumerated by one canonical list (`allProviderEntries` →
`GetAllProviderConfigs`) that every dial path and the router already consume.

## Decision

**1. Every family gains one optional `proxy_url` key.** All five provider
families carry a single flat string (`proxy_url`, `omitempty`):

- empty / absent — the global proxy posture applies (`proxy.enabled` +
  `proxy.url` + `proxy.bypass_list`), unchanged;
- non-empty — **this URL is the provider's dial path** for every request to
  that provider: it replaces the global proxy route for it. The global
  bypass list governs the global proxy's dialing decisions; a provider with
  an explicit URL does not consult it — there is nothing to bypass, the
  provider never rides the global proxy.

The URL is the only switch — no separate enable boolean, mirroring ADR-054
§1's "the pin is the switch". Allowed schemes: `http`, `https`, `socks5`, and
the URL must carry a host (`socks5h` is deliberately absent until a real need
records it). Everything else fails closed.

**2. `tls_fingerprint` stays compatible-only.** The typed families do not
gain a pin key. ADR-054's rationale stands unchanged — vendor endpoints with
publicly trusted certificates, where a pin adds breakage without adding
trust — and this ADR adds no reason to revisit it. What changes is only the
pin's interaction with proxies (decision 3), never its membership.

**3. The pin is enforced on the effective dial path** — superseding ADR-054
§2. For a compatible family, a non-empty pin is verified on whatever path
actually carries the request:

| effective path                | the pin matches                                        |
| ----------------------------- | ------------------------------------------------------ |
| direct (no proxy, or bypassed) | the endpoint's own SPKI (unchanged)                    |
| the global or a per-provider proxy | the SPKI that hop presents                        |

For an inspecting MITM proxy the presented SPKI is the proxy's own
certificate, so the pin then pins the controlled MITM hop — the one trust
decision an operator can actually make on that path. No dial path ignores a
pin anymore.

This is a **behavior change for existing configs** that combine a pin with an
effective global proxy: such a config previously connected with the pin inert
(ADR-054 §2); it now fails closed with a pin mismatch whenever the presented
SPKI differs from the pinned one. The remedies are explicit — re-pin through
the proxy (the fetched fingerprint is then the proxied path's SPKI, exactly
what a pin on that path must match), or add the host to `proxy.bypass_list`
(a bypassed host dials directly, so its origin pin applies, as before). The
failure is a refused connection, never a silent downgrade to accept-any.

**4. One shared validation gate.** `config.ValidateProviderProxyURL` is the
single `proxy_url` gate: empty is valid; anything else must parse as an
absolute URL with an `http` / `https` / `socks5` scheme and a host. Both
frontiers pass through it — `validate()` (the load path) and the
`UpdateLLMConfig` trust boundary — because Save persists without validate,
the same split that ADR-071 D3's `timeout_class` gate already handles.
Values survive saves: the wire `ProviderConfigRequest.ProxyURL` is a pointer
sentinel (nil = keep the persisted value; non-nil applies verbatim, so an
explicit `""` clears it), resolved per instance like the pin (ADR-054 §6)
and carried through every section merge, so a debounced partial save never
drops a hand-edited `proxy_url`. The pin probe's draft rides the same
sentinel: `GetProviderTLSCertificateRequest.ProxyURL` is a pointer too —
nil = the persisted override, an explicit `""` = the override is cleared for
the probe (it dials the global posture) — so a fingerprint is never fetched
through a URL the pending save is about to drop. The gate checks shape
only — it never dials.

**5. The enumeration carries the key.** `providerEntry` and
`ProviderWithModels` (hence `GetAllProviderConfigs` and
`ResolveDefaultModelProvider`) carry `ProxyURL` for all five families, so the
dial-path wiring consumes the one canonical provider list instead of a
parallel per-family read.

**6. A proxy client that cannot build refuses instead of rerouting.** When a
per-provider client build fails at runtime (an unreadable `proxy.tls_cert_dir`,
drift between the shape gate and the build) the dial paths hand out a
REFUSING client — a transport whose proxy resolution fails every request with
the build reason — instead of silently rerouting: the builder's per-provider
cache (`rebuildProviderProxyClients` / `providerProxyClientFor`) never falls
back to the global posture, and the provider-auth instance client never falls
back to a direct connection. A mis-typed `proxy_url` takes its provider down
at the next dial, exactly as the Consequences promise; the failure surfaces
where the request was going, not as a working connection over a different
route. The refusal stays a `*http.Transport` under the hood, so the llmtls
pin-wrapping clones it unchanged — a pinned provider refuses with the same
reason instead of silently dialing direct.

## Consequences

- Per-provider routing is expressible in config: one provider, one URL, no
  state outside `config.yaml`; `${VAR}` expansion applies like every other
  config value at consumption.
- A pin regains meaning under a proxy. "Pin + proxy" stops being a
  contradictory config and becomes the controlled-MITM pattern: pin the hop
  you actually dial.
- Existing "pin + global proxy" configs change behavior on upgrade — a
  working connection can start failing with a pin mismatch. This is
  intentional and documented here and in ADR-054's status; it is fail-closed,
  which is the posture every other misconfiguration in this subsystem takes.
- A mis-typed `proxy_url` takes its provider down at the next dial (fail
  visible, not silent); the shape gate catches scheme/host errors at load and
  at every settings save, but reachability is only proven by dialing.
- Enforcement is a decision, not yet a wiring change: the dial paths
  (builder entry construction, the listing and probe paths, the §5 probe's
  while-the-proxy-dials rejection, the §8 UI gate keyed on the old rule) are
  re-aimed at the effective path by the follow-up wiring, which must keep
  ADR-054's transport disciplines — the two-resolver split, the long-timeout
  inheritance on the inference path, no lock across network calls.
- The settings UI gains the field with the same wiring step; until then the
  key is hand-edit-only and the nil sentinel keeps every existing save from
  touching it.

## Alternatives Considered

- **A pin key on the typed families too.** Rejected: ADR-054's rationale is
  untouched by this ADR — vendor endpoints present publicly trusted
  certificates, and subscription-auth providers additionally dial
  code-pinned endpoints (ADR-074).
- **`proxy_url` only on the compatible families.** Rejected: routing need is
  orthogonal to endpoint trust. The typed families dial fixed vendor hosts —
  exactly the traffic an operator may need to reroute (corporate egress,
  regional blocks) — and their absence of a BaseURL does not matter to a
  proxy URL.
- **A `{enabled, url}` object or a sibling boolean.** Rejected: the URL is
  the only switch; empty = inherit is unambiguous, and a reachable
  "enabled with empty URL" state would need a meaning invented for it — the
  mistake ADR-054 §1 already refused for the pin.
- **Keep "proxy wins" and make pins and proxies mutually exclusive.**
  Rejected: rejecting the config would lock operators out of the one honest
  trust statement available on a proxied path — pinning the controlled MITM
  hop — and silently un-pinning (the old rule) is what this ADR exists to
  end.
- **Express per-provider routing as additions to the global bypass list.**
  Rejected: the bypass list is a property of the global proxy's dialing, not
  a routing table; a per-provider URL replaces the route outright, and
  synthesizing bypass entries per provider would multiply global state to
  express a provider-local decision.
- **Validate reachability at save (dial the proxy).** Rejected: the settings
  save path must stay network-free and fast; a dead proxy fails loudly at
  the provider's next request, which is the same failure surface a bad
  `base_url` already has.

## Related

- [ADR-054](./054-per-provider-tls-pinning.md) — superseded in part (§2; the
  §5 probe gating and §8 UI gate follow the successor rule with the wiring)
- [ADR-171](./171-typed-named-provider-instances.md) — the five typed
  families this key lands on
- [ADR-071](./071-adaptive-llm-request-budgets.md) — decision 3's
  shared-gate pattern for keys both the load path and the settings boundary
  must accept
- [ADR-074](./074-chatgpt-subscription-auth.md) — the subscription endpoints
  that keep their own, non-config transport pinning
- [llm-providers](../domains/llm-providers.md) — the provider domain
- `config.example.yaml` — the authoritative tunable reference

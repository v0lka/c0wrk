# Networking

## Purpose

Defines the outbound-network policy every c0wrk HTTP client obeys: proxy routing — the global posture plus per-provider overrides — and bypass semantics, operator-supplied CA trust, per-provider TLS certificate pinning enforced on the effective dial path, and HTTPS-only hardening for security-relevant downloads. The domain owns transport composition, not protocol clients — LLM, MCP, search, update and tool-download traffic each build their own client on these rules.

## Key Files

- `fl1nt/proxy/proxy.go` (descended from `core/proxy` to fl1nt — the [ADR-141](../decisions/141-fl1nt-extraction.md) descend set; fl1nt owns the package, c0wrk only wires its config) — `Config`, `BuildTransport`/`BuildClient`, `BypassMatcher` (the single authority on bypass semantics), `SetEnvVars`/`ClearEnvVars`, and `MaskURL` for safe display
- `fl1nt/llmtls/llmtls.go` (descended from `core/llmtls` in the same set) — per-provider pinning: `Client` (the composition primitive called with the effective dial path's client), `SPKIFingerprint`, `FetchFingerprint`, `TargetHost`, plus the `DialPolicy`/`DirectDialClient` pair that routes the bypassed/direct leg of the global posture (the DialPolicy-gated `RouterEntryClient` resolver has no c0wrk caller left)
- `internal/securehttp/securehttp.go` — the HTTPS-only download policy shared by the update and tool-manager download surfaces (`RequireHTTPS`, `SecureRedirectCheck`, `SecureHTTPClient`, `ErrNonHTTPS`, `MaxRedirects`)
- `core/builder.go` — builds the global proxy client once per builder (`proxy.BuildClient` with `timeouts.webFetchProxyTimeout`) and threads it into the router, the built-in tool HTTP client, and the model registry; builds the per-provider proxy clients (`rebuildProviderProxyClients`, `providerProxyClientFor`) and composes `llmtls.Client` over the effective dial path's client on every provider connection (`providerEntryFromConfig`, `dialClientForTarget`)
- `core/builder_mcp.go` — hands the proxy client to the MCP gateway (`mcpCfg.HTTPClient`)
- `backend/configadapter.go` — `config.ProxyConfig` → `proxy.Config`, plus the `BuilderConfig.ExpandEnvVars` seam the proxy values and every consumer use
- `core/updater/checker.go`, `core/updater/downloader.go` — proxy-aware release check/download, both hardened with `securehttp`
- `core/toolmanager/download.go` — archive downloads behind `securehttp.SecureHTTPClient`
- `backend/frontend_api_provider_auth.go`, `backend/frontend_api_subscription_catalog.go`, `backend/frontend_api_updater.go` — backend-owned clients built from the live config: the OAuth token endpoints and the signed-in catalogs dial the instance's `proxy_url` first through `providerAuthInstanceOutboundHTTPClient` (empty = the global posture, bypass-aware, as before), while the update check/download follow the global posture

## Core Types

```go
// Proxy settings for every outbound connection (fl1nt/proxy.Config).
type Config struct {
    Enabled      bool
    URL          string   // scheme://user:password@host:port (scheme defaults to http)
    BypassList   []string // hostnames; "*.example.com" matches subdomains
    TLSCertDir   string   // directory of operator CA bundles (.pem/.crt)
    SetGlobalEnv bool     // export the proxy into child-process env
}

// The single authority on bypass semantics, shared by the proxy transport and
// the TLS resolvers so the two can never diverge. The zero value matches
// nothing. See specs/decisions/054-per-provider-tls-pinning.md.
type BypassMatcher struct{ /* exact hosts + "*.suffix" entries */ }

// How the global posture routes one provider dial — through the proxy, or
// direct because the host bypasses it. Decides the direct-vs-tunnel leg
// only: a set pin is enforced on both outcomes (ADR-179), so this is a
// routing verdict, not a pin gate.
type DialPolicy struct {
    ProxyActive    bool
    TargetBypassed bool
}
```

## Flow

```
config.yaml (proxy.*, llm.<provider>.proxy_url, llm.<provider>.tls_fingerprint)
        │
        ├─ configadapter.ToBuilderConfig → proxy.Config (+ ExpandEnvVars seam)
        │        │
        │        ▼
        │   core/builder: proxy.BuildClient(cfg, webFetchProxyTimeout)
        │        ├─ transport: ProxyFunc = bypass ? direct : proxyURL
        │        │              TLSClientConfig.RootCAs = system ∪ TLSCertDir
        │        ├─ RouterConfig.HTTPClient        (LLM inference)
        │        ├─ builtin tools HTTPClient       (web fetch/search)
        │        ├─ ModelRegistry.SetHTTPClient    (model metadata)
        │        └─ mcpCfg.HTTPClient              (MCP transports)
        │
        └─ per provider dial: effective path = own proxy_url ? own tunnel
                 : (global proxy ∧ ¬bypassed) ? global tunnel : direct
                 ├─ own or global tunnel → llmtls.Client: pin matches the SPKI
                 │                          the CONNECT-tunnel hop presents
                 └─ bypassed / no proxy  → pin matches the endpoint's own SPKI

download surfaces (updater, tool manager)
        └─ securehttp.SecureHTTPClient(client): every URL and every redirect
           hop must be https (loopback http excepted), ≤ MaxRedirects hops
```

## Proxy Routing

`proxy.BuildTransport` returns `(nil, nil)` when the section is disabled or the URL is empty, and every consumer treats a nil transport as "dial directly". A configured URL is normalized (a missing scheme becomes `http`), restricted to `http`, `https`, or `socks5`, and required to carry a host. Parse failures surface only the underlying reason, never the raw URL, so a proxy password cannot leak into logs or RPC errors.

**Per-provider override** ([ADR-179](../decisions/179-per-provider-proxy.md)): every provider family carries one optional flat key, `llm.<provider>.proxy_url`. Empty or absent keeps the global posture above unchanged; a non-empty URL is that provider's **only dial path** — it replaces the global proxy route outright for every request to the provider, and the global bypass list is not consulted (there is nothing to bypass: the provider never rides the global proxy). The URL is the only switch — no enable flag — and there is no chaining or failover: a per-provider URL is never composed with or behind the global proxy. A literal URL with a wrong shape fails closed at the config boundary (`config.ValidateProviderProxyURL` is the single gate, passed by both frontiers — the load path's `validate()` and the `UpdateLLMConfig` trust boundary, since Save persists without validate). A value carrying a `${VAR}` reference skips the shape check and expands at consumption like every other config value — the same treatment the gate-free global `proxy.url` gets — so a reference the environment resolves into an unbuildable URL fails closed at the dial path, not at load. At runtime a non-empty URL that cannot build its proxy client (an unreadable `proxy.tls_cert_dir`, a broken expansion) hands the provider a REFUSING client: the builder Warns and every dial fails with the build reason — never a silent reroute over the global posture or a direct dial ([ADR-179](../decisions/179-per-provider-proxy.md) decision 6). The one quiet transition is an expansion that comes out empty: the provider then rides the global posture, exactly as if the key were absent. What remains is genuine unreachability — the provider's requests fail visibly at the next dial.

Bypass matching is centralized in `BypassMatcher`: entries are trimmed and lowercased; matching is on the hostname without a port; an exact entry matches that host, and a `*.` entry matches every subdomain. The global proxy transport's `Proxy` function, the global dial policy (`dialPolicy`) and the TLS Get-probe share this matcher — a bypassed host dials direct on every one of them. A per-provider `proxy_url` never consults the matcher.

When `tls_cert_dir` is set, the transport trusts the system pool **plus** every `.pem`/`.crt` file in that directory, with `MinVersion` TLS 1.2. Unreadable or non-PEM files are warned and skipped; a directory with no usable certificate leaves the system pool in force rather than failing the dial.

`set_global_env` (default true when the proxy is enabled) exports the proxy to child processes: `HTTP_PROXY`/`HTTPS_PROXY` (upper- and lowercase) carry the URL with the userinfo **stripped**, `NO_PROXY`/`no_proxy` carry the bypass list when non-empty, and `SSL_CERT_DIR` carries the CA directory. `ClearEnvVars` removes the whole set when the proxy is disabled, so a stopped proxy does not keep routing child processes.

## TLS Pinning

The pin is the switch: an empty `tls_fingerprint` means ordinary system verification, and there is no accept-any state. A set pin accepts only the certificate whose base64 SPKI SHA-256 matches; a mismatch wraps `llmtls.ErrPinMismatch` and carries no certificate material.

Pinning applies on the **effective dial path** ([ADR-179](../decisions/179-per-provider-proxy.md), superseding [ADR-054](../decisions/054-per-provider-tls-pinning.md) §2's proxy-wins rule): a set pin is verified against whatever the path actually presents — a proxy-free or bypassed dial matches the endpoint's own SPKI, a dial through the global or a per-provider proxy matches the SPKI that hop presents. For an inspecting MITM proxy the presented SPKI is the proxy's own certificate, so the pin then pins the **controlled MITM hop** — the one trust decision an operator can actually make on that path. No dial path ignores a pin: whenever the presented SPKI differs from the pinned one the handshake fails closed with `llmtls.ErrPinMismatch`. For an existing config that combines a pin with an effective global proxy this is an upgrade-time behavior change (the pin was previously inert); the remedies are explicit — re-pin through the proxy (the fetched fingerprint is then the proxied path's SPKI, exactly what a pin on that path must match), or add the host to `proxy.bypass_list` so it dials direct and its origin pin applies.

Composition is load-bearing (`llm-providers.md` owns the full table): `llmtls.Client` is called with the client the effective path already carries — a router entry composes it over the shared LLM client (which holds the request budget) or, for a provider with its own `proxy_url`, over that provider's proxy transport rebuilt under the LLM request timeout; the Fetch Models listing and the lazy probe compose it over the global client only when the host actually rides the proxy, and `DirectDialClient` strips proxy routing from a cloned transport for the bypassed/direct leg. `llmtls.Client` returns the handed client verbatim when no effective pin is set, so an unpinned entry stays byte-identical to the un-pinned path.

## HTTPS-Only Download Hardening

`internal/securehttp` is one implementation shared by the update and tool-manager surfaces because the invariant is security-critical: SHA256 pins bytes, not authorship, so the transport itself must be end-to-end encrypted.

- `RequireHTTPS` rejects any non-`https` URL, with a single exception for loopback `http` (`localhost`, IPv4/IPv6 loopback), which never traverses a network.
- `SecureRedirectCheck` applies the same rule to **every** redirect hop and re-implements the chain cap (`MaxRedirects` = 10) that installing a custom `CheckRedirect` replaces.
- `SecureHTTPClient` returns a shallow copy with the policy installed — the caller's client is never mutated, because one proxy-aware client may be shared across subsystems that each layer their own policy on a copy.
- Callers must run `RequireHTTPS` on the initial URL themselves: `CheckRedirect` sees hops only.

## Consumers

| Consumer | Client composition | Proxy | TLS pin | HTTPS-only |
| -------- | ------------------ | ----- | ------- | ---------- |
| LLM router / main loop | global builder proxy client, or the provider's own proxy client when `proxy_url` is set + `llmtls.Client` composition | yes (global, bypass-aware; a per-provider URL replaces the route strictly) | yes (on the effective path) | — |
| MCP gateway | `mcpCfg.HTTPClient = b.proxyClient` | yes | — | — |
| Built-in HTTP tools (web fetch/search) | tools built with `b.proxyClient` | yes | — | — |
| Model registry metadata | `ModelRegistry.SetHTTPClient(b.proxyClient)` | yes | — | — |
| Provider OAuth token endpoints + signed-in catalogs | `providerAuthInstanceOutboundHTTPClient`: the instance's `proxy_url` when set, else `proxy.BuildClient` from the global posture; an instance client that cannot build (ADR-179 §6) REFUSES to dial — a transport failing every request with the build reason, never a silent direct fallback | yes (per-instance override) | — | — |
| TLS-pin Get probe (`GetProviderTLSCertificate`) | `probeTLSCertificateThroughProxy` CONNECT tunnel on the effective path, else direct `llmtls.FetchFingerprint` | yes (effective path) | — | — |
| Update check | `NewCheckerWithProxy` → `securehttp.SecureHTTPClient` | yes | — | yes |
| Update download | `proxy.BuildClient` → `NewDownloader` → `securehttp` | yes | — | yes |
| Tool-manager archive downloads | `NewManager` default 5-minute client → `securehttp.SecureHTTPClient` | not routed | — | yes |

## Invariants

- One bypass matcher decides the global posture's routing: the global proxy transport, the global dial policy and the TLS Get-probe always agree on whether a host is bypassed. A provider's own `proxy_url` consults no bypass list — it replaces the route outright.
- A proxy password never leaves the process: display masking keeps the username and substitutes `***`; the environment export strips the userinfo entirely.
- TLS verification is never disabled. Trust is widened only by the operator's CA directory, and narrowed only by an explicit per-provider pin.
- An empty pin always means system verification; there is no configuration that accepts any certificate.
- A pin always applies on the effective dial path: a direct (unproxied or bypassed) dial matches the endpoint's own SPKI; a dial through any configured proxy — global or per-provider — matches the SPKI the proxy hop presents. No dial path ignores a set pin.
- An empty per-provider `proxy_url` means the global proxy posture; a set URL is that provider's only dial path and is never chained through, bypassed by, or composed with the global proxy.
- Every security-relevant download fetch starts on `https` and stays on `https` across every redirect hop, except loopback.
- `securehttp` never mutates a caller's `*http.Client`; each hardened client is a copy.
- The proxy client is built with `timeouts.webFetchProxyTimeout`, never with the LLM request budget; an entry that needs a budget receives a clone carrying it rather than the raw proxy client.

## Configuration

| Key | Default | Meaning |
| --- | ------- | ------- |
| `proxy.enabled` | `false` | Master switch; with `false` every consumer dials directly and the env export is cleared |
| `proxy.url` | `""` | `scheme://user:password@host:port`; scheme optional (defaults to `http`), schemes `http`/`https`/`socks5` |
| `proxy.bypass_list` | `["localhost", "127.0.0.1"]` | Hostnames that skip the proxy; `*.example.com` matches subdomains (seeded by `ApplyDefaults` when the key is absent) |
| `proxy.tls_cert_dir` | `""` | Directory of `.pem`/`.crt` CA bundles appended to the system pool |
| `proxy.set_global_env` | `true` when enabled (`*bool`) | Export the proxy (credentials stripped) and `SSL_CERT_DIR` to child processes |
| `llm.<provider>.tls_fingerprint` | `""` | Base64 SPKI SHA-256 pin for a compatible provider, enforced on the effective dial path ([llm-providers.md](llm-providers.md)) |
| `llm.<provider>.proxy_url` | `""` | Per-provider proxy override on every family: empty = the global `proxy.*` posture; a set URL (`http`/`https`/`socks5`, host required) is that provider's only dial path — the bypass list is not consulted ([ADR-179](../decisions/179-per-provider-proxy.md), [llm-providers.md](llm-providers.md)) |
| `timeouts.webFetchProxyTimeout` | `30` s | Timeout of the shared proxy client (web fetch); deliberately not an inference budget |

Values support `${VAR}` expansion, resolved at consumption through the adapter's `ExpandEnvVars` seam.

## Extension Points

A new outbound consumer joins the policy by composing an existing client instead of building a bare one:

1. Accept an `*http.Client` (or build one from `proxy.Config` via `proxy.BuildClient`) instead of `http.DefaultClient`.
2. For download surfaces, wrap it with `securehttp.SecureHTTPClient` **and** call `RequireHTTPS` on the initial URL.
3. For an LLM-endpoint dial, resolve the client through `llmtls` with the provider's `DialPolicy` and pin rather than attaching a raw client to the entry.
4. Never mutate a shared client; clone it and layer the policy.
5. Add the consumer to the table above and cross-reference it from the owning domain.

## Related Specs

- [llm-providers.md](llm-providers.md) — per-provider TLS pinning semantics, the resolver table, and the request-budget interaction that makes a raw proxy client unsafe on an inference entry
- [configuration.md](configuration.md) — the load pipeline and save discipline behind `proxy.*`
- [tool-manager.md](tool-manager.md) — the download surface hardened here
- [updates.md](updates.md) — the update check/download surface hardened here
- [web-access.md](web-access.md) — the inbound-facing sidecar, which is a separate trust boundary
- [../decisions/054-per-provider-tls-pinning.md](../decisions/054-per-provider-tls-pinning.md) — the pinning decision; §2's proxy-wins rule superseded in part by ADR-179
- [../decisions/179-per-provider-proxy.md](../decisions/179-per-provider-proxy.md) — per-provider proxy URLs and pin-through-proxy
- [../contracts/core-fl1nt.md](../contracts/core-fl1nt.md) — the exported `fl1nt/proxy` interface table
- [../architecture/security-model.md](../architecture/security-model.md) — the threat model this policy serves

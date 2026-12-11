# ADR-148: Static Provider API Keys Follow Settings Changes Without a Restart

## Status

Accepted

## Context

Changing an LLM provider's API key in Settings did not take effect until the app restarted. The reported shape: a task stopped on HTTP 429 (the subscription behind the old key was exhausted), the user replaced the key in Settings and resumed the same session — the 429 returned, and switching the model from the resume card did not help either.

The root cause is structural. Every session's orchestrator owns its own `llm.Router`, built at session construction from a `BuilderConfig` snapshot (`core/builder.go` `Build` → `buildRouter`), and each provider entry bakes the API key into its provider clients at that moment. `UpdateLLMConfig` (`backend/frontend_api_config.go`) validates, persists and rebuilds — but `RebuildRouter` replaces only the builder-level cached router used by the one-shot service calls (title, commit message, prompt optimization) and by future builds. Live sessions keep their routers; `ResumeTask` returns the in-memory session with the orchestrator it already had, so resume, continue and the model switch all replay requests through the old key. Only a restart (the lazy restore path rebuilds orchestrators through the session factory) or a brand-new session picks the new key up.

Subscription auth (ChatGPT/Kimi OAuth, ADR-074) never had this problem: the access token lives in a mutable `TokenManager`, and every entry carries a `dynamicSubscriptionSource` that resolves the token per request — builders and session routers alike observe sign-in/sign-out on their next call. Static API keys were the only credential shape with no per-request resolution seam.

Swapping a live session's router after a save was considered and rejected: session routers are entangled with per-session adaptive-budget tables, tracking callers, session-bound judges and context factories, so a swap is an orchestrator rebuild with its own state-migration risk — heavier than the problem.

## Decision

**Static provider API keys become per-request-resolvable credentials. The builder exposes a provider-credential resolver seam; the backend publishes the current keys as an atomic snapshot on every committed LLM config change; every keyed static entry carries a follower that resolves the current key on each request. A key change reaches every router the builder has already built — live sessions included — from the next request on, with no rebuild, and so does key removal: a provider with no key (deleted from the config, tombstoned in the snapshot) makes the follower strip the credential, so live requests fail auth instead of riding the stale key.**

### 1. The seam (`core/builder_credentials.go`)

- `OrchestratorBuilder.SetProviderKeyResolver(fn ProviderKeyResolver)` — a builder-level seam mirroring `SetSubscriptionTokenSource`/`SetEmbeddedLLM`; `nil` withdraws it.
- `dynamicAPIKeySource` implements fl1nt's `llm.TokenSource` for one entry. Its `Token` never fails, and it distinguishes the two unresolvable shapes: a provider ABSENT from the snapshot returns the empty `BearerToken` — fl1nt's "leave the request's existing credentials untouched" — so the build-time key rides exactly as before; a provider PRESENT with an empty key returns the strip token — an empty-value `ExtraHeaders` entry (`"x-api-key"` for anthropic-typed entries, `"Authorization"` otherwise), which fl1nt's `applyBearerToken` turns into a header deletion — so the outgoing request stops carrying the build-time credential and fails auth (the honest signal that no key exists anymore) instead of silently succeeding on a stale key.
- Header shapes preserve the static wire byte-for-byte: openai-typed entries refresh the `Authorization: Bearer` access token; anthropic-typed entries refresh `x-api-key` through `BearerToken.ExtraHeaders` (fl1nt clears the static header only for a resolved access token, so the header name and value shape are unchanged).

### 2. The snapshot (`backend/application.go`, `backend/frontend_api_config.go`)

- `publishProviderCredentials(cfg)` builds an atomic provider→expanded-key snapshot from `GetAllProviderConfigs()` (empty keys skipped, `${VAR}` expanded at publish time with the same helper the router build uses), published at startup and inside `UpdateLLMConfig` under `configMu` before the persist — a failed persist republishes the restored state on the same route, exactly like the auto-retry interval snapshot (ADR-065 pattern). A rejected update never touches the snapshot.
- `NewApplication` installs the resolver on the builder before any session can exist. The startup-built app-level router may predate the wiring by microseconds, but it carries the startup keys, which are the current keys until the first `UpdateLLMConfig` — and that call both republishes and rebuilds it.

### 3. Wire-shape exclusions

`attachProviderKeyFollowers` (one call in `buildRouter`) installs the follower only on entries keyed at build time whose models all authenticate on a shape the follower can refresh in place:

- **Google-protocol models on an openai-typed entry are excluded** — they authenticate via the `?key=` query parameter, which a token source cannot refresh (fl1nt drops it only when a Bearer access token resolves, and a raw API key is not a valid OAuth bearer). Anthropic-typed entries dispatch every model on the anthropic wire — fl1nt's delegation runs openai→anthropic only — so a `gemini`-named model on one still refreshes through the `x-api-key` shape and stays eligible. Eligibility resolves the protocol the way the model registry does at Resolve time: the explicit `llm.models` override (including the local-google remap write) matched case-insensitively — the registry lowercases override keys at construction and resolves by the lowercased id — then the built-in catalog, then name detection; so an unlisted `gemini`-named checkpoint on a keyed openai-typed entry is excluded too. The registry's runtime-entry, fuzzy and network tiers are not approximated: a model resolvable only through them rides name detection.
- **Anthropic-protocol models on an openai-typed entry are excluded** — those dispatch through the co-located Anthropic delegate (e.g. a gateway serving Claude on an OpenAI-compatible entry), where a Bearer access token would replace the delegate's `x-api-key` credential and break auth. Anthropic-typed entries keep all their models eligible (the `x-api-key` refresh shape).

Excluded entries keep their build-time keys; their keys update through the existing paths (next `RebuildRouter`, new session) as before. Key REMOVAL reaches live routers instead of waiting for a rebuild. `publishProviderCredentials` stores a known provider with no key as an EMPTY snapshot value, and a provider deleted from the config is carried forward from the previous snapshot as an empty TOMBSTONE; both resolve to `("", true)` and make the live follower strip the build-time credential — requests fail auth immediately instead of riding a stale key (SECURITY.md classifies provider API keys as Critical assets). Tombstones live only in process memory, bounded by the provider names ever configured since process start, and clear on restart; the rollback republish of a failed persist tombstones a candidate-only provider name harmlessly (no built router references a provider that never committed). Two shapes stay on the rebuild path, unchanged: a first key added to a previously keyless provider attaches no follower (keyless entries are skipped by `attachProviderKeyFollowers`), and the Settings wire cannot clear a configured key in the first place — the masked-keep contract of `UpdateLLMConfig` (an empty or masked `api_key` in a candidate keeps the committed key, because the debounced full-form save sends masked values for every configured provider) makes provider deletion the only reachable removal path through the UI; a hand-edited `config.yaml` takes effect at restart, where routers rebuild keyless anyway. The empty-value strip therefore fires on tombstones today and stands as defense-in-depth for any future path that produces a known-but-empty provider.

### 4. Accepted behavioral delta: no in-SDK retries on follower entries

fl1nt disables a provider client's in-SDK retry loop whenever a `TokenSource` is present (a credential failure must abort the retry chain rather than be retried in-SDK). Follower entries therefore lose the SDK's default internal retries; the router-level retry policy (`llm.retry.max_retries`, backoff) remains the only retry layer — the same posture the OAuth subscription entries have always run, with the router classifying credential failures non-retryable. Wire request bytes are unaffected.

### 5. Invariant amendment

`specs/domains/llm-providers.md` stated that with the subscription marker off, "neither `TokenSource` nor `RequireStreaming` is ever set" on an entry. The marker-gating of the SUBSCRIPTION source stands unchanged; what is amended is the absolute form: a keyed static entry may now carry the builder-owned follower, because its per-request resolution reproduces the static credential exactly (same header name and value; absent resolution = untouched request). The invariant's substance — api_key configurations are byte-for-byte historical ON THE WIRE — is preserved and now enforced by the follower's two fallback rules: an absent provider leaves the request untouched, and a known-but-empty provider strips exactly the credential header (a deletion, never a substitution), so a stripped request goes out header-less and fails auth rather than sending a different credential.

## Consequences

Positive:

- The reported bug class is fixed at the root: resume, auto-resend (ADR-065) and mid-task Settings edits all observe the new key immediately; no restart, no session loss, no orchestrator rebuild.
- Session state (active model, budget table, tracking, judge binding) is untouched — the fix changes credential resolution, not the router graph.
- One publish funnel, one snapshot type, one seam — all mirroring existing patterns (`publishAutoRetryIntervals`, `dynamicSubscriptionSource`).
- The follower degrades to the historical posture whenever the snapshot cannot answer for a provider (nil seam, provider absent), so hand-built builders and exotic configs behave exactly as before; a known-but-empty answer strips instead, so removal is honored live.

Negative (accepted):

- Follower entries run without in-SDK retries (see Decision §4); operators relying on the SDK's silent transport-level retries now depend on the router's retry configuration.
- Keyed openai-typed entries with google-protocol or delegated-anthropic models still need a rebuild/new session to observe a key change (excluded from the follower by design); anthropic-typed entries are always covered.
- A first key added to a previously keyless provider (keyless entries attach no follower) and the excluded wire shapes (google-protocol / delegated-anthropic models on openai-typed entries) still update only on the next `RebuildRouter` or new session; the Settings wire cannot clear a configured key (masked-keep, Decision §3), so the reachable live-removal path is provider deletion, whose tombstone strips the credential immediately.
- One extra atomic load + map lookup per outgoing LLM request on follower entries — immeasurable next to a network round-trip.
- The credential snapshot lives in process memory alongside the config it mirrors; it never reaches logs, events or RPC results, and is published only through the same trust boundary that already holds the keys.

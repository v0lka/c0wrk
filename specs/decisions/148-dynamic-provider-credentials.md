# ADR-148: Static Provider API Keys Follow Settings Changes Without a Restart

## Status

Accepted

## Context

Changing an LLM provider's API key in Settings did not take effect until the app restarted. The reported shape: a task stopped on HTTP 429 (the subscription behind the old key was exhausted), the user replaced the key in Settings and resumed the same session — the 429 returned, and switching the model from the resume card did not help either.

The root cause is structural. Every session's orchestrator owns its own `llm.Router`, built at session construction from a `BuilderConfig` snapshot (`core/builder.go` `Build` → `buildRouter`), and each provider entry bakes the API key into its provider clients at that moment. `UpdateLLMConfig` (`backend/frontend_api_config.go`) validates, persists and rebuilds — but `RebuildRouter` replaces only the builder-level cached router used by the one-shot service calls (title, commit message, prompt optimization) and by future builds. Live sessions keep their routers; `ResumeTask` returns the in-memory session with the orchestrator it already had, so resume, continue and the model switch all replay requests through the old key. Only a restart (the lazy restore path rebuilds orchestrators through the session factory) or a brand-new session picks the new key up.

Subscription auth (ChatGPT/Kimi OAuth, ADR-074) never had this problem: the access token lives in a mutable `TokenManager`, and every entry carries a `dynamicSubscriptionSource` that resolves the token per request — builders and session routers alike observe sign-in/sign-out on their next call. Static API keys were the only credential shape with no per-request resolution seam.

Swapping a live session's router after a save was considered and rejected: session routers are entangled with per-session adaptive-budget tables, tracking callers, session-bound judges and context factories, so a swap is an orchestrator rebuild with its own state-migration risk — heavier than the problem.

## Decision

**Static provider API keys become per-request-resolvable credentials. The builder exposes a provider-credential resolver seam; the backend publishes the current keys as an atomic snapshot on every committed LLM config change; every keyed static entry carries a follower that resolves the current key on each request. A key change reaches every router the builder has already built — live sessions included — from the next request on, with no rebuild.**

### 1. The seam (`core/builder_credentials.go`)

- `OrchestratorBuilder.SetProviderKeyResolver(fn ProviderKeyResolver)` — a builder-level seam mirroring `SetSubscriptionTokenSource`/`SetEmbeddedLLM`; `nil` withdraws it.
- `dynamicAPIKeySource` implements fl1nt's `llm.TokenSource` for one entry. Its `Token` never fails: an unresolvable key (nil resolver, provider absent from the snapshot, empty key) returns the empty `BearerToken`, which fl1nt defines as "leave the request's existing credentials untouched" — the build-time key rides exactly as before.
- Header shapes preserve the static wire byte-for-byte: openai-typed entries refresh the `Authorization: Bearer` access token; anthropic-typed entries refresh `x-api-key` through `BearerToken.ExtraHeaders` (fl1nt clears the static header only for a resolved access token, so the header name and value shape are unchanged).

### 2. The snapshot (`backend/application.go`, `backend/frontend_api_config.go`)

- `publishProviderCredentials(cfg)` builds an atomic provider→expanded-key snapshot from `GetAllProviderConfigs()` (empty keys skipped, `${VAR}` expanded at publish time with the same helper the router build uses), published at startup and inside `UpdateLLMConfig` under `configMu` before the persist — a failed persist republishes the restored state on the same route, exactly like the auto-retry interval snapshot (ADR-065 pattern). A rejected update never touches the snapshot.
- `NewApplication` installs the resolver on the builder before any session can exist. The startup-built app-level router may predate the wiring by microseconds, but it carries the startup keys, which are the current keys until the first `UpdateLLMConfig` — and that call both republishes and rebuilds it.

### 3. Wire-shape exclusions

`attachProviderKeyFollowers` (one call in `buildRouter`) installs the follower only on entries keyed at build time whose models all authenticate on a shape the follower can refresh in place:

- **Google-protocol models on an openai-typed entry are excluded** — they authenticate via the `?key=` query parameter, which a token source cannot refresh (fl1nt drops it only when a Bearer access token resolves, and a raw API key is not a valid OAuth bearer). Anthropic-typed entries dispatch every model on the anthropic wire — fl1nt's delegation runs openai→anthropic only — so a `gemini`-named model on one still refreshes through the `x-api-key` shape and stays eligible. Eligibility resolves the protocol the way the model registry does at Resolve time: the explicit `llm.models` override (including the local-google remap write) matched case-insensitively — the registry lowercases override keys at construction and resolves by the lowercased id — then the built-in catalog, then name detection; so an unlisted `gemini`-named checkpoint on a keyed openai-typed entry is excluded too. The registry's runtime-entry, fuzzy and network tiers are not approximated: a model resolvable only through them rides name detection.
- **Anthropic-protocol models on an openai-typed entry are excluded** — those dispatch through the co-located Anthropic delegate (e.g. a gateway serving Claude on an OpenAI-compatible entry), where a Bearer access token would replace the delegate's `x-api-key` credential and break auth. Anthropic-typed entries keep all their models eligible (the `x-api-key` refresh shape).

Excluded entries keep their build-time keys; their keys update through the existing paths (next `RebuildRouter`, new session) as before. The follower tracks key replacement on already-keyed entries: a first key added to a previously keyless provider attaches no follower, and a key removed outright leaves the snapshot without a value (the live follower returns the no-op token and the build-time key keeps riding) — both take effect on the next `RebuildRouter` or new session. This is a documented limitation, not a regression.

### 4. Accepted behavioral delta: no in-SDK retries on follower entries

fl1nt disables a provider client's in-SDK retry loop whenever a `TokenSource` is present (a credential failure must abort the retry chain rather than be retried in-SDK). Follower entries therefore lose the SDK's default internal retries; the router-level retry policy (`llm.retry.max_retries`, backoff) remains the only retry layer — the same posture the OAuth subscription entries have always run, with the router classifying credential failures non-retryable. Wire request bytes are unaffected.

### 5. Invariant amendment

`specs/domains/llm-providers.md` stated that with the subscription marker off, "neither `TokenSource` nor `RequireStreaming` is ever set" on an entry. The marker-gating of the SUBSCRIPTION source stands unchanged; what is amended is the absolute form: a keyed static entry may now carry the builder-owned follower, because its per-request resolution reproduces the static credential exactly (same header name and value; empty resolution = untouched request). The invariant's substance — api_key configurations are byte-for-byte historical ON THE WIRE — is preserved and now enforced by the follower's no-op fallback.

## Consequences

Positive:

- The reported bug class is fixed at the root: resume, auto-resend (ADR-065) and mid-task Settings edits all observe the new key immediately; no restart, no session loss, no orchestrator rebuild.
- Session state (active model, budget table, tracking, judge binding) is untouched — the fix changes credential resolution, not the router graph.
- One publish funnel, one snapshot type, one seam — all mirroring existing patterns (`publishAutoRetryIntervals`, `dynamicSubscriptionSource`).
- The follower degrades to the historical posture whenever the snapshot cannot answer (nil seam, absent provider, empty key), so hand-built builders and exotic configs behave exactly as before.

Negative (accepted):

- Follower entries run without in-SDK retries (see Decision §4); operators relying on the SDK's silent transport-level retries now depend on the router's retry configuration.
- Keyed openai-typed entries with google-protocol or delegated-anthropic models still need a rebuild/new session to observe a key change (excluded from the follower by design); anthropic-typed entries are always covered.
- The follower tracks key replacement on already-keyed entries: a first key added to a previously keyless provider (keyless entries attach no follower) and a key removed in Settings (the snapshot skips empty values, so the live follower returns the no-op token and the build-time key keeps riding) both take effect only on the next `RebuildRouter` or new session.
- One extra atomic load + map lookup per outgoing LLM request on follower entries — immeasurable next to a network round-trip.
- The credential snapshot lives in process memory alongside the config it mirrors; it never reaches logs, events or RPC results, and is published only through the same trust boundary that already holds the keys.

package core

import (
	"context"
	"strings"

	"github.com/v0lka/fl1nt/llm"
)

// ProviderKeyResolver resolves a provider's CURRENT static API key at request
// time: (provider name) → (expanded key, found). The backend republishes the
// resolver's backing snapshot on every committed LLM config change, so live
// session routers follow a Settings key edit without a rebuild. An unknown
// provider must yield ("", false) — that entry's build-time key keeps riding;
// a KNOWN provider with no key (cleared in Settings, or deleted and carried
// as a tombstone) yields ("", true), and the follower actively strips the
// entry's credential so live requests fail auth instead of riding a stale
// key. Safe for concurrent use and free of I/O — fl1nt resolves it on every
// outgoing request.
type ProviderKeyResolver func(provider string) (string, bool)

// anthropicCredentialHeader is the credential header the Anthropic SDK sends
// for a static key. fl1nt clears it only when a Bearer access token resolves,
// so refreshing the key via ExtraHeaders keeps the static wire shape.
const anthropicCredentialHeader = "x-api-key"

// openAIAuthorizationHeader is the credential header the OpenAI SDKs apply
// from the static option.WithAPIKey. fl1nt's applyBearerToken deletes any
// ExtraHeaders entry carrying an empty value, so an empty value under this
// header strips the build-time credential from the outgoing request.
const openAIAuthorizationHeader = "Authorization"

// SetProviderKeyResolver installs the builder-level provider-credential
// resolver consumed by every static-key router entry's follower; nil withdraws
// it and all entries degrade to their build-time keys. Runtime key changes
// reach routers already built by this builder — live sessions included —
// from their next request (specs/domains/llm-providers.md).
func (b *OrchestratorBuilder) SetProviderKeyResolver(fn ProviderKeyResolver) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.providerKeyResolver = fn
}

// dynamicAPIKeySource is the static-key counterpart of dynamicSubscriptionSource:
// it resolves the provider's current key from the builder resolver on every
// request instead of riding the value baked in at router-build time.
type dynamicAPIKeySource struct {
	builder      *OrchestratorBuilder
	providerName string
	providerType string
}

// Token implements llm.TokenSource. It never fails. An unknown provider
// (absent from the snapshot) returns the empty token, which fl1nt defines as
// "leave the request's existing credentials untouched" — the build-time key
// rides unchanged. A known provider with an empty key returns the strip
// token: the empty-value ExtraHeaders entry makes fl1nt delete the entry's
// credential header from the outgoing request, so a cleared or deleted
// provider's key stops being sent immediately (the request fails auth — the
// honest signal that no key exists anymore) instead of silently succeeding
// on the stale build-time credential.
func (d *dynamicAPIKeySource) Token(_ context.Context) (llm.BearerToken, error) {
	if d == nil || d.builder == nil {
		return llm.BearerToken{}, nil
	}
	d.builder.mu.RLock()
	resolver := d.builder.providerKeyResolver
	d.builder.mu.RUnlock()
	if resolver == nil {
		return llm.BearerToken{}, nil
	}
	key, ok := resolver(d.providerName)
	if !ok {
		return llm.BearerToken{}, nil
	}
	if key == "" {
		// Known provider, no current key: strip the build-time credential.
		if d.providerType == "anthropic" {
			return llm.BearerToken{ExtraHeaders: map[string]string{anthropicCredentialHeader: ""}}, nil
		}
		return llm.BearerToken{ExtraHeaders: map[string]string{openAIAuthorizationHeader: ""}}, nil
	}
	if d.providerType == "anthropic" {
		// Same header the SDK sends for the static key, refreshed in place.
		// An access token would flip the wire to OAuth Bearer and strip
		// x-api-key, which an API-key endpoint rejects.
		return llm.BearerToken{ExtraHeaders: map[string]string{anthropicCredentialHeader: key}}, nil
	}
	return llm.BearerToken{AccessToken: key}, nil
}

// attachProviderKeyFollowers installs the credential follower on every keyed
// static-key entry of the slice being built; subscription-auth entries (which
// carry their own source) and keyless entries are left untouched. A nil
// resolver no-ops the whole pass, so builders without the seam keep the
// historical build-time-key behavior byte-for-byte.
func (b *OrchestratorBuilder) attachProviderKeyFollowers(providers []llm.ProviderEntry, overrides map[string]llm.ModelMetadata) []llm.ProviderEntry {
	b.mu.RLock()
	resolver := b.providerKeyResolver
	b.mu.RUnlock()
	if resolver == nil {
		return providers
	}
	for i := range providers {
		entry := &providers[i]
		if entry.TokenSource != nil || entry.APIKey == "" || !entrySupportsDynamicKeyRefresh(entry, overrides) {
			continue
		}
		entry.TokenSource = &dynamicAPIKeySource{builder: b, providerName: entry.Name, providerType: entry.ProviderType}
	}
	return providers
}

// entrySupportsDynamicKeyRefresh reports whether every model the entry can
// dispatch authenticates on a wire shape the follower refreshes in place:
// Bearer access tokens (OpenAI protocols, any provider type) or the static
// x-api-key header (anthropic-typed entries). An anthropic-typed entry
// dispatches EVERY model on the anthropic wire — delegation runs
// openai→anthropic only — so even a gemini-named model on one is refreshed
// by the x-api-key shape and the entry is always eligible. Openai-typed
// entries keep their build-time key on two per-model shapes: google-protocol
// models authenticate via the ?key= query parameter a token source cannot
// refresh, and anthropic-protocol models delegate on the anthropic wire,
// where a Bearer token would replace the delegate's x-api-key credential
// (specs/domains/llm-providers.md).
func entrySupportsDynamicKeyRefresh(entry *llm.ProviderEntry, overrides map[string]llm.ModelMetadata) bool {
	if entry.ProviderType == "anthropic" {
		return true
	}
	for _, model := range entry.Models {
		switch effectiveModelProtocol(model, overrides) {
		case llm.ProtocolGoogle:
			return false
		case llm.ProtocolAnthropic:
			return false
		}
	}
	return true
}

// effectiveModelProtocol resolves one model's wire protocol the way the
// model registry does at Resolve time: the explicit llm.models override
// (including the local-google remap write) matched CASE-INSENSITIVELY — the
// registry lowercases override keys at construction (NewModelRegistry) and
// resolves by the lowercased id (ResolveLocal) — else the built-in catalog,
// else name-based detection; "" never occurs from DetectProtocol, so an
// unresolved model is one the registry would dispatch by provider type. The
// registry's runtime-entry, fuzzy and network tiers are not approximated: a
// model resolvable only through them rides the detection fallback, the same
// posture as before this check existed.
func effectiveModelProtocol(model string, overrides map[string]llm.ModelMetadata) llm.APIProtocol {
	if ov, ok := overrides[strings.ToLower(model)]; ok && ov.Protocol != "" {
		return ov.Protocol
	}
	// Overrides arrive as raw config keys, not registry-normalized ones; scan
	// for the case-insensitive hit the registry's lowercase normalization
	// would produce. (Two keys differing only by casing cannot be told apart
	// here; the registry's construction collapses them last-wins.)
	for k, ov := range overrides {
		if strings.EqualFold(k, model) && ov.Protocol != "" {
			return ov.Protocol
		}
	}
	if base, ok := llm.ResolveBuiltInModel(model); ok {
		return base.Protocol
	}
	return llm.DetectProtocol(model)
}

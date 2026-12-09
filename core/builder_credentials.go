package core

import (
	"context"

	"github.com/v0lka/fl1nt/llm"
)

// ProviderKeyResolver resolves a provider's CURRENT static API key at request
// time: (provider name) → (expanded key, found). The backend republishes the
// resolver's backing snapshot on every committed LLM config change, so live
// session routers follow a Settings key edit without a rebuild. An unknown
// provider or empty key must yield ("", false); safe for concurrent use and
// free of I/O — fl1nt resolves it on every outgoing request.
type ProviderKeyResolver func(provider string) (string, bool)

// anthropicCredentialHeader is the credential header the Anthropic SDK sends
// for a static key. fl1nt clears it only when a Bearer access token resolves,
// so refreshing the key via ExtraHeaders keeps the static wire shape.
const anthropicCredentialHeader = "x-api-key"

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

// Token implements llm.TokenSource. It never fails: an unresolvable key
// returns the empty token, which fl1nt defines as "leave the request's
// existing credentials untouched" — the build-time key rides unchanged.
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
	if !ok || key == "" {
		return llm.BearerToken{}, nil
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
// x-api-key header (anthropic-typed entries). Two shapes are excluded and
// keep the build-time key: google-protocol models authenticate via the ?key=
// query parameter a token source cannot refresh, and anthropic-protocol
// models on an openai-typed entry delegate on the anthropic wire, where a
// Bearer token would replace the SDK's x-api-key credential
// (specs/domains/llm-providers.md).
func entrySupportsDynamicKeyRefresh(entry *llm.ProviderEntry, overrides map[string]llm.ModelMetadata) bool {
	for _, model := range entry.Models {
		switch effectiveModelProtocol(model, overrides) {
		case llm.ProtocolGoogle:
			return false
		case llm.ProtocolAnthropic:
			if entry.ProviderType != "anthropic" {
				return false
			}
		}
	}
	return true
}

// effectiveModelProtocol resolves one model's wire protocol the way the model
// registry does at Resolve time: the explicit llm.models override (including
// the local-google remap write), else the built-in catalog, else name-based
// detection; "" never occurs from DetectProtocol, so an unresolved model is
// one the registry would dispatch by provider type.
func effectiveModelProtocol(model string, overrides map[string]llm.ModelMetadata) llm.APIProtocol {
	if ov, ok := overrides[model]; ok && ov.Protocol != "" {
		return ov.Protocol
	}
	if base, ok := llm.ResolveBuiltInModel(model); ok {
		return base.Protocol
	}
	return llm.DetectProtocol(model)
}

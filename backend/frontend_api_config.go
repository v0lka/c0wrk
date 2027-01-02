package backend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/modelprofiles"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins/websearch"
)

// maskedAPIKey is the placeholder returned for configured API keys in the UI.
const maskedAPIKey = "***configured***"

// GetConfig returns the current configuration (sanitized, no raw API keys).
func (f *FrontendAPI) GetConfig() ConfigResponse {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return ConfigResponse{Loaded: false}
	}

	resp := ConfigResponse{
		Loaded:       true,
		LogLevel:     f.config.LogLevel,
		ConfigErrors: nonNilStringSlice(f.configLoadErrors),
		LLM:          f.buildLLMResponse(),
		Search: ConfigSearchResp{
			Provider: f.config.Search.Provider,
			APIKey:   maskAPIKey(f.config.Search.APIKey),
			BaseURL:  f.config.Search.BaseURL,
		},
		VectorIndex: VectorIndexSettingsResponse{
			ExecutionProvider: f.config.VectorIndex.ExecutionProvider,
			DeviceID:          f.config.VectorIndex.DeviceID,
			// Indexing-policy half, served RESOLVED (pointer-bool defaults
			// applied through the predicates) — the same values the update
			// path persists and the live factory consumes.
			Enabled:          f.config.VectorIndex.IndexingEnabled(),
			ExcludePatterns:  nonNilStringSlice(f.config.VectorIndex.ExcludePatterns),
			IndexSubmodules:  f.config.VectorIndex.ShouldIndexSubmodules(),
			RespectGitIgnore: f.config.VectorIndex.ShouldRespectGitIgnore(),
			RespectAIIgnore:  f.config.VectorIndex.ShouldRespectAIIgnore(),
		},
		Proxy: ProxySettingsResponse{
			Enabled:    f.config.Proxy.Enabled,
			URL:        proxy.MaskURL(f.config.Proxy.URL),
			BypassList: nonNilStringSlice(f.config.Proxy.BypassList),
			TLSCertDir: f.config.Proxy.TLSCertDir,
		},
		Experimental: ExperimentalSettingsResponse{
			Enabled: f.config.Experimental.Enabled,
		},
		// The EFFECTIVE Model Profiles gate, precomputed by
		// refreshModelProfilesGateLocked — see the GUARANTEE on collectAllModels
		// and specs/contracts/desktop-frontend.md.
		ModelProfiles: f.modelProfilesGateResp,
		// The EFFECTIVE prompt-suggestions gate (ADR-088): nil config = on —
		// see specs/contracts/desktop-frontend.md.
		PromptSuggestions: PromptSuggestionsSettingsResponse{
			Enabled: f.config.PromptSuggestions.SuggestionsEnabled(),
		},
		// The EFFECTIVE sidebar surface gates (research.enabled /
		// specs.enabled): nil config = on — see specs/contracts/desktop-frontend.md.
		Research: SidebarPackSettingsResponse{
			Enabled: f.config.Research.PackEnabled(),
		},
		Specs: SidebarPackSettingsResponse{
			Enabled: f.config.Specs.PackEnabled(),
		},
		// The answer-presentation OWN flag (ADR-154): the plain-bool default
		// is off; the EFFECTIVE gate is the conjunction with
		// experimental.enabled, composed by the consumer — see
		// specs/domains/answer-presentation.md.
		AnswerPresentation: AnswerPresentationSettingsResponse{
			Enabled: f.config.AnswerPresentation.Enabled,
		},
	}

	// The identity half (active/suggested) is filled FRESH — pure in-memory
	// reads, so a default-model change is visible without a Model Profiles
	// mutation; ResolvedProfileID stays cached (resolving it needs the
	// catalog on disk). See specs/contracts/desktop-frontend.md
	// (ModelProfilesSettingsResponse).
	resp.ModelProfiles.ActiveProfileID = f.config.ModelProfiles.ActiveProfile
	if id := suggestModelProfileID(f.config.LLM.DefaultModel); id != "" {
		resp.ModelProfiles.SuggestedProfileID = &id
	}

	// Populate AllModels from the per-provider config lists so configured
	// models appear before the async ModelRegistry initializes; network-free
	// metadata enrichment per specs/contracts/desktop-frontend.md.
	b := f.builder()
	var reg *llm.ModelRegistry
	if b != nil {
		reg = b.ModelRegistry()
	}
	resp.LLM.AllModels = f.collectAllModels(reg)
	resp.LLM.ModelsReady = reg != nil

	return resp
}

// HasDefaultModel reports whether a default LLM model is configured — the
// cheap single-fact probe for UI flows that must not pay for a full GetConfig
// response. See specs/contracts/desktop-frontend.md.
func (f *FrontendAPI) HasDefaultModel() bool {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return false
	}

	return f.config.LLM.DefaultModel != ""
}

// experimentalFeaturesEnabled reports whether experimental features are on;
// fail-closed (false when the config is not yet initialized).
func (f *FrontendAPI) experimentalFeaturesEnabled() bool {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	return f.config != nil && f.config.Experimental.Enabled
}

// buildLLMResponse constructs the sanitized ConfigLLMResponse from config:
// every instance of every provider section, keyed by instance name (the
// frontend sorts the keys at load). API keys are masked; auth_mode /
// auth_region carry the effective values (empty stored values read as
// api_key / global).
func (f *FrontendAPI) buildLLMResponse() ConfigLLMResponse {
	resp := ConfigLLMResponse{
		DefaultModel: f.config.LLM.DefaultModel,
		// The persisted llm.service_models section, verbatim (cloned): the
		// LLM tab's draft loads it so a UI save round-trips hand-edited
		// pins instead of silently dropping them (ADR-131). Cloned so a
		// concurrent builder read can never alias the live map.
		ServiceModels: maps.Clone(f.config.LLM.ServiceModels),
		// The clamping bound for the Settings form's auto-retry interval input,
		// published as the single source of truth (ADR-065,
		// specs/decisions/065-auto-resend-retryable-errors.md).
		AutoRetryMaxSeconds: config.MaxAutoRetrySeconds(),
		Anthropic:           make(map[string]ConfigProviderFull, len(f.config.LLM.Anthropic)),
		ChatGPT:             make(map[string]ConfigProviderFull, len(f.config.LLM.ChatGPT)),
		Kimi:                make(map[string]ConfigProviderFull, len(f.config.LLM.Kimi)),
		OpenAICompatible:    make(map[string]ConfigProviderFull, len(f.config.LLM.OpenAICompatible)),
		AnthropicCompatible: make(map[string]ConfigProviderFull, len(f.config.LLM.AnthropicCompatible)),
	}
	for name, inst := range f.config.LLM.Anthropic {
		resp.Anthropic[name] = ConfigProviderFull{
			AutoRetrySeconds: inst.AutoRetrySeconds,
			APIKey:           maskAPIKey(inst.APIKey),
			Models:           inst.Models,
			ProxyURL:         proxy.MaskURL(inst.ProxyURL),
		}
	}
	for name, inst := range f.config.LLM.ChatGPT {
		resp.ChatGPT[name] = ConfigProviderFull{
			AutoRetrySeconds: inst.AutoRetrySeconds,
			APIKey:           maskAPIKey(inst.APIKey),
			Models:           inst.Models,
			ProxyURL:         proxy.MaskURL(inst.ProxyURL),
			AuthMode:         chatGPTAuthModeOrAPIKey(inst.Auth.Mode),
		}
	}
	for name, inst := range f.config.LLM.Kimi {
		resp.Kimi[name] = ConfigProviderFull{
			AutoRetrySeconds: inst.AutoRetrySeconds,
			APIKey:           maskAPIKey(inst.APIKey),
			Models:           inst.Models,
			ProxyURL:         proxy.MaskURL(inst.ProxyURL),
			AuthMode:         kimiAuthModeOrAPIKey(inst.Auth.Mode),
			AuthRegion:       kimiAuthRegionOrGlobal(inst.Auth.Region),
		}
	}
	// A compatible record shadowed by a typed instance of the same name is
	// hidden from every provider enumeration — the settings draft included
	// (the CarryShadowedCompatible contract): a full-replacement save cannot
	// name it, so a record served here would let the UI delete it while the
	// ride-through silently resurrects it on the next load — a UI ghost.
	// Serve only the effective names.
	shadowed := f.config.LLM.ShadowedCompatibleNames()
	for name, cfg := range f.config.LLM.OpenAICompatible {
		if shadowed[name] {
			continue
		}
		resp.OpenAICompatible[name] = ConfigProviderFull{
			APIKey:           maskAPIKey(cfg.APIKey),
			BaseURL:          cfg.BaseURL,
			Models:           cfg.Models,
			TLSFingerprint:   cfg.TLSFingerprint,
			ProxyURL:         proxy.MaskURL(cfg.ProxyURL),
			AutoRetrySeconds: cfg.AutoRetrySeconds,
			TimeoutClass:     cfg.TimeoutClass,
		}
	}
	for name, cfg := range f.config.LLM.AnthropicCompatible {
		if shadowed[name] {
			continue
		}
		resp.AnthropicCompatible[name] = ConfigProviderFull{
			APIKey:           maskAPIKey(cfg.APIKey),
			BaseURL:          cfg.BaseURL,
			Models:           cfg.Models,
			TLSFingerprint:   cfg.TLSFingerprint,
			ProxyURL:         proxy.MaskURL(cfg.ProxyURL),
			AutoRetrySeconds: cfg.AutoRetrySeconds,
			TimeoutClass:     cfg.TimeoutClass,
		}
	}
	return resp
}

// collectAllModels iterates all enabled provider models and builds ModelInfo
// entries (family/reasoning metadata from reg when non-nil), keyed by
// composite (provider, model) so two providers exposing the same bare name
// both appear.
//
// GUARANTEE: network-free — everything resolves from memory via
// ModelRegistry.ResolveLocal (specs/domains/llm-providers.md,
// specs/contracts/desktop-frontend.md); the Model Profiles gate is
// precomputed by refreshModelProfilesGateLocked.
func (f *FrontendAPI) collectAllModels(reg *llm.ModelRegistry) []ModelInfo {
	// GetAllProviderConfigs returns providers in deterministic order
	// (anthropic, chatgpt, kimi, then sorted openai_compatible, then sorted anthropic_compatible).
	providers := f.config.LLM.GetAllProviderConfigs()

	seen := make(map[string]bool) // dedupe by composite "provider/model"
	var result []ModelInfo
	for _, p := range providers {
		for _, modelName := range p.Models {
			compositeID := llm.CompositeModelID(p.Name, modelName)
			if seen[compositeID] {
				continue
			}
			seen[compositeID] = true

			var family string
			var vision bool
			if reg != nil {
				meta, _ := reg.ResolveLocal(modelName)
				family = meta.Family
				// ResolveLocal output is enriched (non-nil capabilities), but
				// guard anyway: a raw/partial record must not panic the listing.
				vision = meta.Capabilities != nil && meta.Capabilities.Attachment
			}

			info := ModelInfo{
				Name:     modelName,
				Provider: p.Name,
				Family:   family,
				Vision:   vision,
			}

			if family != "" {
				if opts, def, ok := llm.ModelReasoningOptions(family, modelName); ok {
					info.Reasoning = &ReasoningInfo{
						Options: opts,
						Default: def,
					}
				}
			}

			result = append(result, info)
		}
	}
	return result
}

// UpdateLLMConfig updates the full LLM configuration atomically:
// default model, each provider's models list, and API keys.
//
// Locking layout: saveMu serializes whole save sequences (mutation → persist
// → rebuild never interleave); configMu covers validation, the atomic
// commit/rollback and the default capture; provisioning and the judge/router
// rebuilds run outside it (rebuilds under a shared RLock on a fresh snapshot —
// readers never convoyed, concurrent writers never rolled back).
// See specs/domains/llm-providers.md (Config Save Discipline).
// noteConfigEnter reports to the test-only configEnterHook that a config RPC
// reached its serialization point. Called before any lock is taken, so a test
// can park on the hook instead of sampling the wall clock. No-op in production.
func (f *FrontendAPI) noteConfigEnter(name string) {
	if f.configEnterHook != nil {
		f.configEnterHook(name)
	}
}

func (f *FrontendAPI) UpdateLLMConfig(req LLMFullConfigRequest) error {
	f.noteConfigEnter("UpdateLLMConfig")
	f.seedAcquire()
	f.saveMu.Lock()
	defer f.saveMu.Unlock()

	f.configMu.Lock()
	if f.config == nil {
		f.configMu.Unlock()
		return errors.New("config not initialized")
	}

	// Build the proposed LLM state separately. A rejected request must not
	// leak partial provider mutations to GetConfig, YAML, or the router.
	previous := f.config.LLM
	candidate := previous

	// Auth enum values the request applies EXPLICITLY (non-nil pointers),
	// collected during the section build for the strict sorted pass — the
	// RPC rejects even "" (the load path reads an absent mode as api_key,
	// but a wire-sent empty value is a draft bug, not a default).
	type authEnumRequest struct {
		section string // "chatgpt" | "kimi"
		name    string
		field   string // "auth_mode" | "auth_region"
		value   string
	}
	var explicitAuth []authEnumRequest

	// An empty default_model means "leave it unchanged": debounced partial
	// updates use that sentinel while the initial setup has no default yet.
	if req.DefaultModel != "" {
		candidate.DefaultModel = req.DefaultModel
	}

	if req.Anthropic != nil {
		// Full replacement of the section: every request entry overwrites
		// the persisted instance under its key; instances left out are
		// deleted. Per-entry merge rules (resolveTypedAPIKey and the
		// pointer-sentinel helpers): a masked wire key keeps the key stored
		// under the same name — and under a fresh name nothing is kept, the
		// placeholder itself is never persisted; pointer-nil knobs keep the
		// persisted values; output_token_reserve has no wire form at all —
		// it survives from the persisted instance.
		newMap := make(map[string]config.AnthropicConfig, len(req.Anthropic))
		for name, aReq := range req.Anthropic {
			existing, exists := previous.Anthropic[name]
			apiKey := resolveTypedAPIKey(aReq.APIKey, existing.APIKey, exists)
			newMap[name] = config.AnthropicConfig{
				APIKey:             apiKey,
				Models:             resolveModels(aReq.Models, existing.Models, exists),
				ProxyURL:           resolveProxyURL(aReq.ProxyURL, existing.ProxyURL, exists),
				OutputTokenReserve: existing.OutputTokenReserve,
				AutoRetrySeconds:   resolveAutoRetrySeconds(aReq.AutoRetrySeconds, existing.AutoRetrySeconds, exists),
			}
		}
		candidate.Anthropic = newMap
	}
	if req.OpenAICompatible != nil {
		newMap := make(map[string]config.OpenAICompatibleConfig, len(req.OpenAICompatible))
		for name, ocReq := range req.OpenAICompatible {
			apiKey := ocReq.APIKey
			outputReserve := 0
			existing, exists := candidate.OpenAICompatible[name]
			// The masked placeholder is never persisted under a FRESH name:
			// there is no old key to keep, so the mask — a UI round-trip of
			// another instance's redacted key — degrades to an empty key and
			// the renamed instance asks the UI for its key again (the same
			// resolveTypedAPIKey contract the typed sections apply). Under an
			// EXISTING name the mask keeps the persisted key, as below.
			if apiKey == maskedAPIKey {
				apiKey = ""
			}
			if exists {
				if apiKey == "" {
					apiKey = existing.APIKey
				}
				outputReserve = existing.OutputTokenReserve
			}
			newMap[name] = config.OpenAICompatibleConfig{
				APIKey:             apiKey,
				BaseURL:            ocReq.BaseURL,
				Models:             resolveModels(ocReq.Models, existing.Models, exists),
				TLSFingerprint:     resolveTLSFingerprint(ocReq.TLSFingerprint, existing.TLSFingerprint, exists),
				ProxyURL:           resolveProxyURL(ocReq.ProxyURL, existing.ProxyURL, exists),
				OutputTokenReserve: outputReserve,
				AutoRetrySeconds:   resolveAutoRetrySeconds(ocReq.AutoRetrySeconds, existing.AutoRetrySeconds, exists),
				TimeoutClass:       resolveTimeoutClass(ocReq.TimeoutClass, existing.TimeoutClass, exists),
			}
		}
		candidate.OpenAICompatible = newMap
	}
	if req.AnthropicCompatible != nil {
		newMap := make(map[string]config.AnthropicCompatibleConfig, len(req.AnthropicCompatible))
		for name, acReq := range req.AnthropicCompatible {
			apiKey := acReq.APIKey
			outputReserve := 0
			existing, exists := candidate.AnthropicCompatible[name]
			// Same masked-placeholder rule as openai_compatible above: never
			// persisted under a fresh name (degrades to empty — the renamed
			// instance asks the UI for its key again), keeps the persisted
			// key under an existing name.
			if apiKey == maskedAPIKey {
				apiKey = ""
			}
			if exists {
				if apiKey == "" {
					apiKey = existing.APIKey
				}
				outputReserve = existing.OutputTokenReserve
			}
			newMap[name] = config.AnthropicCompatibleConfig{
				APIKey:             apiKey,
				BaseURL:            acReq.BaseURL,
				Models:             resolveModels(acReq.Models, existing.Models, exists),
				TLSFingerprint:     resolveTLSFingerprint(acReq.TLSFingerprint, existing.TLSFingerprint, exists),
				ProxyURL:           resolveProxyURL(acReq.ProxyURL, existing.ProxyURL, exists),
				OutputTokenReserve: outputReserve,
				AutoRetrySeconds:   resolveAutoRetrySeconds(acReq.AutoRetrySeconds, existing.AutoRetrySeconds, exists),
				TimeoutClass:       resolveTimeoutClass(acReq.TimeoutClass, existing.TimeoutClass, exists),
			}
		}
		candidate.AnthropicCompatible = newMap
	}
	if req.ChatGPT != nil {
		// Full replacement of the section (see the anthropic block for the
		// merge rules); a nil AuthMode keeps the persisted mode, an applied
		// value lands verbatim and is enum-checked by the strict pass below
		// — never committed on rejection.
		newMap := make(map[string]config.ChatGPTConfig, len(req.ChatGPT))
		for name, cReq := range req.ChatGPT {
			existing, exists := previous.ChatGPT[name]
			apiKey := resolveTypedAPIKey(cReq.APIKey, existing.APIKey, exists)
			inst := config.ChatGPTConfig{
				APIKey:             apiKey,
				Models:             resolveModels(cReq.Models, existing.Models, exists),
				Auth:               existing.Auth,
				ProxyURL:           resolveProxyURL(cReq.ProxyURL, existing.ProxyURL, exists),
				OutputTokenReserve: existing.OutputTokenReserve,
				AutoRetrySeconds:   resolveAutoRetrySeconds(cReq.AutoRetrySeconds, existing.AutoRetrySeconds, exists),
			}
			if cReq.AuthMode != nil {
				inst.Auth.Mode = *cReq.AuthMode
				explicitAuth = append(explicitAuth, authEnumRequest{"chatgpt", name, "auth_mode", *cReq.AuthMode})
			}
			newMap[name] = inst
		}
		candidate.ChatGPT = newMap
	}
	if req.Kimi != nil {
		// Full replacement of the section (see the anthropic block); nil
		// AuthMode / AuthRegion keep the persisted values, applied values
		// land verbatim for the strict enum pass below.
		newMap := make(map[string]config.KimiConfig, len(req.Kimi))
		for name, kReq := range req.Kimi {
			existing, exists := previous.Kimi[name]
			apiKey := resolveTypedAPIKey(kReq.APIKey, existing.APIKey, exists)
			inst := config.KimiConfig{
				APIKey:             apiKey,
				Models:             resolveModels(kReq.Models, existing.Models, exists),
				Auth:               existing.Auth,
				ProxyURL:           resolveProxyURL(kReq.ProxyURL, existing.ProxyURL, exists),
				OutputTokenReserve: existing.OutputTokenReserve,
				AutoRetrySeconds:   resolveAutoRetrySeconds(kReq.AutoRetrySeconds, existing.AutoRetrySeconds, exists),
			}
			if kReq.AuthMode != nil {
				inst.Auth.Mode = *kReq.AuthMode
				explicitAuth = append(explicitAuth, authEnumRequest{"kimi", name, "auth_mode", *kReq.AuthMode})
			}
			if kReq.AuthRegion != nil {
				inst.Auth.Region = *kReq.AuthRegion
				explicitAuth = append(explicitAuth, authEnumRequest{"kimi", name, "auth_region", *kReq.AuthRegion})
			}
			newMap[name] = inst
		}
		candidate.Kimi = newMap
	}

	// llm.service_models (ADR-131): the nil-map sentinel mirrors the load
	// contract — a field ABSENT from the payload (nil; older drafts and any
	// caller that predates the UI editor) preserves the persisted pins,
	// while a non-nil map REPLACES the section wholesale ({} clears it).
	// Entries are cleaned with the load pipeline's format rule; invalid
	// ones drop fail-soft with the same warning texts, and a fully-invalid
	// map leaves the section empty (vanishing at the next save).
	if req.ServiceModels != nil {
		cleaned, dropped := config.CleanServiceModels(req.ServiceModels)
		for _, w := range dropped {
			f.log().Warn("service-model override dropped", "warning", w)
		}
		candidate.ServiceModels = cleaned
	}

	// The shadowing ride-through: a compatible record shadowed under the
	// persisted config is invisible to the settings draft (the draft map is
	// name-keyed), so this request cannot address it — a replacement that
	// omits it must not delete it (ADR-171 keeps the record byte-for-byte
	// until the typed instance is removed or renamed; the ride-through also
	// makes that removal restore the record into the now-unshadowed
	// enumeration). Entries the request names explicitly are addressed
	// normally and still replace their records.
	candidate.CarryShadowedCompatible(&previous)

	// Typed-instance name contract: the pattern and the cross-section
	// uniqueness rule — the exact gate Load enforces (the exported single
	// source; Save persists without validate, so this boundary must pass
	// through here). A collision with a compatible entry is NOT an error:
	// the typed instance shadows it (typed-beats-compatible), and the live
	// conflict is reported into configLoadErrors after the save succeeds.
	if err := config.ValidateProviderInstanceNames(&candidate); err != nil {
		f.configMu.Unlock()
		return fmt.Errorf("invalid LLM configuration: %w", err)
	}

	// Per-instance auth enums. The STRICT pass covers the values the
	// request applies explicitly — the closed sets with no empty-string
	// escape hatch, checked in fixed section order (chatgpt modes, then
	// kimi mode+region, names sorted within a section) so with several
	// invalid values the error always names the same one. The candidate-wide
	// pass behind it re-checks every persisted value against the load-time
	// sets (where an absent mode reads as api_key) as a cheap backstop. A
	// rejected candidate never commits.
	slices.SortStableFunc(explicitAuth, func(a, b authEnumRequest) int {
		if c := strings.Compare(a.section, b.section); c != 0 {
			// "chatgpt" sorts before "kimi" — the fixed section order.
			return c
		}
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return strings.Compare(a.field, b.field)
	})
	for _, e := range explicitAuth {
		if err := checkAuthEnum(e.section, e.name, e.field, e.value); err != nil {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(candidate.ChatGPT)) {
		mode := candidate.ChatGPT[name].Auth.Mode
		switch mode {
		case "", config.ChatGPTAuthModeAPIKey, config.ChatGPTAuthModeOAuth:
		default:
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: chatgpt instance %q auth_mode %q is not valid; must be one of: %s, %s",
				name, mode, config.ChatGPTAuthModeAPIKey, config.ChatGPTAuthModeOAuth)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(candidate.Kimi)) {
		inst := candidate.Kimi[name]
		switch inst.Auth.Mode {
		case "", config.KimiAuthModeAPIKey, config.KimiAuthModeOAuth:
		default:
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: kimi instance %q auth_mode %q is not valid; must be one of: %s, %s",
				name, inst.Auth.Mode, config.KimiAuthModeAPIKey, config.KimiAuthModeOAuth)
		}
		switch inst.Auth.Region {
		case "", config.KimiRegionGlobal, config.KimiRegionMainlandCN:
		default:
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: kimi instance %q auth_region %q is not valid; must be one of: %s, %s",
				name, inst.Auth.Region, config.KimiRegionGlobal, config.KimiRegionMainlandCN)
		}
	}

	// A first-run config has no default until setup finishes; once one
	// exists, every candidate must still resolve. Validate before committing
	// so a dangling replacement cannot change any state.
	if candidate.DefaultModel != "" {
		if _, _, err := candidate.ResolveDefaultModelProvider(); err != nil {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: default_model would be unresolved: %w", err)
		}
	}

	// Reject out-of-range auto_retry_seconds (ADR-065) and invalid
	// timeout_class (ADR-071) before anything is committed — the same bounds
	// Load enforces; this RPC is a trust boundary for arbitrary callers, and
	// an invalid value would only fail at the next Load (whole-config rollback).
	// Typed instances are checked in a fixed order (anthropic, chatgpt, kimi —
	// names sorted within each section, the allProviderEntries sequence) so
	// several invalid values always name the same one, like the sorted
	// compatible loops below.
	type retryEntry struct {
		name    string
		seconds int
	}
	fixedRetry := make([]retryEntry, 0, len(candidate.Anthropic)+len(candidate.ChatGPT)+len(candidate.Kimi))
	for _, name := range slices.Sorted(maps.Keys(candidate.Anthropic)) {
		fixedRetry = append(fixedRetry, retryEntry{"anthropic." + name, candidate.Anthropic[name].AutoRetrySeconds})
	}
	for _, name := range slices.Sorted(maps.Keys(candidate.ChatGPT)) {
		fixedRetry = append(fixedRetry, retryEntry{"chatgpt." + name, candidate.ChatGPT[name].AutoRetrySeconds})
	}
	for _, name := range slices.Sorted(maps.Keys(candidate.Kimi)) {
		fixedRetry = append(fixedRetry, retryEntry{"kimi." + name, candidate.Kimi[name].AutoRetrySeconds})
	}
	for _, p := range fixedRetry {
		if p.seconds < 0 || p.seconds > config.MaxAutoRetrySeconds() {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: %q auto_retry_seconds must be within [0, %d], got %d",
				p.name, config.MaxAutoRetrySeconds(), p.seconds)
		}
	}
	// A shadowed compatible record is inert — hidden from every enumeration
	// exactly like the load gate hides it (allProviderEntries) — and the
	// carry above may have re-inserted a hand-edited record the settings
	// draft cannot even render. Skip it here so invisible data never blocks
	// every save; it is validated again once the record becomes visible.
	shadowedCompatible := candidate.ShadowedCompatibleNames()
	// A rejected record the persisted config still hides behind a typed
	// instance can only be reached by hand — the draft cannot render it —
	// so the rejection names the remedy directly.
	previousShadowed := previous.ShadowedCompatibleNames()
	remedy := func(name string) string {
		if previousShadowed[name] {
			return "; the record is currently hidden behind the typed instance of the same name — fix or remove it in config.yaml first"
		}
		return ""
	}
	// Sort openai_compatible keys for deterministic order — map iteration is
	// randomized, so with several invalid entries the error must still name
	// the same one (the sequence GetAllProviderConfigs produces).
	openaiNames := make([]string, 0, len(candidate.OpenAICompatible))
	for name := range candidate.OpenAICompatible {
		openaiNames = append(openaiNames, name)
	}
	sort.Strings(openaiNames)
	for _, name := range openaiNames {
		if shadowedCompatible[name] {
			continue
		}
		oc := candidate.OpenAICompatible[name]
		if oc.AutoRetrySeconds < 0 || oc.AutoRetrySeconds > config.MaxAutoRetrySeconds() {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: openai_compatible %q auto_retry_seconds must be within [0, %d], got %d%s",
				name, config.MaxAutoRetrySeconds(), oc.AutoRetrySeconds, remedy(name))
		}
		// The shared validator applies the full timeout_class rule (enum plus
		// its provider-name constraints) — the one gate Load and this
		// boundary share, since Save does not run validate
		// (specs/decisions/071-adaptive-llm-request-budgets.md D3).
		if err := config.ValidateProviderTimeoutClass(name, oc.TimeoutClass); err != nil {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: %w%s", err, remedy(name))
		}
	}
	// Sort anthropic_compatible keys for deterministic order (as above).
	anthropicNames := make([]string, 0, len(candidate.AnthropicCompatible))
	for name := range candidate.AnthropicCompatible {
		anthropicNames = append(anthropicNames, name)
	}
	sort.Strings(anthropicNames)
	for _, name := range anthropicNames {
		if shadowedCompatible[name] {
			continue
		}
		ac := candidate.AnthropicCompatible[name]
		if ac.AutoRetrySeconds < 0 || ac.AutoRetrySeconds > config.MaxAutoRetrySeconds() {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: anthropic_compatible %q auto_retry_seconds must be within [0, %d], got %d%s",
				name, config.MaxAutoRetrySeconds(), ac.AutoRetrySeconds, remedy(name))
		}
		if err := config.ValidateProviderTimeoutClass(name, ac.TimeoutClass); err != nil {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: %w%s", err, remedy(name))
		}
	}

	// Per-provider proxy_url shape (ADR-180): the shared single gate over
	// the canonical enumeration — Save does not run validate, so this
	// boundary must re-check exactly like timeout_class above; shadowed
	// compatible records stay invisible here the same way.
	for _, p := range candidate.GetAllProviderConfigs() {
		if err := config.ValidateProviderProxyURL(p.Name, p.ProxyURL); err != nil {
			f.configMu.Unlock()
			return fmt.Errorf("invalid LLM configuration: %w%s", err, remedy(p.Name))
		}
	}

	if err := candidate.ValidateOpenCodeGoModelIDs(); err != nil {
		f.configMu.Unlock()
		return fmt.Errorf("invalid LLM configuration: %w", err)
	}

	// Per-instance subscription cascade: when an instance's oauth usage
	// vanishes under the candidate — the instance removed, or its auth mode
	// flipped away from oauth — its keychain credential, in-memory flow and
	// registry entry would be orphaned; cascade a sign-out (fail →
	// whole-save rollback). Kimi instances that keep their oauth mode but
	// change their effective region rebind instead (destroy + reauthorize
	// under the new region); a cascaded instance needs neither.
	chatgptCascades := oauthVanishNames(previous.ChatGPT, candidate.ChatGPT, func(c config.ChatGPTConfig) string { return c.Auth.Mode }, config.ChatGPTAuthModeOAuth)
	kimiCascades := oauthVanishNames(previous.Kimi, candidate.Kimi, func(c config.KimiConfig) string { return c.Auth.Mode }, config.KimiAuthModeOAuth)
	type kimiRegionRebind struct{ instance, region string }
	var kimiRebinds []kimiRegionRebind
	for _, name := range slices.Sorted(maps.Keys(candidate.Kimi)) {
		if _, existed := previous.Kimi[name]; !existed {
			// A brand-new instance restores under its configured region in
			// the post-save registry sync; there is no old region to
			// re-authorize away.
			continue
		}
		if kimiAuthModeOrAPIKey(candidate.Kimi[name].Auth.Mode) != config.KimiAuthModeOAuth {
			continue
		}
		if kimiAuthRegionOrGlobal(previous.Kimi[name].Auth.Region) == kimiAuthRegionOrGlobal(candidate.Kimi[name].Auth.Region) {
			continue
		}
		kimiRebinds = append(kimiRebinds, kimiRegionRebind{
			instance: name,
			region:   kimiAuthRegionOrGlobal(candidate.Kimi[name].Auth.Region),
		})
	}

	// persistRollback re-persists the restored config while configMu is
	// still held. The cascade and rebind windows below DROP configMu, and
	// several persisting writers take configMu but NOT saveMu
	// (UpdateSearchSettings, UpdateVectorIndexSettings, SetModelConfig,
	// UpdateExperimentalFeatures) — one of them running inside a window
	// flushes the candidate to disk. The rollback must heal that window:
	// memory is restored at each failure site and disk is overwritten with
	// the restored state — otherwise the process ends with memory=previous,
	// file=candidate, and a removed or re-typed oauth instance resurrects
	// at the next restart with its keychain/state alignment diverged from
	// the config.
	persistRollback := func() error {
		if err := config.Save(f.config, f.configPath); err != nil {
			return fmt.Errorf("failed to persist the rolled-back LLM config: %w", err)
		}
		return nil
	}

	f.config.LLM = candidate
	for _, name := range chatgptCascades {
		f.configMu.Unlock()
		var err error
		if state, ok := f.chatgptAuths.lookup(name); ok {
			err = f.cascadeProviderSignOut(state, f.chatGPTAuthDescriptor(name))
		}
		f.configMu.Lock()
		if err != nil {
			f.config.LLM = previous
			rollbackErr := persistRollback()
			f.configMu.Unlock()
			cascadeErr := fmt.Errorf("signing out the ChatGPT subscription instance %q: %w", name, err)
			if rollbackErr != nil {
				return errors.Join(cascadeErr, rollbackErr)
			}
			return cascadeErr
		}
	}
	for _, name := range kimiCascades {
		f.configMu.Unlock()
		var err error
		if state, ok := f.kimiAuths.lookup(name); ok {
			err = f.cascadeProviderSignOut(state, f.kimiAuthDescriptor(name))
		}
		f.configMu.Lock()
		if err != nil {
			f.config.LLM = previous
			rollbackErr := persistRollback()
			f.configMu.Unlock()
			cascadeErr := fmt.Errorf("signing out the Kimi subscription instance %q: %w", name, err)
			if rollbackErr != nil {
				return errors.Join(cascadeErr, rollbackErr)
			}
			return cascadeErr
		}
	}
	completedRebinds := make([]kimiRegionRebind, 0, len(kimiRebinds))
	for _, rebind := range kimiRebinds {
		f.configMu.Unlock()
		err := f.rebindKimiAuthRegion(rebind.instance, rebind.region)
		f.configMu.Lock()
		if err != nil {
			f.config.LLM = previous
			// Heal the unlocked window FIRST, under configMu: the disk state
			// is the restart source of truth, so a crash between this
			// persist and the manager restores below leaves a consistent
			// (previous-region) config; the reverse order would leave the
			// candidate on disk.
			rollbackErrs := []error{fmt.Errorf("rebinding the Kimi subscription instance %q: %w", rebind.instance, err)}
			if persistErr := persistRollback(); persistErr != nil {
				rollbackErrs = append(rollbackErrs, persistErr)
			}
			f.configMu.Unlock()
			// Mirror the persist-failure restore: the rebinds that already
			// completed moved their managers to the NEW region while the
			// rolled-back config says the previous one — leaving them
			// misaligned would send the next sign-in to the wrong issuer
			// and get the credential rejected at the next start.
			// Restore EVERY completed rebind — abandoning the rest at the
			// first failure would leave those managers on the new region
			// under the rolled-back config — and report every failure.
			restoreErrs := make([]error, 0, len(completedRebinds))
			for _, done := range completedRebinds {
				prevRegion := kimiAuthRegionOrGlobal(previous.Kimi[done.instance].Auth.Region)
				if rollbackErr := f.rebindKimiAuthRegion(done.instance, prevRegion); rollbackErr != nil {
					restoreErrs = append(restoreErrs, fmt.Errorf("restoring the Kimi subscription instance %q: %w", done.instance, rollbackErr))
				}
			}
			return errors.Join(append(rollbackErrs, restoreErrs...)...)
		}
		completedRebinds = append(completedRebinds, rebind)
	}

	// Republish the auto-retry snapshot BEFORE the persist, under configMu:
	// the session-layer resolver reads it lock-free, and a failed persist
	// republishes the restored state on the same path.
	if f.app != nil {
		f.app.publishAutoRetryIntervals(f.config)
		// Same route for the provider-credential snapshot: live routers'
		// per-request key resolution must observe the candidate only once it
		// is committed (specs/domains/llm-providers.md).
		f.app.publishProviderCredentials(f.config)
	}

	// Persist under configMu so a failed write restores the prior state before
	// any reader observes the candidate; the config-updated event waits for
	// success — a failed update must be indistinguishable from a rejection.
	// A completed subscription cascade is NOT rolled back: the keyring
	// credential is already deleted and cannot be restored — the rolled-back
	// config keeps the oauth instance and the operator signs in again (the
	// same accepted loss a failed save after a region rebind carries).
	if err := config.Save(f.config, f.configPath); err != nil {
		f.config.LLM = previous
		if f.app != nil {
			f.app.publishAutoRetryIntervals(f.config)
			f.app.publishProviderCredentials(f.config)
		}
		f.configMu.Unlock()
		persistErr := fmt.Errorf("failed to persist LLM config: %w", err)
		// Restore EVERY rebind and report every failure — abandoning the
		// rest at the first failure would leave those managers on the new
		// region under the rolled-back config.
		restoreErrs := make([]error, 0, len(kimiRebinds))
		for _, rebind := range kimiRebinds {
			prevRegion := kimiAuthRegionOrGlobal(previous.Kimi[rebind.instance].Auth.Region)
			if rollbackErr := f.rebindKimiAuthRegion(rebind.instance, prevRegion); rollbackErr != nil {
				restoreErrs = append(restoreErrs, fmt.Errorf("restoring the Kimi subscription instance %q: %w", rebind.instance, rollbackErr))
			}
		}
		return errors.Join(append([]error{persistErr}, restoreErrs...)...)
	}

	// Capture the provisioning guard here — after the unlock, f.config must
	// only be touched under configMu again.
	defaultModel := f.config.LLM.DefaultModel
	f.configMu.Unlock()
	f.emitConfigUpdated()

	// --- Heavy work below runs OUTSIDE configMu (readers stay responsive) ---
	// saveMu is still held, so concurrent UpdateLLMConfig calls are serialized.

	// The settings are valid now, so the load-error channel is rebuilt from
	// the live state — the persistent-condition warnings (shadowing,
	// web-access exposure, MCP timeouts) survive; see
	// rebuildLoadWarningsLocked for the heal/drop rationale. The MCP-timeout
	// half matters here specifically: this save re-persists the raw invalid
	// duration verbatim (normalizeMCPTimeouts leaves it untouched), so
	// dropping the warning would hide an active misconfiguration until the
	// next restart.
	f.configMu.Lock()
	f.rebuildLoadWarningsLocked()
	f.configMu.Unlock()

	// Ensure No Project exists now that the app is usable (deferred during
	// startup to avoid provisioning before config validation). Guarded on a
	// non-empty default model so the debounced partial saves of initial setup
	// do not create and switch projects on every keystroke while the settings
	// dialog is open.
	if f.projectManager != nil && defaultModel != "" {
		created, err := f.projectManager.EnsureNoProject()
		if err != nil {
			f.log().Warn("failed to ensure No Project after config update", "error", err)
		}
		// Emit backend:ready only when No Project was just created: the
		// frontend reloads its project list then. It does NOT auto-enter
		// No Project — its startup fallback deliberately lands a fresh
		// install in the CODE create-project dialog (CHAT stays one toggle
		// away in the sidebar) — and an active project is never disrupted.
		if err == nil && created {
			if projects, pErr := f.projectManager.ListProjects(); pErr == nil {
				f.emitEvent(EventBackendReady, projects)
			} else {
				f.log().Warn("failed to list projects after config update", "error", pErr)
			}
		}
	}

	// Rebuild judge and router on a FRESH snapshot; configMu.RLock spans
	// snapshot + rebuild so a concurrent config writer's changes are never
	// rolled back, while readers stay shared (no convoy) and the core calls
	// never re-enter FrontendAPI (no deadlock).
	if b := f.builder(); b != nil {
		// The per-instance auth registries are aligned with the saved
		// config BEFORE the rebuild, and the builder's subscription-auth
		// seam is republished from all instances: toBuilderConfigLocked
		// carries no OAuth token sources, so without this the router would
		// serve the signed-out stand-in for every oauth-mode instance.
		// See specs/domains/llm-providers.md (ChatGPT Subscription Auth).
		f.syncProviderAuthRegistries()
		f.syncProviderBuilderSeam()
		f.configMu.RLock()
		fresh := f.toBuilderConfigLocked()
		b.RebuildJudge(fresh)
		rebuildErr := b.RebuildRouter(fresh)
		f.configMu.RUnlock()
		if rebuildErr != nil {
			f.log().Warn("failed to rebuild LLM router after config update", "error", rebuildErr)
		}
	} else {
		f.syncProviderAuthRegistries()
	}

	return nil
}

// syncProviderAuthRegistries aligns both per-instance auth registries with
// the just-saved config: instances the section no longer carry conclude any
// in-flight sign-in (bounded cancel-and-join — a flow completing after the
// state left the registry would write its keychain record and emit a
// terminal event for an instance the config no longer carries; oauth-mode
// removals were already cascaded out above) and leave their registries, and
// every configured instance gets a state — ones new since the last sync get
// an independent keychain restore. Runs under saveMu, outside configMu;
// restoreProviderAuthState skips already-restored states, and a restore
// failure degrades to the state's initError (the status RPC names it) —
// it never fails the already-committed save.
func (f *FrontendAPI) syncProviderAuthRegistries() {
	f.configMu.RLock()
	var chatgptNames, kimiNames []string
	if f.config != nil {
		chatgptNames = slices.Sorted(maps.Keys(f.config.LLM.ChatGPT))
		kimiNames = slices.Sorted(maps.Keys(f.config.LLM.Kimi))
	}
	f.configMu.RUnlock()

	dropVanished := func(states *providerAuthStates, names []string, displayName string) {
		for _, st := range states.all() {
			if slices.Contains(names, st.instance) {
				continue
			}
			// Owning transition (see flowEpoch): the drop takes the
			// instance's terminal ownership — a cancelled flow that outlives
			// the bounded join must not land its dispatch for an instance
			// the config no longer carries.
			st.mu.Lock()
			st.flowEpoch++
			st.mu.Unlock()
			// Conclude the flow BEFORE the registry drops the state — see
			// the sync comment. No SignOut here: oauth-mode removals were
			// cascaded (sign-out included) by the save, while deleting a
			// non-oauth instance deliberately keeps its credential on disk.
			f.cancelProviderAuthFlow(st, displayName, "registry drop proceeded")
			states.remove(st.instance)
		}
	}
	dropVanished(&f.chatgptAuths, chatgptNames, "ChatGPT")
	dropVanished(&f.kimiAuths, kimiNames, "Kimi")
	for _, name := range chatgptNames {
		st := f.chatgptAuths.ensure(name)
		desc := f.chatGPTAuthDescriptor(name)
		// Refresh the captured auth mode: the sync runs after every save,
		// so a mid-restore mode flip leaves the restore's vanish branch the
		// mode the config actually carried, not the pre-flip one.
		mode := desc.authMode()
		st.mu.Lock()
		st.authMode = mode
		// A save that changed the instance's proxy_url must re-point the
		// live manager's token-endpoint client (ADR-180): the client is
		// built at push time, so only changed-URL instances pay a rebuild,
		// and a save that touches no proxy knob re-pushes nothing — every
		// unchanged manager's client stays exactly as it was.
		proxyChanged := st.pushedProxyURL != desc.instanceProxyURL()
		st.mu.Unlock()
		if proxyChanged {
			st.mu.Lock()
			f.pushProviderManagerProxyClientLocked(st, desc)
			st.mu.Unlock()
		}
		f.restoreProviderAuthState(st, desc, func() bool {
			return f.chatgptAuths.owns(name, st)
		})
	}
	for _, name := range kimiNames {
		st := f.kimiAuths.ensure(name)
		desc := f.kimiAuthDescriptor(name)
		mode := desc.authMode()
		st.mu.Lock()
		st.authMode = mode
		proxyChanged := st.pushedProxyURL != desc.instanceProxyURL()
		st.mu.Unlock()
		if proxyChanged {
			st.mu.Lock()
			f.pushProviderManagerProxyClientLocked(st, desc)
			st.mu.Unlock()
		}
		f.restoreProviderAuthState(st, desc, func() bool {
			return f.kimiAuths.owns(name, st)
		})
	}
}

// UpdateSearchSettings updates search configuration.
func (f *FrontendAPI) UpdateSearchSettings(settings SearchSettingsRequest) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	// Validate BEFORE any mutation: a rejected request leaves the in-memory
	// config and YAML untouched; the error wording mirrors load-time
	// validate() so the settings UI shows the same guidance as a bad YAML.
	provider := strings.ToLower(settings.Provider)
	baseURL := strings.TrimSpace(settings.BaseURL)
	if provider == "searxng" && baseURL == "" {
		// Sensible default: the local SearXNG instance (the upstream
		// docker-compose default), mirroring config.ApplyDefaults.
		baseURL = websearch.DefaultSearxngBaseURL
	}
	if err := config.ValidateSearchBaseURL(provider, baseURL); err != nil {
		return err
	}

	f.config.Search.Provider = settings.Provider
	f.config.Search.BaseURL = baseURL
	if settings.APIKey != "" && settings.APIKey != maskedAPIKey {
		f.config.Search.APIKey = settings.APIKey
	}

	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist search settings", "error", err)
	}

	// Rebuild web search tool via the backend builder.
	if b := f.builder(); b != nil {
		if err := b.UpdateSearchTool(f.toBuilderConfigLocked()); err != nil {
			return err
		}
	}

	return nil
}

// UpdateVectorIndexSettings updates the vector-index embedding settings
// (execution provider + device id); deliberately NO hot application — the
// embedder is created once per process, so a change needs a restart.
// See specs/domains/workspace.md.
func (f *FrontendAPI) UpdateVectorIndexSettings(settings VectorIndexSettingsResponse) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	// Validate BEFORE any mutation: a rejected request leaves the in-memory
	// config and YAML untouched; error wording mirrors load-time validate().
	// The accepted set mirrors the load-time validate() enum exactly — the
	// config is portable between machines (validated without OS scoping), so
	// coreml is a valid selection here on every host, exactly as it is on
	// load; a value the host cannot honor fails loudly at embedder creation.
	switch settings.ExecutionProvider {
	case config.VectorIndexProviderAuto, config.VectorIndexProviderCPU, config.VectorIndexProviderCUDA, config.VectorIndexProviderOpenVINO, config.VectorIndexProviderCoreML, config.VectorIndexProviderDirectML:
		// valid
	default:
		return fmt.Errorf(
			"vector_index.execution_provider %q is not valid; must be one of: %s, %s, %s, %s, %s, %s",
			settings.ExecutionProvider,
			config.VectorIndexProviderAuto, config.VectorIndexProviderCPU, config.VectorIndexProviderCUDA, config.VectorIndexProviderOpenVINO, config.VectorIndexProviderCoreML, config.VectorIndexProviderDirectML,
		)
	}
	if settings.DeviceID < 0 {
		return fmt.Errorf(
			"vector_index.device_id %d is not valid; must be >= 0",
			settings.DeviceID,
		)
	}

	f.config.VectorIndex.ExecutionProvider = settings.ExecutionProvider
	f.config.VectorIndex.DeviceID = settings.DeviceID

	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist vector index settings", "error", err)
		return fmt.Errorf("failed to persist vector index settings: %w", err)
	}

	return nil
}

// vectorStateDisabled is the VectorIndexStatus.State value for the switched-
// off subsystem (vector_index.enabled: false) — distinct from "unavailable"
// (a failed backend) so the UI can render an explicit off state.
const vectorStateDisabled = "disabled"

// vectorPolicyChanged reports whether two resolved indexing policies differ
// on any field the manager factory consumes (ignore-file selection, exclude
// patterns, submodule walking). A save that changes nothing live skips the
// manager release/rebuild. IgnoreFiles is compared nil-sensitively — nil
// (both ignore files honoured) and empty (neither honoured) are DISTINCT
// policies — while ExcludePatterns treats nil and empty as the same
// "no excludes" policy, so clearing an unset list is not a spurious change.
func vectorPolicyChanged(a, b VectorIndexingPolicy) bool {
	if (a.IgnoreFiles == nil) != (b.IgnoreFiles == nil) {
		return true
	}
	if !slices.Equal(a.IgnoreFiles, b.IgnoreFiles) {
		return true
	}
	if !slices.Equal(a.ExcludePatterns, b.ExcludePatterns) {
		return true
	}
	return a.IncludeSubmodules != b.IncludeSubmodules
}

// UpdateIndexingSettings updates the vector-index indexing policy
// (vector_index.enabled / exclude_patterns / index_submodules /
// respect_gitignore / respect_aiignore) and applies it LIVE; the
// disable/enable/policy-only semantics are specified in
// specs/domains/workspace.md (the "live-applied by UpdateIndexingSettings"
// invariant) and ADR-103. Locking mirrors UpdateProxySettings: saveMu
// serializes save sequences, configMu covers only validate/mutate/persist —
// the live application (manager shutdowns, the desktop restart) runs
// outside configMu so concurrent GetConfig readers stay responsive.
func (f *FrontendAPI) UpdateIndexingSettings(req IndexingSettingsRequest) error {
	f.saveMu.Lock()
	defer f.saveMu.Unlock()

	f.configMu.Lock()
	if f.config == nil {
		f.configMu.Unlock()
		return errors.New("config not initialized")
	}

	// Validate BEFORE any mutation: a rejected request must leave both the
	// in-memory config and the YAML file untouched. This is the exact
	// load-time rule set (config.ValidateVectorIndexExcludePatterns is the
	// single source), so the settings UI surfaces the same errors a bad
	// config file would.
	if err := config.ValidateVectorIndexExcludePatterns(req.ExcludePatterns); err != nil {
		f.configMu.Unlock()
		return err
	}

	prev := f.config.VectorIndex
	prevEnabled := prev.IndexingEnabled()
	prevPolicy := ResolveVectorIndexingPolicy(prev)

	enabled := req.Enabled
	submodules := req.IndexSubmodules
	respectGit := req.RespectGitIgnore
	respectAI := req.RespectAIIgnore
	f.config.VectorIndex.Enabled = &enabled
	f.config.VectorIndex.ExcludePatterns = slices.Clone(req.ExcludePatterns)
	f.config.VectorIndex.IndexSubmodules = &submodules
	f.config.VectorIndex.RespectGitIgnore = &respectGit
	f.config.VectorIndex.RespectAIIgnore = &respectAI

	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist indexing settings", "error", err)
		f.configMu.Unlock()
		return fmt.Errorf("failed to persist indexing settings: %w", err)
	}

	newPolicy := ResolveVectorIndexingPolicy(f.config.VectorIndex)
	f.configMu.Unlock()

	// --- Live application below runs OUTSIDE configMu ---

	// Disable transition. The desktop hook must run BEFORE
	// VectorRoots.Disable: it invalidates any in-flight background init, so
	// that init's late SetFactory cannot resurrect a factory after Disable
	// unwound it (the launcher's epochal guard makes the stale launch close
	// its own embedder instead).
	if prevEnabled && !req.Enabled {
		if hook := f.vectorIndexEnabledHook.Load(); hook != nil {
			(*hook)(false)
		}
		if b := f.builder(); b != nil {
			b.SetVectorSearchEnabled(false)
		}
		f.vectorRootsRegistry().Disable()
		st := VectorIndexStatus{State: vectorStateDisabled, Indices: []string{}}
		f.applyEmbedderInfo(&st)
		f.emitEvent(EventVectorIndexStatus, st)
		f.log().Info("vector indexing disabled at runtime (vector_index.enabled: false)")
		return nil
	}

	// Enable transition: restore the tool/RAG registration and launch the
	// desktop-side restart. The registry stays parked (errVectorDisabled)
	// until the fresh init lands its factory; the restart's
	// InitVectorIndexForActiveProject re-points the status source and arms
	// the deferred focus build (switchProjectSetupVector → ApplyFocus) —
	// the manager is built on demand, by the next routed request or by the
	// deferred build, with the just-persisted policy.
	if req.Enabled && !prevEnabled {
		if b := f.builder(); b != nil {
			b.SetVectorSearchEnabled(true)
		}
		if hook := f.vectorIndexEnabledHook.Load(); hook != nil {
			(*hook)(true)
		}
		f.log().Info("vector indexing re-enabled at runtime; background ONNX init restarting")
		return nil
	}

	// Policy-only change while enabled: release the live managers (each
	// baked the previous policy into its Indexer at SwitchProject) and
	// rebuild the focus root. A save that resolves to the same policy skips
	// the release — an unchanged policy must not force a full re-index.
	if req.Enabled && vectorPolicyChanged(prevPolicy, newPolicy) {
		f.vectorRootsRegistry().ReloadPolicy(f.ctx())
	}
	return nil
}

// proxyRebuildTimeout bounds the propagation phase of a proxy settings change
// (builder readiness + MCP gateway reconfigure) — the runMCPInit budget.
const proxyRebuildTimeout = 30 * time.Second

// UpdateProxySettings updates proxy configuration at runtime and propagates
// it to all subsystems (LLM providers, web tools, MCP, child processes).
//
// Locking contract (mirrors UpdateLLMConfig): saveMu serializes save
// sequences; configMu covers only the mutation and disk write, never the
// propagation — a queued writer already stops Go's RWMutex readers, so
// holding it across the gateway restart and rebuilds would freeze every
// GetConfig. The bounded local write stays inside.
// See specs/domains/llm-providers.md (Config Save Discipline).
func (f *FrontendAPI) UpdateProxySettings(settings ProxySettingsRequest) error {
	f.noteConfigEnter("UpdateProxySettings")
	f.saveMu.Lock()
	defer f.saveMu.Unlock()

	f.configMu.Lock()
	if f.config == nil {
		f.configMu.Unlock()
		return errors.New("config not initialized")
	}

	f.config.Proxy.Enabled = settings.Enabled
	// Preserve the existing URL ONLY when the incoming value is the masked
	// form GetConfig returned (the frontend round-trips it verbatim when only
	// another field is edited — otherwise "***" would become the stored
	// password). The comparison is against the mask ALONE: MaskURL("") is "",
	// so an empty incoming value still clears the URL — swallowing a clear
	// would keep old credentials dialing while the UI reports no proxy.
	if settings.URL != proxy.MaskURL(f.config.Proxy.URL) {
		f.config.Proxy.URL = settings.URL
	}
	if settings.BypassList != nil {
		f.config.Proxy.BypassList = settings.BypassList
	}
	f.config.Proxy.TLSCertDir = settings.TLSCertDir

	// Persist (and announce) under configMu — a bounded local write; a
	// failure is warn-only and the change stays live in memory.
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist proxy settings", "error", err)
	}

	// Snapshot what the rebuild needs while the lock is still held; after the
	// unlock f.config must only be touched under configMu again.
	b := f.builder()
	bcfg := f.toBuilderConfigLocked()
	f.configMu.Unlock()

	// --- Heavy work below runs OUTSIDE configMu (readers stay responsive);
	// saveMu still held, so a later save never propagates before an earlier
	// one. Bounded: RebuildProxy reconfigures the MCP gateway, which retries
	// previously-failed servers with no deadline of their own (the
	// runMCPInit budget); expiry aborts only the gateway step.
	var rebuildErr error
	if b != nil {
		rebuildCtx, cancel := context.WithTimeout(context.Background(), proxyRebuildTimeout)
		rebuildErr = b.RebuildProxy(rebuildCtx, bcfg)
		cancel()
		if rebuildErr != nil {
			f.log().Warn("failed to rebuild proxy after settings update", "error", rebuildErr)
		}
	}

	// Every auth instance's token-endpoint client rides its effective
	// proxy posture (ADR-180: an instance proxy_url its own URL, everyone
	// else the global posture), even when the rebuild above failed. Nil
	// managers are skipped.
	for _, state := range f.chatgptAuths.all() {
		state.mu.Lock()
		f.pushProviderManagerProxyClientLocked(state, f.chatGPTAuthDescriptor(state.instance))
		state.mu.Unlock()
	}
	for _, state := range f.kimiAuths.all() {
		state.mu.Lock()
		f.pushProviderManagerProxyClientLocked(state, f.kimiAuthDescriptor(state.instance))
		state.mu.Unlock()
	}

	if rebuildErr != nil {
		return fmt.Errorf("proxy rebuild failed: %w", rebuildErr)
	}
	return nil
}

// runExperimentalChangedHook invokes the installed desktop hook (the
// FrontendAPIConfig seam, specs/decisions/101-browser-web-access.md),
// installed once inside Init's seed critical section so callers that passed
// seedAcquire read it unlocked. It runs SYNCHRONOUSLY on the caller's
// goroutine; lock order configMu → webAccessMu, never reversed.
func (f *FrontendAPI) runExperimentalChangedHook(enabled bool) {
	if hook := f.onExperimentalChanged; hook != nil {
		hook(enabled)
	}
}

// UpdateExperimentalFeatures toggles the master experimental-features switch:
// persist, rebuild the router (the E2S gate) and push the gate onto live
// orchestrators. The desktop hook fires only on a successful persist and
// stays INSIDE the configMu critical section, so no reader sees the gate
// flipped while the sidecar still serves the old state. Lock order configMu
// → webAccessMu, one-way — specs/decisions/101-browser-web-access.md.
func (f *FrontendAPI) UpdateExperimentalFeatures(enabled bool) error {
	f.seedAcquire()
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	prev := f.config.Experimental.Enabled
	f.config.Experimental.Enabled = enabled
	if err := f.persistConfig(); err != nil {
		// Roll back: an error return must not leave the in-memory gate
		// diverged from the persisted one (and the hook unrun).
		f.config.Experimental.Enabled = prev
		f.log().Warn("failed to persist experimental features toggle", "error", err)
		return fmt.Errorf("persisting experimental features toggle: %w", err)
	}

	builderCfg := f.toBuilderConfigLocked()
	if b := f.builder(); b != nil {
		if err := b.RebuildRouter(builderCfg); err != nil {
			f.log().Warn("failed to rebuild LLM router after experimental-features toggle", "error", err)
		}
	}

	// Push the refreshed E2S gate onto already-built session orchestrators —
	// otherwise the mode stays stale there until an app restart.
	if app := f.app; app != nil {
		if mgr := app.Manager(); mgr != nil {
			mgr.SetE2SSettings(builderCfg.E2S)
			// The answer-presentation gate is a CONJUNCTION with this switch
			// (ADR-154 D6): a master-gate flip re-resolves the effective
			// value onto the manager in the same beat, so a switched-off
			// experiment stops presenting immediately instead of at the
			// next restart.
			mgr.SetAnswerPresentationEnabled(AnswerPresentationEnabled(f.config))
		}
	}

	f.runExperimentalChangedHook(enabled)

	// The gate flip moves the section's exposure-warning state; recompute the
	// config_errors contribution here, INLINE (this method holds configMu and
	// RefreshWebAccessLoadWarnings re-takes it — self-deadlock), mirroring
	// that method exactly: prefix-filter, then append the fresh slice.
	// See specs/decisions/102-web-access-tls.md (decision 8).
	fresh := config.WebAccessLoadWarnings(f.config.WebAccess, f.config.Experimental.Enabled)
	kept := make([]string, 0, len(f.configLoadErrors)+len(fresh))
	for _, w := range f.configLoadErrors {
		if strings.HasPrefix(w, webAccessLoadWarningPrefix) {
			continue
		}
		kept = append(kept, w)
	}
	kept = append(kept, fresh...)
	f.configLoadErrors = kept

	return nil
}

// GetSecuritySettings returns the group-based security settings for the UI:
// every configurable tool group (seven; the reserved "system" group is never
// included) with its policy and the execute command blocklist.
func (f *FrontendAPI) GetSecuritySettings() SecuritySettingsResponse {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		// No config yet: render the canonical defaults (ApplyDefaults is
		// idempotent and pure) so the UI has a complete group set.
		var defaults config.Config
		config.ApplyDefaults(&defaults)
		return SecuritySettingsResponse{
			Groups:       groupPoliciesToResponse(defaults.Security.Groups),
			AutonomyMode: defaults.Security.AutonomyMode,
			SilentMode:   silentModeToResponse(defaults.Security.SilentMode),
		}
	}
	resp := SecuritySettingsResponse{
		Groups:                     groupPoliciesToResponse(f.config.Security.Groups),
		AutoApproveWorkspaceWrites: f.config.Security.AutoApproveWorkspaceWrites,
		AutonomyMode:               f.config.Security.AutonomyMode,
		SilentMode:                 silentModeToResponse(f.config.Security.SilentMode),
	}
	if b := f.builder(); b != nil {
		resp.JudgeAvailable = b.JudgeAvailable()
	}
	return resp
}

// groupPoliciesToResponse converts config group policies into the frontend
// shape, deep-copying blocklist slices so the caller cannot mutate the live
// config. The nil-vs-empty blocklist distinction round-trips (null vs []) so
// a UI save cannot change the user's editor state; both mean "no patterns".
func groupPoliciesToResponse(groups map[string]config.GroupPolicyConfig) map[string]GroupPolicyResponse {
	out := make(map[string]GroupPolicyResponse, len(groups))
	for name, g := range groups {
		entry := GroupPolicyResponse{Policy: g.Policy}
		if len(g.Blocklist) > 0 {
			entry.Blocklist = make([]string, len(g.Blocklist))
			copy(entry.Blocklist, g.Blocklist)
		} else if g.Blocklist != nil {
			entry.Blocklist = []string{}
		}
		out[name] = entry
	}
	return out
}

// silentModeToResponse converts the config silent-mode sub-policies into the
// frontend response shape. The mode strings are passed through verbatim.
func silentModeToResponse(sm config.SilentModeConfig) SilentModeResponse {
	return SilentModeResponse{
		ToolConfirm: SilentSubPolicyResponse{Mode: sm.ToolConfirm.Mode},
		UserConfirm: SilentSubPolicyResponse{Mode: sm.UserConfirm.Mode},
		StepLimit:   SilentSubPolicyResponse{Mode: sm.StepLimit.Mode},
		AskUser:     SilentSubPolicyResponse{Mode: sm.AskUser.Mode},
	}
}

// responseToSilentMode validates a frontend silent-mode payload: unset modes
// take their defaults, explicit values must be valid enums — mirroring
// config.validate so a UI-sourced value can never store what the loader would
// reject. See specs/decisions/072-silent-mode-user-confirm-policy.md.
func responseToSilentMode(r SilentModeResponse) (config.SilentModeConfig, error) {
	sm := config.SilentModeConfig{
		ToolConfirm: config.SilentSubPolicyConfig{Mode: r.ToolConfirm.Mode},
		UserConfirm: config.SilentSubPolicyConfig{Mode: r.UserConfirm.Mode},
		StepLimit:   config.SilentSubPolicyConfig{Mode: r.StepLimit.Mode},
		AskUser:     config.SilentSubPolicyConfig{Mode: r.AskUser.Mode},
	}
	config.ApplySilentModeDefaults(&sm)
	if err := config.ValidateSilentMode(sm); err != nil {
		return config.SilentModeConfig{}, err
	}
	return sm, nil
}

// responseToAutonomyMode validates against the security.autonomy_mode enum,
// mirroring config validation so a UI-sourced value can never store what the
// loader would reject. Empty means "keep the stored value" — transitional
// tolerance for frontends predating the enum.
func responseToAutonomyMode(mode string) (string, error) {
	switch mode {
	case "":
		return "", nil // keep stored — transitional tolerance for pre-enum payloads
	case config.AutonomyModeStandard, config.AutonomyModeAssisted, config.AutonomyModeSilent:
		return mode, nil
	default:
		return "", fmt.Errorf(
			"security.autonomy_mode has invalid value %q; must be one of: %s, %s, %s",
			mode, config.AutonomyModeStandard, config.AutonomyModeAssisted, config.AutonomyModeSilent,
		)
	}
}

// UpdateSecuritySettings updates security settings at runtime. The groups map
// REPLACES the stored one and must be the COMPLETE set of the seven
// configurable groups — a partial payload would silently weaken security
// (omitted groups fail safe to user_confirm; the reserved "system" group is
// rejected — specs/decisions/024-group-policies.md). Delivery is split — see
// specs/architecture/security-model.md: policies and blocklist reach live
// sessions immediately, the autonomy posture only the shared registry. A
// changed execute blocklist re-registers the shell tool first, atomically.
// See specs/decisions/024-group-policies.md (§8, wholesale groups replacement).
func (f *FrontendAPI) UpdateSecuritySettings(settings SecuritySettingsResponse) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	newGroups, err := responseToGroupPolicies(settings.Groups)
	if err != nil {
		return err
	}

	newSilent, err := responseToSilentMode(settings.SilentMode)
	if err != nil {
		return err
	}

	newAutonomyMode, err := responseToAutonomyMode(settings.AutonomyMode)
	if err != nil {
		return err
	}

	// Replace the full group set; prevSecurity snapshots the block so a
	// failed shell-tool re-registration below rolls the whole change back.
	prevSecurity := f.config.Security
	f.config.Security.Groups = newGroups
	f.config.Security.AutoApproveWorkspaceWrites = settings.AutoApproveWorkspaceWrites
	// An empty payload mode keeps the stored posture (transitional tolerance
	// for frontends predating the enum — see responseToAutonomyMode).
	if newAutonomyMode != "" {
		f.config.Security.AutonomyMode = newAutonomyMode
	}
	f.config.Security.SilentMode = newSilent

	// Apply policies to the shared tool registry via the backend builder.
	if b := f.builder(); b != nil {
		builderCfg := f.toBuilderConfigLocked()
		// Re-register the shell tool FIRST: the blocklist is compiled into the
		// tool instance, so runtime edits need re-registration. Atomic — on
		// error the config is restored with nothing half-applied; nil and an
		// emptied list compare equal, so toggling re-registers nothing.
		if !slices.Equal(
			prevSecurity.Groups[config.ToolGroupExecute].Blocklist,
			newGroups[config.ToolGroupExecute].Blocklist,
		) {
			if err := b.UpdateShellBlocklist(builderCfg); err != nil {
				f.config.Security = prevSecurity
				return fmt.Errorf("failed to apply execute blocklist: %w", err)
			}
		}
		b.UpdateSecurityPolicies(builderCfg)
	}

	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist security settings", "error", err)
	}

	return nil
}

// ---------------------------------------------------------------------------
// Shell execution settings (the shell_exec launch-shape override)
// ---------------------------------------------------------------------------

// ShellExecToolSettings is one shell-exec tool's launch-shape override: the
// argv template (exactly one "{command}" element) and the declared shell.
type ShellExecToolSettings struct {
	Command []string `json:"command"`
	Shell   string   `json:"shell"`
}

// ShellExecSettingsResponse is the shell_exec section surface for the Settings
// UI: exactly one of BashExec/PoshExec is live per platform, both editable so
// the UI renders the full section.
type ShellExecSettingsResponse struct {
	BashExec ShellExecToolSettings `json:"bash_exec"`
	PoshExec ShellExecToolSettings `json:"posh_exec"`
}

// GetShellExecSettings returns the stored shell_exec launch-shape override;
// an uninitialized config renders the built-in defaults. Command slices are
// deep-copied. See specs/contracts/desktop-frontend.md.
func (f *FrontendAPI) GetShellExecSettings() ShellExecSettingsResponse {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	section := config.ShellExecConfig{}
	if f.config != nil {
		section = f.config.ShellExec
	}
	return ShellExecSettingsResponse{
		BashExec: shellExecToolToResponse(section.BashExec),
		PoshExec: shellExecToolToResponse(section.PoshExec),
	}
}

func shellExecToolToResponse(tool config.ShellExecToolConfig) ShellExecToolSettings {
	command := make([]string, len(tool.Command))
	copy(command, tool.Command)
	return ShellExecToolSettings{Command: command, Shell: tool.Shell}
}

// responseToShellExecTool validates one tool's override (argv template shape
// + closed shell enum); an empty command means "no override" and is always
// valid. See specs/contracts/desktop-frontend.md.
func responseToShellExecTool(settings ShellExecToolSettings) (config.ShellExecToolConfig, error) {
	if len(settings.Command) == 0 {
		return config.ShellExecToolConfig{}, nil
	}
	command := make([]string, len(settings.Command))
	copy(command, settings.Command)
	if err := config.ValidateShellExecCommand(command); err != nil {
		return config.ShellExecToolConfig{}, err
	}
	if err := config.ValidateShellKind(settings.Shell); err != nil {
		return config.ShellExecToolConfig{}, err
	}
	return config.ShellExecToolConfig{Command: command, Shell: settings.Shell}, nil
}

// UpdateShellExecSettings replaces the shell_exec launch-shape override and
// applies it without a restart by re-registering the shell tool (the same
// atomic path as the blocklist update — failure rolls the section back). An
// invalid payload mutates nothing; a no-change payload re-registers nothing.
// See specs/contracts/desktop-frontend.md, specs/decisions/058-shell-execution-override.md.
func (f *FrontendAPI) UpdateShellExecSettings(settings ShellExecSettingsResponse) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	newBash, err := responseToShellExecTool(settings.BashExec)
	if err != nil {
		return fmt.Errorf("bash_exec: %w", err)
	}
	newPosh, err := responseToShellExecTool(settings.PoshExec)
	if err != nil {
		return fmt.Errorf("posh_exec: %w", err)
	}

	prev := f.config.ShellExec
	changed := !slices.Equal(prev.BashExec.Command, newBash.Command) ||
		prev.BashExec.Shell != newBash.Shell ||
		!slices.Equal(prev.PoshExec.Command, newPosh.Command) ||
		prev.PoshExec.Shell != newPosh.Shell
	if !changed {
		return nil
	}

	f.config.ShellExec = config.ShellExecConfig{BashExec: newBash, PoshExec: newPosh}

	if b := f.builder(); b != nil {
		builderCfg := f.toBuilderConfigLocked()
		if err := b.UpdateShellBlocklist(builderCfg); err != nil {
			f.config.ShellExec = prev
			return fmt.Errorf("failed to apply shell command override: %w", err)
		}
	}

	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist shell exec settings", "error", err)
	}

	return nil
}

// responseToGroupPolicies validates a frontend groups payload into config
// group policies, deep-copying blocklists; the rules mirror config.validate
// (fixed group set, policy enum, execute-only blocklists, pattern
// compilation) so a UI-sourced update can never store what the loader would
// reject. The payload must carry the COMPLETE set: it replaces the stored
// map wholesale, and a partial one would silently weaken security.
func responseToGroupPolicies(groups map[string]GroupPolicyResponse) (map[string]config.GroupPolicyConfig, error) {
	out := make(map[string]config.GroupPolicyConfig, len(groups))
	for name, g := range groups {
		if name == config.ToolGroupSystem {
			return nil, fmt.Errorf(
				"security group %q is reserved for system tools and cannot be configured",
				config.ToolGroupSystem,
			)
		}
		if !config.IsConfigurableToolGroup(name) {
			return nil, fmt.Errorf(
				"unknown security group %q; must be one of: %s",
				name, strings.Join(config.SortedToolGroupNames(), ", "),
			)
		}
		switch g.Policy {
		case config.GroupPolicyAllow, config.GroupPolicyUserConfirm, config.GroupPolicyDeny:
		default:
			return nil, fmt.Errorf(
				"security group %q has invalid policy %q; must be one of: %s, %s, %s",
				name, g.Policy, config.GroupPolicyAllow, config.GroupPolicyUserConfirm, config.GroupPolicyDeny,
			)
		}
		if name != config.ToolGroupExecute && len(g.Blocklist) > 0 {
			return nil, fmt.Errorf(
				"security group %q does not support a blocklist; only %q does",
				name, config.ToolGroupExecute,
			)
		}
		for _, pattern := range g.Blocklist {
			if _, err := regexp.Compile(pattern); err != nil {
				return nil, fmt.Errorf(
					"security group %q blocklist pattern %q does not compile: %w",
					name, pattern, err,
				)
			}
		}
		entry := config.GroupPolicyConfig{Policy: g.Policy}
		// Preserve nil vs empty: the stored shape round-trips the user's
		// editor state (see groupPoliciesToResponse).
		if g.Blocklist != nil {
			entry.Blocklist = make([]string, len(g.Blocklist))
			copy(entry.Blocklist, g.Blocklist)
		}
		out[name] = entry
	}
	// Completeness: a partial payload is a fail-closed error, never a silent
	// weakening of omitted groups.
	if names := config.SortedToolGroupNames(); len(out) != len(names) {
		missing := make([]string, 0, len(names))
		for _, name := range names {
			if _, ok := out[name]; !ok {
				missing = append(missing, name)
			}
		}
		return nil, fmt.Errorf(
			"security groups payload must include all %d configurable groups; missing: %s",
			len(names), strings.Join(missing, ", "),
		)
	}
	return out, nil
}

// GetModelProfiles returns the model-profile catalog (predefined ∪ custom)
// for the settings picker: every profile's 26 knob values, the stored active
// id, the suggested id, the read-only picker universe from the live tool
// registry (minus the three wait tools — the `wait_tools` knob alone governs
// them, so a pin would be an inert control; see builtinToolInfos), and
// warnings (store, resolver, one-shot notices). Returned even before config
// is initialized. See specs/domains/model-profiles.md.
func (f *FrontendAPI) GetModelProfiles() ModelProfilesResponse {
	f.seedAcquire()
	// The picker universe comes from the live tool registry and the catalog
	// load below does I/O — both run BEFORE the config lock (like
	// modelProfilesGoalBlocked), which then guards only the field copies.
	builtinTools, toolGroups := f.modelProfilesPickerData()

	resp := ModelProfilesResponse{
		Profiles:       []ModelProfileDTO{},
		BuiltinTools:   builtinTools,
		ToolGroups:     toolGroups,
		ProtectedTools: nonNilStringSlice(modelprofiles.ProtectedToolNames()),
		Warnings:       []string{},
	}

	// Fresh store read so runtime-created/deleted custom profiles show up
	// without a restart; the catalog is independent of config.yaml.
	catalog, storeWarnings := config.LoadModelProfilesCatalog(f.agentDir)
	for _, w := range storeWarnings {
		f.log().Warn("model-profile profile warning", "warning", w)
	}
	resp.Warnings = append(resp.Warnings, storeWarnings...)
	for _, p := range catalog {
		resp.Profiles = append(resp.Profiles, modelProfileToDTO(p))
	}

	// Lock (not RLock): the one-shot notices are drained on read; all I/O
	// already ran above.
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return resp
	}

	resp.Enabled = f.config.ModelProfiles.Enabled

	// Stored view, verbatim: a dangling id stays visible while the resolver
	// warning explains the generic fallback.
	resp.ActiveID = f.config.ModelProfiles.ActiveProfile
	_, resolveWarnings := config.ResolveModelProfilesConfig(f.config.ModelProfiles, catalog)
	for _, w := range resolveWarnings {
		f.log().Warn("model-profile profile warning", "warning", w)
	}
	resp.Warnings = append(resp.Warnings, resolveWarnings...)

	// One-shot notices (e.g. delete of the active profile) appear exactly in
	// the next Get.
	resp.Warnings = append(resp.Warnings, f.modelProfilesNotices...)
	f.modelProfilesNotices = nil

	if id := suggestModelProfileID(f.config.LLM.DefaultModel); id != "" {
		resp.SuggestedProfileID = &id
	}
	return resp
}

// Trailing suffixes stripped (with "-") from BOTH the model name and the
// predefined slug before comparison — see specs/domains/model-profiles.md.
var modelProfilesSuggestSuffixTokens = []string{"instruct", "it", "latest", "free"}

// normalizeModelProfilesModelToken canonicalizes a model name or profile slug
// for the suggestion match: lowercase, last "/" segment, drop ":"-decoration,
// strip suffix tokens (see modelProfilesSuggestSuffixTokens), drop
// non-alphanumerics. Grammar specified in specs/domains/model-profiles.md.
func normalizeModelProfilesModelToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[:i]
	}
	for changed := true; changed; {
		changed = false
		for _, suffix := range modelProfilesSuggestSuffixTokens {
			if strings.HasSuffix(s, "-"+suffix) {
				s = strings.TrimSuffix(s, "-"+suffix)
				changed = true
			}
		}
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// modelProfilesSuggestAliasIDs maps a model whose shipping name shares no
// token with its architecture to the predefined profile slug that fits it,
// keyed by the normalized shipping name so a rename moves the key; identity
// outranks containment. Entries are added when a rebranded model needs one
// (the extension point in specs/domains/model-profiles.md). A HINT only —
// nothing is auto-applied.
var modelProfilesSuggestAliasIDs = map[string]string{}

// suggestModelProfileID returns the predefined profile whose slug best
// matches the default model name (containment on normalized tokens, longest
// slug wins; identity aliases outrank; "generic" never suggested), or "" when
// nothing matches. Specified in specs/domains/model-profiles.md.
func suggestModelProfileID(defaultModel string) string {
	norm := normalizeModelProfilesModelToken(defaultModel)
	if norm == "" {
		return ""
	}
	if alias, ok := modelProfilesSuggestAliasIDs[norm]; ok {
		p, found := config.FindPredefinedModelProfile(alias)
		if !found || p.ID == config.ModelProfilesGenericProfileID {
			return ""
		}
		return p.ID
	}
	best := ""
	bestLen := 0
	for _, p := range config.PredefinedModelProfiles() {
		if p.ID == config.ModelProfilesGenericProfileID {
			continue
		}
		slug := normalizeModelProfilesModelToken(p.ID)
		if slug == "" {
			continue
		}
		if (norm == slug || strings.Contains(norm, slug)) && len(slug) > bestLen {
			best = p.ID
			bestLen = len(slug)
		}
	}
	return best
}

// modelProfilesCatalog loads the full profile catalog (predefined ∪ custom
// store under f.agentDir), logging store-level warnings. Reads are fresh so a
// runtime profile change applies without a restart; conversions are not hot.
func (f *FrontendAPI) modelProfilesCatalog() []config.ModelProfile {
	f.seedAcquire()
	return loadModelProfilesCatalog(f.agentDir, f.log())
}

// refreshModelProfilesGateLocked recomputes the cached effective gate served
// as ConfigResponse.model_profiles. Callers must hold configMu for WRITING;
// the catalog (a disk read) is resolved only here, never on the GetConfig
// read path (see the GUARANTEE on collectAllModels).
// See specs/domains/model-profiles.md.
func (f *FrontendAPI) refreshModelProfilesGateLocked() {
	if f.config == nil {
		f.modelProfilesGateResp = ModelProfilesSettingsResponse{}
		return
	}
	catalog := f.modelProfilesCatalog()
	profile, _ := effectiveModelProfilesConfig(f.config, catalog)
	f.modelProfilesGateResp = ModelProfilesSettingsResponse{
		Enabled:               profile.Enabled,
		EssentialToolsEnabled: profile.EssentialTools.Enabled,
		// The resolved id shares the cache's inputs exactly (the stored
		// active id + the catalog), so it cannot go stale without one of the
		// mutations that already trigger this refresh; it applies the same
		// soft fallback and retired-predefined-id aliasing as the value and
		// metrics-identity paths (activeModelProfile).
		ResolvedProfileID: activeModelProfile(f.config.ModelProfiles, catalog).ID,
	}
}

// modelProfilesGoalBlocked reports whether goal mode is refused because the
// essential-tools narrowing is active (resolved master toggle AND variant —
// specs/domains/model-profiles.md). Fail-open on an unloaded config.
func (f *FrontendAPI) modelProfilesGoalBlocked() bool {
	// Cheap shunt under the read lock: no config or master-off can never
	// block — skip the catalog read too. The config pointer is never
	// swapped, so the short hold is safe.
	f.configMu.RLock()
	shunt := f.config == nil || !f.config.ModelProfiles.Enabled
	f.configMu.RUnlock()
	if shunt {
		return false
	}
	// The catalog does file I/O — load it OUTSIDE the lock, then resolve the
	// effective profile UNDER the read lock: the setters mutate
	// cfg.ModelProfiles in place under the write lock, so reading a detached
	// pointer would be a data race.
	catalog := f.modelProfilesCatalog()
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return false
	}
	profile, _ := effectiveModelProfilesConfig(f.config, catalog)
	return profile.Enabled && profile.EssentialTools.Enabled
}

// modelProfilesPickerData returns the read-only picker universe (every
// registered built-in that is neither MCP-sourced, goal-mode-only nor one of
// the knob-governed wait tools, plus the workflow clusters restricted to it);
// non-nil so JSON serializes []. See specs/domains/model-profiles.md.
func (f *FrontendAPI) modelProfilesPickerData() ([]ModelProfilesBuiltinTool, []ModelProfilesToolGroup) {
	// Test seam first: a descriptor source injected by a test replaces the
	// live app registry so GetModelProfiles' picker projection can be
	// exercised end to end without a Wails-bound app (nil in production).
	if f.modelProfilesPickerDescriptors != nil {
		tools := builtinToolInfos(f.modelProfilesPickerDescriptors())
		return tools, modelProfilesToolGroups(tools)
	}
	if f.appCell() == nil {
		return []ModelProfilesBuiltinTool{}, []ModelProfilesToolGroup{}
	}
	tools := builtinToolInfos(f.app.ListTools())
	return tools, modelProfilesToolGroups(tools)
}

// builtinToolInfos extracts the picker universe from a descriptor list, sorted
// by name. MCP tools and goal-mode-only tools are excluded (pinning them is
// inert — specs/domains/model-profiles.md), and so are the three wait tools:
// `essential_tools.wait_tools` alone decides whether they are advertised —
// with the knob on the narrowing keeps them unpinned, with it off the strip
// removes them pinned or not — so a pin would be an inert control in every
// state. Everything else is returned, including the reserved system group and
// the protected tools (the selection's un-narrowable members; the frontend
// subtracts those as already allowed). Freshly allocated; descriptions are
// the registry text verbatim (the UI reformats them into markdown tooltips).
func builtinToolInfos(descriptors []sdktools.ToolDescriptor) []ModelProfilesBuiltinTool {
	out := make([]ModelProfilesBuiltinTool, 0, len(descriptors))
	for _, d := range descriptors {
		if d.SourceCategory == sdktools.SourceCategoryMCP || coretools.IsGoalModeTool(d.Name) || modelprofiles.IsWaitTool(d.Name) {
			continue
		}
		out = append(out, ModelProfilesBuiltinTool{Name: d.Name, Description: d.Description})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// modelProfilesToolGroups projects the workflow-cluster catalog onto the
// picker universe: a cluster survives when at least one member does.
// See specs/domains/model-profiles.md.
func modelProfilesToolGroups(tools []ModelProfilesBuiltinTool) []ModelProfilesToolGroup {
	registered := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		registered[t.Name] = struct{}{}
	}
	catalog := modelprofiles.ToolGroupCatalog()
	out := make([]ModelProfilesToolGroup, 0, len(catalog))
	for _, g := range catalog {
		members := make([]string, 0, len(g.Tools))
		for _, name := range g.Tools {
			if _, ok := registered[name]; ok {
				members = append(members, name)
			}
		}
		if len(members) == 0 {
			continue
		}
		out = append(out, ModelProfilesToolGroup{
			ID:          g.ID,
			Title:       g.Title,
			Description: g.Description,
			Tools:       members,
		})
	}
	return out
}

// modelProfilesStore reads the custom profile store (fail-soft), logging
// store-level warnings; mutations operate on the fresh snapshot.
func (f *FrontendAPI) modelProfilesStore() (custom []config.ModelProfile, storePath string) {
	f.seedAcquire()
	storePath = config.ModelProfilesPath(f.agentDir)
	custom, warnings := config.LoadCustomModelProfiles(storePath)
	for _, w := range warnings {
		f.log().Warn("model-profile profile warning", "warning", w)
	}
	return custom, storePath
}

// applyModelProfilesChange is the post-mutation tail shared by the profile
// CRUD/select methods (callers hold configMu, after a successful write):
// rebuild the load-warning channel from the live config (profile mutations
// heal no persistent condition, so wiping the channel would hide active
// shadowing / web-access / MCP-timeout warnings), emit config:updated,
// rebuild the router, refresh the session manager's snapshot. See
// specs/domains/model-profiles.md.
func (f *FrontendAPI) applyModelProfilesChange() {
	f.seedAcquire()
	f.rebuildLoadWarningsLocked()
	f.emitConfigUpdated()
	// Recompute the cached effective gate GetConfig serves (runs under
	// configMu.Lock) so the UI's goal-mode block tracks the change.
	f.refreshModelProfilesGateLocked()
	builderCfg := f.toBuilderConfigLocked()
	if b := f.builder(); b != nil {
		if err := b.RebuildRouter(builderCfg); err != nil {
			f.log().Warn("failed to rebuild LLM router after model-profile profile change", "error", err)
		}
	}
	if app := f.app; app != nil {
		if mgr := app.Manager(); mgr != nil {
			modelProfilesCatalog := f.modelProfilesCatalog()
			modelProfile, _ := effectiveModelProfilesConfig(f.config, modelProfilesCatalog)
			mgr.SetModelProfile(modelProfile, activeModelProfile(f.config.ModelProfiles, modelProfilesCatalog))
			// Push the refreshed settings onto live orchestrators so the
			// goal-mode guard and essential-tools filter track the change —
			// mirrors the E2S push.
			mgr.SetModelProfilesSettings(core.ModelProfilesSettingsFromBuilderConfig(builderCfg.ModelProfiles))
		}
	}
}

// CreateModelProfile duplicates catalog profile baseID under a new display
// name as a custom profile (empty baseID = generic) and persists it. The name
// must be unique across predefined ∪ custom; the active profile is not
// changed; validation runs before the atomic write. Returns the new id.
// See specs/domains/model-profiles.md.
func (f *FrontendAPI) CreateModelProfile(baseID, name string) (string, error) {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return "", errors.New("config not initialized")
	}
	if baseID == "" {
		baseID = config.ModelProfilesGenericProfileID
	}
	base, ok := config.FindModelProfile(f.modelProfilesCatalog(), baseID)
	if !ok {
		return "", fmt.Errorf("base profile %q does not exist in the model-profile profile catalog", baseID)
	}

	custom, storePath := f.modelProfilesStore()
	created, err := config.CreateCustomModelProfile(name, base.Config, custom)
	if err != nil {
		return "", fmt.Errorf("invalid model-profile profile: %w", err)
	}
	if err := config.SaveCustomModelProfiles(storePath, slices.Concat(custom, []config.ModelProfile{created})); err != nil {
		return "", fmt.Errorf("failed to persist the model-profile profile store: %w", err)
	}
	f.applyModelProfilesChange()
	return created.ID, nil
}

// UpdateModelProfile updates the CUSTOM profile id: nil Name/Config keep the
// stored values; a supplied Config is a whole-value replacement of all 26
// knobs. Predefined profiles are read-only; validation runs before the atomic
// write. See specs/domains/model-profiles.md.
func (f *FrontendAPI) UpdateModelProfile(id string, req ModelProfileUpdateRequest) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	if req.Name == nil && req.Config == nil {
		return nil // nothing requested — nothing to validate or persist
	}
	if _, isPredefined := config.FindPredefinedModelProfile(id); isPredefined {
		return fmt.Errorf("the model-profile profile %q is predefined and read-only; duplicate it as a custom profile to edit it", id)
	}

	custom, storePath := f.modelProfilesStore()
	idx := slices.IndexFunc(custom, func(p config.ModelProfile) bool { return p.ID == id })
	if idx < 0 {
		return fmt.Errorf("the model-profile profile %q does not exist in the profile catalog", id)
	}

	// Next name: trimmed, non-empty, unique against every OTHER profile
	// (predefined ∪ custom, self excluded).
	nextName := custom[idx].Name
	if req.Name != nil {
		nextName = strings.TrimSpace(*req.Name)
		if nextName == "" {
			return errors.New("model-profile profile name must not be empty")
		}
		for _, p := range config.PredefinedModelProfiles() {
			if p.Name == nextName {
				return fmt.Errorf("model-profile profile name %q collides with the predefined profile %q", nextName, p.ID)
			}
		}
		for i, p := range custom {
			if i != idx && p.Name == nextName {
				return fmt.Errorf("model-profile profile name %q is already used by custom profile %q", nextName, p.ID)
			}
		}
	}

	// Next values: the profile constructor re-validates everything
	// (config.ValidateModelProfileConfig semantics).
	nextCfg := custom[idx].Config
	if req.Config != nil {
		nextCfg = modelProfilesValuesToProfileConfig(*req.Config)
	}
	updated, err := config.NewModelProfile(custom[idx].ID, nextName, config.ModelProfileKindCustom, nextCfg)
	if err != nil {
		return fmt.Errorf("invalid model-profile profile payload: %w", err)
	}
	next := slices.Clone(custom)
	next[idx] = updated
	if err := config.SaveCustomModelProfiles(storePath, next); err != nil {
		return fmt.Errorf("failed to persist the model-profile profile: %w", err)
	}
	f.applyModelProfilesChange()
	return nil
}

// DeleteModelProfile removes the CUSTOM profile id; predefined and unknown
// ids are rejected. Deleting the active profile falls back to generic in
// config.yaml and records a one-shot notice. See specs/domains/model-profiles.md.
func (f *FrontendAPI) DeleteModelProfile(id string) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	if _, isPredefined := config.FindPredefinedModelProfile(id); isPredefined {
		return fmt.Errorf("the model-profile profile %q is predefined and cannot be deleted", id)
	}

	custom, storePath := f.modelProfilesStore()
	if !slices.ContainsFunc(custom, func(p config.ModelProfile) bool { return p.ID == id }) {
		return fmt.Errorf("the model-profile profile %q does not exist in the profile catalog", id)
	}

	// Switch config.yaml to generic FIRST: a failed persist restores the id
	// and never touches the store; a failed store delete after that leaves
	// config pointing at generic while the profile exists — benign, retry-safe.
	wasActive := f.config.ModelProfiles.ActiveProfile == id
	if wasActive {
		if f.configPath == "" {
			return errors.New("config path not set")
		}
		prev := f.config.ModelProfiles.ActiveProfile
		f.config.ModelProfiles.ActiveProfile = config.ModelProfilesGenericProfileID
		if err := config.Save(f.config, f.configPath); err != nil {
			f.config.ModelProfiles.ActiveProfile = prev
			return fmt.Errorf("failed to persist model-profile config: %w", err)
		}
	}

	if _, err := config.DeleteCustomModelProfile(storePath, id); err != nil {
		return fmt.Errorf("failed to delete the model-profile profile: %w", err)
	}
	if wasActive {
		f.modelProfilesNotices = append(f.modelProfilesNotices,
			fmt.Sprintf("the active model-profile profile %q was deleted; switched to the generic profile", id))
	}
	f.applyModelProfilesChange()
	return nil
}

// SelectModelProfile makes id the active profile and persists it to
// config.yaml; the id must exist in the catalog; a failed write rolls the
// in-memory state back. See specs/domains/model-profiles.md.
func (f *FrontendAPI) SelectModelProfile(id string) error {
	f.noteConfigEnter("SelectModelProfile")
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	if id == "" {
		return errors.New("model-profile profile id must not be empty")
	}
	if f.configPath == "" {
		return errors.New("config path not set")
	}
	if _, ok := config.FindModelProfile(f.modelProfilesCatalog(), id); !ok {
		return fmt.Errorf("model-profile profile %q does not exist in the profile catalog", id)
	}
	if f.config.ModelProfiles.ActiveProfile == id {
		return nil // already active — no state change
	}

	prev := f.config.ModelProfiles.ActiveProfile
	f.config.ModelProfiles.ActiveProfile = id
	if err := config.Save(f.config, f.configPath); err != nil {
		f.config.ModelProfiles.ActiveProfile = prev
		return fmt.Errorf("failed to persist model-profile config: %w", err)
	}
	f.applyModelProfilesChange()
	return nil
}

// SetModelProfilesEnabled toggles the global master switch
// (model_profiles.enabled) and persists it — the feature's only switch, not
// gated by experimental features. A matching request is a no-op; a failed
// write rolls back. See specs/domains/model-profiles.md.
func (f *FrontendAPI) SetModelProfilesEnabled(enabled bool) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	if f.configPath == "" {
		return errors.New("config path not set")
	}
	if f.config.ModelProfiles.Enabled == enabled {
		return nil // already in the requested state — no state change
	}

	prev := f.config.ModelProfiles.Enabled
	f.config.ModelProfiles.Enabled = enabled
	if err := config.Save(f.config, f.configPath); err != nil {
		f.config.ModelProfiles.Enabled = prev
		return fmt.Errorf("failed to persist model-profile config: %w", err)
	}
	f.applyModelProfilesChange()
	return nil
}

// modelProfileToDTO converts one catalog profile into the picker DTO.
func modelProfileToDTO(p config.ModelProfile) ModelProfileDTO {
	return ModelProfileDTO{
		ID:     p.ID,
		Name:   p.Name,
		Kind:   string(p.Kind),
		Values: modelProfileConfigToValues(p.Config),
	}
}

// modelProfileConfigToValues converts the 26-knob struct into the values DTO;
// AlwaysPresent is normalized to a non-nil slice so JSON yields [].
func modelProfileConfigToValues(c config.ModelProfileConfig) ModelProfileValues {
	return ModelProfileValues{
		EssentialTools: ModelProfilesEssentialToolsValues{
			Enabled:             c.EssentialTools.Enabled,
			AlwaysPresent:       nonNilStringSlice(c.EssentialTools.AlwaysPresent),
			CompactDescriptions: c.EssentialTools.CompactDescriptions,
			// The resolved knob: an absent YAML key (nil) reads as true, so
			// the UI shows the effective value and writes it back explicitly.
			WaitTools: c.EssentialTools.WaitToolsEnabled(),
		},
		SystemPrompt: ModelProfilesSystemPromptResp{
			Lite:              c.SystemPrompt.Lite,
			FewShot:           c.SystemPrompt.FewShot,
			ReasoningScaffold: c.SystemPrompt.ReasoningScaffold,
		},
		Sampling: ModelProfilesSamplingResp{
			Enabled:           c.Sampling.Enabled,
			Temperature:       c.Sampling.Temperature,
			TopP:              c.Sampling.TopP,
			TopK:              c.Sampling.TopK,
			RepetitionPenalty: c.Sampling.RepetitionPenalty,
			PresencePenalty:   c.Sampling.PresencePenalty,
			ReasoningEffort:   c.Sampling.ReasoningEffort,
		},
		LoopHardening: ModelProfilesLoopHardeningResp{
			Enabled:                      c.LoopHardening.Enabled,
			RepeatNudgeThreshold:         c.LoopHardening.RepeatNudgeThreshold,
			ParseErrorAbortThreshold:     c.LoopHardening.ParseErrorAbortThreshold,
			FruitlessNudgeThreshold:      c.LoopHardening.FruitlessNudgeThreshold,
			FruitlessAbortThreshold:      c.LoopHardening.FruitlessAbortThreshold,
			SameToolRepeatNudgeThreshold: c.LoopHardening.SameToolRepeatNudgeThreshold,
		},
		Context: ModelProfilesContextResp{
			Enabled: c.Context.Enabled,
			Compaction: ModelProfilesCompactionResp{
				KeepLast:       c.Context.Compaction.KeepLast,
				BlockSize:      c.Context.Compaction.BlockSize,
				TriggerPercent: c.Context.Compaction.TriggerPercent,
			},
			ToolOutputKeepLastN: c.Context.ToolOutputKeepLastN,
			OutputTokenReserve:  c.Context.OutputTokenReserve,
		},
	}
}

// modelProfilesBoolPtr builds the pointer-valued profile knobs the write path
// stores explicitly (essential_tools.wait_tools; nil means true at load).
func modelProfilesBoolPtr(v bool) *bool { return &v }

// modelProfilesValuesToProfileConfig converts the values DTO into the 26-knob
// struct for validation/persistence via config.NewModelProfile.
func modelProfilesValuesToProfileConfig(r ModelProfileValues) config.ModelProfileConfig {
	return config.ModelProfileConfig{
		EssentialTools: config.EssentialToolsConfig{
			Enabled:             r.EssentialTools.Enabled,
			AlwaysPresent:       r.EssentialTools.AlwaysPresent,
			CompactDescriptions: r.EssentialTools.CompactDescriptions,
			// Always stored explicitly: the DTO carries the resolved bool, so a
			// saved custom profile never depends on the nil-means-true default.
			// The DTO field is a plain bool — an absent JSON key decodes as
			// `false` — so this path REQUIRES the key (the shipped frontend
			// types and guards always send it); the nil⇒true rule protects the
			// YAML store path only (specs/domains/model-profiles.md).
			WaitTools: modelProfilesBoolPtr(r.EssentialTools.WaitTools),
		},
		SystemPrompt: config.SystemPromptConfig{
			Lite:              r.SystemPrompt.Lite,
			FewShot:           r.SystemPrompt.FewShot,
			ReasoningScaffold: r.SystemPrompt.ReasoningScaffold,
		},
		Sampling: config.ModelProfilesSamplingConfig{
			Enabled:           r.Sampling.Enabled,
			Temperature:       r.Sampling.Temperature,
			TopP:              r.Sampling.TopP,
			TopK:              r.Sampling.TopK,
			RepetitionPenalty: r.Sampling.RepetitionPenalty,
			PresencePenalty:   r.Sampling.PresencePenalty,
			ReasoningEffort:   r.Sampling.ReasoningEffort,
		},
		LoopHardening: config.LoopHardeningConfig{
			Enabled:                      r.LoopHardening.Enabled,
			RepeatNudgeThreshold:         r.LoopHardening.RepeatNudgeThreshold,
			ParseErrorAbortThreshold:     r.LoopHardening.ParseErrorAbortThreshold,
			FruitlessNudgeThreshold:      r.LoopHardening.FruitlessNudgeThreshold,
			FruitlessAbortThreshold:      r.LoopHardening.FruitlessAbortThreshold,
			SameToolRepeatNudgeThreshold: r.LoopHardening.SameToolRepeatNudgeThreshold,
		},
		Context: config.ModelProfilesContextConfig{
			Enabled: r.Context.Enabled,
			Compaction: config.ModelProfilesCompactionConfig{
				KeepLast:       r.Context.Compaction.KeepLast,
				BlockSize:      r.Context.Compaction.BlockSize,
				TriggerPercent: r.Context.Compaction.TriggerPercent,
			},
			ToolOutputKeepLastN: r.Context.ToolOutputKeepLastN,
			OutputTokenReserve:  r.Context.OutputTokenReserve,
		},
	}
}

// GetLogLevel returns the current log level.
func (f *FrontendAPI) GetLogLevel() string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	return f.logLevel
}

// SetLogLevel sets the log level dynamically.
func (f *FrontendAPI) SetLogLevel(level string) error {
	f.seedAcquire()
	f.configMu.Lock()
	defer f.configMu.Unlock()

	level = strings.ToUpper(level)
	switch level {
	case "DEBUG", "INFO", "WARN", "ERROR":
		f.logLevel = level
		// Nil-checked like the sibling call sites: a shell app can have f.app
		// non-nil with no manager yet; a bare dereference would panic the RPC.
		if f.app != nil {
			if m := f.app.Manager(); m != nil {
				m.SetLogLevel(level)
			}
		}
		if f.config != nil {
			f.config.LogLevel = level
		}
		if err := f.persistConfig(); err != nil {
			f.log().Warn("failed to persist log level change", "error", err)
		}
		return nil
	default:
		return fmt.Errorf("invalid log level: %s", level)
	}
}

// GetNotificationBannerTimeout returns how long an OS notification banner
// stays on screen, in seconds: -1 (daemon default), 0 (never expire) or an
// explicit lifetime. Fail-safe: an unloaded config answers -1, never the Go
// zero value (which would silently mean "banners never go away"). See
// specs/domains/frontend/system-notifications.md.
func (f *FrontendAPI) GetNotificationBannerTimeout() int {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil || f.config.Notifications.BannerTimeoutSeconds == nil {
		return config.NotificationBannerTimeoutDaemonDefault
	}
	return *f.config.Notifications.BannerTimeoutSeconds
}

// SetNotificationBannerTimeout persists the banner lifetime (see
// GetNotificationBannerTimeout for the accepted values).
func (f *FrontendAPI) SetNotificationBannerTimeout(seconds int) error {
	if seconds < config.NotificationBannerTimeoutDaemonDefault ||
		seconds > config.NotificationBannerTimeoutMaxSeconds {
		return fmt.Errorf("invalid notification banner timeout: %d seconds "+
			"(want -1 for the daemon default, 0 for never, or 1..%d)",
			seconds, config.NotificationBannerTimeoutMaxSeconds)
	}

	f.configMu.Lock()
	defer f.configMu.Unlock()
	if f.config == nil {
		return errors.New("configuration is not loaded")
	}
	f.config.Notifications.BannerTimeoutSeconds = &seconds
	if err := f.persistConfig(); err != nil {
		return fmt.Errorf("persist notification banner timeout: %w", err)
	}
	return nil
}

// ListProviderModels returns a provider's model listing — deduplicated names
// plus, for OpenAI-compatible endpoints, the detector-chain metadata parsed
// from the same raw listing entries (specs/domains/llm-providers.md,
// "Detector chain"). Metadata is re-keyed from the builder's lowercased ids
// to the exact names in Models so the UI can look entries up directly; models
// without a detector match are simply absent from the map. Draft credentials
// on req are merged into a throwaway BuilderConfig copy so the settings UI
// can list models for a not-yet-persisted provider. See
// specs/contracts/desktop-frontend.md.
func (f *FrontendAPI) ListProviderModels(req ListProviderModelsRequest) (ProviderModelsResponse, error) {
	if req.Provider == "" {
		return ProviderModelsResponse{}, errors.New("provider is required")
	}

	f.configMu.RLock()
	if f.config == nil {
		f.configMu.RUnlock()
		return ProviderModelsResponse{}, errors.New("config not initialized")
	}
	b := f.builder()
	if b == nil {
		f.configMu.RUnlock()
		return ProviderModelsResponse{}, errors.New("application not initialized")
	}
	cfg := f.toBuilderConfigLocked()
	f.configMu.RUnlock()

	if err := applyListProviderModelsOverrides(cfg, req); err != nil {
		return ProviderModelsResponse{}, err
	}
	listing, err := b.ListProviderModels(context.Background(), req.Provider, cfg)
	if err != nil {
		return ProviderModelsResponse{}, err
	}
	resp := ProviderModelsResponse{Models: listing.Models}
	if len(listing.Metadata) > 0 || len(listing.ProtocolHints) > 0 {
		resp.Metadata = make(map[string]ModelMetadataInfo, len(listing.Metadata)+len(listing.ProtocolHints))
		for _, name := range listing.Models {
			meta, detected := listing.Metadata[strings.ToLower(name)]
			protocol, hinted := listing.ProtocolHints[name]
			if !detected && !hinted {
				continue
			}
			info := ModelMetadataInfo{
				ContextWindow: meta.ContextWindow,
				OutputLimit:   meta.OutputLimit,
				Protocol:      string(protocol),
			}
			if meta.Capabilities != nil {
				caps := *meta.Capabilities
				info.Capabilities = &caps
			}
			resp.Metadata[name] = info
		}
	}
	return resp, nil
}

// GetProviderTLSCertificate dials the provider's endpoint and returns the
// SPKI fingerprint it currently presents — handshake only, no HTTP, no API
// key, verification deliberately skipped (the fingerprint IS the payload) —
// unconditional with respect to any configured pin. The draft base_url and
// draft proxy_url win over the persisted ones (${VAR} expanded like every
// dial path). The probe follows the EFFECTIVE dial path (ADR-180): a
// provider proxy_url — draft first, then persisted — carries a CONNECT
// tunnel strictly (no bypass list); otherwise the global proxy carries the
// tunnel unless the host is bypassed, in which case — and whenever no proxy
// is effective — the probe dials directly as before, so the fingerprint it
// returns is exactly what a saved pin will be verified against. The raw
// per-provider value — draft or persisted — passes the same
// ValidateProviderProxyURL gate the save boundary enforces, so the probe
// never blesses a URL a save would reject; ${VAR} references pass the gate
// and expand here like on the dial path. Snapshotted
// under configMu.RLock, released before the handshake. See
// specs/decisions/054-per-provider-tls-pinning.md and
// specs/decisions/180-per-provider-proxy.md.
func (f *FrontendAPI) GetProviderTLSCertificate(req GetProviderTLSCertificateRequest) (TLSCertificateResponse, error) {
	if req.Provider == "" {
		return TLSCertificateResponse{}, errors.New("provider is required")
	}

	f.configMu.RLock()
	var bypass proxy.BypassMatcher
	var tlsCertDir, globalProxyURL, persistedBaseURL, persistedProxyURL string
	if f.config != nil {
		bypass = proxy.NewBypassMatcher(f.config.Proxy.BypassList)
		// Expanded at use time like every other env-referenced dial-path
		// input (the persisted value stays raw) — the proxied leg trusts the
		// pool this dir defines, so "${CERTS}" must resolve before
		// probeProxyCAPool loads it.
		tlsCertDir = config.ExpandEnvVars(f.config.Proxy.TLSCertDir)
		// The global posture mirrors proxy.BuildTransport: enabled AND a URL
		// must both be set; an enabled-but-empty proxy dials directly.
		if f.config.Proxy.Enabled {
			// Expanded like every dial-path input: the probe must parse the
			// same URL the runtime client dials, credentials included.
			globalProxyURL = config.ExpandEnvVars(f.config.Proxy.URL)
		}
		// The canonical provider list carries the raw (env-var) URLs; the
		// expander resolves them below.
		for _, p := range f.config.LLM.GetAllProviderConfigs() {
			if p.Name == req.Provider {
				persistedBaseURL = p.BaseURL
				persistedProxyURL = p.ProxyURL
				break
			}
		}
	}
	f.configMu.RUnlock()
	// No lock is held from here on — the handshake below is a network call.

	raw := req.BaseURL
	if raw == "" {
		raw = persistedBaseURL
	}
	if raw == "" {
		return TLSCertificateResponse{}, fmt.Errorf("provider %q has no base URL configured", req.Provider)
	}
	// ${VAR} expansion — every dial path's treatment; a persisted
	// "${LLM_BASE_URL}" would otherwise fail url.Parse inside the probe.
	raw = config.ExpandEnvVars(raw)

	// Effective proxy (ADR-180): the provider's own proxy_url — the draft
	// wins over the persisted one — routes the probe strictly (no bypass
	// list); without one the global posture applies, bypass-aware. The
	// draft rides the same pointer sentinel the listing request uses: nil
	// = persisted (the default), non-nil verbatim — an explicit "" means
	// the operator cleared the field, so the probe must not resurrect the
	// persisted URL.
	providerProxy := persistedProxyURL
	if req.ProxyURL != nil {
		providerProxy = *req.ProxyURL
	}
	// The probe proves the dial path a save would persist, so the raw
	// per-provider value — draft or persisted — passes the same
	// ValidateProviderProxyURL gate the save boundary enforces: a scheme-less
	// spelling fails the probe with the save's exact error instead of
	// blessing a URL no save could accept (ADR-180 decision 4). ${VAR}
	// references pass the gate and expand below, like on the dial path. No
	// TrimSpace: the save gate judges the raw spelling, so the probe must
	// too — a whitespace-padded draft is rejected here exactly as the save
	// would reject it.
	if providerProxy != "" {
		if err := config.ValidateProviderProxyURL(req.Provider, providerProxy); err != nil {
			return TLSCertificateResponse{}, err
		}
	}
	effectiveProxy := config.ExpandEnvVars(providerProxy)
	if effectiveProxy == "" && globalProxyURL != "" &&
		!bypass.Matches(llmtls.TargetHost(raw)) {
		// The bypass decision must use the same URL the probe will dial —
		// the draft wins over the persisted base_url, like every dial path.
		effectiveProxy = globalProxyURL
	}

	var (
		fp  string
		err error
	)
	if effectiveProxy != "" {
		fp, err = probeTLSCertificateThroughProxy(context.Background(), raw,
			proxy.Config{Enabled: true, URL: effectiveProxy, TLSCertDir: tlsCertDir}, f.log())
	} else {
		fp, err = llmtls.FetchFingerprint(context.Background(), raw, f.log())
	}
	if err != nil {
		return TLSCertificateResponse{}, fmt.Errorf("fetching certificate fingerprint from %q: %w", raw, err)
	}
	return TLSCertificateResponse{Fingerprint: fp}, nil
}

// resolveTLSFingerprint applies the pointer sentinel for the per-provider
// TLS pin (ADR-054): nil keeps the persisted pin (a debounced partial save
// must not silently clear it); non-nil applies verbatim (explicit "" clears).
// See specs/contracts/desktop-frontend.md.
func resolveTLSFingerprint(requested *string, persisted string, providerExists bool) string {
	if requested != nil {
		return *requested
	}
	if providerExists {
		return persisted
	}
	return ""
}

// resolveProxyURL applies the pointer sentinel for the per-provider proxy
// override (ADR-180): nil keeps the persisted URL (a debounced partial save
// must not silently clear it). A non-nil value equal to the MASK GetConfig
// served for this entry keeps the persisted URL too — the frontend
// round-trips the displayed form when only another field is edited, and
// storing it would corrupt the credentials into "***". The comparison is
// against the mask of THIS entry's persisted value: MaskURL("") is "", so an
// explicit "" still clears (returning the provider to the global proxy
// posture), exactly like UpdateProxySettings. Any other non-nil value
// applies verbatim; the applied value's shape is gated by
// config.ValidateProviderProxyURL before commit. A FRESH provider name has
// nothing to keep, so a masked spelling arriving under one flows through
// verbatim (the UI must re-collect the password on rename — same contract
// as the round-tripped display URL the global proxy field documents).
// See specs/contracts/desktop-frontend.md.
func resolveProxyURL(requested *string, persisted string, providerExists bool) string {
	if requested != nil {
		if providerExists && *requested == proxy.MaskURL(persisted) {
			return persisted
		}
		return *requested
	}
	if providerExists {
		return persisted
	}
	return ""
}

// resolveModels applies the pointer sentinel for the per-provider models
// list: nil keeps the persisted list (a debounced partial save must not
// silently drop it — validate() resolves default_model against these
// lists, so a dropped list fails the whole save with an unrelated pin
// error); non-nil REPLACES it — an explicit [] clears the list. Same
// contract as resolveTLSFingerprint.
func resolveModels(requested *[]string, persisted []string, providerExists bool) []string {
	if requested != nil {
		return *requested
	}
	if providerExists {
		return persisted
	}
	return nil
}

// resolveAutoRetrySeconds applies the pointer sentinel for the per-provider
// auto-retry interval (ADR-065): nil keeps the persisted value; non-nil
// applies verbatim (explicit 0 disables). See specs/domains/llm-providers.md.
func resolveAutoRetrySeconds(requested *int, persisted int, providerExists bool) int {
	if requested != nil {
		return *requested
	}
	if providerExists {
		return persisted
	}
	return 0
}

// resolveTimeoutClass applies the pointer sentinel for the per-provider
// timeout_class override (ADR-071 D3): nil keeps the persisted value; non-nil
// applies verbatim (explicit "" = infer). See
// specs/decisions/071-adaptive-llm-request-budgets.md.
func resolveTimeoutClass(requested *string, persisted string, providerExists bool) string {
	if requested != nil {
		return *requested
	}
	if providerExists {
		return persisted
	}
	return ""
}

// resolveTypedAPIKey applies the masked-key keep rule to one typed instance
// entry: a masked wire key keeps the key stored under the SAME name (the
// debounced full-form save sends the mask for every configured provider —
// under a new name there is nothing to keep, and the placeholder itself is
// never persisted, so a renamed instance asks the UI for its key again);
// an empty wire key on an existing entry keeps the persisted key. Anything
// else applies verbatim.
func resolveTypedAPIKey(requested, persisted string, exists bool) string {
	switch {
	case requested == maskedAPIKey:
		if exists {
			return persisted
		}
		return ""
	case requested == "" && exists:
		return persisted
	default:
		return requested
	}
}

// checkAuthEnum validates one auth knob a request applies EXPLICITLY
// (non-nil AuthMode/AuthRegion pointer): the closed sets with no
// empty-string escape hatch — an absent mode reads as api_key at load, but
// a wire-sent empty value is a draft bug, not a default. Shared wording
// with the candidate-wide backstop pass in UpdateLLMConfig.
func checkAuthEnum(section, name, field, value string) error {
	var allowed []string
	switch {
	case section == "chatgpt" && field == "auth_mode":
		allowed = []string{config.ChatGPTAuthModeAPIKey, config.ChatGPTAuthModeOAuth}
	case section == "kimi" && field == "auth_mode":
		allowed = []string{config.KimiAuthModeAPIKey, config.KimiAuthModeOAuth}
	case section == "kimi" && field == "auth_region":
		allowed = []string{config.KimiRegionGlobal, config.KimiRegionMainlandCN}
	default:
		return fmt.Errorf("unknown auth field %q on %s instance %q", field, section, name)
	}
	for _, v := range allowed {
		if value == v {
			return nil
		}
	}
	return fmt.Errorf("%s instance %q %s %q is not valid; must be one of: %s",
		section, name, field, value, strings.Join(allowed, ", "))
}

// applyListProviderModelsOverrides merges draft credentials from the settings
// UI into cfg so ListProviderModels can resolve providers that exist only in
// the frontend draft (not yet written to config.yaml). cfg must be a
// throwaway ToBuilderConfig result — this mutates its ProviderConfigs map.
// See specs/contracts/desktop-frontend.md, specs/domains/llm-providers.md.
func applyListProviderModelsOverrides(cfg *core.BuilderConfig, req ListProviderModelsRequest) error {
	existing, exists := cfg.LLM.ProviderConfigs[req.Provider]

	apiKey := req.APIKey
	if (apiKey == "" || apiKey == maskedAPIKey) && exists {
		apiKey = existing.APIKey
	}

	baseURL := req.BaseURL
	if baseURL == "" && exists {
		baseURL = existing.BaseURL
	}

	providerType := req.Type
	switch providerType {
	case "openai", "anthropic":
		// explicit draft transport
	case "":
		if exists {
			providerType = existing.ProviderType
		} else {
			// Unsaved compatible providers default to OpenAI Chat Completions.
			providerType = "openai"
		}
	default:
		return fmt.Errorf("unsupported provider type %q", providerType)
	}

	// Draft TLS pin (ADR-054): nil falls back to the saved value so a partial
	// draft (only credentials edited) does not silently drop the pin; a
	// non-nil value applies verbatim, so an explicit draft "" wins.
	tlsFingerprint := resolveTLSFingerprint(req.TLSFingerprint, existing.TLSFingerprint, exists)

	// Draft proxy override (ADR-180): the same sentinel shape — nil keeps
	// the saved value (possibly empty = the global posture), non-nil applies
	// verbatim so the listing dials the path the form shows.
	proxyURL := resolveProxyURL(req.ProxyURL, existing.ProxyURL, exists)

	if !exists && baseURL == "" {
		// Frontend contract: typed instances leave the request type empty
		// (the transport is derived from the addressed instance) while
		// compatible drafts always send the explicit transport — so an
		// unknown provider with no type is an unsaved TYPED instance, which
		// has no base URL to set. Point at saving instead; the base-URL
		// advice only fits a named compatible provider.
		if req.Type == "" {
			return fmt.Errorf("unknown provider: %s (save the provider before fetching models)", req.Provider)
		}
		// Fixed providers are always present in ToBuilderConfig; reaching here
		// with an explicit transport means a named compatible provider that
		// has not been saved yet.
		return fmt.Errorf("unknown provider: %s (set a base URL to fetch models before saving)", req.Provider)
	}

	cfg.LLM.ProviderConfigs[req.Provider] = core.BuilderProviderConfig{
		ProviderType:       providerType,
		APIKey:             apiKey,
		BaseURL:            baseURL,
		Models:             existing.Models,
		TLSFingerprint:     tlsFingerprint,
		ProxyURL:           proxyURL,
		OutputTokenReserve: existing.OutputTokenReserve,
	}
	return nil
}

// validTokenizerTypes enumerates the TokenizerType values the Configure dialog
// may select (mirrors llm.NewTokenCounter; enumerated explicitly because the
// dialog offers a fixed, curated list). Keep in sync with NewTokenCounter.
var validTokenizerTypes = map[string]struct{}{
	"approximate":          {},
	"tiktoken/o200k_base":  {},
	"tiktoken/cl100k_base": {},
	"anthropic-api":        {},
}

// validFamilies enumerates the ModelFamily values the dialog may select,
// built from the llm.Family* constants (stays in sync with DetectFamily).
var validFamilies = map[string]struct{}{
	string(llm.FamilyAnthropic):      {},
	string(llm.FamilyOpenAIFlagship): {},
	string(llm.FamilyOpenAIStandard): {},
	string(llm.FamilyGoogle):         {},
	string(llm.FamilyMistral):        {},
	string(llm.FamilyDeepSeek):       {},
	string(llm.FamilyOpenAICodex):    {},
	string(llm.FamilyQwen):           {},
	string(llm.FamilyGLM):            {},
	string(llm.FamilyKimi):           {},
	string(llm.FamilyDefault):        {},
}

// validProtocols enumerates the APIProtocol values the dialog may select,
// built from the llm.Protocol* constants (stays in sync with DetectProtocol).
var validProtocols = map[string]struct{}{
	string(llm.ProtocolChatCompletions): {},
	string(llm.ProtocolResponses):       {},
	string(llm.ProtocolAnthropic):       {},
	string(llm.ProtocolGoogle):          {},
}

// GetModelConfig returns a single model's configurable parameters — the
// currently-effective values (override when set, otherwise the built-in
// default) and the factory defaults — for the Configure dialog's pre-fill.
// An override field of 0/""/nil means "inherit"; llm.ResolveBuiltInModel
// resolves network-free and always fills Family/Protocol.
func (f *FrontendAPI) GetModelConfig(model string) (ModelConfigResponse, error) {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return ModelConfigResponse{}, errors.New("config not initialized")
	}

	defMeta, _ := llm.ResolveBuiltInModel(model)

	// ResolveBuiltInModel always resolves non-nil capabilities today; guard
	// so a future nil-returning path degrades to all-false instead of panicking.
	defCaps := llm.ModelCapabilities{}
	if defMeta.Capabilities != nil {
		defCaps = *defMeta.Capabilities
	}

	resp := ModelConfigResponse{
		Model:                model,
		ContextWindow:        defMeta.ContextWindow,
		OutputLimit:          defMeta.OutputLimit,
		TokenizerType:        defMeta.TokenizerType,
		Family:               defMeta.Family,
		Protocol:             string(defMeta.Protocol),
		Capabilities:         defCaps,
		DefaultContextWindow: defMeta.ContextWindow,
		DefaultOutputLimit:   defMeta.OutputLimit,
		DefaultTokenizerType: defMeta.TokenizerType,
		DefaultFamily:        defMeta.Family,
		DefaultProtocol:      string(defMeta.Protocol),
		DefaultCapabilities:  defCaps,
	}

	if override, ok := f.config.LLM.Models[model]; ok {
		resp.HasOverride = true
		if override.ContextWindow > 0 {
			resp.ContextWindow = override.ContextWindow
		}
		if override.OutputLimit > 0 {
			resp.OutputLimit = override.OutputLimit
		}
		if override.TokenizerType != "" {
			resp.TokenizerType = override.TokenizerType
		}
		if override.Family != "" {
			resp.Family = override.Family
		}
		if override.Protocol != "" {
			resp.Protocol = override.Protocol
			resp.HasProtocolOverride = true
		}
		if override.Capabilities != nil {
			resp.Capabilities = *override.Capabilities
		}
	}

	return resp, nil
}

// GetBuiltinModelNames returns the sorted model names of the fl1nt/llm built-in
// model registry (llm.BuiltInModelNames with the empty tokenizer filter = all
// entries). Pure in-memory catalog data: no config access, no network — the
// receiver is not consulted at all, so the call is safe before the config
// loads or the ModelRegistry initializes. The web transport resolves the
// method via reflection (MethodByName), so no extra registration is needed.
func (f *FrontendAPI) GetBuiltinModelNames() []string {
	// BuiltInModelNames already returns a fresh, sorted (sort.Strings) slice
	// of registry keys — no copy or re-sort here.
	return llm.BuiltInModelNames("")
}

// SetModelConfig persists per-model overrides and rebuilds the router.
// See specs/domains/llm-providers.md for the Configure dialog's save contract.
func (f *FrontendAPI) SetModelConfig(model string, req ModelConfigRequest) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}

	// ContextWindow/OutputLimit must be positive: the Input's min={1} is
	// advisory only, and a negative would persist as nonsensical state.
	if req.ContextWindow < 1 || req.OutputLimit < 1 {
		return fmt.Errorf("context window and output limit must be positive integers, got %d/%d",
			req.ContextWindow, req.OutputLimit)
	}

	// The same ceiling config.validate enforces at load; Save does not run
	// validate, so an out-of-range window would surface only at the next
	// launch — whose failed validation discards the whole config.
	if req.ContextWindow > config.MaxModelContextWindow {
		return fmt.Errorf("context window %d is not valid; must be within 1-%d tokens",
			req.ContextWindow, config.MaxModelContextWindow)
	}

	// TokenizerType/Family/Protocol are selected from fixed dropdown lists; the
	// backend is the enforcement boundary. Empty is allowed (means "inherit").
	if req.TokenizerType != "" {
		if _, ok := validTokenizerTypes[req.TokenizerType]; !ok {
			return fmt.Errorf("invalid tokenizer type %q", req.TokenizerType)
		}
	}
	if req.Family != "" {
		if _, ok := validFamilies[req.Family]; !ok {
			return fmt.Errorf("invalid family %q", req.Family)
		}
	}
	if req.Protocol != "" {
		if _, ok := validProtocols[req.Protocol]; !ok {
			return fmt.Errorf("invalid protocol %q", req.Protocol)
		}
	}

	defMeta, _ := llm.ResolveBuiltInModel(model)
	defCaps := llm.ModelCapabilities{}
	if defMeta.Capabilities != nil {
		defCaps = *defMeta.Capabilities
	}

	// Protocol already carries its own inherit sentinel; equality is not inheritance.
	var newCW, newOL int
	var newTok, newFam string
	var newCaps *llm.ModelCapabilities

	if req.ContextWindow != defMeta.ContextWindow {
		newCW = req.ContextWindow
	}
	if req.OutputLimit != defMeta.OutputLimit {
		newOL = req.OutputLimit
	}
	if req.TokenizerType != defMeta.TokenizerType {
		newTok = req.TokenizerType
	}
	if req.Family != defMeta.Family {
		newFam = req.Family
	}
	if req.Capabilities != nil && *req.Capabilities != defCaps {
		newCaps = req.Capabilities
	}

	candidate := f.config.LLM
	candidate.Models = maps.Clone(candidate.Models)
	if candidate.Models == nil {
		candidate.Models = make(map[string]config.ModelOverride)
	}

	// The dialog has no editor for request_timeout (ADR-071) — a hand-edited
	// key the rebuilt entry must carry through untouched, or an all-defaults
	// save would delete the whole entry.
	existing := candidate.Models[model]

	if newCW == 0 && newOL == 0 && newTok == "" && newFam == "" && req.Protocol == "" && newCaps == nil && existing.RequestTimeout == 0 {
		delete(candidate.Models, model)
	} else {
		candidate.Models[model] = config.ModelOverride{
			ContextWindow:  newCW,
			OutputLimit:    newOL,
			TokenizerType:  newTok,
			Family:         newFam,
			Protocol:       req.Protocol,
			Capabilities:   newCaps,
			RequestTimeout: existing.RequestTimeout,
		}
	}

	if err := candidate.ValidateOpenCodeGoModelIDs(); err != nil {
		return fmt.Errorf("invalid model configuration: %w", err)
	}
	f.config.LLM.Models = candidate.Models
	if err := f.persistConfig(); err != nil {
		return fmt.Errorf("failed to persist model config: %w", err)
	}

	// This save heals no persistent condition — the model-override section
	// is untouched by shadowing, web-access and MCP-timeout state — so the
	// load-warning channel is REBUILT from the live config, not wiped: a
	// wholesale nil would silently hide active warnings (an exposure
	// warning is security-relevant) until the next restart.
	f.rebuildLoadWarningsLocked()

	// Rebuild the LLM router so the new override takes effect for new sessions.
	if b := f.builder(); b != nil {
		bcfg := f.toBuilderConfigLocked()
		if err := b.RebuildRouter(bcfg); err != nil {
			f.log().Warn("failed to rebuild LLM router after model config update", "error", err)
		}
	}

	return nil
}

// persistConfig saves the in-memory config to disk — the funnel every
// successful config mutation goes through, and the single point announcing
// config changes (see emitConfigUpdated, specs/contracts/event-catalog.md).
func (f *FrontendAPI) persistConfig() error {
	if f.configPath == "" || f.config == nil {
		return errors.New("config path or config not set")
	}
	err := config.Save(f.config, f.configPath)
	// Announce even when the disk write failed: the in-memory config GetConfig
	// serves has already changed (specs/contracts/event-catalog.md).
	f.emitConfigUpdated()
	return err
}

// rebuildLoadWarningsLocked recomputes the configLoadErrors channel from the
// live config after a successful save. The channel carries exactly the
// persistent-condition warnings — conditions a settings save does NOT heal:
// a compatible record shadowed by a typed instance (the hidden record stays
// in the config), a service-models pin targeting such a shadowed provider
// (kept, still resolves), a default_model pin targeting such a shadowed
// provider and still resolving (kept — silently re-aimed at the typed
// instance, same attention-needed advisory), a non-loopback web-access bind
// (stays enabled with the exposure warning) and an invalid MCP timeout
// duration (deliberately left untouched; the builder adapter resolves it).
// One-time migration and normalization warnings legitimately drop for the
// full-config saves: the save persisted their rewritten values; the
// profile-store-only tails normalize in memory (the next full save heals
// the disk), so their drop is at worst temporary. Callers must hold
// configMu for writing.
func (f *FrontendAPI) rebuildLoadWarningsLocked() {
	rebuilt := config.ProviderShadowingWarnings(&f.config.LLM)
	rebuilt = append(rebuilt, config.ServiceModelsShadowPinWarnings(&f.config.LLM)...)
	rebuilt = append(rebuilt, config.DefaultModelShadowPinWarnings(&f.config.LLM)...)
	rebuilt = append(rebuilt, config.WebAccessLoadWarnings(f.config.WebAccess, f.config.Experimental.Enabled)...)
	rebuilt = append(rebuilt, config.MCPTimeoutWarnings(f.config)...)
	f.configLoadErrors = rebuilt
}

// emitConfigUpdated notifies the frontend of a config mutation. Dispatched on
// a fresh goroutine: persistConfig runs under its caller's configMu and
// emitEvent is a synchronous Wails dispatch that must never run under it.
// Nil-guarded: most tests exercise persistConfig without wiring emitEvent.
// See specs/contracts/event-catalog.md.
func (f *FrontendAPI) emitConfigUpdated() {
	f.seedAcquire()
	if f.emitEvent == nil {
		return
	}
	go f.emitEvent(EventConfigUpdated)
}

// maskAPIKey returns a masked representation of an API key for display.
func maskAPIKey(key string) string {
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "${") && strings.HasSuffix(key, "}") {
		return key
	}
	return maskedAPIKey
}

// nonNilStringSlice returns an empty slice if the input is nil,
// ensuring JSON serialization produces [] instead of null.
func nonNilStringSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

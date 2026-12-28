package backend

import (
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
)

// setKimiConfig replaces the fixture's kimi section with a single instance
// named "kimi".
func setKimiConfig(cfg *config.Config, inst config.KimiConfig) {
	cfg.LLM.Kimi = map[string]config.KimiConfig{"kimi": inst}
}

func TestToBuilderConfigKimiAuthModes(t *testing.T) {
	cfg := subscriptionAuthFixture()
	setKimiConfig(cfg, config.KimiConfig{APIKey: "moonshot-key", Models: []string{"kimi-k3"}})

	for _, mode := range []string{"", config.KimiAuthModeAPIKey} {
		inst := cfg.LLM.Kimi["kimi"]
		inst.Auth.Mode = mode
		cfg.LLM.Kimi["kimi"] = inst
		got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs["kimi"]
		if got.SubscriptionAuth || got.BaseURL != config.KimiAPIKeyBaseURL || got.APIKey != "moonshot-key" || got.ProviderType != "openai" {
			t.Errorf("api_key mode %q entry = %+v", mode, got)
		}
	}

	inst := cfg.LLM.Kimi["kimi"]
	inst.Auth.Mode = config.KimiAuthModeOAuth
	inst.Models = []string{"k3"}
	cfg.LLM.Kimi["kimi"] = inst
	got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs["kimi"]
	if !got.SubscriptionAuth || got.BaseURL != providerauth.Kimi().APIBaseURL {
		t.Errorf("oauth entry = %+v, want marker and pinned endpoint", got)
	}
	if got.APIKey != "moonshot-key" {
		t.Errorf("static key = %q, want retained but overridden on wire", got.APIKey)
	}
	if sibling := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs["chatgpt"]; sibling.SubscriptionAuth {
		t.Error("Kimi oauth mode marked ChatGPT as subscription auth")
	}
}

// TestToBuilderConfig_KimiInstancesMixedModes is the multi-instance AC: an
// api_key instance carries KimiAPIKeyBaseURL and no marker, an oauth
// instance carries the regional coding endpoint and the marker, and both
// coexist under their own names at the same time.
func TestToBuilderConfig_KimiInstancesMixedModes(t *testing.T) {
	cfg := subscriptionAuthFixture()
	cfg.LLM.Kimi = map[string]config.KimiConfig{
		"kimi-platform": {
			APIKey: "moonshot-key", Models: []string{"kimi-k3"},
			Auth: config.KimiAuthConfig{Mode: config.KimiAuthModeAPIKey},
		},
		"kimi-coding": {
			APIKey: "sub-key", Models: []string{"k3"},
			Auth: config.KimiAuthConfig{Mode: config.KimiAuthModeOAuth},
		},
	}

	got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs

	if entry := got["kimi-platform"]; entry.SubscriptionAuth || entry.BaseURL != config.KimiAPIKeyBaseURL || entry.APIKey != "moonshot-key" {
		t.Errorf("api_key instance entry = %+v, want no marker and the platform endpoint", entry)
	}
	if entry := got["kimi-coding"]; !entry.SubscriptionAuth || entry.BaseURL != providerauth.Kimi().APIBaseURL {
		t.Errorf("oauth instance entry = %+v, want the marker and the regional coding endpoint", entry)
	}
}

// TestKimiTypedInstanceOwnsNameOverCompatible pins the upgraded
// pre-issue-coexistence shape: a user who had a legacy compatible "kimi"
// record before the typed section existed keeps that record in the YAML,
// but the typed instance now owns the name — the compatible entry is
// shadowed out of the enumeration, so exactly one kimi entry (the typed
// one) reaches the builder.
func TestKimiTypedInstanceOwnsNameOverCompatible(t *testing.T) {
	tests := []struct {
		name      string
		openAI    bool
		anthropic bool
	}{
		{name: "openai", openAI: true},
		{name: "anthropic", anthropic: true},
		{name: "both", openAI: true, anthropic: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := subscriptionAuthFixture()
			setKimiConfig(cfg, config.KimiConfig{
				APIKey: "fixed-key", Models: []string{"fixed-model"},
				Auth: config.KimiAuthConfig{Mode: config.KimiAuthModeOAuth},
			})
			cfg.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{}
			cfg.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{}
			if tt.openAI {
				cfg.LLM.OpenAICompatible["kimi"] = config.OpenAICompatibleConfig{
					BaseURL: "https://openai.legacy.test/v1", APIKey: "legacy-openai-key", Models: []string{"legacy-openai-model"},
				}
			}
			if tt.anthropic {
				cfg.LLM.AnthropicCompatible["kimi"] = config.AnthropicCompatibleConfig{
					BaseURL: "https://anthropic.legacy.test", APIKey: "legacy-anthropic-key", Models: []string{"legacy-anthropic-model"},
				}
			}

			// The compatible records stay persisted in their sections —
			// shadowing hides them from the enumeration, not from the YAML.
			if tt.openAI {
				if _, ok := cfg.LLM.OpenAICompatible["kimi"]; !ok {
					t.Fatal("openai_compatible kimi record vanished from its section")
				}
			}
			if tt.anthropic {
				if _, ok := cfg.LLM.AnthropicCompatible["kimi"]; !ok {
					t.Fatal("anthropic_compatible kimi record vanished from its section")
				}
			}

			var kimiEntries []config.ProviderWithModels
			for _, provider := range cfg.LLM.GetAllProviderConfigs() {
				if provider.Name != "kimi" {
					continue
				}
				kimiEntries = append(kimiEntries, provider)
				if provider.APIKey == "legacy-openai-key" || provider.APIKey == "legacy-anthropic-key" ||
					provider.BaseURL == "https://openai.legacy.test/v1" || provider.BaseURL == "https://anthropic.legacy.test" {
					t.Errorf("shadowed compatible kimi record reached the enumeration: %+v", provider)
				}
			}
			if len(kimiEntries) != 1 {
				t.Fatalf("kimi entries = %d, want exactly the typed instance: %+v", len(kimiEntries), kimiEntries)
			}
			if kimiEntries[0].ProviderType != "openai" || kimiEntries[0].APIKey != "fixed-key" {
				t.Errorf("typed kimi entry = %+v, want the typed instance's mapping", kimiEntries[0])
			}

			got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs["kimi"]
			if !got.SubscriptionAuth || got.APIKey != "fixed-key" || got.BaseURL != providerauth.Kimi().APIBaseURL {
				t.Errorf("adapter kimi entry = %+v, want the typed oauth instance mapping", got)
			}
			for _, model := range got.Models {
				if model == "legacy-openai-model" || model == "legacy-anthropic-model" {
					t.Errorf("shadowed compatible model leaked into the entry: %+v", got.Models)
				}
			}
		})
	}
}

func TestToBuilderConfigKimiRegions(t *testing.T) {
	for _, tc := range []struct {
		region  string
		baseURL string
	}{
		{region: config.KimiRegionGlobal, baseURL: "https://api.kimi.ai/coding/v1"},
		{region: config.KimiRegionMainlandCN, baseURL: "https://api.kimi.com/coding/v1"},
	} {
		t.Run(tc.region, func(t *testing.T) {
			cfg := subscriptionAuthFixture()
			setKimiConfig(cfg, config.KimiConfig{
				APIKey: "moonshot-key", Models: []string{"k3"},
				Auth: config.KimiAuthConfig{Mode: config.KimiAuthModeOAuth, Region: tc.region},
			})
			got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ProviderConfigs["kimi"]
			if !got.SubscriptionAuth || got.BaseURL != tc.baseURL {
				t.Errorf("OAuth region entry = %+v, want base URL %q", got, tc.baseURL)
			}
		})
	}
}

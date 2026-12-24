package backend

import (
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
)

// subscriptionAuthFixture builds a config whose chatgpt instance owns the
// default model, so ToBuilderConfig always produces a chatgpt entry.
func subscriptionAuthFixture() *config.Config {
	return &config.Config{LLM: config.LLMConfig{
		DefaultModel: "chatgpt/gpt-4o",
		ChatGPT: map[string]config.ChatGPTConfig{
			"chatgpt": {APIKey: "sk-static", Models: []string{"gpt-4o"}},
		},
		Anthropic: map[string]config.AnthropicConfig{
			"anthropic": {APIKey: "ak", Models: []string{"claude-sonnet-4-20250514"}},
		},
	}}
}

// setChatGPTMode rewrites the auth mode of the fixture's chatgpt instance
// in place (a map element's fields are not directly assignable).
func setChatGPTMode(cfg *config.Config, mode string) {
	inst := cfg.LLM.ChatGPT["chatgpt"]
	inst.Auth.Mode = mode
	cfg.LLM.ChatGPT["chatgpt"] = inst
}

// TestToBuilderConfig_APIKeyModeIsUnchanged is the AC: with the mode at its
// default (or explicitly api_key, or the empty bypassed-defaults reading) the
// chatgpt entry maps exactly as it did before the mode existed — no
// SubscriptionAuth marker, no BaseURL, the static key carried verbatim.
func TestToBuilderConfig_APIKeyModeIsUnchanged(t *testing.T) {
	cases := []struct {
		name    string
		setMode bool
		mode    string
	}{
		{name: "bypassed-empty"},
		{name: "defaulted", setMode: true, mode: config.ChatGPTAuthModeAPIKey},
		{name: "explicit", setMode: true, mode: config.ChatGPTAuthModeAPIKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := subscriptionAuthFixture()
			if tc.setMode {
				setChatGPTMode(cfg, tc.mode)
			}

			bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())
			got := bc.LLM.ProviderConfigs["chatgpt"]
			if got.SubscriptionAuth {
				t.Error("SubscriptionAuth = true — api_key mode must never mark the entry")
			}
			if got.BaseURL != "" {
				t.Errorf("BaseURL = %q, want empty (the SDK default endpoint)", got.BaseURL)
			}
			if got.ProviderType != "openai" || got.APIKey != "sk-static" || len(got.Models) != 1 || got.Models[0] != "gpt-4o" {
				t.Errorf("entry = %+v, want the plain historical mapping", got)
			}
		})
	}
}

// TestToBuilderConfig_OAuthModeMarksAndPinsTheEntry verifies the oauth
// mapping: the chatgpt entry carries SubscriptionAuth and its BaseURL is
// pinned to the ChatGPT Codex backend (subscription credentials are accepted
// only there). The static api_key still travels on the entry — the token
// source overrides it on the wire, and a signed-out user gets an error
// rather than a silent key fallback.
func TestToBuilderConfig_OAuthModeMarksAndPinsTheEntry(t *testing.T) {
	cfg := subscriptionAuthFixture()
	setChatGPTMode(cfg, config.ChatGPTAuthModeOAuth)

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	got := bc.LLM.ProviderConfigs["chatgpt"]
	if !got.SubscriptionAuth {
		t.Error("SubscriptionAuth = false, want true in oauth mode")
	}
	if want := providerauth.ChatGPT().APIBaseURL; got.BaseURL != want {
		t.Errorf("BaseURL = %q, want the pinned Codex endpoint %q", got.BaseURL, want)
	}
	if got.APIKey != "sk-static" {
		t.Errorf("APIKey = %q, want it carried through untouched", got.APIKey)
	}

	// The pin and the marker are per-instance: the sibling anthropic
	// instance must map exactly as before.
	if sibling := bc.LLM.ProviderConfigs["anthropic"]; sibling.SubscriptionAuth {
		t.Error("anthropic SubscriptionAuth = true — the marker is chatgpt-instances-only")
	}
}

// TestToBuilderConfig_TwoOAuthInstancesMarkIndependently is the
// multi-instance AC: two oauth-mode instances of the same type yield two
// SubscriptionAuth entries — each under its own name, each pinned to the
// Codex backend, each carrying its own key — so several subscriptions of
// the same type coexist side by side.
func TestToBuilderConfig_TwoOAuthInstancesMarkIndependently(t *testing.T) {
	cfg := subscriptionAuthFixture()
	cfg.LLM.ChatGPT["chatgpt-pro"] = config.ChatGPTConfig{
		APIKey: "sk-pro", Models: []string{"gpt-4o"},
		Auth: config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth},
	}
	setChatGPTMode(cfg, config.ChatGPTAuthModeOAuth)

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	for name, key := range map[string]string{"chatgpt": "sk-static", "chatgpt-pro": "sk-pro"} {
		got, ok := bc.LLM.ProviderConfigs[name]
		if !ok {
			t.Fatalf("ProviderConfigs[%q] missing, want an entry per oauth instance", name)
		}
		if !got.SubscriptionAuth {
			t.Errorf("ProviderConfigs[%q].SubscriptionAuth = false, want true for every oauth-mode instance", name)
		}
		if want := providerauth.ChatGPT().APIBaseURL; got.BaseURL != want {
			t.Errorf("ProviderConfigs[%q].BaseURL = %q, want the pinned Codex endpoint %q", name, got.BaseURL, want)
		}
		if got.APIKey != key {
			t.Errorf("ProviderConfigs[%q].APIKey = %q, want the instance's own %q", name, got.APIKey, key)
		}
	}
}

// TestToBuilderConfig_ShadowedCompatibleNotInProviderConfigs is the AC: a
// compatible provider whose name a typed instance takes is shadowed — it
// never reaches ProviderConfigs, while the typed instance owns the name.
func TestToBuilderConfig_ShadowedCompatibleNotInProviderConfigs(t *testing.T) {
	cfg := subscriptionAuthFixture()
	cfg.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"chatgpt": {BaseURL: "https://shadow.test/v1", APIKey: "shadow-openai-key", Models: []string{"shadow-model"}},
	}
	cfg.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"anthropic": {BaseURL: "https://shadow-anthropic.test", APIKey: "shadow-anthropic-key", Models: []string{"shadow-anthropic-model"}},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	for name, wantKey := range map[string]string{"chatgpt": "sk-static", "anthropic": "ak"} {
		got, ok := bc.LLM.ProviderConfigs[name]
		if !ok {
			t.Fatalf("typed instance %q missing from ProviderConfigs", name)
		}
		if got.APIKey != wantKey {
			t.Errorf("ProviderConfigs[%q].APIKey = %q, want the typed instance's %q", name, got.APIKey, wantKey)
		}
	}
	for name, entry := range bc.LLM.ProviderConfigs {
		if entry.APIKey == "shadow-openai-key" || entry.APIKey == "shadow-anthropic-key" ||
			entry.BaseURL == "https://shadow.test/v1" || entry.BaseURL == "https://shadow-anthropic.test" {
			t.Errorf("shadowed compatible provider leaked into ProviderConfigs as %q: %+v", name, entry)
		}
	}
}

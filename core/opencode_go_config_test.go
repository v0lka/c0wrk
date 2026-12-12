package core

import (
	"strings"
	"testing"
)

func TestBuildRouterOpenCodeGoCaseDistinctIDs(t *testing.T) {
	for _, tc := range []struct {
		name, baseURL string
		models, other []string
		wantErr       bool
	}{
		{name: "same provider", baseURL: openCodeGoTestURL, models: []string{"Model", "model"}, wantErr: true},
		{name: "across providers", baseURL: openCodeGoTestURL, models: []string{"Model"}, other: []string{"model"}, wantErr: true},
		{name: "override only", baseURL: openCodeGoTestURL, models: []string{"Model"}, wantErr: true},
		{name: "non-Go control", baseURL: "https://other.example/v1", models: []string{"Model", "model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newSubscriptionRouterBuilder()
			cfg := &BuilderConfig{ExpandEnvVars: identityExpand, LLM: BuilderLLMConfig{
				DefaultModel: "fixture/Model",
				ProviderConfigs: map[string]BuilderProviderConfig{
					"fixture": {ProviderType: "openai", APIKey: "fixture-key", BaseURL: tc.baseURL, Models: tc.models},
					"other":   {ProviderType: "openai", APIKey: "other-key", BaseURL: "https://other.example/v1", Models: tc.other},
				},
				Models: map[string]BuilderModelOverride{
					"Model": {Protocol: "responses"},
					"model": {Protocol: "chat_completions"},
				},
			}}
			router, _, err := b.buildRouter(t.Context(), cfg, nil)
			if tc.wantErr {
				if router != nil || err == nil || !strings.Contains(err.Error(), `"Model"`) || !strings.Contains(err.Error(), `"model"`) {
					t.Fatalf("buildRouter(%s): router created=%t, error=%v; want rejection naming both IDs", tc.name, router != nil, err)
				}
			} else if err != nil || router == nil {
				t.Fatalf("buildRouter(%s): router created=%t, error=%v; want success", tc.name, router != nil, err)
			}
		})
	}
}

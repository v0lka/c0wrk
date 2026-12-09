package core

import (
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

func TestListProviderModels_OpenCodeGoCatalog(t *testing.T) {
	const provider = "my-go-provider"
	const key = "fixture-console-key"
	const baseURL = openCodeGoTestURL + "/"
	var requests atomic.Int32
	b := newSubscriptionRouterBuilder()
	b.proxyClient = &http.Client{Transport: openCodeGoTestTransport(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		const wantURL = "https://opencode.ai/inference/go/v1/models"
		if req.Method != http.MethodGet || req.URL.String() != wantURL {
			t.Errorf("ListProviderModels(%q) sent %s %s, want GET %s", provider, req.Method, req.URL, wantURL)
			return openCodeGoTestResponse(http.StatusNotFound, ""), nil
		}
		if req.Header.Get("Authorization") != "Bearer "+key {
			t.Error("OpenCode Go catalog request did not use the configured Bearer key")
		}
		if req.Header.Get(openCodeGoSessionHeader) != "" {
			t.Error("OpenCode Go catalog request carried an inference session header")
		}
		return openCodeGoTestResponse(http.StatusOK, `{"data":[
			{"id":"model-b","type":"chat","api":{"responses":{}},"max_model_len":512000},
			{"id":"model-a","type":"chat","api":{"chat-completions":{}}},
			{"id":"Model-A","api":{"responses":{}}},
			{"id":"conflict","api":{"chat-completions":{}}},
			{"id":"conflict","api":{"responses":{}}},
			{"id":"conflict","api":{"chat-completions":{}}},
			{"id":"model-b"},
			{"id":"bare-model"},
			{"id":"both-model","api":{"chat-completions":{},"responses":{}}},
			{"id":"embedding-only","type":"embedding"},
			{"id":"decision-only","type":"decision"},
			{"id":"messages-only","type":"chat","api":{"messages":{}}},
			{"id":"generate-content-only","api":{"generate-content":{}}}
		]}`), nil
	})}
	cfg := &BuilderConfig{
		LLM: BuilderLLMConfig{ProviderConfigs: map[string]BuilderProviderConfig{
			provider: {ProviderType: "openai", APIKey: key, BaseURL: baseURL},
		}},
		ExpandEnvVars: identityExpand,
	}
	got, err := b.ListProviderModels(WithOpenCodeGoSession(t.Context(), "dialogue"), provider, cfg)
	if err != nil {
		t.Errorf("ListProviderModels(%q) error = %v, want nil", provider, err)
	}
	if want := []string{"Model-A", "bare-model", "both-model", "conflict", "model-a", "model-b"}; !slices.Equal(got.Models, want) {
		t.Errorf("ListProviderModels(%q) models = %v, want %v", provider, got.Models, want)
	}
	for model, want := range map[string]llm.APIProtocol{
		"Model-A": llm.ProtocolResponses, "model-a": llm.ProtocolChatCompletions, "model-b": llm.ProtocolResponses,
	} {
		if protocol := got.ProtocolHints[model]; protocol != want {
			t.Errorf("ListProviderModels(%q) protocol for %q = %q, want %q", provider, model, protocol, want)
		}
	}
	for _, model := range []string{"bare-model", "both-model", "conflict"} {
		if protocol, ok := got.ProtocolHints[model]; ok {
			t.Errorf("ListProviderModels(%q) protocol for %q = %q, want absent", provider, model, protocol)
		}
		if _, ok := got.Metadata[model]; ok {
			t.Errorf("ListProviderModels(%q) metadata for %q = %+v, want absent", provider, model, got.Metadata[model])
		}
	}
	if window := got.Metadata["model-b"].ContextWindow; window != 512000 {
		t.Errorf("ListProviderModels(%q) context window for model-b = %d, want 512000", provider, window)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("ListProviderModels(%q) sent %d requests, want 1", provider, got)
	}
	if got := cfg.LLM.ProviderConfigs[provider].BaseURL; got != baseURL {
		t.Errorf("ListProviderModels(%q) left BaseURL = %q, want %q", provider, got, baseURL)
	}
}

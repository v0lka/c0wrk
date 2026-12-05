package core

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/version"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/proxy"
)

const openCodeGoTestURL = "https://opencode.ai" + openCodeGoBasePath

type openCodeGoTestTransport func(*http.Request) (*http.Response, error)

func (f openCodeGoTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func openCodeGoTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestBuildRouterOpenCodeGo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol llm.APIProtocol
		path     string
		response string
	}{
		{"my-go-chat", llm.ProtocolChatCompletions, "/chat/completions", subscriptionChatBody},
		{"my-go-responses", llm.ProtocolResponses, "/responses", `{"id":"resp_test","object":"response","status":"completed","model":"manual-model","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "manual-model"
			const key = "fixture-console-key"
			const otherBase = "https://other.example/v1"
			const otherModel = "other-manual-model"
			const otherKey = "fixture-other-key"
			var otherHeaders []http.Header
			calls := 0
			b := newSubscriptionRouterBuilder()
			b.proxyClient = &http.Client{Transport: openCodeGoTestTransport(func(req *http.Request) (*http.Response, error) {
				defer func() { _ = req.Body.Close() }()
				if req.URL.Host == "other.example" {
					if req.Method != http.MethodPost || req.URL.String() != otherBase+"/chat/completions" {
						t.Errorf("unexpected control request: %s %s", req.Method, req.URL)
					}
					if req.Header.Get("Authorization") != "Bearer "+otherKey || req.Header.Get("User-Agent") == "c0wrk/"+version.Version || len(req.Header.Values(openCodeGoSessionHeader)) != 0 {
						t.Error("control provider did not retain its own authorization or received OpenCode Go headers")
					}
					otherHeaders = append(otherHeaders, req.Header.Clone())
					return openCodeGoTestResponse(http.StatusOK, subscriptionChatBody), nil
				}
				calls++
				if req.Method != http.MethodPost || req.URL.String() != openCodeGoTestURL+tc.path {
					t.Errorf("unexpected request: %s %s", req.Method, req.URL)
				}
				if req.Header.Get("Authorization") != "Bearer "+key || req.Header.Get("User-Agent") != "c0wrk/"+version.Version {
					t.Error("missing Console authorization or c0wrk User-Agent")
				}
				if got := req.Header.Get(openCodeGoSessionHeader); got == "" || got == "dialogue" {
					t.Errorf("missing opaque dialogue identity: %q", got)
				}
				if _, ok := req.Context().Deadline(); !ok {
					t.Error("missing inherited inference deadline")
				}
				var payload struct{ Model string }
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.Model != model {
					t.Errorf("request did not carry configured model: %q, %v", payload.Model, err)
				}
				return openCodeGoTestResponse(http.StatusOK, tc.response), nil
			})}
			cfg := &BuilderConfig{
				LLM: BuilderLLMConfig{
					DefaultModel: tc.name + "/" + model,
					ProviderConfigs: map[string]BuilderProviderConfig{
						tc.name: {ProviderType: "openai", APIKey: key, BaseURL: openCodeGoTestURL, Models: []string{model}},
						"other": {ProviderType: "openai", APIKey: otherKey, BaseURL: otherBase, Models: []string{otherModel}},
					},
					Models: map[string]BuilderModelOverride{
						model:      {Protocol: string(tc.protocol)},
						otherModel: {Protocol: string(llm.ProtocolChatCompletions)},
					},
				},
				Timeouts: BuilderTimeoutsConfig{LLMRequestTimeout: 5}, ExpandEnvVars: identityExpand,
			}
			ctx := WithOpenCodeGoSession(t.Context(), "dialogue")
			router, _, err := b.buildRouter(ctx, cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			call := func(provider, model string) {
				t.Helper()
				resp, err := router.Call(ctx, llm.ChatRequest{Provider: provider, Model: model, Messages: []llm.Message{{Role: "user", Content: "ping"}}, MaxTokens: 32})
				if err != nil || resp == nil || resp.Message.Content != "ok" {
					t.Fatalf("%s/%s: response = %+v, err = %v", provider, model, resp, err)
				}
			}
			call("other", otherModel)
			call("", "")
			call("other", otherModel)
			if calls != 1 || len(otherHeaders) != 2 {
				t.Fatalf("got %d Go requests and %d control requests, want 1 and 2", calls, len(otherHeaders))
			}
			if !reflect.DeepEqual(otherHeaders[0], otherHeaders[1]) {
				t.Error("OpenCode Go request changed the other provider's headers")
			}
		})
	}
}

func TestOpenCodeGoBaseURLScope(t *testing.T) {
	for _, raw := range []string{openCodeGoTestURL, openCodeGoTestURL + "/", "HTTPS://OpenCode.AI:443" + openCodeGoBasePath} {
		if !isOpenCodeGoBaseURL(raw) {
			t.Errorf("official base URL rejected: %q", raw)
		}
	}
	for _, raw := range []string{
		"http://opencode.ai" + openCodeGoBasePath,
		"https://opencode.ai.example.com" + openCodeGoBasePath,
		"https://sub.opencode.ai" + openCodeGoBasePath,
		"https://opencode.ai:8443" + openCodeGoBasePath,
		"https://opencode.ai@elsewhere.example" + openCodeGoBasePath,
		"https://user@opencode.ai" + openCodeGoBasePath,
		"https://opencode.ai/v1",
		"https://opencode.ai/inference/go/openai/%76%31",
		openCodeGoTestURL + "//",
		openCodeGoTestURL + "?",
		openCodeGoTestURL + "#fragment",
	} {
		if isOpenCodeGoBaseURL(raw) {
			t.Errorf("unexpected OpenCode Go base URL: %q", raw)
		}
	}
}

func TestOpenCodeGoProviderEntryScope(t *testing.T) {
	shared := &http.Client{}
	for _, pc := range []BuilderProviderConfig{
		{ProviderType: "openai", BaseURL: "https://other.example/v1"},
		{ProviderType: "anthropic", BaseURL: openCodeGoTestURL},
		{ProviderType: "openai", BaseURL: "http://opencode.ai" + openCodeGoBasePath},
	} {
		entry := providerEntryFromConfig("opencode-go", pc, shared, nil, proxy.BypassMatcher{}, BuilderEmbeddedLLMConfig{}, llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
		configureOpenCodeGoEntry(&entry, shared, pc.SubscriptionAuth, "session")
		if entry.HTTPClient != nil {
			t.Errorf("provider %q at %q should use the existing shared client", pc.ProviderType, pc.BaseURL)
		}
	}
}

func TestOpenCodeGoClientPreservesTLSPin(t *testing.T) {
	shared := buildLLMHTTPClient(nil, 5)
	pc := BuilderProviderConfig{ProviderType: "openai", BaseURL: openCodeGoTestURL, TLSFingerprint: pinFixture}
	entry := providerEntryFromConfig("custom", pc, shared, nil, proxy.BypassMatcher{}, BuilderEmbeddedLLMConfig{}, llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
	configureOpenCodeGoEntry(&entry, shared, pc.SubscriptionAuth, "session")
	if entry.HTTPClient == nil || entry.HTTPClient.Timeout != shared.Timeout {
		t.Fatal("Go client lost the existing HTTP timeout")
	}
	wrapped, ok := entry.HTTPClient.Transport.(openCodeGoTransport)
	if !ok {
		t.Fatal("missing Go transport")
	}
	pinned, ok := wrapped.next.(*http.Transport)
	if !ok || pinned.TLSClientConfig == nil || pinned.TLSClientConfig.VerifyPeerCertificate == nil {
		t.Fatal("Go transport did not retain the TLS pin verifier")
	}
}

func TestOpenCodeGoSkipsSelfHostedMetadataProbe(t *testing.T) {
	const model = "manual-model"
	b := newSubscriptionRouterBuilder()
	b.goAsync = func(func()) { t.Fatal("OpenCode Go must not start a self-hosted listing probe") }
	cfg := &BuilderConfig{LLM: BuilderLLMConfig{ProviderConfigs: map[string]BuilderProviderConfig{
		"custom": {ProviderType: "openai", BaseURL: openCodeGoTestURL, Models: []string{model}},
	}}, ExpandEnvVars: identityExpand}
	b.buildLocalModelProbe(cfg, llm.NewModelRegistry(nil), nil)(model)
}

func TestOpenCodeGoTransportRequestScope(t *testing.T) {
	for _, tc := range []struct{ method, url, host string }{
		{http.MethodPost, "http://opencode.ai" + openCodeGoBasePath + "/responses", ""},
		{http.MethodPost, "https://opencode.ai.example.com" + openCodeGoBasePath + "/responses", ""},
		{http.MethodPost, openCodeGoTestURL + "/responses", "elsewhere.example"},
		{http.MethodPost, openCodeGoTestURL + "/responses/", ""},
		{http.MethodPost, openCodeGoTestURL + "/%72esponses", ""},
		{http.MethodGet, openCodeGoTestURL + "/responses", ""},
		{http.MethodPost, openCodeGoTestURL + "/models", ""},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, tc.url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if tc.host != "" {
			req.Host = tc.host
		}
		req.Header.Set("User-Agent", "existing-client")
		transport := openCodeGoTransport{sessionID: "must-not-leak", next: openCodeGoTestTransport(func(got *http.Request) (*http.Response, error) {
			if got != req || got.Header.Get("User-Agent") != "existing-client" || got.Header.Get(openCodeGoSessionHeader) != "" {
				t.Errorf("request changed: %s %s Host=%q", tc.method, tc.url, req.Host)
			}
			return openCodeGoTestResponse(http.StatusOK, "{}"), nil
		})}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
}

func TestOpenCodeGoClientBlocksRedirects(t *testing.T) {
	for _, location := range []string{"/unrelated", openCodeGoTestURL + "/responses", "https://sub.opencode.ai" + openCodeGoBasePath + "/responses", "http://opencode.ai" + openCodeGoBasePath + "/responses"} {
		t.Run(location, func(t *testing.T) {
			calls := 0
			base := &http.Client{Transport: openCodeGoTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				_ = req.Body.Close()
				resp := openCodeGoTestResponse(http.StatusTemporaryRedirect, "")
				if calls == 1 {
					resp.Header.Set("Location", location)
				}
				return resp, nil
			})}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, openCodeGoTestURL+"/chat/completions", strings.NewReader(`{"model":"manual-model"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer fixture-console-key")
			resp, err := openCodeGoClient(base, "dialogue").Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if calls != 1 || resp.StatusCode != http.StatusTemporaryRedirect {
				t.Errorf("redirect was followed: status=%d, calls=%d", resp.StatusCode, calls)
			}
			if req.Header.Get("User-Agent") != "" || base.CheckRedirect != nil {
				t.Error("wrapper mutated the original request or shared client")
			}
		})
	}
}

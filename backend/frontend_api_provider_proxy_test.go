package backend

import (
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// seedProxyProvider installs an openai_compatible instance with a persisted
// proxy_url and a default model resolving against it.
func seedProxyProvider(t *testing.T, f *FrontendAPI, proxyURL string) {
	t.Helper()
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {BaseURL: "http://localhost:1234/v1", APIKey: "k", Models: []string{"qwen3-6"}, ProxyURL: proxyURL},
	}
	f.config.LLM.DefaultModel = "lmstudio/qwen3-6"
	f.configMu.Unlock()
}

// A save that does not mention proxy_url must keep the persisted value — the
// wire field is a pointer sentinel (nil = keep), so the section merge carries
// it like the pin (ADR-054 §6 discipline; ADR-180).
func TestUpdateLLMConfig_KeepsPersistedProxyURL(t *testing.T) {
	f, _, _ := newTestAPI(t)
	seedProxyProvider(t, f, "socks5://127.0.0.1:1080")

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"qwen3-6"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if got := f.config.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != "socks5://127.0.0.1:1080" {
		t.Errorf("proxy_url after an unmentioned save = %q, want the persisted value", got)
	}
}

// The trust boundary gates an invalid wire proxy_url before anything is
// committed — the whole save rolls back (ADR-180).
func TestUpdateLLMConfig_RejectsInvalidProxyURL(t *testing.T) {
	f, _, _ := newTestAPI(t)
	seedProxyProvider(t, f, "socks5://127.0.0.1:1080")

	bad := "ftp://proxy.lan:3128"
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"qwen3-6"}, ProxyURL: &bad},
		},
	})
	if err == nil {
		t.Fatal("UpdateLLMConfig accepted a proxy_url with a non-http/https/socks5 scheme")
	}

	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if got := f.config.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != "socks5://127.0.0.1:1080" {
		t.Errorf("proxy_url after a rejected save = %q, want the persisted value (rollback)", got)
	}
}

// A non-nil wire proxy_url applies verbatim; an explicit "" clears it,
// returning the provider to the global proxy posture (ADR-180).
func TestUpdateLLMConfig_AppliesAndClearsProxyURL(t *testing.T) {
	f, _, _ := newTestAPI(t)
	seedProxyProvider(t, f, "")

	httpProxy := "http://proxy.lan:3128"
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"qwen3-6"}, ProxyURL: &httpProxy},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	f.configMu.RLock()
	if got := f.config.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != httpProxy {
		f.configMu.RUnlock()
		t.Fatalf("proxy_url after applying = %q, want %q", got, httpProxy)
	}
	f.configMu.RUnlock()

	cleared := ""
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"qwen3-6"}, ProxyURL: &cleared},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if got := f.config.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != "" {
		t.Errorf("proxy_url after an explicit clear = %q, want empty", got)
	}
}

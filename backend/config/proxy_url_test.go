package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestValidateProviderProxyURL pins the single proxy_url gate (ADR-180):
// empty is the inherit-global state and always passes; a literal value must
// be an absolute http/https/socks5 URL carrying a host; a value carrying a
// ${VAR} reference skips the shape check — its final shape is a consumption
// concern, resolved (and, if unbuildable, refused) on the dial path exactly
// like the gate-free global proxy.url.
func TestValidateProviderProxyURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"empty inherits the global posture", "", false},
		{"http", "http://proxy.lan:3128", false},
		{"https with userinfo", "https://user:pw@corp.example:8443", false},
		{"socks5 loopback", "socks5://127.0.0.1:1080", false},
		{"env reference, whole value", "${CORP_PROXY}", false},
		{"env reference in host", "http://${PROXY_HOST}:3128", false},
		{"env reference in userinfo", "http://user:${PROXY_PW}@proxy.lan:3128", false},
		{"unsupported scheme", "ftp://proxy.lan:3128", true},
		{"protocol-relative URL has no scheme", "//proxy.lan:3128", true},
		{"host:port reads as an unknown scheme", "proxy.lan:3128", true},
		{"scheme without host", "http://", true},
		{"opaque garbage", "not a url at all", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateProviderProxyURL("selfhosted", tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateProviderProxyURL(%q) error = %v, wantErr %v", tt.raw, err, tt.wantErr)
			}
		})
	}
}

// A hand-edited proxy_url that fails the shape gate must fail the whole load
// — validate() is fail-closed, like every other per-provider knob (ADR-180).
func TestProxyURL_LoadFailsClosed(t *testing.T) {
	const yaml = `llm:
  default_model: "selfhosted/qwen3"
  openai_compatible:
    selfhosted:
      base_url: "https://llm.lan:8443/v1"
      api_key: "k"
      models:
        - "qwen3"
      proxy_url: "ftp://proxy.lan:3128"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted a provider proxy_url with a non-http/https/socks5 scheme")
	}
}

// A ${VAR}-referencing proxy_url loads verbatim: the gate skips the shape
// check for env-referential values — their final shape is a consumption
// concern (the builder expands proxy values when it builds the provider's
// client, exactly like the gate-free global proxy.url) — and a reference the
// environment resolves into an unbuildable URL fails closed on the dial path
// (the refuse client), not at load.
func TestProxyURL_EnvReferenceLoadsVerbatim(t *testing.T) {
	const yaml = `llm:
  default_model: "selfhosted/qwen3"
  openai_compatible:
    selfhosted:
      base_url: "https://llm.lan:8443/v1"
      api_key: "k"
      models:
        - "qwen3"
      proxy_url: "${CORP_PROXY}"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load rejected a ${VAR} proxy_url: %v", err)
	}
	if got := loaded.LLM.OpenAICompatible["selfhosted"].ProxyURL; got != "${CORP_PROXY}" {
		t.Fatalf("loaded proxy_url = %q, want the raw ${CORP_PROXY} reference", got)
	}
}

// proxy_url must enumerate through the canonical provider list for all five
// families (and ride ResolveDefaultModelProvider like the pin), round-trip
// through Save→Load, and stay omitted for providers configured without one —
// the same omitempty discipline the pin's test pins (ADR-180).
func TestProxyURL_EnumerationAndSaveRoundTrip(t *testing.T) {
	const socks = "socks5://127.0.0.1:1080"

	cfg := &Config{}
	ApplyDefaults(cfg)
	cfg.LLM.DefaultModel = "anthropic-inst/claude-sonnet-4-20250514"
	cfg.LLM.Anthropic = map[string]AnthropicConfig{
		"anthropic-inst": {APIKey: "k", Models: []string{"claude-sonnet-4-20250514"}, ProxyURL: socks},
	}
	cfg.LLM.ChatGPT = map[string]ChatGPTConfig{
		"chatgpt-inst": {APIKey: "k", Models: []string{"gpt-5.5"}},
	}
	cfg.LLM.Kimi = map[string]KimiConfig{
		"kimi-inst": {APIKey: "k", Models: []string{"kimi-k3"}, ProxyURL: socks},
	}
	cfg.LLM.OpenAICompatible = map[string]OpenAICompatibleConfig{
		"selfhosted": {BaseURL: "https://llm.lan:8443/v1", APIKey: "k", Models: []string{"qwen3"}, ProxyURL: socks},
		"plain":      {BaseURL: "http://127.0.0.1:1234/v1", APIKey: "k", Models: []string{"llama"}},
	}
	cfg.LLM.AnthropicCompatible = map[string]AnthropicCompatibleConfig{
		"gateway": {BaseURL: "https://claude.lan:8443", APIKey: "k", Models: []string{"claude-sonnet-4-20250514"}},
	}

	// Enumeration: exactly the three configured URLs surface, keyed by name.
	want := map[string]string{"anthropic-inst": socks, "kimi-inst": socks, "selfhosted": socks}
	got := make(map[string]string)
	for _, p := range cfg.LLM.GetAllProviderConfigs() {
		if p.ProxyURL != "" {
			got[p.Name] = p.ProxyURL
		}
	}
	if len(got) != len(want) {
		t.Fatalf("enumerated proxy urls = %v, want %v", got, want)
	}
	for name, wantURL := range want {
		if got[name] != wantURL {
			t.Errorf("GetAllProviderConfigs[%q].ProxyURL = %q, want %q", name, got[name], wantURL)
		}
	}

	p, _, err := cfg.LLM.ResolveDefaultModelProvider()
	if err != nil {
		t.Fatalf("ResolveDefaultModelProvider: %v", err)
	}
	if p.ProxyURL != socks {
		t.Errorf("ResolveDefaultModelProvider ProxyURL = %q, want %q", p.ProxyURL, socks)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading saved config: %v", err)
	}
	// Exactly three proxy_url keys: omitempty must drop the three providers
	// configured without one.
	if n := strings.Count(string(raw), "proxy_url"); n != 3 {
		t.Errorf("saved YAML has %d proxy_url keys, want 3 (omitempty must drop the providers without one)\n%s", n, raw)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := loaded.LLM.Anthropic["anthropic-inst"].ProxyURL; got != socks {
		t.Errorf("round-tripped anthropic proxy_url = %q, want %q", got, socks)
	}
	if got := loaded.LLM.Kimi["kimi-inst"].ProxyURL; got != socks {
		t.Errorf("round-tripped kimi proxy_url = %q, want %q", got, socks)
	}
	if got := loaded.LLM.OpenAICompatible["selfhosted"].ProxyURL; got != socks {
		t.Errorf("round-tripped openai_compatible proxy_url = %q, want %q", got, socks)
	}
	if got := loaded.LLM.ChatGPT["chatgpt-inst"].ProxyURL; got != "" {
		t.Errorf("round-tripped chatgpt proxy_url = %q, want empty", got)
	}
	if got := loaded.LLM.OpenAICompatible["plain"].ProxyURL; got != "" {
		t.Errorf("round-tripped unpinned openai proxy_url = %q, want empty", got)
	}
	if got := loaded.LLM.AnthropicCompatible["gateway"].ProxyURL; got != "" {
		t.Errorf("round-tripped anthropic_compatible proxy_url = %q, want empty", got)
	}
}

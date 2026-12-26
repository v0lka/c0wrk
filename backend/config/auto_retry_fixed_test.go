package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFixedAutoRetrySeconds(t *testing.T) {
	for _, provider := range []string{"anthropic", "chatgpt", "kimi"} {
		for _, seconds := range []int{0, 30, MaxAutoRetrySeconds(), -1, MaxAutoRetrySeconds() + 1} {
			t.Run(fmt.Sprintf("%s/%d", provider, seconds), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.yaml")
				content := fmt.Sprintf("llm:\n  default_model: %s/test-model\n  %s:\n    api_key: k\n    models: [test-model]\n    auto_retry_seconds: %d\n", provider, provider, seconds)
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, err := Load(path)
				if seconds < 0 || seconds > MaxAutoRetrySeconds() {
					if err == nil {
						t.Errorf("Load(%s, %d) succeeded, want bounds error", provider, seconds)
					}
					return
				}
				if err != nil {
					t.Fatalf("Load(%s, %d): %v", provider, seconds, err)
				}
				check := func(cfg *Config) {
					t.Helper()
					found := false
					for _, p := range cfg.LLM.GetAllProviderConfigs() {
						if p.Name != provider {
							continue
						}
						found = true
						if p.AutoRetrySeconds != seconds {
							t.Errorf("GetAllProviderConfigs(%s) interval = %d, want %d", provider, p.AutoRetrySeconds, seconds)
						}
					}
					if !found {
						t.Errorf("provider %q missing from GetAllProviderConfigs", provider)
					}
				}
				check(cfg)
				if err := Save(cfg, path); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				wantKeys := 1
				if seconds == 0 {
					wantKeys = 0
				}
				// The count anchors on a leading space so the section-level
				// llm.network_auto_retry_seconds key (materialized by
				// ApplyDefaults, ADR-128) cannot ride the substring.
				if got := strings.Count(string(raw), " auto_retry_seconds:"); got != wantKeys {
					t.Errorf("Save(%s, %d) interval keys = %d, want %d\n%s", provider, seconds, got, wantKeys, raw)
				}
				loaded, err := Load(path)
				if err != nil {
					t.Fatal(err)
				}
				check(loaded)
			})
		}
		t.Run(provider+"/omitted", func(t *testing.T) {
			cfg := loadFromYAML(t, fmt.Sprintf("llm:\n  default_model: %s/test-model\n  %s:\n    api_key: k\n    models: [test-model]\n", provider, provider))
			for _, p := range cfg.LLM.GetAllProviderConfigs() {
				if p.AutoRetrySeconds != 0 {
					t.Errorf("Load(omitted).%s interval = %d, want 0", p.Name, p.AutoRetrySeconds)
				}
			}
		})
	}
}

// TestFixedAutoRetryHiddenKimiKnobDrop pins what became of the old
// "hidden interval" load gate under the ADR-171 unconfigured-singleton
// drop: a singleton carrying ONLY auto_retry_seconds (no credential, no
// models) is not materialized as an instance, so an out-of-range value can
// no longer fail the load — validate() never sees it. The knob warning
// names the dropped value instead, the compatible record named kimi
// becomes visible again (the drop precedes the shadowing pass) and owns
// the default_model pin.
func TestFixedAutoRetryHiddenKimiKnobDrop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := `llm:
  default_model: kimi/legacy
  kimi:
    auto_retry_seconds: -1
  openai_compatible:
    kimi:
      models: [legacy]
      api_key: k
      base_url: https://example.test/v1
      auto_retry_seconds: 30
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("Load(knob-only Kimi singleton with interval -1): %v — the unconfigured singleton drops, it must not fail the load", err)
	}
	want := []string{
		`llm.kimi was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (auto_retry_seconds=-1) are dropped — set them again on the instance once the provider is configured`,
	}
	if !slices.Equal(result.LoadErrors, want) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
	}
	if _, ok := result.Config.LLM.Kimi["kimi"]; ok {
		t.Error("the knob-only singleton materialized a kimi instance, want none")
	}
	if got := result.Config.LLM.OpenAICompatible["kimi"].AutoRetrySeconds; got != 30 {
		t.Errorf("compatible kimi auto_retry_seconds = %d, want 30", got)
	}
	// The pin resolves against the compatible record the drop un-shadowed.
	if provider, model, err := result.Config.LLM.ResolveDefaultModelProvider(); err != nil || provider.Name != "kimi" || model != "legacy" {
		t.Errorf("ResolveDefaultModelProvider = %q/%q, %v — want kimi/legacy", provider.Name, model, err)
	}
}

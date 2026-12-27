package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// setKimiAuth replaces the kimi instance's auth record: map elements are not
// addressable, so the instance is copied, mutated and written back. A nil
// section materializes the "kimi" instance.
func setKimiAuth(cfg *Config, auth KimiAuthConfig) {
	inst := cfg.LLM.Kimi["kimi"]
	inst.Auth = auth
	if cfg.LLM.Kimi == nil {
		cfg.LLM.Kimi = map[string]KimiConfig{}
	}
	cfg.LLM.Kimi["kimi"] = inst
}

func TestKimiAuthModeDefaultsAndValidation(t *testing.T) {
	cfg := minimalValidChatGPTConfig(t)
	// A typed instance exists only where a section defines one; add the
	// "kimi" instance the fixture's baseline lacks and re-apply defaults so
	// the per-instance seeding runs over it.
	cfg.LLM.Kimi = map[string]KimiConfig{"kimi": {}}
	ApplyDefaults(cfg)
	if got := cfg.LLM.Kimi["kimi"].Auth.Mode; got != KimiAuthModeAPIKey {
		t.Errorf("default Kimi auth mode = %q, want api_key", got)
	}
	for _, mode := range []string{"", KimiAuthModeAPIKey, KimiAuthModeOAuth} {
		setKimiAuth(cfg, KimiAuthConfig{Mode: mode})
		if err := validate(cfg); err != nil {
			t.Errorf("validate mode %q: %v", mode, err)
		}
	}
	setKimiAuth(cfg, KimiAuthConfig{Mode: "OAuth"})
	err := validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "llm.kimi.kimi.auth.mode") {
		t.Fatalf("invalid Kimi mode error = %v", err)
	}
}

func TestKimiConfigYAMLRoundTrip(t *testing.T) {
	original := minimalValidChatGPTConfig(t)
	original.LLM.Kimi = map[string]KimiConfig{"kimi": {
		APIKey: "secret", Models: []string{"k3"},
		Auth: KimiAuthConfig{Mode: KimiAuthModeOAuth}, OutputTokenReserve: 4096,
	}}
	data, err := yaml.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var restored Config
	if err := yaml.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	got := restored.LLM.Kimi["kimi"]
	if got.APIKey != "secret" || got.Auth.Mode != KimiAuthModeOAuth || got.OutputTokenReserve != 4096 || len(got.Models) != 1 || got.Models[0] != "k3" {
		t.Errorf("round-tripped Kimi config = %+v", got)
	}
}

func TestKimiRegionDefaultsAndValidation(t *testing.T) {
	cfg := minimalValidChatGPTConfig(t)
	// Defaults seed per existing instance; add the "kimi" instance before
	// applying them.
	cfg.LLM.Kimi = map[string]KimiConfig{"kimi": {}}
	ApplyDefaults(cfg)
	if got := cfg.LLM.Kimi["kimi"].Auth.Region; got != KimiRegionGlobal {
		t.Errorf("default Kimi region = %q, want global", got)
	}
	for _, region := range []string{KimiRegionGlobal, KimiRegionMainlandCN} {
		setKimiAuth(cfg, KimiAuthConfig{Region: region})
		if err := validate(cfg); err != nil {
			t.Errorf("validate region %q: %v", region, err)
		}
	}
	setKimiAuth(cfg, KimiAuthConfig{Region: "europe"})
	if err := validate(cfg); err == nil || !strings.Contains(err.Error(), "llm.kimi.kimi.auth.region") {
		t.Fatalf("invalid Kimi region error = %v", err)
	}
}

func TestKimiConfigYAMLRoundTripRegion(t *testing.T) {
	original := minimalValidChatGPTConfig(t)
	setKimiAuth(original, KimiAuthConfig{Region: KimiRegionMainlandCN})
	data, err := yaml.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var restored Config
	if err := yaml.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if got := restored.LLM.Kimi["kimi"].Auth.Region; got != KimiRegionMainlandCN {
		t.Errorf("round-tripped Kimi region = %q, want mainland_cn", got)
	}
}

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The retired embedded local model leaves up to four residues in a config.yaml
// written by an older build: the `embedded_llm:` section, the backend-generated
// `openai_compatible.embedded` record, the bare `llm.models."Bonsai 2 27B"`
// override, and a default_model / service_models pin naming the provider.
// These tests drive the REAL load pipeline (LoadWithResult) so the migration's
// position — after ApplyDefaults, before validate — is what keeps a dangling
// pin from failing the load.

// migrationBaseLLM is a minimal valid llm: section with one real provider, so
// every fixture built on it loads once the embedded residues are gone.
const migrationBaseLLM = `llm:
  default_model: "anthropic/claude-3-haiku"
  anthropic:
    anthropic:
      api_key: "k"
      models: ["claude-3-haiku"]
`

// embeddedResidues carries every residue an older build could have written,
// all at once, appended to migrationBaseLLM's tail (the llm: block stays open).
const embeddedResidues = `  openai_compatible:
    embedded:
      base_url: "http://127.0.0.1:8765/v1"
      models: ["Bonsai 2 27B"]
  models:
    "Bonsai 2 27B":
      context_window: 8192
      output_limit: 2048
  service_models:
    title: "embedded/Bonsai 2 27B"
    judge: "anthropic/claude-3-haiku"
embedded_llm:
  engine: auto
  installed: true
  port: 8765
  auto_unload:
    enabled: true
    minutes: 60
`

const (
	warnLegacySection = `legacy embedded_llm section (auto_unload, engine, installed, port) is no longer supported: the embedded local model was removed; it is dropped at the next save`
	warnProvider      = `llm.openai_compatible.embedded ignored (dropped): the backend-owned embedded provider was removed with the embedded local model`
	warnModelOverride = `llm.models."Bonsai 2 27B" ignored (dropped): the override belonged to the removed embedded local model`
	warnDefault       = `llm.default_model "embedded/Bonsai 2 27B" pointed at the removed embedded provider and was cleared; falling back to "anthropic/claude-3-haiku"`
	warnTitlePin      = `llm.service_models.title ignored (dropped): "embedded/Bonsai 2 27B" targets the removed embedded provider`
)

// writeConfigYAML writes content to a fresh temp config.yaml and returns its
// path.
func writeConfigYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// TestMigrateLegacyEmbeddedLLM_FullResidue is the acceptance scenario: a
// config carrying all four residues loads with one warning per residue, none
// of the residues survives in memory, and nothing is persisted on Save.
func TestMigrateLegacyEmbeddedLLM_FullResidue(t *testing.T) {
	path := writeConfigYAML(t, "llm:\n  default_model: \"embedded/Bonsai 2 27B\"\n  anthropic:\n    anthropic:\n      api_key: \"k\"\n      models: [\"claude-3-haiku\"]\n"+embeddedResidues)

	result, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a config carrying only retired embedded residues must still load", err)
	}
	cfg := result.Config

	wantWarnings := []string{warnLegacySection, warnProvider, warnModelOverride, warnDefault, warnTitlePin}
	if !slices.Equal(result.LoadErrors, wantWarnings) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, wantWarnings)
	}

	// None of the four residues survives in memory.
	if cfg.LegacyEmbeddedLLM != nil {
		t.Errorf("LegacyEmbeddedLLM = %v, want nil (dropped)", cfg.LegacyEmbeddedLLM)
	}
	if entry, ok := cfg.LLM.OpenAICompatible["embedded"]; ok {
		t.Errorf("openai_compatible.embedded survived the migration: %+v", entry)
	}
	if override, ok := cfg.LLM.Models["Bonsai 2 27B"]; ok {
		t.Errorf("llm.models.\"Bonsai 2 27B\" survived the migration: %+v", override)
	}
	if got := cfg.LLM.DefaultModel; got != "anthropic/claude-3-haiku" {
		t.Errorf("default_model = %q, want the deterministic fallback", got)
	}
	// The unrelated service pin survives verbatim; the embedded one is gone.
	if got := cfg.LLM.ServiceModels["judge"]; got != "anthropic/claude-3-haiku" {
		t.Errorf("service_models.judge = %q, want it untouched", got)
	}
	if got, ok := cfg.LLM.ServiceModels["title"]; ok {
		t.Errorf("service_models.title = %q, want it dropped", got)
	}

	// Nothing persisted: Save rewrites the file without any residue, and a
	// reload of that file is warning-free (the migration is a one-time step).
	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	for _, token := range []string{"embedded_llm", "embedded:", "Bonsai"} {
		if strings.Contains(string(data), token) {
			t.Errorf("saved config still carries %q:\n%s", token, data)
		}
	}
	again, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("reload of the saved config: %v", err)
	}
	if len(again.LoadErrors) != 0 {
		t.Errorf("reload warnings = %q, want none", again.LoadErrors)
	}
	if again.Config.LLM.DefaultModel != "anthropic/claude-3-haiku" {
		t.Errorf("reloaded default_model = %q, want the persisted fallback", again.Config.LLM.DefaultModel)
	}
}

// TestMigrateLegacyEmbeddedLLM_SectionPresence pins the one residue whose
// presence is detected structurally (a yaml-only mirror, not a value):
// absent and null are silence; present — even empty — is one warning, naming
// the top-level keys in sorted order when there are any.
func TestMigrateLegacyEmbeddedLLM_SectionPresence(t *testing.T) {
	t.Run("absent: no warning, config untouched", func(t *testing.T) {
		cfg := minimalValidConfig()
		before := *cfg
		if warnings := migrateLegacyEmbeddedLLM(cfg); len(warnings) != 0 {
			t.Fatalf("warnings = %q, want none", warnings)
		}
		if !reflect.DeepEqual(*cfg, before) {
			t.Fatal("the migration mutated a config carrying no embedded residue")
		}
	})

	t.Run("present with keys: one warning naming them sorted", func(t *testing.T) {
		cfg := minimalValidConfig()
		cfg.LegacyEmbeddedLLM = &LegacyEmbeddedLLMConfig{"port": 8765, "engine": "auto"}
		warnings := migrateLegacyEmbeddedLLM(cfg)
		want := []string{"legacy embedded_llm section (engine, port) is no longer supported: the embedded local model was removed; it is dropped at the next save"}
		if !slices.Equal(warnings, want) {
			t.Fatalf("warnings = %q, want %q", warnings, want)
		}
		if cfg.LegacyEmbeddedLLM != nil {
			t.Error("LegacyEmbeddedLLM not cleared")
		}
	})

	t.Run("present but empty: one warning without a key list", func(t *testing.T) {
		cfg := minimalValidConfig()
		cfg.LegacyEmbeddedLLM = &LegacyEmbeddedLLMConfig{}
		warnings := migrateLegacyEmbeddedLLM(cfg)
		want := []string{"legacy embedded_llm section is no longer supported: the embedded local model was removed; it is dropped at the next save"}
		if !slices.Equal(warnings, want) {
			t.Fatalf("warnings = %q, want %q", warnings, want)
		}
	})

	t.Run("a null `embedded_llm:` key decodes as absence", func(t *testing.T) {
		result, err := LoadWithResult(writeConfigYAML(t, migrationBaseLLM+"embedded_llm:\n"))
		if err != nil {
			t.Fatalf("LoadWithResult: %v", err)
		}
		if len(result.LoadErrors) != 0 {
			t.Errorf("warnings = %q, want none for a null section", result.LoadErrors)
		}
		if result.Config.LegacyEmbeddedLLM != nil {
			t.Errorf("LegacyEmbeddedLLM = %v, want nil", result.Config.LegacyEmbeddedLLM)
		}
	})

	t.Run("an empty `embedded_llm: {}` decodes as present", func(t *testing.T) {
		result, err := LoadWithResult(writeConfigYAML(t, migrationBaseLLM+"embedded_llm: {}\n"))
		if err != nil {
			t.Fatalf("LoadWithResult: %v", err)
		}
		want := []string{"legacy embedded_llm section is no longer supported: the embedded local model was removed; it is dropped at the next save"}
		if !slices.Equal(result.LoadErrors, want) {
			t.Errorf("warnings = %q, want %q", result.LoadErrors, want)
		}
	})
}

// TestMigrateLegacyEmbeddedLLM_OperatorOwnedProviderUntouched: with no legacy
// section, a provider under the key `embedded` is the operator's own (e.g. a
// self-hosted Bonsai 2 27B or any other server) WHATEVER its model list — the
// generator could never write a record without the section, so the model
// name is no evidence. It survives with its `Bonsai 2 27B` override, its
// default_model and its service pins, the load is warning-free, and a
// save → reload round trip is byte-for-byte the same state (the migration is
// one-shot: nothing about the record triggers it again). The regression this
// pins is a record with models: ["Bonsai 2 27B"] being deleted on EVERY load.
func TestMigrateLegacyEmbeddedLLM_OperatorOwnedProviderUntouched(t *testing.T) {
	cases := map[string]struct {
		model  string
		pin    string
		record string
	}{
		"the generator's exact model list": {
			model:  "Bonsai 2 27B",
			pin:    "embedded/Bonsai 2 27B",
			record: "      models: [\"Bonsai 2 27B\"]\n",
		},
		"any other model list": {
			model:  "my-local-model",
			pin:    "embedded/my-local-model",
			record: "      models: [\"my-local-model\"]\n",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeConfigYAML(t, "llm:\n  default_model: \""+tc.pin+"\"\n  anthropic:\n    anthropic:\n      api_key: \"k\"\n      models: [\"claude-3-haiku\"]\n  openai_compatible:\n    embedded:\n      base_url: \"http://127.0.0.1:1234/v1\"\n"+tc.record+"  models:\n    \"Bonsai 2 27B\":\n      context_window: 8192\n  service_models:\n    title: \""+tc.pin+"\"\n")

			result, err := LoadWithResult(path)
			if err != nil {
				t.Fatalf("LoadWithResult: %v", err)
			}
			if len(result.LoadErrors) != 0 {
				t.Fatalf("load warnings = %q, want none for an operator-owned provider", result.LoadErrors)
			}
			assertOperatorRecordIntact(t, result.Config, tc.model, tc.pin)

			// load → save → load: the record, its override and its pins are
			// persisted as written, and the reload is warning-free with the
			// same state.
			if err := Save(result.Config, path); err != nil {
				t.Fatalf("Save: %v", err)
			}
			again, err := LoadWithResult(path)
			if err != nil {
				t.Fatalf("reload of the saved config: %v", err)
			}
			if len(again.LoadErrors) != 0 {
				t.Fatalf("reload warnings = %q, want none", again.LoadErrors)
			}
			assertOperatorRecordIntact(t, again.Config, tc.model, tc.pin)
		})
	}
}

// assertOperatorRecordIntact checks the operator's `embedded` record, its
// model override and the pins that target it are all present.
func assertOperatorRecordIntact(t *testing.T, cfg *Config, model, pin string) {
	t.Helper()
	if entry, ok := cfg.LLM.OpenAICompatible["embedded"]; !ok || !slices.Equal(entry.Models, []string{model}) {
		t.Errorf("openai_compatible.embedded = %+v, %v; want the operator's record untouched", entry, ok)
	}
	if override, ok := cfg.LLM.Models["Bonsai 2 27B"]; !ok || override.ContextWindow != 8192 {
		t.Errorf("llm.models.\"Bonsai 2 27B\" = %+v, %v; want the operator's override untouched", override, ok)
	}
	if got := cfg.LLM.DefaultModel; got != pin {
		t.Errorf("default_model = %q, want the operator's pin untouched", got)
	}
	if got := cfg.LLM.ServiceModels["title"]; got != pin {
		t.Errorf("service_models.title = %q, want the operator's pin untouched", got)
	}
}

// TestMigrateLegacyEmbeddedLLM_HandWrittenOverrideSurvivesWithoutRecord: the
// bare `llm.models."Bonsai 2 27B"` override is a residue only behind the
// section. With neither the section nor an `embedded` record — e.g. an
// override written for a self-hosted Bonsai served under another provider
// name — it is the operator's own sizing and survives every load untouched.
func TestMigrateLegacyEmbeddedLLM_HandWrittenOverrideSurvivesWithoutRecord(t *testing.T) {
	path := writeConfigYAML(t, migrationBaseLLM+`  models:
    "Bonsai 2 27B":
      context_window: 8192
      output_limit: 2048
`)
	result, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Fatalf("load warnings = %q, want none for a hand-written override", result.LoadErrors)
	}
	override, ok := result.Config.LLM.Models["Bonsai 2 27B"]
	if !ok || override.ContextWindow != 8192 || override.OutputLimit != 2048 {
		t.Fatalf("llm.models.\"Bonsai 2 27B\" = %+v, %v; want the hand-written override untouched", override, ok)
	}
	if err := Save(result.Config, path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	again, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("reload of the saved config: %v", err)
	}
	if len(again.LoadErrors) != 0 {
		t.Fatalf("reload warnings = %q, want none", again.LoadErrors)
	}
	if override, ok := again.Config.LLM.Models["Bonsai 2 27B"]; !ok || override.ContextWindow != 8192 || override.OutputLimit != 2048 {
		t.Errorf("reloaded llm.models.\"Bonsai 2 27B\" = %+v, %v; want the override persisted", override, ok)
	}
}

// TestMigrateLegacyEmbeddedLLM_SectionProvesOwnership: the legacy section
// proves the `embedded` key was backend-owned when the config was written, so
// the record under it is a residue whatever its model list says — it is
// dropped, and the default_model naming it is re-pointed.
func TestMigrateLegacyEmbeddedLLM_SectionProvesOwnership(t *testing.T) {
	path := writeConfigYAML(t, `llm:
  default_model: "embedded/my-local-model"
  anthropic:
    anthropic:
      api_key: "k"
      models: ["claude-3-haiku"]
  openai_compatible:
    embedded:
      base_url: "http://127.0.0.1:1234/v1"
      models: ["my-local-model"]
embedded_llm:
  installed: false
`)
	result, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	wantWarnings := []string{
		"legacy embedded_llm section (installed) is no longer supported: the embedded local model was removed; it is dropped at the next save",
		warnProvider,
		`llm.default_model "embedded/my-local-model" pointed at the removed embedded provider and was cleared; falling back to "anthropic/claude-3-haiku"`,
	}
	if !slices.Equal(result.LoadErrors, wantWarnings) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, wantWarnings)
	}
	if entry, ok := result.Config.LLM.OpenAICompatible["embedded"]; ok {
		t.Errorf("openai_compatible.embedded survived: %+v", entry)
	}
	if got := result.Config.LLM.DefaultModel; got != "anthropic/claude-3-haiku" {
		t.Errorf("default_model = %q, want the deterministic fallback", got)
	}
}

// TestMigrateLegacyEmbeddedLLM_DanglingDefaultModel pins WHY the migration
// sits before validate: with the generated record gone (an uninstalled model
// never had one), a default_model still naming the provider is a hard load
// failure — the migration turns it into a warning plus a deterministic
// fallback onto the first provider that still has an enabled model.
func TestMigrateLegacyEmbeddedLLM_DanglingDefaultModel(t *testing.T) {
	content := "llm:\n  default_model: \"embedded/Bonsai 2 27B\"\n  anthropic:\n    anthropic:\n      api_key: \"k\"\n      models: [\"claude-3-haiku\"]\n"

	// Without the migration the dangling pin fails validation ...
	var raw Config
	if err := yaml.Unmarshal([]byte(content), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ApplyDefaults(&raw)
	err := validate(&raw)
	if err == nil || !strings.Contains(err.Error(), `default_model "Bonsai 2 27B" not found in provider "embedded"`) {
		t.Fatalf("validate without the migration = %v, want the dangling default_model rejection", err)
	}

	// ... with it, the same file loads and the default is re-pointed.
	result, err := LoadWithResult(writeConfigYAML(t, content))
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	if !slices.Equal(result.LoadErrors, []string{warnDefault}) {
		t.Fatalf("load warnings = %q, want %q", result.LoadErrors, []string{warnDefault})
	}
	if got := result.Config.LLM.DefaultModel; got != "anthropic/claude-3-haiku" {
		t.Errorf("default_model = %q, want the deterministic fallback", got)
	}
}

// TestMigrateLegacyEmbeddedLLM_DanglingDefaultModel_NoModelLeft: when nothing
// is left to fall back onto, the default is cleared to "" (validate()'s
// "llm.default_model is not set" names it) and the warning says so instead of
// promising a fallback.
func TestMigrateLegacyEmbeddedLLM_DanglingDefaultModel_NoModelLeft(t *testing.T) {
	cfg := minimalValidConfig()
	cfg.LLM.Anthropic = map[string]AnthropicConfig{"anthropic": {APIKey: "key"}} // no enabled models anywhere
	cfg.LLM.DefaultModel = "embedded/Bonsai 2 27B"
	warnings := migrateLegacyEmbeddedLLM(cfg)
	want := []string{`llm.default_model "embedded/Bonsai 2 27B" pointed at the removed embedded provider and was cleared; no other provider has an enabled model — set llm.default_model`}
	if !slices.Equal(warnings, want) {
		t.Fatalf("warnings = %q, want %q", warnings, want)
	}
	if cfg.LLM.DefaultModel != "" {
		t.Errorf("default_model = %q, want empty", cfg.LLM.DefaultModel)
	}
}

// TestMigrateLegacyEmbeddedLLM_ServicePins: only pins whose PROVIDER part is
// exactly the retired provider are dropped, in sorted key order; a provider
// whose name merely contains the word stays.
func TestMigrateLegacyEmbeddedLLM_ServicePins(t *testing.T) {
	cfg := minimalValidConfig()
	cfg.LLM.ServiceModels = map[string]string{
		ServiceModelTitle:         "embedded/Bonsai 2 27B",
		ServiceModelJudge:         "anthropic/claude-3-haiku",
		ServiceModelCommitMessage: "embedded/other-model",
		ServiceModelRouter:        "notembedded/model",
	}
	warnings := migrateLegacyEmbeddedLLM(cfg)
	want := []string{
		`llm.service_models.commit_message ignored (dropped): "embedded/other-model" targets the removed embedded provider`,
		warnTitlePin,
	}
	if !slices.Equal(warnings, want) {
		t.Fatalf("warnings = %q, want %q", warnings, want)
	}
	wantRemaining := map[string]string{
		ServiceModelJudge:  "anthropic/claude-3-haiku",
		ServiceModelRouter: "notembedded/model",
	}
	if !reflect.DeepEqual(cfg.LLM.ServiceModels, wantRemaining) {
		t.Errorf("service_models = %v, want %v", cfg.LLM.ServiceModels, wantRemaining)
	}
}

// TestMigrateLegacyEmbeddedLLM_IsIdempotent: a second pass over an already
// migrated config reports nothing and changes nothing.
func TestMigrateLegacyEmbeddedLLM_IsIdempotent(t *testing.T) {
	result, err := LoadWithResult(writeConfigYAML(t, "llm:\n  default_model: \"embedded/Bonsai 2 27B\"\n  anthropic:\n    anthropic:\n      api_key: \"k\"\n      models: [\"claude-3-haiku\"]\n"+embeddedResidues))
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	before := *result.Config
	if warnings := migrateLegacyEmbeddedLLM(result.Config); len(warnings) != 0 {
		t.Fatalf("second pass warnings = %q, want none", warnings)
	}
	if !reflect.DeepEqual(*result.Config, before) {
		t.Fatal("the second pass mutated the config")
	}
}

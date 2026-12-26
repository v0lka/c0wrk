package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/v0lka/fl1nt/llm"
)

// Residues of the retired embedded local model in config.yaml. The section
// itself was `embedded_llm:`; while that section existed the app GENERATED
// the provider record under the openai_compatible key `embedded`, keyed its
// model override by the bare model name, and llm.default_model /
// llm.service_models pins referenced the composite id. The migration below
// drops each residue, one load warning per residue — but only behind the
// section, which is the one proof that the generator wrote them. The key
// `embedded` is no longer reserved: a provider under it that the section
// does not vouch for is the operator's own. See specs/domains/configuration.md.
const (
	legacyEmbeddedProviderName = "embedded"
	legacyEmbeddedModelName    = "Bonsai 2 27B"
)

// LegacyEmbeddedLLMConfig is the load-time mirror of the retired
// `embedded_llm:` section: yaml-decode only, so the migration can name what
// it drops. Arbitrary keys are accepted (the section carried install-state
// fields plus the auto_unload / tuning sub-sections), so a stale section can
// never fail the decode; no value is read from it. Never persisted.
type LegacyEmbeddedLLMConfig map[string]any

// migrateLegacyEmbeddedLLM removes every trace of the retired embedded local
// model from a loaded config — the legacy `embedded_llm:` section, the
// backend-generated `openai_compatible.embedded` record, the bare
// `llm.models."Bonsai 2 27B"` override, and every default_model /
// service_models pin that still targets the provider — reporting one load
// warning per residue (fail-soft: nothing here fails the load). A re-pointed
// default_model falls back to the first provider that still has an enabled
// model (allProviderEntries order, deterministic), so the load stays valid;
// with no model left the default stays empty and validate() names it. Must
// run after ApplyDefaults and before validate; warnings surface through
// configLoadErrors, mirroring migrateLegacyAutonomyMode.
//
// The legacy section is the SOLE provenance signal for the `embedded` key.
// It proves the removed generator ran on this config, so the record under
// that key is a residue whatever its model list, and so is the generator's
// model override. Without the section the key was never backend-owned — the
// generator deleted the record whenever the model was not installed, and the
// installed state lived only in the section — so a provider named `embedded`
// is the operator's own: it stays, with its override and every pin that
// targets it. Because the first save omits the section, the migration is
// naturally one-shot: a provider re-created under the key is never
// re-evaluated.
//
// Pins are keyed on the provider's EXISTENCE, not on the section: a pin
// naming `embedded` is re-pointed only when no `embedded` record remains
// (dropped above, or never written because the model was not installed). A
// record that survived keeps every pin targeting it; a pin with no record
// behind it cannot resolve and would otherwise fail validate().
func migrateLegacyEmbeddedLLM(cfg *Config) []string {
	var warnings []string

	if legacy := cfg.LegacyEmbeddedLLM; legacy != nil {
		detail := ""
		if keys := sortedLegacyKeys(*legacy); len(keys) > 0 {
			detail = " (" + strings.Join(keys, ", ") + ")"
		}
		warnings = append(warnings, fmt.Sprintf(
			"legacy embedded_llm section%s is no longer supported: the embedded local model was removed; it is dropped at the next save",
			detail))
		cfg.LegacyEmbeddedLLM = nil

		if _, ok := cfg.LLM.OpenAICompatible[legacyEmbeddedProviderName]; ok {
			delete(cfg.LLM.OpenAICompatible, legacyEmbeddedProviderName)
			warnings = append(warnings, fmt.Sprintf(
				"llm.openai_compatible.%s ignored (dropped): the backend-owned embedded provider was removed with the embedded local model",
				legacyEmbeddedProviderName))
		}

		if _, ok := cfg.LLM.Models[legacyEmbeddedModelName]; ok {
			delete(cfg.LLM.Models, legacyEmbeddedModelName)
			warnings = append(warnings, fmt.Sprintf(
				"llm.models.%q ignored (dropped): the override belonged to the removed embedded local model",
				legacyEmbeddedModelName))
		}
	}

	if _, hasRecord := cfg.LLM.OpenAICompatible[legacyEmbeddedProviderName]; hasRecord {
		return warnings
	}

	if previous := cfg.LLM.DefaultModel; targetsEmbeddedProvider(previous) {
		cfg.LLM.DefaultModel = cfg.LLM.firstEnabledCompositeModel()
		warning := fmt.Sprintf(
			"llm.default_model %q pointed at the removed embedded provider and was cleared", previous)
		if cfg.LLM.DefaultModel != "" {
			warning += fmt.Sprintf("; falling back to %q", cfg.LLM.DefaultModel)
		} else {
			warning += "; no other provider has an enabled model — set llm.default_model"
		}
		warnings = append(warnings, warning)
	}

	for _, key := range sortedServiceModelKeys(cfg.LLM.ServiceModels) {
		value := cfg.LLM.ServiceModels[key]
		if !targetsEmbeddedProvider(value) {
			continue
		}
		delete(cfg.LLM.ServiceModels, key)
		warnings = append(warnings, fmt.Sprintf(
			"llm.service_models.%s ignored (dropped): %q targets the removed embedded provider",
			key, value))
	}

	return warnings
}

// targetsEmbeddedProvider reports whether a composite "provider/model" id's
// provider part is the retired backend-owned provider (anything else —
// including a bare name — is left alone).
func targetsEmbeddedProvider(composite string) bool {
	provider, _, ok := llm.ParseCompositeModelID(composite)
	return ok && provider == legacyEmbeddedProviderName
}

// sortedLegacyKeys renders a decoded legacy section's top-level keys in
// sorted order, so the warning that names them is deterministic.
func sortedLegacyKeys(legacy LegacyEmbeddedLLMConfig) []string {
	keys := make([]string, 0, len(legacy))
	for key := range legacy {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// sortedServiceModelKeys lists the service-model override keys in sorted
// order, so the warnings produced while dropping them are deterministic.
func sortedServiceModelKeys(models map[string]string) []string {
	keys := make([]string, 0, len(models))
	for key := range models {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// firstEnabledCompositeModel returns the composite "provider/model" id of
// the first provider (in allProviderEntries order) that still has an enabled
// model, or "" when none does.
func (c *LLMConfig) firstEnabledCompositeModel() string {
	for _, entry := range c.allProviderEntries() {
		if len(entry.models) > 0 {
			return entry.name + "/" + entry.models[0]
		}
	}
	return ""
}

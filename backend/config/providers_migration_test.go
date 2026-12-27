package config

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The anthropic / chatgpt / kimi sections moved from a singleton record to a
// multi-instance map (providers_migration.go). These tests drive the REAL
// load pipeline (LoadWithResult) so the migration's position — after
// ApplyDefaults, before validate — is what keeps a pin left dangling by the
// typed-beats-compatible shadowing from failing the load.

// legacySingletonLLM carries all three sections in the retired singleton
// shape, with a default_model / service_models pin targeting the migrated
// "anthropic" instance.
const legacySingletonLLM = `llm:
  default_model: "anthropic/claude-3-haiku"
  anthropic:
    api_key: "anthropic-key"
    models: ["claude-3-haiku"]
  chatgpt:
    api_key: "openai-key"
    models: ["gpt-4o"]
  kimi:
    api_key: "moonshot-key"
    models: ["k3"]
  service_models:
    title: "anthropic/claude-3-haiku"
`

// warnSingleton returns the migration warning for a singleton-shaped
// section, in the exact wording providers_migration.go emits.
func warnSingleton(section string) string {
	return `llm.` + section + ` was written in the retired singleton shape; it is migrated to the same-named typed instance "` + section + `" and the next save persists the multi-instance form`
}

// TestMigrateLegacyProviders_SingletonToInstance is the acceptance scenario:
// an old YAML with all three singletons loads without error, each section
// becomes the same-named typed instance, and default_model /
// service_models keep resolving against it.
func TestMigrateLegacyProviders_SingletonToInstance(t *testing.T) {
	result, err := LoadWithResult(writeConfigYAML(t, legacySingletonLLM))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a config with legacy singletons must load", err)
	}
	cfg := result.Config

	wantWarnings := []string{
		warnSingleton("anthropic"),
		warnSingleton("chatgpt"),
		warnSingleton("kimi"),
	}
	if !slices.Equal(result.LoadErrors, wantWarnings) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, wantWarnings)
	}

	// Every singleton landed under its own section name.
	for _, section := range []string{"anthropic", "chatgpt", "kimi"} {
		if _, ok := typedInstance(cfg, section); !ok {
			t.Errorf("instance %q missing after migration", section)
		}
	}
	if got := cfg.LLM.Anthropic["anthropic"].APIKey; got != "anthropic-key" {
		t.Errorf("migrated anthropic APIKey = %q, want %q", got, "anthropic-key")
	}
	if got := cfg.LLM.Kimi["kimi"].Auth.Region; got != KimiRegionGlobal {
		t.Errorf("migrated kimi Auth.Region = %q, want the ApplyDefaults seed %q", got, KimiRegionGlobal)
	}

	// The migration markers are consumed: they never leak into a save path
	// or a second migration run.
	if len(cfg.LLM.legacyProviderSections) != 0 {
		t.Errorf("legacyProviderSections = %v, want empty after the migration ran", cfg.LLM.legacyProviderSections)
	}

	// The pins keep resolving against the migrated instance.
	provider, model, err := cfg.LLM.ResolveDefaultModelProvider()
	if err != nil {
		t.Fatalf("ResolveDefaultModelProvider on the migrated instance: %v", err)
	}
	if provider.Name != "anthropic" || model != "claude-3-haiku" {
		t.Errorf("resolved provider/model = %q/%q, want anthropic/claude-3-haiku", provider.Name, model)
	}
	if pin := cfg.LLM.ServiceModels["title"]; pin != "anthropic/claude-3-haiku" {
		t.Errorf("service_models.title = %q, want the pin preserved", pin)
	}
}

// typedInstance reports whether name is an instance of one of the three
// typed sections (test-side mirror of typedProviderSection).
func typedInstance(cfg *Config, name string) (any, bool) {
	if _, ok := cfg.LLM.Anthropic[name]; ok {
		return cfg.LLM.Anthropic[name], true
	}
	if _, ok := cfg.LLM.ChatGPT[name]; ok {
		return cfg.LLM.ChatGPT[name], true
	}
	if _, ok := cfg.LLM.Kimi[name]; ok {
		return cfg.LLM.Kimi[name], true
	}
	return nil, false
}

// findMappingValue walks a decoded YAML node tree along the given keys and
// returns the value node of the last key, or nil when any level is missing
// or not a mapping.
func findMappingValue(node *yaml.Node, keys ...string) *yaml.Node {
	if node == nil {
		return nil
	}
	current := node
	if current.Kind == yaml.DocumentNode {
		if len(current.Content) == 0 {
			return nil
		}
		current = current.Content[0]
	}
	for len(keys) > 0 {
		if current.Kind != yaml.MappingNode {
			return nil
		}
		key := keys[0]
		found := false
		for i := 0; i+1 < len(current.Content); i += 2 {
			if current.Content[i].Value == key {
				current = current.Content[i+1]
				found = true
				break
			}
		}
		if !found {
			return nil
		}
		keys = keys[1:]
	}
	return current
}

// TestMigrateLegacyProviders_OneShotOnSave pins the one-shot property: the
// FIRST save rewrites the YAML into the map shape, and a reload of the
// rewritten file produces no migration warnings — an already-migrated
// config never re-enters the legacy path.
func TestMigrateLegacyProviders_OneShotOnSave(t *testing.T) {
	path := writeConfigYAML(t, legacySingletonLLM)

	first, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	if len(first.LoadErrors) == 0 {
		t.Fatal("the legacy load must warn about the singleton rewrite")
	}
	if err := Save(first.Config, path); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// The persisted shape is the map form: the anthropic section is a
	// mapping of instances, not a flat singleton record (asserted on the
	// node tree, so the file's indent policy cannot mask the shape).
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse saved config: %v", err)
	}
	anthropicSection := findMappingValue(&doc, "llm", "anthropic")
	if anthropicSection == nil || anthropicSection.Kind != yaml.MappingNode {
		t.Fatalf("saved llm.anthropic is not a mapping:\n%s", data)
	}
	instance := findMappingValue(anthropicSection, "anthropic")
	if instance == nil || instance.Kind != yaml.MappingNode {
		t.Fatalf("saved llm.anthropic has no anthropic instance record:\n%s", data)
	}
	if findMappingValue(instance, "api_key") == nil {
		t.Fatalf("the migrated api_key did not survive the save:\n%s", data)
	}

	second, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("reload after save: %v", err)
	}
	if len(second.LoadErrors) != 0 {
		t.Errorf("reload warnings = %v, want none — the migration must be one-shot", second.LoadErrors)
	}
	if got := second.Config.LLM.Anthropic["anthropic"].APIKey; got != "anthropic-key" {
		t.Errorf("reloaded APIKey = %q, want %q", got, "anthropic-key")
	}
}

// TestMigrateLegacyProviders_TypedBeatsCompatible pins the conflict rule: a
// typed instance takes precedence over a compatible entry of the same name —
// the shadowed entry stays in the YAML, disappears from every provider
// enumeration, and the load surfaces one warning. A default_model pin that
// still resolves against the typed instance is left untouched — behind the
// kept-pin advisory, because the shadowing silently re-aimed it.
func TestMigrateLegacyProviders_TypedBeatsCompatible(t *testing.T) {
	src := `llm:
  default_model: "kimi/k3"
  kimi:
    kimi:
      api_key: "typed-key"
      models: ["k3"]
  openai_compatible:
    kimi:
      base_url: "https://compat.example/v1"
      api_key: "compat-key"
      models: ["legacy-model"]
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a name conflict loads fail-soft, not as an error", err)
	}
	cfg := result.Config

	want := []string{
		`llm.openai_compatible.kimi is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed`,
		`llm.default_model kept: "kimi/k3" targets the compatible provider shadowed by the typed instance of the same name — verify the pin still targets the intended provider`,
	}
	if !slices.Equal(result.LoadErrors, want) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
	}

	// Exactly one "kimi" is enumerated — the typed one.
	var enumerated []ProviderWithModels
	for _, p := range cfg.LLM.GetAllProviderConfigs() {
		if p.Name == "kimi" {
			enumerated = append(enumerated, p)
		}
	}
	if len(enumerated) != 1 {
		t.Fatalf("enumerated %d kimi providers, want exactly 1", len(enumerated))
	}
	if got := enumerated[0].APIKey; got != "typed-key" {
		t.Errorf("enumerated kimi APIKey = %q, want the typed instance's %q", got, "typed-key")
	}
	if len(enumerated[0].Models) != 1 || enumerated[0].Models[0] != "k3" {
		t.Errorf("enumerated kimi Models = %v, want [k3]", enumerated[0].Models)
	}

	// The shadowed record stays in the YAML (in memory: in the map).
	compat, ok := cfg.LLM.OpenAICompatible["kimi"]
	if !ok {
		t.Fatal("the shadowed compatible record must stay in the config file's data")
	}
	if compat.APIKey != "compat-key" {
		t.Errorf("shadowed compatible APIKey = %q, want %q", compat.APIKey, "compat-key")
	}

	// A pin the typed instance satisfies resolves untouched.
	if provider, model, err := cfg.LLM.ResolveDefaultModelProvider(); err != nil || provider.Name != "kimi" || model != "k3" {
		t.Errorf("ResolveDefaultModelProvider = %q/%q, %v — want kimi/k3 with no error", provider.Name, model, err)
	}
}

// TestProviderShadowingWarnings_BothCompatibleSections pins the per-record
// warning contract: a typed instance whose name both compatible sections
// carry shadows TWO records (the name-uniqueness gate skips shadowed names,
// so the config stays valid), and every hidden record warns under its own
// section label — none disappears silently behind a differently-labeled
// sibling's warning.
func TestProviderShadowingWarnings_BothCompatibleSections(t *testing.T) {
	src := `llm:
  default_model: "kimi/k3"
  kimi:
    kimi:
      api_key: "typed-key"
      models: ["k3"]
  openai_compatible:
    kimi:
      base_url: "https://openai-compat.example/v1"
      api_key: "openai-compat-key"
      models: ["legacy-model"]
  anthropic_compatible:
    kimi:
      base_url: "https://anthropic-compat.example"
      api_key: "anthropic-compat-key"
      models: ["legacy-model"]
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — shadowed names are exempt from the uniqueness gate", err)
	}

	shadowWarnings := []string{
		`llm.openai_compatible.kimi is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed`,
		`llm.anthropic_compatible.kimi is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed`,
	}
	want := slices.Concat(shadowWarnings,
		[]string{`llm.default_model kept: "kimi/k3" targets the compatible provider shadowed by the typed instance of the same name — verify the pin still targets the intended provider`})
	if !slices.Equal(result.LoadErrors, want) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
	}

	// The direct reporter agrees with the load report's shadowing half.
	if got := ProviderShadowingWarnings(&result.Config.LLM); !slices.Equal(got, shadowWarnings) {
		t.Errorf("ProviderShadowingWarnings =\n%q\nwant\n%q", got, shadowWarnings)
	}

	// Both records stay in the config data; only the typed instance enumerates.
	if _, ok := result.Config.LLM.OpenAICompatible["kimi"]; !ok {
		t.Error("the shadowed openai_compatible record must stay in the config file's data")
	}
	if _, ok := result.Config.LLM.AnthropicCompatible["kimi"]; !ok {
		t.Error("the shadowed anthropic_compatible record must stay in the config file's data")
	}
	for _, p := range result.Config.LLM.GetAllProviderConfigs() {
		if p.Name == "kimi" && p.APIKey != "typed-key" {
			t.Errorf("enumerated kimi APIKey = %q, want the typed instance's %q", p.APIKey, "typed-key")
		}
	}
}

// TestMigrateLegacyProviders_ShadowedPinsReconciled covers the fail-soft pin
// reconciliation: a default_model left dangling by the shadowing falls back
// to the first provider with an enabled model, and a service_models pin
// naming the shadowed provider is kept with a warning (the name still
// resolves — to the typed instance).
func TestMigrateLegacyProviders_ShadowedPinsReconciled(t *testing.T) {
	src := `llm:
  default_model: "kimi/legacy-model"
  anthropic:
    anthropic:
      api_key: "k"
      models: ["claude-3-haiku"]
  kimi:
    kimi:
      api_key: "typed-key"
      models: ["k3"]
  openai_compatible:
    kimi:
      base_url: "https://compat.example/v1"
      api_key: "compat-key"
      models: ["legacy-model"]
  service_models:
    judge: "kimi/legacy-model"
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	cfg := result.Config

	want := []string{
		`llm.openai_compatible.kimi is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed`,
		`llm.default_model "kimi/legacy-model" pointed at the compatible provider "kimi" shadowed by the typed instance of the same name and was re-pointed to "anthropic/claude-3-haiku"`,
		`llm.service_models.judge kept: "kimi/legacy-model" targets the compatible provider shadowed by the typed instance of the same name — verify the pin still resolves`,
	}
	if !slices.Equal(result.LoadErrors, want) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
	}
	if cfg.LLM.DefaultModel != "anthropic/claude-3-haiku" {
		t.Errorf("DefaultModel = %q, want the fail-soft fallback", cfg.LLM.DefaultModel)
	}
	if pin := cfg.LLM.ServiceModels["judge"]; pin != "kimi/legacy-model" {
		t.Errorf("service_models.judge = %q, want the pin kept", pin)
	}
}

// TestMigrateLegacyProviders_ShadowedPinWithNoEnabledModelsNamesTheCause
// pins the degenerate re-point corner: the shadowed pin cannot be
// re-pointed because NO provider exposes an enabled model (the kept
// singleton carried none; the shadowed record's models leave every
// enumeration), so the pin is cleared and validate refuses the load with
// the generic "is not set" refusal — the dedicated migration warning is
// what names the shadowing cause and the rename-one-side remedy.
func TestMigrateLegacyProviders_ShadowedPinWithNoEnabledModelsNamesTheCause(t *testing.T) {
	src := `llm:
  default_model: "kimi/legacy-model"
  kimi:
    api_key: "typed-key"
    models: []
  openai_compatible:
    kimi:
      base_url: "https://compat.example/v1"
      api_key: "compat-key"
      models: ["legacy-model"]
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err == nil {
		t.Fatal("LoadWithResult succeeded — with no enabled model anywhere the cleared pin must fail validate")
	}
	if !strings.Contains(err.Error(), "llm.default_model is not set") {
		t.Errorf("load error %q does not name the generic refusal", err)
	}
	want := []string{
		warnSingleton("kimi"),
		`llm.openai_compatible.kimi is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed`,
		`llm.default_model "kimi/legacy-model" pointed at the compatible provider "kimi" shadowed by the typed instance of the same name; no provider exposes an enabled model, so the pin was cleared and the load will refuse it — rename the typed instance or the shadowed compatible record so the record's models resolve, then set llm.default_model`,
		"Config validation failed: llm.default_model is not set",
	}
	if !slices.Equal(result.LoadErrors, want) {
		t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
	}
	if result.Config.LLM.DefaultModel != "" {
		t.Errorf("DefaultModel = %q, want cleared", result.Config.LLM.DefaultModel)
	}
}

// TestMigrateLegacyProviders_NestedMergeInsideInstanceRecord pins the
// record-level merge: a merge key INSIDE an instance record resolves
// against the record's own decode (explicit keys win over merged ones), so
// shared credentials anchor once and per-instance overrides layer on top —
// the shape the section-level merge gate deliberately lets through.
func TestMigrateLegacyProviders_NestedMergeInsideInstanceRecord(t *testing.T) {
	doc := `llm:
  default_model: "work/m"
  creds: &creds
    api_key: "moonshot-key"
    models: ["m"]
  kimi:
    work:
      <<: *creds
      api_key: "work-key"
    eu:
      <<: *creds
`
	result, err := LoadWithResult(writeConfigYAML(t, doc))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a merge inside instance records must decode", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none", result.LoadErrors)
	}
	work := result.Config.LLM.Kimi["work"]
	if work.APIKey != "work-key" || len(work.Models) != 1 || work.Models[0] != "m" {
		t.Errorf("work = %+v, want the explicit api_key over the merged models", work)
	}
	eu := result.Config.LLM.Kimi["eu"]
	if eu.APIKey != "moonshot-key" || len(eu.Models) != 1 || eu.Models[0] != "m" {
		t.Errorf("eu = %+v, want the fully merged record", eu)
	}
}

// TestDefaultModelShadowPinWarnings recomputes the kept-pin advisory from a
// live config: a default_model whose composite provider names a compatible
// record shadowed by the typed instance of the same name is reported once —
// but only while it still resolves (against the typed instance); the
// dangling variant is the load pipeline's re-point, which warns separately,
// and an unshadowed (or absent) pin has nothing to report.
func TestDefaultModelShadowPinWarnings(t *testing.T) {
	live := func(defaultModel string) *LLMConfig {
		return &LLMConfig{
			DefaultModel: defaultModel,
			Kimi: map[string]KimiConfig{
				"kimi": {APIKey: "typed-key", Models: []string{"k3"}},
			},
			OpenAICompatible: map[string]OpenAICompatibleConfig{
				"kimi": {BaseURL: "https://compat.example/v1", APIKey: "compat-key", Models: []string{"legacy-model"}},
			},
		}
	}

	want := `llm.default_model kept: "kimi/k3" targets the compatible provider shadowed by the typed instance of the same name — verify the pin still targets the intended provider`

	// Shadowed and still resolving: one advisory naming the pin.
	if got := DefaultModelShadowPinWarnings(live("kimi/k3")); !slices.Equal(got, []string{want}) {
		t.Errorf("shadowed resolving pin =\n%q\nwant\n%q", got, []string{want})
	}

	// Shadowed but dangling: the load pipeline's re-point owns that case.
	if got := DefaultModelShadowPinWarnings(live("kimi/legacy-model")); got != nil {
		t.Errorf("shadowed dangling pin = %q, want none (the re-point warning owns it)", got)
	}

	// The compatible record renamed — nothing shadowed, nothing to report.
	noShadow := live("kimi/k3")
	noShadow.OpenAICompatible = nil
	if got := DefaultModelShadowPinWarnings(noShadow); got != nil {
		t.Errorf("unshadowed pin = %q, want none", got)
	}

	// Degenerate inputs stay silent.
	if got := DefaultModelShadowPinWarnings(nil); got != nil {
		t.Errorf("nil config = %q, want none", got)
	}
	if got := DefaultModelShadowPinWarnings(live("")); got != nil {
		t.Errorf("empty pin = %q, want none", got)
	}
}

// TestKeepOrDropLegacySingleton_AbsentInstanceIsSilent pins the defensive
// branch: a rewritten-section marker whose instance is absent cannot arise
// via the load pipeline (the decode always materializes the one-entry map),
// and if a future caller ever reaches it the answer is silence — a record
// that does not exist has nothing to migrate, and a migration warning
// naming an unmaterialized instance would lie.
func TestKeepOrDropLegacySingleton_AbsentInstanceIsSilent(t *testing.T) {
	section := map[string]AnthropicConfig{}
	kept, knobs := keepOrDropLegacySingleton(section, "anthropic",
		func(AnthropicConfig) bool { return true },
		func(AnthropicConfig) string { return "SHOULD-NOT-BE-RENDERED" })
	if kept || knobs != "" {
		t.Errorf("keepOrDropLegacySingleton on an absent instance = (%v, %q), want (false, \"\")", kept, knobs)
	}
}

// TestMigrateLegacyProviders_AliasedSingletonSections pins the alias-aware
// shape checks: a provider section arriving as a YAML alias of an anchored
// mapping goes through the same singleton rewrite (and the same
// ambiguous-shape error) as the inline mapping — the raw decode that would
// surface instead fails with a map-form error naming neither the section
// nor the key.
func TestMigrateLegacyProviders_AliasedSingletonSections(t *testing.T) {
	t.Run("singleton alias rewrites like the inline record", func(t *testing.T) {
		src := `llm:
  default_model: "kimi/k3"
  kimi: &legacy
    api_key: "moonshot-key"
    models: ["k3"]
  anthropic: *legacy
`
		result, err := LoadWithResult(writeConfigYAML(t, src))
		if err != nil {
			t.Fatalf("LoadWithResult: %v — an aliased singleton must rewrite like the inline one", err)
		}
		want := []string{warnSingleton("anthropic"), warnSingleton("kimi")}
		if !slices.Equal(result.LoadErrors, want) {
			t.Fatalf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
		}
		if got := result.Config.LLM.Anthropic["anthropic"].APIKey; got != "moonshot-key" {
			t.Errorf("aliased anthropic instance APIKey = %q, want the anchor's %q", got, "moonshot-key")
		}
		if got := result.Config.LLM.Kimi["kimi"].APIKey; got != "moonshot-key" {
			t.Errorf("anchored kimi instance APIKey = %q, want %q", got, "moonshot-key")
		}
	})

	t.Run("ambiguous alias names the section", func(t *testing.T) {
		src := `llm:
  notes: &legacy
    api_key: "k"
    mystery: 1
  anthropic: *legacy
`
		_, err := LoadWithResult(writeConfigYAML(t, src))
		if err == nil {
			t.Fatal("LoadWithResult succeeded, want the ambiguous-singleton error for the aliased section")
		}
		for _, want := range []string{"llm.anthropic", `"mystery"`, "llm.anthropic.<name>"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("load error %q does not mention %q", err, want)
			}
		}
	})
}

// TestMigrateLegacyProviders_InstanceNamedLikeALegacyKey pins the shape
// disambiguation: a map-form instance named after a singleton field
// ("api_key") holds a MAPPING where the singleton wanted a scalar, so it is
// never mistaken for a legacy record — and it validates like any instance.
func TestMigrateLegacyProviders_InstanceNamedLikeALegacyKey(t *testing.T) {
	src := `llm:
  default_model: "api_key/m"
  anthropic:
    api_key:
      api_key: "k"
      models: ["m"]
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a mapping value under api_key is an instance, not a singleton", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none (the section is map-form)", result.LoadErrors)
	}
	inst, ok := result.Config.LLM.Anthropic["api_key"]
	if !ok || inst.APIKey != "k" {
		t.Errorf("instance api_key = %+v (present %t), want APIKey k", inst, ok)
	}
}

// TestValidateProviderInstanceNames covers the name contract: the pattern
// ^[a-zA-Z][a-zA-Z0-9_-]*$ for typed instances, and uniqueness across all
// five provider sections — typed-vs-typed and compatible-vs-compatible
// duplicates fail the load, while the typed-vs-compatible case is the
// shadowing warning, not an error.
func TestValidateProviderInstanceNames(t *testing.T) {
	t.Run("pattern", func(t *testing.T) {
		for name, want := range map[string]bool{
			"anthropic": true,
			"Work-2":    true,
			"a_b-c9":    true,
			"1abc":      false,
			"-lead":     false,
			"a b":       false,
			"":          false,
			"ключ":      false,
		} {
			if got := validProviderInstanceName(name); got != want {
				t.Errorf("validProviderInstanceName(%q) = %t, want %t", name, got, want)
			}
		}
	})

	t.Run("typed duplicate across sections fails", func(t *testing.T) {
		src := `llm:
  default_model: "x/m"
  anthropic:
    x:
      api_key: "k"
      models: ["m"]
  kimi:
    x:
      api_key: "k"
      models: ["m"]
`
		_, err := LoadWithResult(writeConfigYAML(t, src))
		if err == nil {
			t.Fatal("two typed instances may not share a name across sections")
		}
		if !strings.Contains(err.Error(), `provider name "x" is defined more than once`) {
			t.Errorf("err = %v, want it to name the duplicate provider", err)
		}
		if !strings.Contains(err.Error(), "llm.anthropic.x") || !strings.Contains(err.Error(), "llm.kimi.x") {
			t.Errorf("err = %v, want it to name both defining sections", err)
		}
	})

	t.Run("case-variant typed names fail", func(t *testing.T) {
		src := `llm:
  default_model: "Work/m"
  kimi:
    Work:
      api_key: "k"
      models: ["m"]
    work:
      api_key: "k2"
      models: ["m"]
`
		_, err := LoadWithResult(writeConfigYAML(t, src))
		if err == nil {
			t.Fatal("typed instance names differing only in case must fail validation")
		}
		for _, want := range []string{`differ only in case`, `"Work"`, `"work"`, "llm.kimi"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to mention %q", err, want)
			}
		}
	})

	t.Run("compatible duplicate across sections fails", func(t *testing.T) {
		src := `llm:
  default_model: "anthropic/m"
  anthropic:
    anthropic:
      api_key: "k"
      models: ["m"]
  openai_compatible:
    dup:
      base_url: "https://a.example/v1"
      models: ["m"]
  anthropic_compatible:
    dup:
      base_url: "https://b.example"
      models: ["m"]
`
		_, err := LoadWithResult(writeConfigYAML(t, src))
		if err == nil {
			t.Fatal("the same compatible name in both compatible sections must fail validation")
		}
		if !strings.Contains(err.Error(), `provider name "dup" is defined more than once`) {
			t.Errorf("err = %v, want it to name the duplicate provider", err)
		}
	})

	t.Run("bad typed instance name fails with the pattern named", func(t *testing.T) {
		src := `llm:
  default_model: "anthropic/m"
  anthropic:
    anthropic:
      api_key: "k"
      models: ["m"]
    "2nd-account":
      models: ["m"]
`
		_, err := LoadWithResult(writeConfigYAML(t, src))
		if err == nil {
			t.Fatal("an instance name starting with a digit must fail the load")
		}
		if !strings.Contains(err.Error(), `llm.anthropic."2nd-account" is not a valid provider instance name`) {
			t.Errorf("err = %v, want it to name the section, the instance and the pattern", err)
		}
	})
}

// TestUnmarshalYAML_MapShapeRoundTrip verifies the custom decode hook keeps
// the map shape lossless: marshal → unmarshal round-trips every instance,
// and no legacy markers appear for map-form documents.
func TestUnmarshalYAML_MapShapeRoundTrip(t *testing.T) {
	cfg := &Config{}
	src := `llm:
  default_model: "work/m"
  anthropic:
    work:
      api_key: "k"
      models: ["m"]
    anthropic:
      api_key: "k2"
      models: ["m2"]
`
	if err := yaml.Unmarshal([]byte(src), cfg); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if len(cfg.LLM.legacyProviderSections) != 0 {
		t.Errorf("legacyProviderSections = %v, want none for a map-form document", cfg.LLM.legacyProviderSections)
	}
	if len(cfg.LLM.Anthropic) != 2 {
		t.Fatalf("Anthropic instances = %d, want 2", len(cfg.LLM.Anthropic))
	}

	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("yaml.Marshal: %v", err)
	}
	var restored Config
	if err := yaml.Unmarshal(data, &restored); err != nil {
		t.Fatalf("round-trip yaml.Unmarshal: %v", err)
	}
	if len(restored.LLM.Anthropic) != 2 || restored.LLM.Anthropic["work"].APIKey != "k" || restored.LLM.Anthropic["anthropic"].APIKey != "k2" {
		t.Errorf("round-tripped instances = %+v, want work/anthropic preserved", restored.LLM.Anthropic)
	}
}

// TestMigrateLegacyProviders_AmbiguousSingletonNamesTheStrayKey pins the
// ambiguous-singleton diagnosis: a section carrying the singleton fields
// alongside a key the singleton shape does not define fails the load with
// an error naming the section, the offending key and the map-form remedy.
// Before ADR-171 the non-strict decode silently ignored such fields, so a
// pre-migration file is the likeliest source of this shape — and decoding
// it as the map form would surface only "cannot unmarshal !!str into
// config.AnthropicConfig", naming neither.
func TestMigrateLegacyProviders_AmbiguousSingletonNamesTheStrayKey(t *testing.T) {
	doc := `llm:
  anthropic:
    api_key: "anthropic-key"
    models: ["claude-3-haiku"]
    base_url: "https://example.invalid"
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the ambiguous-singleton error")
	}
	for _, want := range []string{"llm.anthropic", `"base_url"`, "llm.anthropic.<name>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}
}

// TestMigrateLegacyProviders_AmbiguousSingletonAuthNamesTheStrayKey pins
// the auth-record half of the diagnosis: unknown keys inside the singleton
// auth record are named with their section path and the supported key set,
// not the generic top-level wording.
func TestMigrateLegacyProviders_AmbiguousSingletonAuthNamesTheStrayKey(t *testing.T) {
	doc := `llm:
  kimi:
    api_key: "moonshot-key"
    auth:
      mode: oauth
      bogus: true
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the ambiguous-auth error")
	}
	for _, want := range []string{`llm.kimi.auth`, `"bogus"`, `"mode"`, `"region"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}
}

// TestMigrateLegacyProviders_AnthropicMappingAuthPreemptsTheStrayKey pins
// the diagnosis layering: an anthropic auth mapping alongside singleton
// fields is unrepresentable whatever its content, so the shape diagnosis
// fires before the ambiguous-auth stray-key detail (the chatgpt and kimi
// per-family stray-key notes stay pinned by NamesTheStrayKey) — the
// remediation it names (drop the auth key, or write map-form instances)
// removes the stray key with it.
func TestMigrateLegacyProviders_AnthropicMappingAuthPreemptsTheStrayKey(t *testing.T) {
	doc := `llm:
  anthropic:
    api_key: "anthropic-key"
    auth:
      mode: oauth
      bogus: true
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the auth-shape error")
	}
	for _, want := range []string{`llm.anthropic.auth`, `"api_key"`, "no auth field"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}
}

// TestMigrateLegacyProviders_ScalarAuthNamesTheSection pins the non-mapping
// auth diagnosis: a scalar or sequence under a section's top-level auth key
// fails the load naming the section path and the singleton auth fields,
// instead of the generic decode error the wrapped singleton surfaces
// ("cannot unmarshal !!str into config.ChatGPTAuthConfig") or the silent
// key loss an anthropic section suffers.
func TestMigrateLegacyProviders_ScalarAuthNamesTheSection(t *testing.T) {
	for _, tc := range []struct{ name, section, record, want string }{
		{"chatgpt scalar", "chatgpt", "api_key: \"k\"\n    auth: oauth", `llm.chatgpt.auth holds a scalar or sequence`},
		{"kimi sequence", "kimi", "auth: [oauth]", `llm.kimi.auth holds a scalar or sequence`},
		{"anthropic scalar", "anthropic", "api_key: \"k\"\n    auth: oauth", "the anthropic singleton record has no auth field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "llm:\n  " + tc.section + ":\n    " + tc.record + "\n"
			_, err := LoadWithResult(writeConfigYAML(t, doc))
			if err == nil {
				t.Fatal("LoadWithResult succeeded, want the auth-shape error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("load error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestMigrateLegacyProviders_AnthropicMappingAuthWithSingletonFields pins
// the mapping-auth diagnosis: a fully-known auth mapping — the shape the
// chatgpt and kimi singleton records legally carry — next to anthropic
// singleton fields used to wrap as the singleton and silently lose the
// record at the wrap decode (the anthropic singleton has no auth field).
// The load now fails naming the section path, the singleton fields and the
// remedy; a mapping-only section stays a legal map-form instance named
// "auth".
func TestMigrateLegacyProviders_AnthropicMappingAuthWithSingletonFields(t *testing.T) {
	doc := `llm:
  anthropic:
    api_key: "k"
    models: ["claude-3-haiku"]
    auth:
      mode: oauth
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the anthropic auth-mapping error")
	}
	for _, want := range []string{"llm.anthropic.auth", `"api_key"`, `"models"`, "no auth field"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}

	// The same mapping without singleton fields is an instance literally
	// named "auth" — the legal map form whose records the decode owns.
	legal := `llm:
  default_model: "other/m"
  openai_compatible:
    other:
      base_url: "https://other.example/v1"
      api_key: "other-key"
      models: ["m"]
  anthropic:
    auth:
      api_key: "k"
      models: ["claude-3-haiku"]
`
	result, err := LoadWithResult(writeConfigYAML(t, legal))
	if err != nil {
		t.Fatalf("LoadWithResult failed on the map-form instance named auth: %v", err)
	}
	if _, ok := result.Config.LLM.Anthropic["auth"]; !ok {
		t.Fatalf("the map-form instance named auth did not survive: %+v", result.Config.LLM.Anthropic)
	}
}

// TestMigrateLegacyProviders_MixedSingletonAndRecordsLoadStops pins the
// mixed-section diagnosis: the singleton auth record standing beside a
// map-form instance record named like a singleton field fails
// isLegacyProviderSection, but it used to pass the classifier silently —
// the map decode materialized TWO garbage instances ("auth" carrying an
// unknown "mode" key the non-strict decode drops, and the record-named
// entry), and the operator's subscription mode vanished without a
// warning. The load now fails naming both halves and the one-shape
// remedy; a mapping-only entry named like a singleton field stays the
// legal map form.
func TestMigrateLegacyProviders_MixedSingletonAndRecordsLoadStops(t *testing.T) {
	doc := `llm:
  chatgpt:
    auth:
      mode: oauth
    models:
      main:
        api_key: "chatgpt-key"
        models: ["gpt-5"]
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the mixed-section error")
	}
	for _, want := range []string{"llm.chatgpt", `"auth"`, `"models"`, "either the one singleton record or a map of instance records", "llm.chatgpt.<name>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}

	// The same record-named entry WITHOUT singleton fields is the legal
	// map form: an instance literally named "models" whose record decodes
	// like any instance record.
	legal := `llm:
  default_model: "other/m"
  openai_compatible:
    other:
      base_url: "https://other.example/v1"
      api_key: "other-key"
      models: ["m"]
  chatgpt:
    models:
      api_key: "chatgpt-key"
      models: ["gpt-5"]
`
	result, err := LoadWithResult(writeConfigYAML(t, legal))
	if err != nil {
		t.Fatalf("LoadWithResult failed on the map-form instance named models: %v", err)
	}
	if inst, ok := result.Config.LLM.ChatGPT["models"]; !ok || inst.APIKey != "chatgpt-key" {
		t.Fatalf("the map-form instance named models did not survive: %+v", result.Config.LLM.ChatGPT)
	}
}

// TestMigrateLegacyProviders_ScalarFieldBesideRecordsNamesBothHalves pins
// the scalar-field half of the mixed-section diagnosis: a scalar
// singleton field beside a map-form record named like a singleton field
// used to surface only the generic decode error ("cannot unmarshal !!str
// into config.KimiConfig" — a scalar cannot be an instance record),
// naming neither the section nor the key; the load now fails naming both
// singleton halves.
func TestMigrateLegacyProviders_ScalarFieldBesideRecordsNamesBothHalves(t *testing.T) {
	doc := `llm:
  kimi:
    api_key: "moonshot-key"
    models:
      main:
        api_key: "moonshot-key"
        models: ["m"]
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the mixed-section error")
	}
	for _, want := range []string{"llm.kimi", `"api_key"`, `"models"`, "llm.kimi.<name>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}
}

// TestMigrateLegacyProviders_NonScalarUnderKnownAuthKeyLoadStops pins the
// auth-record half of the terminal diagnosis: a mapping or sequence under
// a KNOWN singleton auth key is a shape no provider form represents — the
// singleton auth record holds only scalars, and the map form names
// instances at the section's top level, not inside the auth record.
// Before the terminal load-stop such a section decoded into a garbage
// instance literally named "auth" whose non-scalar the non-strict decode
// silently dropped.
func TestMigrateLegacyProviders_NonScalarUnderKnownAuthKeyLoadStops(t *testing.T) {
	for _, tc := range []struct{ name, section, value string }{
		{"chatgpt mapping under mode", "chatgpt", "\n        main:\n          api_key: \"k\"\n          models: [\"m\"]"},
		{"kimi sequence under mode", "kimi", "[global]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "llm:\n  " + tc.section + ":\n    auth:\n      mode: " + tc.value + "\n"
			_, err := LoadWithResult(writeConfigYAML(t, doc))
			if err == nil {
				t.Fatal("LoadWithResult succeeded, want the auth-record error")
			}
			for _, want := range []string{"llm." + tc.section + ".auth", `"mode"`, "llm." + tc.section + ".<name>"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("load error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// TestMigrateLegacyProviders_MergeKeySingletonNamesTheMerge pins the
// merge-key diagnosis: a merge key anchoring singleton-shaped fields into
// a provider section cannot produce instance records (its values are
// scalars and sequences), so the merged keys would decode into the
// instance set as scalar garbage — the load fails with an error naming
// the section, the merge key and the map-of-records remedy (the generic
// decode error names neither).
func TestMigrateLegacyProviders_MergeKeySingletonNamesTheMerge(t *testing.T) {
	doc := `llm:
  credentials: &creds
    api_key: "anthropic-key"
    models: ["claude-3-haiku"]
  anthropic:
    <<: *creds
    output_token_reserve: 100
`
	_, err := LoadWithResult(writeConfigYAML(t, doc))
	if err == nil {
		t.Fatal("LoadWithResult succeeded, want the merge-key error")
	}
	for _, want := range []string{"llm.anthropic", "<<", "merge key", "instance records"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error %q does not mention %q", err, want)
		}
	}
}

// TestMigrateLegacyProviders_MergeKeyInstanceAnchorDecodes pins the merge
// gate's narrow scope: yaml.v3 DOES resolve a section-level merge whose
// anchor holds instance records — into the map decode exactly like the
// inlined records — so the load succeeds and the instances materialize;
// only an anchor that cannot produce instance records is load-stopped
// (MergeKeySingletonNamesTheMerge).
func TestMigrateLegacyProviders_MergeKeyInstanceAnchorDecodes(t *testing.T) {
	doc := `llm:
  default_model: "work/m"
  shared: &shared
    work:
      api_key: "moonshot-key"
      models: ["m"]
  kimi:
    <<: *shared
`
	result, err := LoadWithResult(writeConfigYAML(t, doc))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — an instances-map anchor must decode", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none", result.LoadErrors)
	}
	inst, ok := result.Config.LLM.Kimi["work"]
	if !ok || inst.APIKey != "moonshot-key" || len(inst.Models) != 1 || inst.Models[0] != "m" {
		t.Errorf("merged kimi instance work = %+v (present %t), want the anchored record", inst, ok)
	}
}

// TestIsLegacyProviderSection_AuthValuesAreScalars pins the auth-shape
// boundary: a mapping or sequence under a known auth key is a map-form
// record, not the singleton shape — wrapping it would decode (and fail)
// under a doubled section path that does not exist in the document.
func TestIsLegacyProviderSection_AuthValuesAreScalars(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want bool
	}{
		{"scalar mode", "auth:\n  mode: oauth\n", true},
		{"scalar mode and region", "auth:\n  mode: oauth\n  region: global\n", true},
		{"aliased scalar mode", "auth:\n  mode: &m oauth\n  region: *m\n", true},
		{"aliased mapping mode", "auth:\n  mode: &m {}\n  region: *m\n", false},
		{"mapping mode", "auth:\n  mode: {}\n", false},
		{"sequence region", "auth:\n  region: [global]\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var node yaml.Node
			if err := yaml.Unmarshal([]byte(tc.doc), &node); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if node.Kind != yaml.DocumentNode || len(node.Content) == 0 {
				t.Fatalf("unexpected node shape: kind %v", node.Kind)
			}
			section := node.Content[0]
			if got := isLegacyProviderSection(section); got != tc.want {
				t.Errorf("isLegacyProviderSection(%q) = %v, want %v", tc.doc, got, tc.want)
			}
		})
	}
}

// TestMigrateLegacyProviders_StrayScalarNamesTheKey pins the unknown-key
// half of the diagnosis without singleton fields: a scalar or sequence
// under an unknown key cannot be a map-form instance record (a record is
// a mapping), so the load fails naming the section and the key even though
// the section carries no singleton fields — decoding it as the map form
// would surface only "cannot unmarshal !!str into config.KimiConfig",
// naming neither, and the pre-ADR-171 decode silently ignored the key
// outright.
func TestMigrateLegacyProviders_StrayScalarNamesTheKey(t *testing.T) {
	for _, tc := range []struct{ name, section, key, record string }{
		{"scalar", "kimi", "base_url", `base_url: "https://example.invalid"`},
		{"sequence", "anthropic", "models_override", `models_override: ["claude-opus"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "llm:\n  " + tc.section + ":\n    " + tc.record + "\n"
			_, err := LoadWithResult(writeConfigYAML(t, doc))
			if err == nil {
				t.Fatal("LoadWithResult succeeded, want the stray-key error")
			}
			for _, want := range []string{"llm." + tc.section, `"` + tc.key + `"`, "cannot be map-form instance records", "llm." + tc.section + ".<name>"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("load error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// TestMigrateLegacyProviders_MapFormUnknownKeyMappingStillLoads pins the
// boundary the stray-key diagnosis must not cross: an unknown key holding
// a MAPPING in a section without singleton fields is an ordinary map-form
// instance record — the decode proceeds and validate() owns its contents.
func TestMigrateLegacyProviders_MapFormUnknownKeyMappingStillLoads(t *testing.T) {
	doc := `llm:
  default_model: "whatever/k3"
  kimi:
    whatever:
      api_key: "moonshot-key"
      models: ["k3"]
`
	result, err := LoadWithResult(writeConfigYAML(t, doc))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — a mapping under an unknown key is a legal map-form instance", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none", result.LoadErrors)
	}
	if got := result.Config.LLM.Kimi["whatever"].APIKey; got != "moonshot-key" {
		t.Errorf("instance api_key = %q, want %q", got, "moonshot-key")
	}
}

// The unconfigured-singleton rule (migrateLegacyProviders): a rewritten
// singleton carrying no credential, no enabled models and no subscription
// oauth mode is the pre-ADR-171 default record the operator never filled
// in — NO typed instance is materialized for it, the user creates the
// provider themselves once it is needed. The tests below drive the real
// load pipeline: a pristine drop is silent, a knob-only drop warns, and a
// configured record keeps the ordinary migration warning.

// compatFallbackSection is a compatible provider every fixture below rides
// with: validate() requires a default_model that resolves and at least one
// provider with enabled models, and a dropped (pristine or knob-only)
// singleton leaves no typed instance behind.
const compatFallbackSection = `  default_model: "other/m"
  openai_compatible:
    other:
      base_url: "https://other.example/v1"
      api_key: "other-key"
      models: ["m"]
`

// singletonDoc wraps a singleton-shaped llm.<section> record (record lines
// at 4-space indent) with the compatible fallback provider.
func singletonDoc(section, record string) string {
	return "llm:\n" + compatFallbackSection + "  " + section + ":\n    " + record + "\n"
}

// pristineSingletonsLLM carries empty singletons of all three families,
// plus a compatible record named "kimi" — the name the dropped kimi
// singleton would have taken (the drop must un-shadow it).
const pristineSingletonsLLM = `llm:
  default_model: "kimi/legacy-model"
  anthropic:
    api_key: ""
    models: []
  chatgpt:
    api_key: ""
    models: []
  kimi:
    api_key: ""
    models: []
  openai_compatible:
    kimi:
      base_url: "https://compat.example/v1"
      api_key: "compat-key"
      models: ["legacy-model"]
`

// TestMigrateLegacyProviders_PristineSingletonsDropSilently pins the
// pristine half of the rule: empty singletons of all three families
// materialize NO typed instances and warn NOTHING (D6: a pristine drop is
// silent); the first save persists the map shape with the sections empty;
// the compatible record named like the dropped kimi family becomes visible
// again (the drop precedes the shadowing pass) and the default_model pin
// keeps resolving against it — the drop never breaks a pin.
func TestMigrateLegacyProviders_PristineSingletonsDropSilently(t *testing.T) {
	path := writeConfigYAML(t, pristineSingletonsLLM)
	result, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("LoadWithResult: %v — pristine singletons must not block the load", err)
	}
	cfg := result.Config

	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none — a pristine drop is silent", result.LoadErrors)
	}
	for _, section := range []string{"anthropic", "chatgpt", "kimi"} {
		if _, ok := typedInstance(cfg, section); ok {
			t.Errorf("a typed instance %q was materialized for a pristine singleton, want none", section)
		}
	}

	// The drop un-shadows the compatible record: no shadowing warnings and
	// exactly one enumerated kimi — the compatible one.
	if got := ProviderShadowingWarnings(&cfg.LLM); len(got) != 0 {
		t.Errorf("ProviderShadowingWarnings = %v, want none — nothing shadows after the drop", got)
	}
	enumerated := 0
	for _, p := range cfg.LLM.GetAllProviderConfigs() {
		if p.Name != "kimi" {
			continue
		}
		enumerated++
		if p.APIKey != "compat-key" {
			t.Errorf("enumerated kimi APIKey = %q, want the compatible record's %q", p.APIKey, "compat-key")
		}
	}
	if enumerated != 1 {
		t.Errorf("enumerated %d kimi providers, want exactly 1 (the compatible record)", enumerated)
	}
	if _, ok := cfg.LLM.OpenAICompatible["kimi"]; !ok {
		t.Error("the openai_compatible.kimi record must stay in the config data")
	}

	// The pin keeps resolving against the compatible record — untouched.
	if provider, model, err := cfg.LLM.ResolveDefaultModelProvider(); err != nil || provider.Name != "kimi" || model != "legacy-model" {
		t.Errorf("ResolveDefaultModelProvider = %q/%q, %v — want kimi/legacy-model", provider.Name, model, err)
	}

	// The first save persists the map shape; the dropped sections are empty
	// mappings (the section fields are not omitempty).
	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse saved config: %v", err)
	}
	for _, section := range []string{"anthropic", "chatgpt", "kimi"} {
		node := findMappingValue(&doc, "llm", section)
		if node == nil || node.Kind != yaml.MappingNode || len(node.Content) != 0 {
			t.Errorf("saved llm.%s is not an empty mapping:\n%s", section, data)
		}
	}

	// Reloading the rewritten file stays warning-free (the migration is
	// one-shot even when it dropped everything).
	second, err := LoadWithResult(path)
	if err != nil {
		t.Fatalf("reload after save: %v", err)
	}
	if len(second.LoadErrors) != 0 {
		t.Errorf("reload warnings = %v, want none", second.LoadErrors)
	}
}

// TestMigrateLegacyProviders_ConfiguredSingletonStays pins the other half:
// a singleton carrying a credential, an enabled model, or a subscription
// oauth mode IS configured and keeps the ordinary migration warning — the
// same-named typed instance is materialized exactly as before.
func TestMigrateLegacyProviders_ConfiguredSingletonStays(t *testing.T) {
	cases := []struct {
		name    string
		section string
		record  string
	}{
		{"api_key", "anthropic", `api_key: "k"` + "\n    models: []"},
		{"models", "chatgpt", `api_key: ""` + "\n    models: [gpt-4o]"},
		{"oauth chatgpt", "chatgpt", `api_key: ""` + "\n    auth:\n      mode: oauth"},
		{"oauth kimi", "kimi", `api_key: ""` + "\n    auth:\n      mode: oauth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := LoadWithResult(writeConfigYAML(t, singletonDoc(tc.section, tc.record)))
			if err != nil {
				t.Fatalf("LoadWithResult: %v", err)
			}
			if want := []string{warnSingleton(tc.section)}; !slices.Equal(result.LoadErrors, want) {
				t.Errorf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
			}
			if _, ok := typedInstance(result.Config, tc.section); !ok {
				t.Errorf("instance %q missing — a configured singleton must stay", tc.section)
			}
		})
	}
}

// TestMigrateLegacyProviders_KnobSingletonDropWarns pins the visibility
// rule for dropped knobs: an unconfigured singleton that still carries a
// non-default knob (output_token_reserve / auto_retry_seconds, or a kimi
// region other than global) drops its instance WITH a warning naming the
// knob — nothing the operator wrote disappears unnoticed.
func TestMigrateLegacyProviders_KnobSingletonDropWarns(t *testing.T) {
	cases := []struct {
		name    string
		section string
		record  string
		want    string
	}{
		{
			name:    "auto_retry_seconds",
			section: "anthropic",
			record:  `api_key: ""` + "\n    models: []" + "\n    auto_retry_seconds: 30",
			want:    `llm.anthropic was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (auto_retry_seconds=30) are dropped — set them again on the instance once the provider is configured`,
		},
		{
			name:    "output_token_reserve",
			section: "chatgpt",
			record:  `api_key: ""` + "\n    models: []" + "\n    output_token_reserve: 4096",
			want:    `llm.chatgpt was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (output_token_reserve=4096) are dropped — set them again on the instance once the provider is configured`,
		},
		{
			name:    "kimi region",
			section: "kimi",
			record:  `api_key: ""` + "\n    auth:\n      region: mainland_cn",
			want:    `llm.kimi was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (region=mainland_cn) are dropped — set them again on the instance once the provider is configured`,
		},
		{
			name:    "kimi every knob",
			section: "kimi",
			record:  `api_key: ""` + "\n    models: []" + "\n    output_token_reserve: 4096" + "\n    auto_retry_seconds: 30" + "\n    auth:\n      region: mainland_cn",
			want:    `llm.kimi was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (output_token_reserve=4096, auto_retry_seconds=30, region=mainland_cn) are dropped — set them again on the instance once the provider is configured`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := LoadWithResult(writeConfigYAML(t, singletonDoc(tc.section, tc.record)))
			if err != nil {
				t.Fatalf("LoadWithResult: %v", err)
			}
			if want := []string{tc.want}; !slices.Equal(result.LoadErrors, want) {
				t.Errorf("load warnings =\n%q\nwant\n%q", result.LoadErrors, want)
			}
			if _, ok := typedInstance(result.Config, tc.section); ok {
				t.Errorf("instance %q kept for an unconfigured singleton, want dropped", tc.section)
			}
		})
	}
}

// TestMigrateLegacyProviders_MapFormNeverDropped pins the rule's boundary:
// only singleton-REWRITTEN sections are eligible — an operator-authored
// map-form instance with nothing configured stays untouched, because it
// never enters the legacy path.
func TestMigrateLegacyProviders_MapFormNeverDropped(t *testing.T) {
	src := `llm:
  default_model: "other/m"
  kimi:
    kimi:
      api_key: ""
      models: []
  openai_compatible:
    other:
      base_url: "https://other.example/v1"
      api_key: "other-key"
      models: ["m"]
`
	result, err := LoadWithResult(writeConfigYAML(t, src))
	if err != nil {
		t.Fatalf("LoadWithResult: %v", err)
	}
	if len(result.LoadErrors) != 0 {
		t.Errorf("load warnings = %v, want none — a map-form section is not the legacy path", result.LoadErrors)
	}
	inst, ok := result.Config.LLM.Kimi["kimi"]
	if !ok || inst.APIKey != "" || len(inst.Models) != 0 {
		t.Errorf("map-form kimi instance = (%+v, present %t), want it kept untouched", inst, ok)
	}
}

// TestMigrateLegacyProviders_NullAuthLoads pins the YAML-null auth rule:
// `auth:` empty, `auth: null` and `auth: ~` in a legacy singleton are an
// unset key, not a shape violation — before the typed schema they decoded
// to the zero auth record (and they still do inside a map-form instance
// record), so the migration must let the wrapped singleton decode produce
// that zero record instead of load-stopping with the scalar/sequence
// diagnosis that names a value which is not there.
func TestMigrateLegacyProviders_NullAuthLoads(t *testing.T) {
	for _, tc := range []struct{ name, section, record string }{
		{"anthropic empty", "anthropic", "api_key: \"k\"\n    models: [\"m\"]\n    auth:\n"},
		{"anthropic null", "anthropic", "api_key: \"k\"\n    models: [\"m\"]\n    auth: null\n"},
		{"chatgpt tilde", "chatgpt", "api_key: \"k\"\n    models: [\"m\"]\n    auth: ~\n"},
		{"kimi empty", "kimi", "api_key: \"k\"\n    models: [\"m\"]\n    auth:\n"},
		{"kimi null", "kimi", "api_key: \"k\"\n    models: [\"m\"]\n    auth: null\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "llm:\n  default_model: \"" + tc.section + "/m\"\n  " + tc.section + ":\n    " + tc.record
			result, err := LoadWithResult(writeConfigYAML(t, doc))
			if err != nil {
				t.Fatalf("LoadWithResult: %v — a null auth is an unset key, not a load-stop", err)
			}
			var instanceAPIKey string
			switch tc.section {
			case "anthropic":
				instanceAPIKey = result.Config.LLM.Anthropic[tc.section].APIKey
			case "chatgpt":
				instanceAPIKey = result.Config.LLM.ChatGPT[tc.section].APIKey
			case "kimi":
				instanceAPIKey = result.Config.LLM.Kimi[tc.section].APIKey
			}
			if instanceAPIKey != "k" {
				t.Errorf("migrated %s instance api_key = %q, want the singleton's \"k\"", tc.section, instanceAPIKey)
			}
		})
	}
}

// TestMigrateLegacyProviders_LLMMergeKeySingletons pins the llm-level
// merge-key expansion: a template anchored beside llm and merged in
// through `<<` carries its singleton-shaped provider sections into the
// plain decode through the anchor's own nodes, so the classifier must
// classify and rewrite the anchor's pairs in place — otherwise the merged
// singletons reach the decode unwrapped and die with raw type errors
// naming neither the section nor the merge key. A rewritten anchor reports
// the same one-shot migration warning a literal singleton does.
func TestMigrateLegacyProviders_LLMMergeKeySingletons(t *testing.T) {
	doc := `x: &x
  chatgpt:
    api_key: "k"
    models: ["gpt-4o"]
llm:
  default_model: "chatgpt/gpt-4o"
  <<: *x
`
	result, err := LoadWithResult(writeConfigYAML(t, doc))
	if err != nil {
		t.Fatalf("LoadWithResult: %v — an llm-level merge key carrying a singleton section must migrate, not die in the decode", err)
	}
	instance := result.Config.LLM.ChatGPT["chatgpt"]
	if instance.APIKey != "k" || len(instance.Models) != 1 || instance.Models[0] != "gpt-4o" {
		t.Errorf("merged singleton decoded to %+v, want the api_key/models record", instance)
	}
	warned := false
	for _, warning := range result.LoadErrors {
		warned = warned || strings.Contains(warning, `llm.chatgpt was written in the retired singleton shape`)
	}
	if !warned {
		t.Errorf("load warnings %v do not name the merged singleton's migration", result.LoadErrors)
	}

	// The sequence form expands each anchored mapping in turn; disjoint
	// sections keep the pin off yaml.v3's intra-sequence precedence.
	doc = `a: &a
  chatgpt:
    api_key: "k"
    models: ["gpt-4o"]
b: &b
  kimi:
    api_key: "moonshot-key"
llm:
  default_model: "chatgpt/gpt-4o"
  <<: [*a, *b]
`
	if _, err := LoadWithResult(writeConfigYAML(t, doc)); err != nil {
		t.Fatalf("LoadWithResult (sequence merge): %v", err)
	}
}

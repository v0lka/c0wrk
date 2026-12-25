package backend

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// --- Multi-instance typed sections: GetConfig / UpdateLLMConfig ---

// TestGetConfig_ReturnsAllTypedInstances pins the map-shaped response: every
// instance of every typed section is exposed under its name, with masked
// keys and the effective auth values (empty stored values read as
// api_key / global).
func TestGetConfig_ReturnsAllTypedInstances(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.Anthropic["work"] = config.AnthropicConfig{APIKey: "sk-work", Models: []string{"claude-3-opus"}}
	f.config.LLM.ChatGPT = map[string]config.ChatGPTConfig{
		"chatgpt": {Models: []string{"gpt-5.5"}, Auth: config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth}},
		"second":  {APIKey: "sk-second", Models: []string{"gpt-5.5"}},
	}
	f.config.LLM.Kimi = map[string]config.KimiConfig{
		"kimi": {
			APIKey: "sk-kimi",
			Models: []string{"k3"},
			Auth:   config.KimiAuthConfig{Mode: config.KimiAuthModeOAuth, Region: config.KimiRegionMainlandCN},
		},
	}
	f.configMu.Unlock()

	resp := f.GetConfig()
	if len(resp.LLM.Anthropic) != 2 || len(resp.LLM.ChatGPT) != 2 || len(resp.LLM.Kimi) != 1 {
		t.Fatalf("instance counts = %d/%d/%d, want 2/2/1",
			len(resp.LLM.Anthropic), len(resp.LLM.ChatGPT), len(resp.LLM.Kimi))
	}
	for name, wantKey := range map[string]string{
		"anthropic": "sk-test-original",
		"work":      "sk-work",
	} {
		if got := resp.LLM.Anthropic[name]; got.APIKey != maskedAPIKey {
			t.Errorf("anthropic[%q].api_key = %q, want the mask of %q", name, got.APIKey, wantKey)
		}
	}
	if got := resp.LLM.ChatGPT["chatgpt"]; got.AuthMode != config.ChatGPTAuthModeOAuth {
		t.Errorf("chatgpt[chatgpt].auth_mode = %q, want oauth", got.AuthMode)
	}
	if got := resp.LLM.ChatGPT["second"]; got.AuthMode != config.ChatGPTAuthModeAPIKey || got.APIKey != maskedAPIKey {
		t.Errorf("chatgpt[second] = %+v, want the mask plus the api_key default mode", got)
	}
	if got := resp.LLM.Kimi["kimi"]; got.AuthMode != config.KimiAuthModeOAuth || got.AuthRegion != config.KimiRegionMainlandCN {
		t.Errorf("kimi[kimi] auth = %q/%q, want oauth/mainland_cn", got.AuthMode, got.AuthRegion)
	}
}

// TestUpdateLLMConfig_TypedInstanceAddRenameDelete covers the replacement
// contract of the typed sections: an entry the payload adds is created, a
// renamed instance (old key out, new key in) replaces it, and an instance
// left out of the map is deleted — in memory and in the persisted YAML.
func TestUpdateLLMConfig_TypedInstanceAddRenameDelete(t *testing.T) {
	f, _, path := newTestAPI(t)

	// Add "second" beside the fixture's "chatgpt" instance.
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: "sk-first", Models: &[]string{"gpt-5.5"}},
			"second":  {APIKey: "sk-second", Models: &[]string{"gpt-5.5"}},
		},
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(f.config.LLM.ChatGPT) != 2 {
		t.Fatalf("chatgpt section = %d instances, want 2", len(f.config.LLM.ChatGPT))
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.LLM.ChatGPT["second"]; !ok {
		t.Fatal("added instance did not persist")
	}

	// Rename "second" → "renamed": the new entry carries its key verbatim
	// (a masked key under a fresh name has nothing to keep — the UI asks
	// for the key again on a rename), the old name disappears.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
			"renamed": {APIKey: "sk-renamed", Models: &[]string{"gpt-5.5"}},
		},
	})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, ok := f.config.LLM.ChatGPT["second"]; ok {
		t.Error("renamed-away instance still present in memory")
	}
	if got := f.config.LLM.ChatGPT["chatgpt"].APIKey; got != "sk-first" {
		t.Errorf("chatgpt key after masked save = %q, want sk-first (masked keep)", got)
	}
	loaded, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.LLM.ChatGPT["second"]; ok {
		t.Error("renamed-away instance still present in YAML")
	}
	if got := loaded.LLM.ChatGPT["renamed"].APIKey; got != "sk-renamed" {
		t.Errorf("renamed instance key = %q, want sk-renamed", got)
	}

	// Delete: the payload leaves "renamed" out, so only "chatgpt" remains.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
		},
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := f.config.LLM.ChatGPT["renamed"]; ok {
		t.Error("deleted instance still present in memory")
	}
	loaded, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.LLM.ChatGPT["renamed"]; ok {
		t.Error("deleted instance still present in YAML")
	}
	if len(loaded.LLM.ChatGPT) != 1 {
		t.Errorf("YAML chatgpt section = %d instances, want 1", len(loaded.LLM.ChatGPT))
	}
}

// TestUpdateLLMConfig_NameConflictShadowsCompatibleWithWarning pins the live
// name-conflict handling: a typed instance that takes a compatible entry's
// name does NOT fail the save — the typed instance wins the name
// (typed-beats-compatible), the shadowed record stays in the YAML, and the
// conflict surfaces in configLoadErrors (the Settings banner).
func TestUpdateLLMConfig_NameConflictShadowsCompatibleWithWarning(t *testing.T) {
	f, _, path := newTestAPI(t)
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"kimi": {APIKey: "oc-key", Models: []string{"legacy-m"}},
	}

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Kimi: map[string]ProviderConfigRequest{
			"kimi": {APIKey: "sk-kimi", Models: &[]string{"k3"}},
		},
	})
	if err != nil {
		t.Fatalf("conflicting save: %v", err)
	}

	// Type priority: the provider enumeration resolves "kimi" to the typed
	// instance, never to the compatible record.
	var gotModels []string
	for _, p := range f.config.LLM.GetAllProviderConfigs() {
		if p.Name == "kimi" {
			gotModels = p.Models
		}
	}
	if len(gotModels) != 1 || gotModels[0] != "k3" {
		t.Errorf("provider kimi models = %v, want the typed instance's [k3]", gotModels)
	}

	// The live conflict lands in the configLoadErrors channel (GetConfig's
	// ConfigErrors → the Settings header).
	f.configMu.RLock()
	warnings := f.configLoadErrors
	f.configMu.RUnlock()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "llm.openai_compatible.kimi is shadowed") {
		t.Errorf("configLoadErrors = %v, want the single shadowing warning", warnings)
	}
	if got := f.GetConfig().ConfigErrors; len(got) != 1 || !strings.Contains(got[0], "shadowed") {
		t.Errorf("GetConfig ConfigErrors = %v, want the shadowing warning", got)
	}

	// Both records survive in the YAML — the compatible one until renamed.
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.LLM.OpenAICompatible["kimi"]; !ok {
		t.Error("shadowed compatible record left the YAML")
	}
	if _, ok := loaded.LLM.Kimi["kimi"]; !ok {
		t.Error("typed kimi instance did not persist")
	}

	// Resolving the conflict removes the typed instance: the compatible
	// record — undeletable by omission while it was shadowed — comes back
	// byte-for-byte, re-enters the enumeration, and the banner clears.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		Kimi:             map[string]ProviderConfigRequest{},
		OpenAICompatible: map[string]ProviderConfigRequest{},
	})
	if err != nil {
		t.Fatalf("conflict-resolving save: %v", err)
	}
	if got, ok := f.config.LLM.OpenAICompatible["kimi"]; !ok || got.APIKey != "oc-key" {
		t.Errorf("compatible record after unshadowing = (present: %v, key %q), want the original record back", ok, got.APIKey)
	}
	for _, p := range f.config.LLM.GetAllProviderConfigs() {
		if p.Name != "kimi" || len(p.Models) != 1 || p.Models[0] != "legacy-m" {
			continue
		}
		f.configMu.RLock()
		warnings = f.configLoadErrors
		f.configMu.RUnlock()
		if len(warnings) != 0 {
			t.Errorf("configLoadErrors after resolving the conflict = %v, want clean", warnings)
		}
		return
	}
	t.Error("compatible record did not re-enter the enumeration after the typed instance left")
}

// TestUpdateLLMConfig_FullFormSaveKeepsShadowedCompatibleRecord pins the
// shadowing ride-through: the settings draft hides a shadowed compatible
// record (the flat draft map is name-keyed), so the debounced full-form save
// replaces every section map WITHOUT it — the replacement must not delete
// the record the shadowing contract keeps byte-for-byte (ADR-171). The
// warning stays live after the save.
func TestUpdateLLMConfig_FullFormSaveKeepsShadowedCompatibleRecord(t *testing.T) {
	f, _, path := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.ChatGPT = map[string]config.ChatGPTConfig{
		"kimi": {APIKey: "typed-key", Models: []string{"k3"}, Auth: config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth}},
	}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"kimi": {
			APIKey:         "compat-key",
			BaseURL:        "https://legacy.example.com",
			Models:         []string{"legacy-m"},
			TLSFingerprint: "aa:bb",
		},
	}
	f.configMu.Unlock()

	// The full-form payload the frontend sends: all five sections present,
	// the shadowed entry absent from the draft's openai_compatible map; the
	// draft's own entries (the fixture's default_model rides the anthropic
	// instance) travel with the mask.
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}},
		},
		ChatGPT: map[string]ProviderConfigRequest{
			"kimi": {APIKey: maskedAPIKey, Models: &[]string{"k3"}},
		},
		Kimi:                map[string]ProviderConfigRequest{},
		OpenAICompatible:    map[string]ProviderConfigRequest{},
		AnthropicCompatible: map[string]ProviderConfigRequest{},
	})
	if err != nil {
		t.Fatalf("full-form save: %v", err)
	}

	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := loaded.LLM.OpenAICompatible["kimi"]
	if !ok {
		t.Fatal("the full-form save deleted the shadowed compatible record")
	}
	if got.APIKey != "compat-key" || got.BaseURL != "https://legacy.example.com" ||
		len(got.Models) != 1 || got.Models[0] != "legacy-m" || got.TLSFingerprint != "aa:bb" {
		t.Errorf("carried record drifted: %+v", got)
	}

	// The conflict is still live — the banner keeps naming it.
	f.configMu.RLock()
	warnings := f.configLoadErrors
	f.configMu.RUnlock()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "llm.openai_compatible.kimi is shadowed") {
		t.Errorf("configLoadErrors = %v, want the single shadowing warning", warnings)
	}
}

// TestUpdateLLMConfig_ShadowedRecordDoesNotBlockSaveValidation pins the
// save-boundary symmetry with the load gate: a shadowed compatible record is
// inert — even one hand-edited to an out-of-range auto_retry_seconds must
// not block every save with an error naming a record the settings draft
// cannot render, delete or fix. The same record, once visible again (the
// shadowing typed instance removed), is validated like any visible entry.
func TestUpdateLLMConfig_ShadowedRecordDoesNotBlockSaveValidation(t *testing.T) {
	f, _, path := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.ChatGPT = map[string]config.ChatGPTConfig{
		"kimi": {APIKey: "typed-key", Models: []string{"k3"}},
	}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"kimi": {
			APIKey:           "compat-key",
			BaseURL:          "https://legacy.example.com",
			Models:           []string{"legacy-m"},
			AutoRetrySeconds: config.MaxAutoRetrySeconds() + 1,
		},
	}
	f.configMu.Unlock()

	// The shadowed record rides through the full-form save; its invalid
	// interval must not fail the save.
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic:           map[string]ProviderConfigRequest{"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}}},
		ChatGPT:             map[string]ProviderConfigRequest{"kimi": {APIKey: maskedAPIKey, Models: &[]string{"k3"}}},
		Kimi:                map[string]ProviderConfigRequest{},
		OpenAICompatible:    map[string]ProviderConfigRequest{},
		AnthropicCompatible: map[string]ProviderConfigRequest{},
	})
	if err != nil {
		t.Fatalf("save with an out-of-range SHADOWED record: %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.LLM.OpenAICompatible["kimi"]; got.AutoRetrySeconds != config.MaxAutoRetrySeconds()+1 {
		t.Errorf("carried record's interval drifted: %+v", got)
	}

	// Removing the typed instance makes the record visible: the same invalid
	// interval now blocks the save exactly like any visible entry.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic:           map[string]ProviderConfigRequest{"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}}},
		ChatGPT:             map[string]ProviderConfigRequest{},
		Kimi:                map[string]ProviderConfigRequest{},
		OpenAICompatible:    map[string]ProviderConfigRequest{"kimi": {APIKey: maskedAPIKey}},
		AnthropicCompatible: map[string]ProviderConfigRequest{},
	})
	if err == nil {
		t.Fatal("expected the now-visible invalid interval to block the save")
	}
	if !strings.Contains(err.Error(), "auto_retry_seconds must be within") {
		t.Errorf("error = %v, want the interval gate", err)
	}
}

// TestUpdateLLMConfig_MaskedKeyKeepsPersistedTypedKey pins the masked-key
// keep rule for the typed sections: the debounced full-form save sends the
// mask for every configured provider, so it must never overwrite the stored
// key — an empty wire key keeps it too.
func TestUpdateLLMConfig_MaskedKeyKeepsPersistedTypedKey(t *testing.T) {
	f, _, path := newTestAPI(t) // fixture key: anthropic instance holds "sk-test-original"

	for _, wireKey := range []string{maskedAPIKey, ""} {
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			Anthropic: map[string]ProviderConfigRequest{
				"anthropic": {APIKey: wireKey, Models: &[]string{"claude-3-opus"}},
			},
		})
		if err != nil {
			t.Fatalf("masked save (%q): %v", wireKey, err)
		}
		loaded, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := loaded.LLM.Anthropic["anthropic"].APIKey; got != "sk-test-original" {
			t.Fatalf("persisted key after wire key %q = %q, want sk-test-original", wireKey, got)
		}
	}

	// A masked key under a FRESH name has nothing to keep: the placeholder
	// itself is never persisted.
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}},
			"fresh":     {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}},
		},
	})
	if err != nil {
		t.Fatalf("fresh masked save: %v", err)
	}
	if got := f.config.LLM.Anthropic["fresh"].APIKey; got != "" {
		t.Errorf("fresh instance key = %q, want empty (the mask is not a key)", got)
	}
}

// TestUpdateLLMConfig_InvalidNamesRejectedClean pins the name gate: a
// pattern-violating instance name and a cross-section typed collision are
// rejected before anything commits — memory and YAML both stay pristine.
func TestUpdateLLMConfig_InvalidNamesRejectedClean(t *testing.T) {
	f, _, path := newTestAPI(t)

	// Persist a baseline so "YAML unchanged" is byte-comparable.
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: "sk-first", Models: &[]string{"gpt-5.5"}},
		},
	}); err != nil {
		t.Fatalf("baseline save: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInstances := len(f.config.LLM.ChatGPT)

	requests := []LLMFullConfigRequest{
		// Regex violations: leading digit, space, non-ASCII.
		{ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
			"1bad":    {Models: &[]string{"gpt-5.5"}},
		}},
		{ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt":  {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
			"bad name": {Models: &[]string{"gpt-5.5"}},
		}},
		// A typed name that collides with the untouched anthropic section's
		// instance: neither side is a shadowable compatible record.
		{ChatGPT: map[string]ProviderConfigRequest{
			"anthropic": {Models: &[]string{"gpt-5.5"}},
		}},
	}
	for i, req := range requests {
		if err := f.UpdateLLMConfig(req); err == nil {
			t.Errorf("case %d: invalid name accepted", i)
		}
	}
	if got := len(f.config.LLM.ChatGPT); got != beforeInstances {
		t.Errorf("chatgpt instances after rejections = %d, want %d", got, beforeInstances)
	}
	if _, ok := f.config.LLM.ChatGPT["anthropic"]; ok {
		t.Error("colliding instance leaked into memory")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("a rejected name changed the persisted YAML")
	}
}

// TestUpdateLLMConfig_InvalidAuthEnumsRejectedClean pins the per-instance
// auth-enum boundary: an explicitly-sent invalid mode/region — including the
// empty string — is rejected before anything commits.
func TestUpdateLLMConfig_InvalidAuthEnumsRejectedClean(t *testing.T) {
	f, _, path := newTestAPI(t)
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: "sk-first", Models: &[]string{"gpt-5.5"}},
		},
		Kimi: map[string]ProviderConfigRequest{
			"kimi": {APIKey: "sk-k", Models: &[]string{"k3"}},
		},
	}); err != nil {
		t.Fatalf("baseline save: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	badMode, badRegion := "subscription", "europe"
	requests := []LLMFullConfigRequest{
		{ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}, AuthMode: &badMode},
		}},
		{ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}, AuthMode: strPtr("")},
		}},
		{Kimi: map[string]ProviderConfigRequest{
			"kimi": {APIKey: maskedAPIKey, Models: &[]string{"k3"}, AuthMode: &badMode},
		}},
		{Kimi: map[string]ProviderConfigRequest{
			"kimi": {APIKey: maskedAPIKey, Models: &[]string{"k3"}, AuthRegion: &badRegion},
		}},
	}
	for i, req := range requests {
		err := f.UpdateLLMConfig(req)
		if err == nil {
			t.Errorf("case %d: invalid auth enum accepted", i)
			continue
		}
		if !strings.Contains(err.Error(), "invalid LLM configuration") {
			t.Errorf("case %d: rejection = %v, want the invalid-configuration cause", i, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("a rejected auth enum changed the persisted YAML")
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// The rejections must not have touched the persisted region; ApplyDefaults
	// materializes the absent value as global at load.
	if got := loaded.LLM.Kimi["kimi"].Auth.Region; got != config.KimiRegionGlobal {
		t.Errorf("kimi region after rejections = %q, want the untouched global default", got)
	}
}

// --- Subscription-auth cascade on instance removal ---

// TestChatGPTCascadeSignOutOnOAuthToAPIKeyFlip pins the cascade's flip half:
// the keyring credential is per instance (providerauth:chatgpt:<instance>),
// and a save that keeps the instance but flips its auth mode away from oauth
// (oauth → api_key) signs out that instance's credential and invalidates the
// account-scoped UI state. The removal half is pinned by
// TestProviderAuth_RemovedInstanceLeavesSeamAndRegistry and
// TestKimiCascadeSignOutOnDeleteAll.
func TestChatGPTCascadeSignOutOnOAuthToAPIKeyFlip(t *testing.T) {
	f, _, rec := newChatGPTAuthTestAPI(t)
	chatgptInst := f.config.LLM.ChatGPT["chatgpt"]
	chatgptInst.Auth.Mode = config.ChatGPTAuthModeOAuth
	f.config.LLM.ChatGPT["chatgpt"] = chatgptInst
	m := &fakeChatGPTManager{signedIn: true}
	installChatGPTManager(t, f, m)

	apiKey := config.ChatGPTAuthModeAPIKey
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}, AuthMode: &apiKey},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	if m.signOutCalls != 1 {
		t.Errorf("manager sign-out calls = %d, want 1", m.signOutCalls)
	}
	if got := rec.waitForState(t, providerAuthEventCancelled).State; got != providerAuthEventCancelled {
		t.Errorf("cascade event = %q, want cancelled", got)
	}
	if st := f.GetChatGPTAuthStatus("chatgpt"); st.SignedIn || st.Mode != config.ChatGPTAuthModeAPIKey {
		t.Errorf("status after cascade = %+v, want signed out in api_key mode", st)
	}
	loaded, err := config.Load(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.LLM.ChatGPT["chatgpt"].Auth.Mode; got != config.ChatGPTAuthModeAPIKey {
		t.Errorf("persisted mode = %q, want api_key", got)
	}
}

// TestChatGPTCascadeSignOutFailureRollsBackSave pins the failure contract: a
// failing keychain delete fails the whole save and rolls the config back —
// the oauth instance stays and no cancelled event is published.
func TestChatGPTCascadeSignOutFailureRollsBackSave(t *testing.T) {
	f, _, rec := newChatGPTAuthTestAPI(t)
	chatgptInst := f.config.LLM.ChatGPT["chatgpt"]
	chatgptInst.Auth.Mode = config.ChatGPTAuthModeOAuth
	f.config.LLM.ChatGPT["chatgpt"] = chatgptInst
	m := &fakeChatGPTManager{signedIn: true, signOutErr: errors.New("keychain delete failed")}
	installChatGPTManager(t, f, m)

	// Persist the pre-save state so the rollback is byte-comparable (the
	// fixture's config file does not exist until the first save).
	if err := config.Save(f.config, f.configPath); err != nil {
		t.Fatalf("baseline save: %v", err)
	}
	before, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}

	apiKey := config.ChatGPTAuthModeAPIKey
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}, AuthMode: &apiKey},
		},
	})
	if err == nil {
		t.Fatal("the cascade sign-out failure must fail the save")
	}
	if m.signOutCalls != 1 {
		t.Errorf("manager sign-out calls = %d, want exactly 1", m.signOutCalls)
	}
	if got := f.config.LLM.ChatGPT["chatgpt"].Auth.Mode; got != config.ChatGPTAuthModeOAuth {
		t.Errorf("mode after the failed save = %q, want the rolled-back oauth", got)
	}
	// The failed cascade publishes no account-invalidation event (the
	// restore during install emits its own success event, which stays).
	for _, st := range rec.states() {
		if st == providerAuthEventCancelled {
			t.Errorf("events after the failed save = %v, want no cancelled event", rec.states())
			break
		}
	}
	after, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the failed save changed the persisted YAML")
	}
}

// TestKimiCascadeSignOutOnDeleteAll pins the cascade for a WHOLE-SECTION
// deletion: replacing the kimi section with an empty map deletes every
// instance and, the oauth subscription having lost its last holder, signs
// the provider out.
func TestKimiCascadeSignOutOnDeleteAll(t *testing.T) {
	f, _, rec := newKimiAuthTestAPI(t) // oauth kimi instance + "kimi/k3" default
	m := &fakeChatGPTManager{signedIn: true}
	installKimiManager(t, f, m)
	// A second provider keeps the post-deletion config loadable (the load
	// path requires a resolvable default and at least one enabled model).
	f.config.LLM.Anthropic = map[string]config.AnthropicConfig{
		"anthropic": {APIKey: "sk-a", Models: []string{"claude-3-opus"}},
	}
	f.config.LLM.DefaultModel = "anthropic/claude-3-opus"

	if err := f.UpdateLLMConfig(LLMFullConfigRequest{Kimi: map[string]ProviderConfigRequest{}}); err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	if m.signOutCalls != 1 {
		t.Errorf("manager sign-out calls = %d, want 1", m.signOutCalls)
	}
	rec.waitForState(t, providerAuthEventCancelled)
	if len(f.config.LLM.Kimi) != 0 {
		t.Errorf("kimi section = %d instances, want 0", len(f.config.LLM.Kimi))
	}
	loaded, err := config.Load(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.LLM.Kimi) != 0 {
		t.Errorf("persisted kimi section = %d instances, want 0", len(loaded.LLM.Kimi))
	}
}

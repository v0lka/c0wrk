package core

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

// keySnapshot is a mutable resolver backing store: swapping a value models the
// backend republishing the credential snapshot after a Settings save.
type keySnapshot struct {
	mu  sync.RWMutex
	val map[string]string
}

func (k *keySnapshot) resolve(provider string) (string, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	key, ok := k.val[provider]
	return key, ok
}

func (k *keySnapshot) set(provider, key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.val == nil {
		k.val = make(map[string]string)
	}
	k.val[provider] = key
}

// noopToken reports whether tok is fl1nt's "leave credentials untouched"
// empty bearer: no access token, no extra headers.
func noopToken(tok llm.BearerToken) bool {
	return tok.AccessToken == "" && tok.TokenType == "" && tok.ExpiresAt.IsZero() && len(tok.ExtraHeaders) == 0
}

func TestDynamicAPIKeySourceTokenHeaderShapes(t *testing.T) {
	snap := &keySnapshot{val: map[string]string{"p": "key-1"}}
	b := newSubscriptionRouterBuilder()
	b.SetProviderKeyResolver(snap.resolve)

	t.Run("openai entries refresh the Bearer access token", func(t *testing.T) {
		tok, err := (&dynamicAPIKeySource{builder: b, providerName: "p", providerType: "openai"}).Token(t.Context())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok.AccessToken != "key-1" || len(tok.ExtraHeaders) != 0 {
			t.Fatalf("token = %+v, want AccessToken key-1 and no extra headers", tok)
		}
	})
	t.Run("anthropic entries refresh x-api-key in place", func(t *testing.T) {
		tok, err := (&dynamicAPIKeySource{builder: b, providerName: "p", providerType: "anthropic"}).Token(t.Context())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok.AccessToken != "" || tok.ExtraHeaders["x-api-key"] != "key-1" {
			t.Fatalf("token = %+v, want empty access token and x-api-key key-1 (static wire shape)", tok)
		}
	})
	t.Run("provider missing from the snapshot is a no-op", func(t *testing.T) {
		tok, err := (&dynamicAPIKeySource{builder: b, providerName: "absent", providerType: "openai"}).Token(t.Context())
		if err != nil || !noopToken(tok) {
			t.Fatalf("token = %+v, err = %v; want the empty no-op token", tok, err)
		}
	})
	t.Run("empty resolved key strips the build-time credential", func(t *testing.T) {
		snap.set("empty", "")
		tok, err := (&dynamicAPIKeySource{builder: b, providerName: "empty", providerType: "openai"}).Token(t.Context())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok.AccessToken != "" || len(tok.ExtraHeaders) != 1 || tok.ExtraHeaders["Authorization"] != "" {
			t.Fatalf("openai strip token = %+v, want empty access token and ExtraHeaders {\"Authorization\": \"\"}", tok)
		}
		tok, err = (&dynamicAPIKeySource{builder: b, providerName: "empty", providerType: "anthropic"}).Token(t.Context())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok.AccessToken != "" || len(tok.ExtraHeaders) != 1 || tok.ExtraHeaders["x-api-key"] != "" {
			t.Fatalf("anthropic strip token = %+v, want empty access token and ExtraHeaders {\"x-api-key\": \"\"}", tok)
		}
	})
	t.Run("nil resolver and nil builder degrade to the static key", func(t *testing.T) {
		noSeam := newSubscriptionRouterBuilder()
		tok, err := (&dynamicAPIKeySource{builder: noSeam, providerName: "p", providerType: "openai"}).Token(t.Context())
		if err != nil || !noopToken(tok) {
			t.Fatalf("nil-resolver token = %+v, err = %v", tok, err)
		}
		tok, err = (&dynamicAPIKeySource{providerName: "p", providerType: "openai"}).Token(t.Context())
		if err != nil || !noopToken(tok) {
			t.Fatalf("nil-builder token = %+v, err = %v", tok, err)
		}
	})
}

func TestDynamicAPIKeySourceFollowsSnapshotSwap(t *testing.T) {
	snap := &keySnapshot{}
	b := newSubscriptionRouterBuilder()
	b.SetProviderKeyResolver(snap.resolve)
	source := &dynamicAPIKeySource{builder: b, providerName: "p", providerType: "openai"}

	if tok, _ := source.Token(t.Context()); !noopToken(tok) {
		t.Fatalf("token before any publish = %+v, want the static-key no-op", tok)
	}
	snap.set("p", "key-a")
	if tok, _ := source.Token(t.Context()); tok.AccessToken != "key-a" {
		t.Fatalf("token = %+v, want key-a after publish", tok)
	}
	snap.set("p", "key-b")
	if tok, _ := source.Token(t.Context()); tok.AccessToken != "key-b" {
		t.Fatalf("token = %+v, want key-b after the swap", tok)
	}
	// The key cleared in Settings publishes as a known-but-empty snapshot
	// entry: the next request must stop carrying the credential entirely
	// (the strip token), not ride the last known key.
	snap.set("p", "")
	tok, err := source.Token(t.Context())
	if err != nil {
		t.Fatalf("Token after clearing: %v", err)
	}
	if tok.AccessToken != "" || len(tok.ExtraHeaders) != 1 || tok.ExtraHeaders["Authorization"] != "" {
		t.Fatalf("token = %+v after clearing, want the strip token {\"Authorization\": \"\"}", tok)
	}
	b.SetProviderKeyResolver(nil)
	if tok, _ := source.Token(t.Context()); !noopToken(tok) {
		t.Fatalf("token = %+v after resolver withdrawal, want the static-key no-op", tok)
	}
}

func TestAttachProviderKeyFollowersRules(t *testing.T) {
	overrides := map[string]llm.ModelMetadata{
		"gemini-pinned":  {Protocol: llm.ProtocolGoogle},
		"claude-via-zen": {Protocol: llm.ProtocolAnthropic},
		"remapped-local": {Protocol: llm.ProtocolChatCompletions},
	}
	snap := &keySnapshot{val: map[string]string{"p": "k"}}
	b := newSubscriptionRouterBuilder()
	b.SetProviderKeyResolver(snap.resolve)

	subSource := &stubTokenSource{}
	entries := []llm.ProviderEntry{
		{Name: "p", ProviderType: "openai", APIKey: "k", Models: []string{"m1"}},
		{Name: "sub", ProviderType: "openai", APIKey: "k", Models: []string{"m1"}, TokenSource: subSource},
		{Name: "keyless", ProviderType: "openai", Models: []string{"m1"}},
		{Name: "gem", ProviderType: "openai", APIKey: "k", Models: []string{"gemini-pinned"}},
		{Name: "gemdetect", ProviderType: "openai", APIKey: "k", Models: []string{"unlisted-gemini-checkpoint"}},
		{Name: "zen", ProviderType: "openai", APIKey: "k", Models: []string{"m1", "claude-via-zen"}},
		{Name: "claudedetect", ProviderType: "openai", APIKey: "k", Models: []string{"unlisted-claude-proxy"}},
		{Name: "anthro", ProviderType: "anthropic", APIKey: "k", Models: []string{"claude-via-anthro"}},
		{Name: "remapped", ProviderType: "openai", APIKey: "k", Models: []string{"remapped-local"}},
		{Name: "gemcase", ProviderType: "openai", APIKey: "k", Models: []string{"GEMINI-PINNED"}},
		{Name: "anthrogem", ProviderType: "anthropic", APIKey: "k", Models: []string{"unlisted-gemini-checkpoint"}},
	}
	got := b.attachProviderKeyFollowers(entries, overrides)

	if _, ok := got[0].TokenSource.(*dynamicAPIKeySource); !ok {
		t.Errorf("keyed openai entry source = %v, want a dynamicAPIKeySource", got[0].TokenSource)
	}
	if got[1].TokenSource != llm.TokenSource(subSource) {
		t.Errorf("subscription entry source = %v, want it untouched", got[1].TokenSource)
	}
	for _, i := range []int{2, 3, 4, 5, 6} {
		if got[i].TokenSource != nil {
			t.Errorf("entry %q gained source %v; build-time key must keep riding", got[i].Name, got[i].TokenSource)
		}
	}
	if _, ok := got[7].TokenSource.(*dynamicAPIKeySource); !ok {
		t.Errorf("anthropic-typed entry source = %v, want a dynamicAPIKeySource (x-api-key refresh)", got[7].TokenSource)
	}
	if _, ok := got[8].TokenSource.(*dynamicAPIKeySource); !ok {
		t.Errorf("remapped google-checkpoint entry source = %v, want a dynamicAPIKeySource (chat_completions wire)", got[8].TokenSource)
	}
	if got[9].TokenSource != nil {
		t.Errorf("cased google override entry source = %v; tier-1 parity must exclude it (the registry resolves overrides case-insensitively)", got[9].TokenSource)
	}
	if _, ok := got[10].TokenSource.(*dynamicAPIKeySource); !ok {
		t.Errorf("anthropic-typed google-named entry source = %v, want a dynamicAPIKeySource (x-api-key dispatch wire)", got[10].TokenSource)
	}

	noSeam := newSubscriptionRouterBuilder()
	plain := []llm.ProviderEntry{{Name: "p", ProviderType: "openai", APIKey: "k", Models: []string{"m1"}}}
	if out := noSeam.attachProviderKeyFollowers(plain, nil); out[0].TokenSource != nil {
		t.Errorf("nil-resolver builder installed %v; the historical static-key posture must hold", out[0].TokenSource)
	}
}

// TestBuildRouterKeyFollowerReachesLiveRouter is the user-scenario AC at the
// router level: a session-built router switches to the republished key on its
// next request, with no rebuild — the resume-after-429 flow.
func TestBuildRouterKeyFollowerReachesLiveRouter(t *testing.T) {
	var mu sync.Mutex
	keys := make([]string, 0, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(subscriptionChatBody))
	}))
	t.Cleanup(srv.Close)

	snap := &keySnapshot{}
	snap.set("p", "key-a")
	b := newSubscriptionRouterBuilder()
	b.SetProviderKeyResolver(snap.resolve)
	cfg := &BuilderConfig{
		LLM: BuilderLLMConfig{
			DefaultModel: "p/m1",
			ProviderConfigs: map[string]BuilderProviderConfig{
				"p": {ProviderType: "openai", APIKey: "key-a", BaseURL: srv.URL + "/v1", Models: []string{"m1"}},
			},
		},
		Timeouts: BuilderTimeoutsConfig{LLMRequestTimeout: 60}, ExpandEnvVars: identityExpand,
	}
	router, _, err := b.buildRouter(t.Context(), cfg, nil)
	if err != nil {
		t.Fatalf("buildRouter: %v", err)
	}
	call := func() {
		t.Helper()
		if _, err := router.Call(t.Context(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "ping"}}, MaxTokens: 8}); err != nil {
			t.Fatalf("router call: %v", err)
		}
	}

	call()
	mu.Lock()
	sentA := len(keys) == 1 && keys[0] == "Bearer key-a"
	mu.Unlock()
	if !sentA {
		t.Fatalf("first request Authorization = %v, want [Bearer key-a]", snapshotKeys(&mu, &keys))
	}

	// The Settings save republished the snapshot; the SAME router must send
	// the new key on its next request.
	snap.set("p", "key-b")
	call()
	mu.Lock()
	sentB := len(keys) == 2 && keys[1] == "Bearer key-b"
	mu.Unlock()
	if !sentB {
		t.Fatalf("Authorization after key swap = %v, want [Bearer key-a Bearer key-b]", snapshotKeys(&mu, &keys))
	}
}

func snapshotKeys(mu *sync.Mutex, keys *[]string) []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(*keys))
	copy(out, *keys)
	return out
}

// TestEntrySupportsDynamicKeyRefreshTiers pins the protocol-resolution tiers
// the refresh-eligibility check relies on: explicit override, then name
// detection for models outside the catalog.
func TestEntrySupportsDynamicKeyRefreshTiers(t *testing.T) {
	entry := func(models ...string) *llm.ProviderEntry {
		return &llm.ProviderEntry{ProviderType: "openai", Models: models}
	}
	overrides := map[string]llm.ModelMetadata{"explicit": {Protocol: llm.ProtocolChatCompletions}}
	if !entrySupportsDynamicKeyRefresh(entry("explicit"), overrides) {
		t.Error("explicit chat_completions override must keep the entry refreshable")
	}
	if entrySupportsDynamicKeyRefresh(entry("explicit", "unlisted-gemini-checkpoint"), overrides) {
		t.Error("one google-protocol model must exclude the whole entry")
	}
	if entrySupportsDynamicKeyRefresh(entry("explicit", "unlisted-claude-proxy"), overrides) {
		t.Error("an anthropic-protocol model on an openai-typed entry must exclude it (delegate wire)")
	}
	if !entrySupportsDynamicKeyRefresh((&llm.ProviderEntry{ProviderType: "anthropic", Models: []string{"claude-3"}}), overrides) {
		t.Error("anthropic-typed entries refresh via x-api-key and stay eligible")
	}
	// An anthropic-typed entry dispatches every model on the anthropic wire
	// (delegation runs openai→anthropic only), so the google exclusion is
	// scoped to openai-typed entries.
	if !entrySupportsDynamicKeyRefresh((&llm.ProviderEntry{ProviderType: "anthropic", Models: []string{"unlisted-gemini-checkpoint"}}), overrides) {
		t.Error("google-named model on an anthropic-typed entry must stay eligible (x-api-key dispatch wire)")
	}
	// Tier-1 parity: the registry resolves overrides case-insensitively, so a
	// cased model id must hit the same override — exclusion and eligibility
	// alike.
	if !entrySupportsDynamicKeyRefresh(entry("EXPLICIT"), overrides) {
		t.Error("cased override hit must keep the entry refreshable (registry tier-1 parity)")
	}
	if entrySupportsDynamicKeyRefresh(entry("EXPLICIT", "unlisted-gemini-checkpoint"), overrides) {
		t.Error("cased override hit + google-named model must still exclude (registry tier-1 parity)")
	}
}

// TestEffectiveModelProtocolCaseParity pins tier-1 registry parity: the model
// registry lowercases llm.models keys at construction and resolves by the
// lowercased id, so an override must be found whatever the casing split
// between the config key and the entry's model name.
func TestEffectiveModelProtocolCaseParity(t *testing.T) {
	overrides := map[string]llm.ModelMetadata{
		"gemini-pinned":  {Protocol: llm.ProtocolGoogle},
		"Remapped-Local": {Protocol: llm.ProtocolChatCompletions},
	}
	for model, want := range map[string]llm.APIProtocol{
		"gemini-pinned":  llm.ProtocolGoogle,
		"GEMINI-PINNED":  llm.ProtocolGoogle,
		"remapped-local": llm.ProtocolChatCompletions,
		"REMAPPED-LOCAL": llm.ProtocolChatCompletions,
	} {
		if got := effectiveModelProtocol(model, overrides); got != want {
			t.Errorf("effectiveModelProtocol(%q) = %v, want %v", model, got, want)
		}
	}
}

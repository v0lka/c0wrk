package backend

import (
	"slices"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// TestOAuthVanishNames pins the cascade classification: an instance's oauth
// usage vanishes when it is removed OR its auth mode flips away from oauth —
// a name that still exists under the candidate must vanish exactly when its
// mode stops being oauth — while kept-oauth, newly added and api_key-only
// instances never do.
func TestOAuthVanishNames(t *testing.T) {
	oauth := func() config.ChatGPTConfig {
		return config.ChatGPTConfig{Auth: config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth}}
	}
	apiKey := func() config.ChatGPTConfig {
		return config.ChatGPTConfig{Auth: config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeAPIKey}}
	}
	mode := func(c config.ChatGPTConfig) string { return c.Auth.Mode }

	t.Run("removed oauth instance vanishes", func(t *testing.T) {
		previous := map[string]config.ChatGPTConfig{"a": oauth(), "b": apiKey()}
		candidate := map[string]config.ChatGPTConfig{"b": apiKey()}
		if got, want := oauthVanishNames(previous, candidate, mode), []string{"a"}; !slices.Equal(got, want) {
			t.Errorf("oauthVanishNames = %v, want %v", got, want)
		}
	})

	t.Run("flipped instance vanishes though the name survives", func(t *testing.T) {
		previous := map[string]config.ChatGPTConfig{"a": oauth()}
		candidate := map[string]config.ChatGPTConfig{"a": apiKey()}
		if got, want := oauthVanishNames(previous, candidate, mode), []string{"a"}; !slices.Equal(got, want) {
			t.Errorf("oauthVanishNames = %v, want %v", got, want)
		}
	})

	t.Run("kept oauth instance does not vanish", func(t *testing.T) {
		previous := map[string]config.ChatGPTConfig{"a": oauth()}
		candidate := map[string]config.ChatGPTConfig{"a": oauth()}
		if got := oauthVanishNames(previous, candidate, mode); len(got) != 0 {
			t.Errorf("oauthVanishNames = %v, want none", got)
		}
	})

	t.Run("added instance never vanishes and api_key removal does not cascade", func(t *testing.T) {
		previous := map[string]config.ChatGPTConfig{"key": apiKey()}
		candidate := map[string]config.ChatGPTConfig{"new": oauth()}
		if got := oauthVanishNames(previous, candidate, mode); len(got) != 0 {
			t.Errorf("oauthVanishNames = %v, want none", got)
		}
	})

	t.Run("multiple vanished names come back sorted", func(t *testing.T) {
		previous := map[string]config.ChatGPTConfig{"z": oauth(), "m": oauth(), "a": oauth()}
		candidate := map[string]config.ChatGPTConfig{"a": apiKey(), "m": apiKey(), "z": apiKey()}
		if got, want := oauthVanishNames(previous, candidate, mode), []string{"a", "m", "z"}; !slices.Equal(got, want) {
			t.Errorf("oauthVanishNames = %v, want %v", got, want)
		}
	})

	t.Run("empty previous yields none", func(t *testing.T) {
		if got := oauthVanishNames(map[string]config.ChatGPTConfig{}, map[string]config.ChatGPTConfig{"a": oauth()}, mode); len(got) != 0 {
			t.Errorf("oauthVanishNames = %v, want none", got)
		}
	})
}

// TestOAuthModeConstantsAgree pins the equality the cascade helpers rely
// on: oauthVanishNames and oauthModeNames compare BOTH families' auth
// modes against ChatGPTAuthModeOAuth, so a divergence between the two
// constants would silently skip the kimi half of the sign-out cascade
// (see the comment in oauthVanishNames).
func TestOAuthModeConstantsAgree(t *testing.T) {
	if config.ChatGPTAuthModeOAuth != config.KimiAuthModeOAuth {
		t.Fatalf("ChatGPTAuthModeOAuth = %q, KimiAuthModeOAuth = %q: the oauth cascade helpers compare both families against the ChatGPT constant",
			config.ChatGPTAuthModeOAuth, config.KimiAuthModeOAuth)
	}
}

package backend

import (
	"slices"

	"github.com/v0lka/c0wrk/backend/config"
)

// The typed provider sections hold named instances (llm.anthropic,
// llm.chatgpt and llm.kimi are maps) served per-instance by the config RPC
// surface and by the provider-auth flows: one auth state, keychain record
// and builder seam entry per instance name.

// oauthVanishNames lists the typed instances whose oauth usage a section
// replacement terminates: oauth-mode under `previous` and either removed or
// no longer oauth-mode under `candidate`, in sorted order. Each such
// instance's subscription credential would be orphaned — the cascade
// sign-out set (the instance's keychain record is per instance since the
// per-instance auth registry).
func oauthVanishNames[V any](previous, candidate map[string]V, authMode func(V) string) []string {
	// One constant stands for both families' oauth mode: ChatGPTAuthModeOAuth
	// and KimiAuthModeOAuth are both the string "oauth", so the comparison
	// below covers kimi too — a divergence between the constants would
	// silently skip the kimi half of the sign-out cascade.
	isOAuth := func(m map[string]V, name string) bool {
		v, ok := m[name]
		return ok && authMode(v) == config.ChatGPTAuthModeOAuth
	}
	vanished := make([]string, 0)
	for name := range previous {
		if isOAuth(previous, name) && !isOAuth(candidate, name) {
			vanished = append(vanished, name)
		}
	}
	slices.Sort(vanished)
	return vanished
}

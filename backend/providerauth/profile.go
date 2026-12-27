package providerauth

import (
	"fmt"
	"strings"

	"github.com/v0lka/c0wrk/backend/config"
)

// Profile describes one subscription provider's OAuth and API endpoints as
// pure data; ChatGPT() and Kimi() are the production profiles.
type Profile struct {
	// ProviderID keys the persisted secret and appears in diagnostics.
	ProviderID string
	// Issuer is the OAuth issuer base URL, without a trailing slash
	// (e.g. "https://auth.openai.com").
	Issuer string
	// ClientID is the public OAuth client identifier (PKCE, no client secret).
	ClientID string
	// Scopes is the OAuth scope list requested at authorization.
	Scopes []string
	// Originator is the value of the "originator" header sent to the issuer's
	// token endpoint, identifying the calling application ("c0wrk").
	Originator string
	// TokenHeaders carries additional provider-required token-endpoint headers.
	TokenHeaders map[string]string
	// APIHeaders carries static headers required on model-API requests.
	APIHeaders map[string]string
	// AccountIDHeader, when set, carries Identity.ChatGPTAccountID under this
	// model-API header name. Only OpenAI's profile sets it.
	AccountIDHeader string
	// DeviceFlow selects Device Authorization Grant instead of loopback PKCE.
	DeviceFlow bool
	// Region binds persisted credentials to the selected issuer region; empty
	// disables region scoping for providers without regional profiles.
	Region string
	// Instance is the typed-instance name (the llm.chatgpt / llm.kimi map
	// key) this profile's credentials belong to; it addresses the
	// SecretStore key and the region-rejection marker, never the OAuth
	// endpoints. Empty keeps the pre-instances keys
	// ("providerauth:<provider>").
	Instance string
	// APIBaseURL is the provider's model-API base URL.
	APIBaseURL string
	// RedirectPort is the loopback redirect port — not negotiable: the issuer
	// allow-lists the exact redirect URI, so a busy port fails the sign-in
	// with an actionable error, never a port fallback
	// (specs/domains/llm-providers.md).
	RedirectPort int
	// RedirectHost is the host named in the registered redirect URI
	// ("localhost") — a name browsers may resolve to either loopback family.
	RedirectHost string
	// RedirectPath is the exact redirect path registered for the OAuth client
	// ("/auth/callback" for the Codex CLI client), served by the listener.
	RedirectPath string
	// AuthorizeParams carries provider-specific extra authorize-query
	// parameters (Codex simplified-flow switches, originator, …); the flow
	// always sets the core OAuth parameters itself.
	AuthorizeParams map[string]string
}

// AuthorizeURL returns the issuer's authorization endpoint.
func (p Profile) AuthorizeURL() string {
	return p.Issuer + "/oauth/authorize"
}

// TokenURL returns the issuer's token endpoint for the selected flow.
func (p Profile) TokenURL() string {
	if p.DeviceFlow {
		return p.Issuer + "/api/oauth/token"
	}
	return p.Issuer + "/oauth/token"
}

// DeviceAuthorizationURL returns the Device Authorization Grant start endpoint.
func (p Profile) DeviceAuthorizationURL() string {
	return p.Issuer + "/api/oauth/device_authorization"
}

// RedirectURI returns the loopback redirect URI for the given local port.
func (p Profile) RedirectURI(port int) string {
	return fmt.Sprintf("http://%s:%d%s", p.RedirectHost, port, p.RedirectPath)
}

// ScopeString returns the space-joined scope list for the authorize request.
func (p Profile) ScopeString() string {
	return strings.Join(p.Scopes, " ")
}

// secretKey returns the SecretStore key under which this provider's tokens
// are persisted: "providerauth:<provider>:<instance>" once an instance is
// bound, "providerauth:<provider>" for the pre-instances single record. The
// instance segment feeds a store key, so it must satisfy the
// provider-instance name contract — an invalid name fails closed instead of
// addressing (or creating) a record the config boundary would never have
// derived (config names are validated at load and save; this re-check keeps
// every future caller honest).
func (p Profile) secretKey() (string, error) {
	key := "providerauth:" + p.ProviderID
	if p.Instance != "" {
		if !config.ValidProviderInstanceName(p.Instance) {
			return "", fmt.Errorf("providerauth: instance name %q is not a valid provider-instance name", p.Instance)
		}
		key += ":" + p.Instance
	}
	return key, nil
}

// legacySecretKey is the pre-instances SecretStore key this provider's
// single credential lived under; the restore migrates it into the scoped
// key of the instance carrying the provider's own id ("chatgpt"/"kimi").
func (p Profile) legacySecretKey() string {
	return "providerauth:" + p.ProviderID
}

// legacyInstance reports whether this profile is the provider-type's
// default instance — the sole heir of the pre-instances keychain record and
// region-rejection marker. Only it reads those legacy artifacts; any other
// instance starts from a clean slate instead of inheriting another
// instance's credential.
func (p Profile) legacyInstance() bool {
	return p.Instance == p.ProviderID
}

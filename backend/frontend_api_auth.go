package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
	"github.com/v0lka/fl1nt/llm"
)

const (
	chatGPTSignInJoinTimeout  = providerAuthSignInJoinTimeout
	chatGPTSignInStartTimeout = providerAuthSignInStartTimeout
	chatgptAuthEventPending   = providerAuthEventPending
	chatgptAuthEventSuccess   = providerAuthEventSuccess
	chatgptAuthEventError     = providerAuthEventError
	chatgptAuthEventCancelled = providerAuthEventCancelled
)

type chatGPTAuthManager = providerAuthManager

// chatGPTAuthDescriptor builds the provider-auth descriptor of one chatgpt
// typed instance: the profile carries the instance name (the keychain key
// suffix), the auth mode and profile region read the instance's own config
// entry, and the emitted events name the instance.
func (f *FrontendAPI) chatGPTAuthDescriptor(instance string) providerAuthDescriptor {
	return providerAuthDescriptor{
		displayName: "ChatGPT",
		profile: func() providerauth.Profile {
			p := providerauth.ChatGPT()
			p.Instance = instance
			return p
		},
		authMode: func() string {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			if f.config == nil {
				return config.ChatGPTAuthModeAPIKey
			}
			return chatGPTAuthModeOrAPIKey(f.config.LLM.ChatGPT[instance].Auth.Mode)
		},
		proxyURL: func() string {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			if f.config == nil {
				return ""
			}
			return f.config.LLM.ChatGPT[instance].ProxyURL
		},
		emit: func(event providerAuthEvent) {
			f.emitChatGPTAuthState(ChatGPTAuthEventData{
				Instance: instance,
				State:    event.state, AuthURL: event.authURL, Error: event.err,
				Email: event.email, AccountID: event.accountID, ExpiresAt: event.expiresAt,
			})
		},
	}
}

func chatGPTAuthModeOrAPIKey(mode string) string {
	if mode == "" {
		return config.ChatGPTAuthModeAPIKey
	}
	return mode
}

// chatGPTAuthState resolves the registry state the chatgpt auth RPCs
// address: the instance must name an entry of the live config's chatgpt
// section — the auth surface never invents states for unknown names.
func (f *FrontendAPI) chatGPTAuthState(instance string) (*providerAuthState, error) {
	if instance == "" {
		return nil, errors.New("ChatGPT auth requires the name of a configured chatgpt instance")
	}
	if !f.chatGPTInstanceKnown(instance) {
		return nil, unknownProviderAuthInstanceError("ChatGPT", instance, f.chatGPTInstanceNames())
	}
	state := f.chatgptAuths.ensure(instance)
	// The known-check and the ensure are two critical sections: a config
	// save dropping the instance between them (dropVanished) would leave
	// ensure's just-created state orphaned — manager-less and invisible to
	// every later save. The re-check withdraws only that empty shell
	// (removeIfIdle, atomically): a state that meanwhile grew a manager, a
	// restore, an in-flight flow or a rebind is LIVE — dropVanished owns
	// its teardown, and removing it here would orphan exactly what the
	// cascade exists to conclude. Either way the RPC answers the
	// unknown-instance refusal.
	if !f.chatGPTInstanceKnown(instance) {
		f.chatgptAuths.removeIfIdle(instance, state)
		return nil, unknownProviderAuthInstanceError("ChatGPT", instance, f.chatGPTInstanceNames())
	}
	return state, nil
}

// chatGPTInstanceKnown reports whether the live config's chatgpt section
// carries the instance.
func (f *FrontendAPI) chatGPTInstanceKnown(instance string) bool {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return false
	}
	_, ok := f.config.LLM.ChatGPT[instance]
	return ok
}

// chatGPTInstanceNames snapshots the live chatgpt section's instance names.
func (f *FrontendAPI) chatGPTInstanceNames() []string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(f.config.LLM.ChatGPT))
}

// chatGPTAuthOwned builds the start-guard closure the chatgpt sign-in RPCs
// hand to startProviderSignIn: at the start's critical section the resolved
// state must still be the registry's live entry and a current config
// member.
func (f *FrontendAPI) chatGPTAuthOwned(instance string, state *providerAuthState) func() bool {
	return func() bool {
		return f.chatgptAuths.owns(instance, state) && f.chatGPTInstanceKnown(instance)
	}
}

// unknownProviderAuthInstanceError is the actionable refusal for an auth
// RPC naming an instance the config does not carry.
func unknownProviderAuthInstanceError(kind, instance string, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("unknown %s instance %q: no %s instances are configured", kind, instance, kind)
	}
	return fmt.Errorf("unknown %s instance %q (configured: %s)", kind, instance, strings.Join(names, ", "))
}

// InitChatGPTAuth restores every configured chatgpt instance's credentials
// without network I/O.
func (l *FrontendAPILifecycle) InitChatGPTAuth() {
	initProviderAuthType(l.f, "ChatGPT", &l.f.chatgptAuths,
		func() []string {
			l.f.configMu.RLock()
			defer l.f.configMu.RUnlock()
			if l.f.config == nil {
				return nil
			}
			return slices.Sorted(maps.Keys(l.f.config.LLM.ChatGPT))
		},
		l.f.chatGPTAuthDescriptor)
}

// StartChatGPTSignIn starts one cancellable browser OAuth flow for the
// named instance.
func (f *FrontendAPI) StartChatGPTSignIn(instance string) (*ChatGPTSignInResponse, error) {
	state, err := f.chatGPTAuthState(instance)
	if err != nil {
		return nil, err
	}
	authURL, err := f.startProviderSignIn(state, f.chatGPTAuthDescriptor(instance), f.chatGPTAuthOwned(instance, state))
	if err != nil {
		return nil, err
	}
	return &ChatGPTSignInResponse{AuthURL: authURL}, nil
}

// CancelChatGPTSignIn cancels the instance's in-flight sign-in; it is
// idempotent.
func (f *FrontendAPI) CancelChatGPTSignIn(instance string) error {
	state, err := f.chatGPTAuthState(instance)
	if err != nil {
		return err
	}
	return f.cancelProviderSignIn(state)
}

// GetChatGPTAuthStatus returns secret-free account and flow state of one
// instance; an unknown instance answers the zero status with the refusal in
// LastError.
func (f *FrontendAPI) GetChatGPTAuthStatus(instance string) ChatGPTAuthStatusResponse {
	state, err := f.chatGPTAuthState(instance)
	if err != nil {
		return ChatGPTAuthStatusResponse{LastError: err.Error()}
	}
	st := f.providerAuthStatus(state, f.chatGPTAuthDescriptor(instance))
	return ChatGPTAuthStatusResponse{
		SignedIn: st.signedIn, Email: st.email, AccountID: st.accountID,
		ExpiresAt: st.expiresAt, Mode: st.mode, InFlight: st.inFlight, LastError: st.lastError,
	}
}

// SignOutChatGPT clears one instance's credentials and withdraws its token
// source.
func (f *FrontendAPI) SignOutChatGPT(instance string) error {
	state, err := f.chatGPTAuthState(instance)
	if err != nil {
		return err
	}
	return f.signOutProvider(state, f.chatGPTAuthDescriptor(instance))
}

// GetChatGPTModelPreset returns the offline Codex preset with fail-soft
// metadata. The preset is provider-type-static: the instance parameter
// rides the per-instance auth contract every subscription RPC shares, and
// an unresolvable instance still yields the offline answer —
// GetChatGPTAuthStatus is the surface that reports unknown instances.
func (f *FrontendAPI) GetChatGPTModelPreset(instance string) ChatGPTModelPresetResponse {
	_, _ = f.chatGPTAuthState(instance)
	var reg *llm.ModelRegistry
	if b := f.builder(); b != nil {
		reg = b.ModelRegistry()
	}
	models := make([]ChatGPTModelPresetEntry, 0, len(chatGPTModelPreset))
	for _, name := range chatGPTModelPreset {
		metadata := resolveSubscriptionModelMetadata(name, reg)
		models = append(models, ChatGPTModelPresetEntry{
			Name: name, ContextWindow: metadata.contextWindow,
			OutputLimit: metadata.outputLimit, Reasoning: metadata.reasoning,
		})
	}
	return ChatGPTModelPresetResponse{Models: models}
}

var chatGPTModelPreset = []string{
	"gpt-6.3-astra",
	"gpt-6.2-sol",
	"gpt-6.2-astra",
	"gpt-5.5",
	"gpt-5.4",
	"gpt-5.4-mini",
	"gpt-5.3-codex",
	"codex-mini-latest",
}

const (
	chatGPTModelsPath = "/models"
	// The current stable Codex CLI release. The ChatGPT backend gates the
	// model catalog PER ENTRY by minimal_client_version and answers a stale
	// client with a 200 and an empty (or clipped) catalog, so this pin must
	// track Codex CLI releases or newly shipped models stay invisible.
	chatGPTCatalogClientVersion = "0.177.4"
)

type chatGPTModelsCatalog struct {
	Models []chatGPTCatalogModel `json:"models"`
}

type chatGPTCatalogModel struct {
	Slug             string `json:"slug"`
	Visibility       string `json:"visibility"`
	Priority         int    `json:"priority"`
	ContextWindow    *int64 `json:"context_window"`
	MaxContextWindow *int64 `json:"max_context_window"`
}

// FetchChatGPTModels returns the live per-account Codex catalog of one
// instance's subscription.
func (f *FrontendAPI) FetchChatGPTModels(instance string) (ChatGPTModelPresetResponse, error) {
	state, err := f.chatGPTAuthState(instance)
	if err != nil {
		return ChatGPTModelPresetResponse{}, err
	}
	query := "?client_version=" + url.QueryEscape(chatGPTCatalogClientVersion)
	body, err := f.fetchSubscriptionCatalog(state, f.chatGPTAuthDescriptor(instance), query, true)
	if err != nil {
		return ChatGPTModelPresetResponse{}, err
	}
	var catalog chatGPTModelsCatalog
	if err := json.Unmarshal(body, &catalog); err != nil {
		return ChatGPTModelPresetResponse{}, fmt.Errorf("fetching the ChatGPT model list: decoding the catalog: %w", err)
	}
	visible := make([]chatGPTCatalogModel, 0, len(catalog.Models))
	for _, cm := range catalog.Models {
		if cm.Slug == "" || cm.Visibility != "list" {
			continue
		}
		visible = append(visible, cm)
	}
	slices.SortStableFunc(visible, func(a, b chatGPTCatalogModel) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.Slug, b.Slug)
	})

	var reg *llm.ModelRegistry
	if b := f.builder(); b != nil {
		reg = b.ModelRegistry()
	}
	models := make([]ChatGPTModelPresetEntry, 0, len(visible))
	for _, cm := range visible {
		models = append(models, chatGPTCatalogEntry(cm, reg))
	}
	return ChatGPTModelPresetResponse{Models: models}, nil
}

func chatGPTCatalogEntry(cm chatGPTCatalogModel, reg *llm.ModelRegistry) ChatGPTModelPresetEntry {
	metadata := resolveSubscriptionModelMetadata(cm.Slug, reg)
	entry := ChatGPTModelPresetEntry{
		Name: cm.Slug, ContextWindow: metadata.contextWindow,
		OutputLimit: metadata.outputLimit, Reasoning: metadata.reasoning,
	}
	if entry.ContextWindow <= 0 {
		if cm.ContextWindow != nil && *cm.ContextWindow > 0 {
			entry.ContextWindow = int(*cm.ContextWindow)
		} else if cm.MaxContextWindow != nil && *cm.MaxContextWindow > 0 {
			entry.ContextWindow = int(*cm.MaxContextWindow)
		}
	}
	return entry
}

// emitChatGPTAuthState publishes secret-free flow transitions.
func (f *FrontendAPI) emitChatGPTAuthState(data ChatGPTAuthEventData) {
	f.seedAcquire()
	if f.emitEvent != nil {
		f.emitEvent(EventChatGPTAuthState, data)
	}
}

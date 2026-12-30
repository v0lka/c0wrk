package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
	"github.com/v0lka/fl1nt/llm"
)

func (f *FrontendAPI) kimiAuthDescriptor(instance string) providerAuthDescriptor {
	return providerAuthDescriptor{
		displayName:     "Kimi",
		notifySignedOut: true,
		profile: func() providerauth.Profile {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			region := ""
			if f.config != nil {
				region = kimiAuthRegionOrGlobal(f.config.LLM.Kimi[instance].Auth.Region)
			}
			p := providerauth.KimiForRegion(region)
			p.Instance = instance
			return p
		},
		authMode: func() string {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			if f.config == nil {
				return config.KimiAuthModeAPIKey
			}
			return kimiAuthModeOrAPIKey(f.config.LLM.Kimi[instance].Auth.Mode)
		},
		proxyURL: func() string {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			if f.config == nil {
				return ""
			}
			return f.config.LLM.Kimi[instance].ProxyURL
		},
		emit: func(event providerAuthEvent) {
			f.emitKimiAuthState(KimiAuthEventData{
				Instance: instance,
				State:    event.state, AuthURL: event.authURL, Error: event.err,
				Email: event.email, ExpiresAt: event.expiresAt,
			})
		},
	}
}

func kimiAuthModeOrAPIKey(mode string) string {
	if mode == "" {
		return config.KimiAuthModeAPIKey
	}
	return mode
}

func kimiAuthRegionOrGlobal(region string) string {
	if region == "" {
		return config.KimiRegionGlobal
	}
	return region
}

// kimiAuthState resolves the registry state the kimi auth RPCs address:
// the instance must name an entry of the live config's kimi section — the
// auth surface never invents states for unknown names.
func (f *FrontendAPI) kimiAuthState(instance string) (*providerAuthState, error) {
	if instance == "" {
		return nil, errors.New("kimi auth requires the name of a configured kimi instance")
	}
	if !f.kimiInstanceKnown(instance) {
		return nil, unknownProviderAuthInstanceError("Kimi", instance, f.kimiInstanceNames())
	}
	state := f.kimiAuths.ensure(instance)
	// The known-check and the ensure are two critical sections: a config
	// save dropping the instance between them (dropVanished) would leave
	// ensure's just-created state orphaned — manager-less and invisible to
	// every later save. The re-check withdraws only that empty shell
	// (removeIfIdle, atomically): a state that meanwhile grew a manager, a
	// restore, an in-flight flow or a rebind is LIVE — dropVanished owns
	// its teardown, and removing it here would orphan exactly what the
	// cascade exists to conclude. Either way the RPC answers the
	// unknown-instance refusal.
	if !f.kimiInstanceKnown(instance) {
		f.kimiAuths.removeIfIdle(instance, state)
		return nil, unknownProviderAuthInstanceError("Kimi", instance, f.kimiInstanceNames())
	}
	return state, nil
}

// kimiInstanceKnown reports whether the live config's kimi section carries
// the instance.
func (f *FrontendAPI) kimiInstanceKnown(instance string) bool {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return false
	}
	_, ok := f.config.LLM.Kimi[instance]
	return ok
}

// kimiInstanceNames snapshots the live kimi section's instance names.
func (f *FrontendAPI) kimiInstanceNames() []string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(f.config.LLM.Kimi))
}

// kimiAuthOwned builds the start-guard closure the kimi sign-in RPCs hand
// to startProviderSignIn: at the start's critical section the resolved
// state must still be the registry's live entry and a current config
// member.
func (f *FrontendAPI) kimiAuthOwned(instance string, state *providerAuthState) func() bool {
	return func() bool {
		return f.kimiAuths.owns(instance, state) && f.kimiInstanceKnown(instance)
	}
}

// rebindKimiAuthRegion forces reauthorization after one instance's region
// switch: the cancelled sign-in is joined, the old credential signed out,
// and a fresh manager constructed under the selected region's profile.
func (f *FrontendAPI) rebindKimiAuthRegion(instance, region string) error {
	state := f.kimiAuths.ensure(instance)
	state.mu.Lock()
	if state.restoring {
		state.mu.Unlock()
		return errors.New("changing the Kimi region is unavailable while the account restore is still reading the OS keychain — try again in a moment")
	}
	if state.rebinding {
		state.mu.Unlock()
		return errors.New("changing the Kimi region is already in progress — try again in a moment")
	}
	state.rebinding = true
	// Owning transition (see providerAuthState.flowEpoch): the rebind takes
	// the instance's terminal ownership whether or not its flow is still
	// inside its dispatch window.
	state.flowEpoch++
	m := state.manager
	if state.inFlight {
		state.cancelRequested = true
		state.cancel()
		done := state.runDone
		timeout := state.rebindJoinTimeoutOverride
		if timeout <= 0 {
			timeout = providerAuthSignInJoinTimeout
		}
		state.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-time.After(timeout):
				state.mu.Lock()
				state.rebinding = false
				state.mu.Unlock()
				return errors.New("changing the Kimi region is unavailable while sign-in cancellation is still concluding — try again in a moment")
			}
		}
	} else {
		state.mu.Unlock()
	}
	defer func() {
		state.mu.Lock()
		state.rebinding = false
		state.mu.Unlock()
	}()

	if m != nil {
		if err := m.SignOut(); err != nil {
			return fmt.Errorf("signing out of Kimi before the region change: %w", err)
		}
	}
	desc := f.kimiAuthDescriptor(instance)
	desc.profile = func() providerauth.Profile {
		p := providerauth.KimiForRegion(region)
		p.Instance = instance
		return p
	}
	newManager := state.newManagerFn
	if newManager == nil {
		newManager = func() (chatGPTAuthManager, error) {
			return providerauth.NewTokenManager(providerauth.ManagerConfig{
				Profile: desc.profile(), Store: providerauth.NewKeyringSecretStore(),
				HTTPClient: f.providerAuthInstanceOutboundHTTPClient(30*time.Second, desc.instanceProxyURL()), Logger: f.log(), AgentDir: f.agentDir,
			})
		}
	}
	m, err := constructProviderAuthManager(newManager)
	if err != nil {
		return fmt.Errorf("initializing Kimi auth for the selected region: %w", err)
	}
	baseURL := state.modelsBaseURLOverride
	if baseURL == "" {
		baseURL = desc.profile().APIBaseURL
	}
	state.mu.Lock()
	state.manager = m
	state.modelsBaseURL = baseURL
	state.initError = ""
	state.lastError = ""
	state.inFlight = false
	state.cancel = nil
	state.runDone = nil
	state.cancelRequested = false
	f.pushProviderManagerProxyClientLocked(state, desc)
	state.mu.Unlock()
	f.syncProviderBuilderSeam()
	desc.emit(providerAuthEvent{state: providerAuthEventCancelled})
	return nil
}

// InitKimiAuth restores every configured kimi instance's credentials
// without network I/O.
func (l *FrontendAPILifecycle) InitKimiAuth() {
	initProviderAuthType(l.f, "Kimi", &l.f.kimiAuths,
		func() []string {
			l.f.configMu.RLock()
			defer l.f.configMu.RUnlock()
			if l.f.config == nil {
				return nil
			}
			return slices.Sorted(maps.Keys(l.f.config.LLM.Kimi))
		},
		l.f.kimiAuthDescriptor)
}

// StartKimiSignIn starts one cancellable browser OAuth flow for the named
// instance.
func (f *FrontendAPI) StartKimiSignIn(instance string) (*KimiSignInResponse, error) {
	state, err := f.kimiAuthState(instance)
	if err != nil {
		return nil, err
	}
	authURL, err := f.startProviderSignIn(state, f.kimiAuthDescriptor(instance), f.kimiAuthOwned(instance, state))
	if err != nil {
		return nil, err
	}
	return &KimiSignInResponse{AuthURL: authURL}, nil
}

// CancelKimiSignIn cancels the instance's in-flight sign-in; it is
// idempotent.
func (f *FrontendAPI) CancelKimiSignIn(instance string) error {
	state, err := f.kimiAuthState(instance)
	if err != nil {
		return err
	}
	return f.cancelProviderSignIn(state)
}

// GetKimiAuthStatus returns secret-free account and flow state of one
// instance; an unknown instance answers the zero status with the refusal in
// LastError.
func (f *FrontendAPI) GetKimiAuthStatus(instance string) KimiAuthStatusResponse {
	state, err := f.kimiAuthState(instance)
	if err != nil {
		return KimiAuthStatusResponse{LastError: err.Error()}
	}
	st := f.providerAuthStatus(state, f.kimiAuthDescriptor(instance))
	return KimiAuthStatusResponse{
		SignedIn: st.signedIn, Email: st.email, ExpiresAt: st.expiresAt,
		Mode: st.mode, InFlight: st.inFlight, LastError: st.lastError,
	}
}

// SignOutKimi clears one instance's credentials and withdraws its token
// source.
func (f *FrontendAPI) SignOutKimi(instance string) error {
	state, err := f.kimiAuthState(instance)
	if err != nil {
		return err
	}
	return f.signOutProvider(state, f.kimiAuthDescriptor(instance))
}

func (f *FrontendAPI) emitKimiAuthState(data KimiAuthEventData) {
	f.seedAcquire()
	if f.emitEvent != nil {
		f.emitEvent(EventKimiAuthState, data)
	}
}

// kimiModelPreset is the offline fallback when the live coding catalog
// cannot be read. Order matches the public Kimi Code model table.
var kimiModelPreset = []string{
	"k3.1-pro",
	"k3.1-pro-highspeed",
	"k3",
	"k3-256k",
	"kimi-for-coding",
	"kimi-for-coding-highspeed",
}

// GetKimiModelPreset returns the offline Kimi for Coding subscription preset.
// API-key mode lists Moonshot platform models through ListProviderModels.
// The signed-in checklist comes from FetchKimiModels.
func (f *FrontendAPI) GetKimiModelPreset() KimiModelPresetResponse {
	var reg *llm.ModelRegistry
	if b := f.builder(); b != nil {
		reg = b.ModelRegistry()
	}
	models := make([]KimiModelPresetEntry, 0, len(kimiModelPreset))
	for _, name := range kimiModelPreset {
		metadata := resolveSubscriptionModelMetadata(name, reg)
		models = append(models, KimiModelPresetEntry{
			Name: name, ContextWindow: metadata.contextWindow,
			OutputLimit: metadata.outputLimit, Reasoning: metadata.reasoning,
		})
	}
	return KimiModelPresetResponse{Models: models}
}

type kimiModelsCatalog struct {
	Data []kimiCatalogModel `json:"data"`
}

type kimiCatalogModel struct {
	ID                string `json:"id"`
	ContextLength     int64  `json:"context_length"`
	SupportsReasoning bool   `json:"supports_reasoning"`
}

// FetchKimiModels returns the models this instance's Kimi for Coding
// subscription currently serves. Server order is kept and redirects are not
// followed.
func (f *FrontendAPI) FetchKimiModels(instance string) (KimiModelPresetResponse, error) {
	state, err := f.kimiAuthState(instance)
	if err != nil {
		return KimiModelPresetResponse{}, err
	}
	body, err := f.fetchSubscriptionCatalog(state, f.kimiAuthDescriptor(instance), "", false)
	if err != nil {
		return KimiModelPresetResponse{}, err
	}
	var catalog kimiModelsCatalog
	if err := json.Unmarshal(body, &catalog); err != nil {
		return KimiModelPresetResponse{}, fmt.Errorf("fetching the Kimi model list: decoding the catalog: %w", err)
	}
	var reg *llm.ModelRegistry
	if b := f.builder(); b != nil {
		reg = b.ModelRegistry()
	}
	models := make([]KimiModelPresetEntry, 0, len(catalog.Data))
	seen := make(map[string]struct{}, len(catalog.Data))
	for _, cm := range catalog.Data {
		if cm.ID == "" {
			continue
		}
		if _, ok := seen[cm.ID]; ok {
			continue
		}
		seen[cm.ID] = struct{}{}
		models = append(models, kimiCatalogEntry(cm, reg))
	}
	return KimiModelPresetResponse{Models: models}, nil
}

func kimiCatalogEntry(cm kimiCatalogModel, reg *llm.ModelRegistry) KimiModelPresetEntry {
	metadata := resolveSubscriptionModelMetadata(cm.ID, reg)
	entry := KimiModelPresetEntry{
		Name: cm.ID, ContextWindow: metadata.contextWindow,
		OutputLimit: metadata.outputLimit, Reasoning: metadata.reasoning,
	}
	if entry.ContextWindow > 0 {
		return entry
	}
	if cm.ContextLength > 0 && cm.ContextLength <= config.MaxModelContextWindow {
		entry.ContextWindow = int(cm.ContextLength)
	}
	entry.Reasoning = cm.SupportsReasoning
	return entry
}

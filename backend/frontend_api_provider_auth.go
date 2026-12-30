package backend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/proxy"
)

// Shared subscription-auth timeouts, mode and flow states.
const (
	providerAuthSignInJoinTimeout  = 5 * time.Second  // Bound joining a cancelled sign-in.
	providerAuthSignInStartTimeout = 10 * time.Second // Bound waiting for the authorization URL.
	providerAuthModeOAuth          = "oauth"          // Browser-issued subscription credentials.
	providerAuthEventPending       = "pending"        // Authorization URL is ready.
	providerAuthEventSuccess       = "success"        // Fresh credentials are usable.
	providerAuthEventError         = "error"          // Sign-in failed.
	providerAuthEventCancelled     = "cancelled"      // Flow or credentials were invalidated.
)

// providerAuthState holds one typed instance's independently restored
// account and in-flight browser flow. The manager is called outside mu,
// except for the proxy-client ordering protocol documented on pushMu.
type providerAuthState struct {
	mu sync.Mutex

	// instance is the typed-instance name (the config llm.chatgpt /
	// llm.kimi map key) this state serves — the keychain record suffix,
	// the builder seam key and the auth event payload's instance field.
	instance string

	pushMu           sync.Mutex
	pushSeq          uint64
	pushInstalledSeq uint64
	// pushedProxyURL mirrors the instance proxy_url the manager's current
	// token-endpoint client was built from ("" = the global posture).
	// Guarded by mu; written by pushProviderManagerProxyClientLocked, read
	// by syncProviderAuthRegistries to re-push only when a save changed the
	// URL. Typed instances carry no TLS pin — only routing (ADR-179).
	pushedProxyURL string

	manager   providerAuthManager
	initError string
	restoring bool

	// authMode is the instance's config auth mode captured at the last
	// known-configured moment (the restore call sites read the live
	// config before the unbounded keychain read starts, and every config
	// save's registry sync re-reads it for every configured instance).
	// The restore's vanish branch consults it because at that point the
	// live config no longer carries the instance: an oauth-mode removal's
	// save cascade is a nil-manager no-op against an in-flight restore, so
	// the vanish branch completes it, while a non-oauth removal
	// deliberately keeps its credential on disk (the dropVanished
	// contract).
	authMode string

	inFlight        bool
	cancel          context.CancelFunc
	runDone         chan struct{}
	cancelRequested bool
	// rebinding excludes new sign-ins during a region transition.
	rebinding                 bool
	rebindJoinTimeoutOverride time.Duration
	lastError                 string

	// flowEpoch increments on every lifecycle transition that takes ownership
	// of the instance's flow state: a new sign-in start, a region rebind, a
	// sign-out. A flow goroutine captures the epoch it ran under and
	// re-checks it at its terminal dispatch — the inFlight flag it clears
	// early can be observed false in its wake by a transition that then
	// proceeds WITHOUT joining runDone, and that transition's own terminal
	// state and event must not be reordered behind (or misattributed by) the
	// finishing flow's dispatch (dispatchSignInTerminal).
	flowEpoch uint64

	modelsBaseURL string
	// The *Override fields and newManagerFn below are test-injected seams:
	// written only from tests before the RPC runs, read without state.mu at
	// their single use site — do not add a production writer without taking
	// state.mu (fetchSubscriptionCatalog reads modelsBaseURLOverride under
	// the lock as belt-and-braces for the same inject-once data).
	modelsBaseURLOverride string

	signInStartTimeoutOverride time.Duration
	newManagerFn               func() (providerAuthManager, error)
}

type providerAuthManager interface {
	SignIn(ctx context.Context, opener providerauth.BrowserOpener) (*providerauth.SignInResult, error)
	SignOut() error
	Status() providerauth.AccountStatus
	Token(ctx context.Context) (llm.BearerToken, error)
}

var _ providerAuthManager = (*providerauth.TokenManager)(nil)

// providerAuthStates is one provider type's per-instance auth-state
// registry, keyed by the typed-instance name. The shared lifecycle ensures
// a state per configured instance at startup and after every config save;
// the auth RPCs address instances through it. Instances removed from the
// config conclude any in-flight sign-in and leave the registry: an
// oauth-mode credential was cascaded out by the save, while a non-oauth
// instance's on-disk credential is deliberately left in place.
type providerAuthStates struct {
	mu     sync.Mutex
	states map[string]*providerAuthState
}

// ensure returns the named state, creating it on first use.
func (s *providerAuthStates) ensure(name string) *providerAuthState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states == nil {
		s.states = make(map[string]*providerAuthState)
	}
	st, ok := s.states[name]
	if !ok {
		st = &providerAuthState{instance: name}
		s.states[name] = st
	}
	return st
}

// lookup returns the named state without creating it; ok is false when the
// instance has no state.
func (s *providerAuthStates) lookup(name string) (*providerAuthState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[name]
	return st, ok
}

// remove drops the named state from the registry (its credential was
// cascaded out or it never had one).
func (s *providerAuthStates) remove(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, name)
}

// removeIfIdle drops the named state from the registry only while it still
// resolves to st and st is idle — no manager, no restore, no in-flight
// flow, no region rebind. Holding the state lock across the emptiness
// check and the registry delete closes the check-then-act window a
// lookup+remove pair would leave: a sign-in start that slipped in between
// either sets inFlight before the check reads it (the delete is refused)
// or finds its state deleted from under it (its owned() start guard
// refuses). The state lock is taken FIRST and held across the registry
// delete — the st.mu → s.mu order every ownership re-check under st.mu
// already uses (startProviderSignIn's owned(), the restore's stillOwned()
// closures reaching owns() → lookup()) — so the registry mutex is never
// held while waiting for a state mutex and the two critical sections can
// never form the circular wait an s.mu → st.mu acquisition would invite.
// The auth RPCs' vanished-instance re-check uses this so the withdraw can
// only ever take the empty shell ensure() just created — a state that is
// live belongs to dropVanished's teardown (flowEpoch bump,
// cancel-and-join, remove), and an unconditional remove would orphan
// exactly what that cascade exists to conclude.
func (s *providerAuthStates) removeIfIdle(name string, st *providerAuthState) bool {
	st.mu.Lock()
	if st.manager != nil || st.restoring || st.inFlight || st.rebinding {
		st.mu.Unlock()
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer st.mu.Unlock()
	if s.states[name] != st {
		return false
	}
	delete(s.states, name)
	return true
}

// all lists the live states in instance-name order.
func (s *providerAuthStates) all() []*providerAuthState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*providerAuthState, 0, len(s.states))
	for _, name := range slices.Sorted(maps.Keys(s.states)) {
		out = append(out, s.states[name])
	}
	return out
}

// owns reports whether name still resolves to exactly this state — false
// once a registry drop removed it, or a remove + re-ensure replaced the
// state object behind the same name.
func (s *providerAuthStates) owns(name string, st *providerAuthState) bool {
	live, ok := s.lookup(name)
	return ok && live == st
}

type providerAuthDescriptor struct {
	displayName string
	profile     func() providerauth.Profile
	authMode    func() string
	// proxyURL reads the instance's live config proxy_url (ADR-179): empty
	// = the global proxy posture applies to this instance's auth traffic,
	// set = the URL is the instance's ONLY dial path. Nil reads as ""
	// (descriptors a test double assembled by hand).
	proxyURL func() string
	// notifySignedOut publishes cancelled so account-scoped UI state is invalidated.
	notifySignedOut bool
	emit            func(providerAuthEvent)
}

// instanceProxyURL resolves the descriptor's per-instance proxy URL,
// treating a nil closure as the inherit-global posture.
func (d providerAuthDescriptor) instanceProxyURL() string {
	if d.proxyURL == nil {
		return ""
	}
	return d.proxyURL()
}

type providerAuthEvent struct {
	state     string
	authURL   string
	err       string
	email     string
	accountID string
	expiresAt string
}

type providerAuthStatus struct {
	signedIn  bool
	email     string
	accountID string
	expiresAt string
	mode      string
	inFlight  bool
	lastError string
}

// initProviderAuthType restores every instance of one subscription provider
// type: each configured instance gets a registry state and an independent
// keychain restore, then the builder seam is republished once and the
// router rebuilt once when any restored oauth-mode instance is signed in.
// snapshot returns the sorted instance names of the live config section;
// re-reading it per instance skips names a concurrent config save removed
// mid-init, and the same re-read plus the registry ownership check drives
// the restore's vanish branch (see restoreProviderAuthState). The restore
// runs without network I/O.
func initProviderAuthType(
	f *FrontendAPI,
	displayName string,
	states *providerAuthStates,
	snapshot func() []string,
	descFn func(string) providerAuthDescriptor,
) {
	if err := f.ctx().Err(); err != nil {
		return
	}
	anySignedIn := false
	processed := map[string]struct{}{}
	for {
		target := ""
		for _, name := range snapshot() {
			if _, done := processed[name]; !done {
				target = name
				break
			}
		}
		if target == "" {
			break
		}
		processed[target] = struct{}{}
		st := states.ensure(target)
		// Capture the config auth mode while the instance is still a live
		// config entry — the restore's vanish branch needs it after the
		// removal, when the live config no longer answers.
		mode := descFn(target).authMode()
		st.mu.Lock()
		st.authMode = mode
		st.mu.Unlock()
		stillOwned := func() bool {
			return slices.Contains(snapshot(), target) && states.owns(target, st)
		}
		if f.restoreProviderAuthState(st, descFn(target), stillOwned) &&
			descFn(target).authMode() == providerAuthModeOAuth {
			anySignedIn = true
		}
	}
	f.syncProviderBuilderSeam()
	if anySignedIn {
		f.rebuildRouterAfterProviderAuthChange(displayName)
	}
}

// restoreProviderAuthState constructs the instance's manager and restores
// its persisted credentials, reporting whether the restore landed signed
// in. stillOwned re-checks ownership once the unbounded keychain read
// returns: a config save that raced the restore saw no manager (its
// cascade is a nil-manager no-op) and dropped the state, so installing the
// late manager would orphan a signed-in credential behind a removed
// instance — it is dropped instead, with the vanish branch completing the
// save's cascade for an oauth-mode instance (a best-effort sign-out) and
// deliberately keeping the on-disk credential for any other mode (the
// dropVanished contract), with no install and no event. An
// already-restored (or in-flight) state is left alone, so init and
// config-save syncs can call it interchangeably; a construction failure is
// recorded as the state's initError (the RPC refusal names it) until a
// later restore attempt succeeds — the registry syncs retry it after every
// save.
func (f *FrontendAPI) restoreProviderAuthState(state *providerAuthState, desc providerAuthDescriptor, stillOwned func() bool) bool {
	if err := f.ctx().Err(); err != nil {
		return false
	}
	state.mu.Lock()
	if state.manager != nil || state.restoring {
		m := state.manager
		state.mu.Unlock()
		if m == nil {
			return false
		}
		return m.Status().SignedIn
	}
	newManager := state.newManagerFn
	if newManager == nil {
		newManager = func() (providerAuthManager, error) {
			return providerauth.NewTokenManager(providerauth.ManagerConfig{
				Profile:    desc.profile(),
				Store:      providerauth.NewKeyringSecretStore(),
				HTTPClient: f.providerAuthInstanceOutboundHTTPClient(30*time.Second, desc.instanceProxyURL()),
				Logger:     f.log(),
				AgentDir:   f.agentDir,
			})
		}
	}
	state.restoring = true
	state.mu.Unlock()
	m, err := constructProviderAuthManager(newManager)
	baseURL := state.modelsBaseURLOverride
	if baseURL == "" {
		baseURL = desc.profile().APIBaseURL
	}
	state.mu.Lock()
	state.restoring = false
	if err != nil {
		state.initError = err.Error()
		state.mu.Unlock()
		f.log().Warn(desc.displayName+" subscription auth unavailable", "instance", state.instance, "error", err)
		return false
	}
	if !stillOwned() {
		// The probe and the install share this critical section: a save
		// committing the removal mid-window still cascades (its
		// nil-manager no-op ran before this lock) against the installed
		// manager instead of dropping it, and a save that already
		// committed makes the probe false here.
		authMode := state.authMode
		state.mu.Unlock()
		if authMode != providerAuthModeOAuth {
			// A non-oauth instance's removal deliberately keeps its
			// credential on disk (the dropVanished contract, mirrored by
			// the save's own cascade), and that cascade was a nil-manager
			// no-op against this in-flight restore — so the vanish branch
			// must not complete a sign-out the removal never asked for:
			// the late manager is discarded, the keychain record stays
			// exactly as the removal found it.
			f.log().Info(desc.displayName+" instance was removed while its restore was reading the keychain; its auth mode is not oauth, so the on-disk credential is kept", "instance", state.instance)
			return false
		}
		if signErr := m.SignOut(); signErr != nil {
			f.log().Warn(desc.displayName+" subscription credential could not be cleared for the removed instance", "instance", state.instance, "error", signErr)
		} else {
			f.log().Info(desc.displayName+" subscription credential cleared: the instance was removed while its restore was reading the keychain", "instance", state.instance)
		}
		return false
	}
	state.manager = m
	state.modelsBaseURL = baseURL
	state.mu.Unlock()

	var restoreWarning string
	if wm, ok := m.(interface{ LoadWarning() string }); ok {
		restoreWarning = wm.LoadWarning()
	}
	state.mu.Lock()
	f.pushProviderManagerProxyClientLocked(state, desc)
	if restoreWarning != "" {
		state.lastError = restoreWarning
		f.log().Warn(desc.displayName+" subscription auth restored with a problem", "instance", state.instance, "warning", restoreWarning)
	}
	state.mu.Unlock()
	if err := f.ctx().Err(); err != nil {
		return false
	}

	st := m.Status()
	if st.SignedIn {
		// No in-flight guard is needed on this correction: it can only run
		// on FRESH construction (a state with a live manager short-circuits
		// at the top), while an interactive sign-in runs only on a state
		// that already has its manager — the two are mutually exclusive.
		state.mu.Lock()
		event := providerAuthEvent{
			state:     providerAuthEventSuccess,
			email:     providerAuthIdentityField(st.Identity, func(i *providerauth.Identity) string { return i.Email }),
			accountID: providerAuthIdentityField(st.Identity, func(i *providerauth.Identity) string { return i.ChatGPTAccountID }),
		}
		if !st.ExpiresAt.IsZero() {
			event.expiresAt = st.ExpiresAt.Format(time.RFC3339)
		}
		desc.emit(event)
		state.mu.Unlock()
	}
	return st.SignedIn
}

func constructProviderAuthManager(newManager func() (providerAuthManager, error)) (m providerAuthManager, err error) {
	defer func() {
		if r := recover(); r != nil {
			m = nil
			err = fmt.Errorf("the OS keychain backend panicked during the account restore: %v", r)
		}
	}()
	return newManager()
}

func providerAuthNilManagerRefusalLocked(state *providerAuthState, desc providerAuthDescriptor, action string) error {
	switch {
	case state.initError != "":
		return fmt.Errorf("%s %s is unavailable on this machine: %s", desc.displayName, action, state.initError)
	case state.restoring:
		return fmt.Errorf("%s %s is unavailable while the account restore is still reading the OS keychain — try again in a moment", desc.displayName, action)
	default:
		return fmt.Errorf("%s %s is unavailable: the auth subsystem was not initialized", desc.displayName, action)
	}
}

type providerAuthSignInStart struct {
	url string
	err error
}

// startProviderSignIn launches the state's browser sign-in flow and waits
// (bounded) for the authorization URL. owned re-validates the caller's
// resolution inside the start's critical section: a config save can drop
// the instance between the registry resolution and here, and a flow
// launched under a dropped state would run its keychain write for an
// instance the current config no longer carries (a re-created same-named
// instance would resurrect the orphaned account). A save committing after
// the guard observes the inFlight transition and cancels the flow instead —
// see cancelProviderAuthFlow.
func (f *FrontendAPI) startProviderSignIn(state *providerAuthState, desc providerAuthDescriptor, owned func() bool) (string, error) {
	state.mu.Lock()
	if state.rebinding {
		state.mu.Unlock()
		return "", fmt.Errorf("%s sign-in is unavailable while the account region is changing — try again in a moment", desc.displayName)
	}
	if state.inFlight {
		state.mu.Unlock()
		return "", fmt.Errorf("a %s sign-in is already in progress — cancel it before starting another", desc.displayName)
	}
	m := state.manager
	if m == nil {
		err := providerAuthNilManagerRefusalLocked(state, desc, "sign-in")
		state.mu.Unlock()
		return "", err
	}
	if !owned() {
		state.mu.Unlock()
		return "", fmt.Errorf("cannot start the %s sign-in: the instance is no longer a live configuration entry — restart the sign-in from the provider settings", desc.displayName)
	}
	ctx, cancel := context.WithCancel(f.ctx())
	// Owning transition (see flowEpoch): this flow becomes the instance's
	// terminal owner; the goroutine captures the epoch to re-check at its
	// dispatch.
	state.inFlight = true
	state.flowEpoch++
	flowEpoch := state.flowEpoch
	state.cancel = cancel
	runDone := make(chan struct{})
	state.runDone = runDone
	state.cancelRequested = false
	state.lastError = ""
	state.mu.Unlock()

	// Defense-in-depth at the keychain commit: arm the manager's commit
	// guard with THIS flow's ownership (its epoch, the registry entry and
	// the live config membership — the same predicate the start guard
	// checked). The cancel-and-join helpers conclude a superseded flow
	// before it can write; a flow that outlives its bounded join is stopped
	// here, at the persist, instead of resurrecting a credential for an
	// instance the current state no longer owns. Test doubles without the
	// setter skip the armament — production TokenManager carries it.
	if setter, ok := m.(interface{ SetCommitGuard(func() error) }); ok {
		flowOwned := func() bool {
			state.mu.Lock()
			sameEpoch := state.flowEpoch == flowEpoch
			state.mu.Unlock()
			return sameEpoch && owned()
		}
		setter.SetCommitGuard(func() error {
			if flowOwned() {
				return nil
			}
			return errors.New("this flow no longer owns the instance's auth state")
		})
	}

	urlCh := make(chan providerAuthSignInStart, 1)
	openerCalled := false
	opener := func(authURL string) error {
		openerCalled = true
		desc.emit(providerAuthEvent{state: providerAuthEventPending, authURL: authURL})
		urlCh <- providerAuthSignInStart{url: authURL}
		return nil
	}
	go func() {
		defer close(runDone)
		result, err := m.SignIn(ctx, opener)
		if err != nil && !openerCalled {
			urlCh <- providerAuthSignInStart{err: err}
		}
		state.mu.Lock()
		requested := state.cancelRequested
		rebinding := state.rebinding
		state.inFlight = false
		state.cancel = nil
		state.runDone = nil
		state.cancelRequested = false
		state.mu.Unlock()
		cancel()
		f.dispatchSignInTerminal(state, desc, flowEpoch, result, err, requested, rebinding)
	}()

	timeout := state.signInStartTimeoutOverride
	if timeout <= 0 {
		timeout = providerAuthSignInStartTimeout
	}
	select {
	case start := <-urlCh:
		if start.err != nil {
			return "", fmt.Errorf("starting the %s sign-in flow: %w", desc.displayName, start.err)
		}
		return start.url, nil
	case <-time.After(timeout):
		select {
		case start := <-urlCh:
			if start.err != nil {
				return "", fmt.Errorf("starting the %s sign-in flow: %w", desc.displayName, start.err)
			}
			return start.url, nil
		default:
		}
		state.mu.Lock()
		if state.inFlight {
			state.cancelRequested = true
		}
		state.mu.Unlock()
		cancel()
		return "", fmt.Errorf("starting the %s sign-in flow: no authorization URL within %s", desc.displayName, timeout)
	}
}

func (f *FrontendAPI) cancelProviderSignIn(state *providerAuthState) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.inFlight && state.cancel != nil {
		state.cancelRequested = true
		state.cancel()
	}
	return nil
}

func (f *FrontendAPI) providerAuthStatus(state *providerAuthState, desc providerAuthDescriptor) providerAuthStatus {
	mode := desc.authMode()
	state.mu.Lock()
	m := state.manager
	resp := providerAuthStatus{mode: mode, inFlight: state.inFlight, lastError: state.lastError}
	initErr := state.initError
	state.mu.Unlock()
	if m == nil {
		if resp.lastError == "" {
			resp.lastError = initErr
		}
		return resp
	}
	st := m.Status()
	resp.signedIn = st.SignedIn
	if st.SignedIn {
		resp.email = providerAuthIdentityField(st.Identity, func(i *providerauth.Identity) string { return i.Email })
		resp.accountID = providerAuthIdentityField(st.Identity, func(i *providerauth.Identity) string { return i.ChatGPTAccountID })
		if !st.ExpiresAt.IsZero() {
			resp.expiresAt = st.ExpiresAt.Format(time.RFC3339)
		}
	}
	return resp
}

// cancelProviderAuthFlow cancels the state's in-flight sign-in and waits
// (bounded) for the flow goroutine to conclude, so a cancelled flow can
// never land its keychain write or emit a terminal event after the caller
// proceeded: an orphaned credential would resurrect a signed-in account
// under a re-created instance name. A no-op when nothing is in flight; the
// cancelled event the flow goroutine emits on its way out is part of the
// contract (this helper emits nothing of its own). Caller holds no locks.
func (f *FrontendAPI) cancelProviderAuthFlow(state *providerAuthState, displayName, proceedNote string) {
	state.mu.Lock()
	if !state.inFlight {
		state.mu.Unlock()
		return
	}
	state.cancelRequested = true
	state.cancel()
	done := state.runDone
	state.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(providerAuthSignInJoinTimeout):
		f.log().Warn(proceedNote + " while a cancelled " + displayName + " sign-in was still concluding")
	}
}

func (f *FrontendAPI) signOutProvider(state *providerAuthState, desc providerAuthDescriptor) error {
	state.mu.Lock()
	m := state.manager
	if m == nil {
		err := providerAuthNilManagerRefusalLocked(state, desc, "sign-out")
		state.mu.Unlock()
		return err
	}
	// Owning transition (see flowEpoch): the sign-out takes the instance's
	// terminal ownership even when its flow already cleared inFlight and is
	// inside its dispatch window.
	state.flowEpoch++
	state.mu.Unlock()
	f.cancelProviderAuthFlow(state, desc.displayName, "sign-out proceeded")
	if err := m.SignOut(); err != nil {
		return fmt.Errorf("signing out of %s: %w", desc.displayName, err)
	}
	state.mu.Lock()
	state.lastError = ""
	state.mu.Unlock()
	f.syncProviderBuilderSeam()
	f.rebuildRouterAfterProviderAuthChange(desc.displayName)
	if desc.notifySignedOut {
		desc.emit(providerAuthEvent{state: providerAuthEventCancelled})
	}
	return nil
}

// dispatchSignInTerminal is the flow goroutine's post-SignIn terminal
// dispatch. epoch is the flowEpoch the flow ran under: the inFlight flag the
// goroutine clears can be observed false in its wake by a lifecycle
// transition (region rebind, sign-out, a newer sign-in) that then proceeds
// WITHOUT joining runDone — such a transition owns the instance's terminal
// state and event stream when it concludes, so a dispatch whose epoch moved
// must not re-sync the seam for a replaced manager, write its lastError over
// the transition's cleared state, or land its terminal event behind the
// transition's own. A user-requested cancellation keeps the flow as the
// terminal owner (its cancelled event is the flow's own, and a region
// rebind's follow-up cancelled is the documented per-source contract), so
// only the success and error branches re-check.
func (f *FrontendAPI) dispatchSignInTerminal(state *providerAuthState, desc providerAuthDescriptor, epoch uint64, result *providerauth.SignInResult, err error, requested, rebinding bool) {
	current := func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.flowEpoch == epoch
	}
	switch {
	case err == nil && !rebinding:
		if !current() {
			return
		}
		state.mu.Lock()
		state.lastError = ""
		state.mu.Unlock()
		f.syncProviderBuilderSeam()
		f.rebuildRouterAfterProviderAuthChange(desc.displayName)
		// The seam sync and the rebuild queue behind f.saveMu: a lifecycle
		// transition concluding inside that window owns the terminal event
		// stream — re-check so the stale flow's success never lands after
		// the transition's own event.
		if !current() {
			return
		}
		desc.emit(providerAuthEvent{
			state:     providerAuthEventSuccess,
			email:     providerAuthIdentityField(providerAuthIdentity(result), func(i *providerauth.Identity) string { return i.Email }),
			accountID: providerAuthIdentityField(providerAuthIdentity(result), func(i *providerauth.Identity) string { return i.ChatGPTAccountID }),
			expiresAt: providerAuthExpiry(result),
		})
	case requested && (err == nil || errors.Is(err, context.Canceled)):
		desc.emit(providerAuthEvent{state: providerAuthEventCancelled})
	case rebinding && err == nil:
		// The region rebind owns the terminal event and builder state.
	default:
		if !current() {
			return
		}
		state.mu.Lock()
		state.lastError = err.Error()
		state.mu.Unlock()
		// Same terminal re-check as the success branch: the write window is
		// lock-free, but a transition concluding before the emit still owns
		// the stream — its sign-out clears lastError and lands its own
		// event, which the stale flow's error must not follow.
		if !current() {
			return
		}
		desc.emit(providerAuthEvent{state: providerAuthEventError, err: err.Error()})
	}
}

func (f *FrontendAPI) syncProviderBuilderSeam() {
	b := f.builder()
	if b == nil {
		return
	}
	// Only oauth-mode instances participate: the router consults a source
	// solely for entries the adapter marked SubscriptionAuth, and a
	// signed-in instance whose config flipped to api_key must not keep
	// serving its credential. A removed instance left the registry and is
	// absent from both the states and the config section.
	f.configMu.RLock()
	var chatgptOAuth, kimiOAuth map[string]struct{}
	if f.config != nil {
		chatgptOAuth = oauthModeNames(f.config.LLM.ChatGPT, func(c config.ChatGPTConfig) string { return c.Auth.Mode })
		kimiOAuth = oauthModeNames(f.config.LLM.Kimi, func(c config.KimiConfig) string { return c.Auth.Mode })
	}
	f.configMu.RUnlock()
	sources := make(map[string]llm.TokenSource, len(chatgptOAuth)+len(kimiOAuth))
	collect := func(states *providerAuthStates, oauth map[string]struct{}) {
		for _, st := range states.all() {
			if _, ok := oauth[st.instance]; !ok {
				continue
			}
			st.mu.Lock()
			m := st.manager
			st.mu.Unlock()
			if m == nil || !m.Status().SignedIn {
				continue
			}
			sources[st.instance] = m
		}
	}
	collect(&f.chatgptAuths, chatgptOAuth)
	collect(&f.kimiAuths, kimiOAuth)
	if len(sources) == 0 {
		// An EMPTY (non-nil) map, not the zero value: the zero value takes
		// the legacy single-provider path and withdraws "chatgpt" only,
		// leaving a signed-out kimi instance's stale source installed; the
		// empty map takes the replacement path and withdraws the whole set
		// (specs/domains/llm-providers.md, builder invariants).
		b.SetSubscriptionTokenSource(core.BuilderSubscriptionAuthConfig{TokenSources: map[string]llm.TokenSource{}})
		return
	}
	b.SetSubscriptionTokenSource(core.BuilderSubscriptionAuthConfig{TokenSources: sources})
}

// oauthModeNames collects the section's instance names whose auth mode is
// the subscription mode (mirroring oauthVanishNames). Unlike
// oauthVanishNames, the helper takes no per-family constant: both families
// spell their subscription mode with the same "oauth" literal
// (config.ChatGPTAuthModeOAuth and config.KimiAuthModeOAuth), and this
// classification deliberately leans on that — ChatGPTAuthModeOAuth
// compares both sections' auth modes. oauthVanishNames threads each
// caller's own constant precisely so its classification never leans on
// the equality; if the two literals ever diverge, oauthModeNames must
// split per family the same way.
func oauthModeNames[V any](m map[string]V, authMode func(V) string) map[string]struct{} {
	out := make(map[string]struct{}, len(m))
	for name, v := range m {
		if authMode(v) == config.ChatGPTAuthModeOAuth {
			out[name] = struct{}{}
		}
	}
	return out
}

func (f *FrontendAPI) rebuildRouterAfterProviderAuthChange(displayName string) {
	f.saveMu.Lock()
	defer f.saveMu.Unlock()
	f.syncProviderBuilderSeam()
	b := f.builder()
	if b == nil {
		return
	}
	f.configMu.RLock()
	fresh := f.toBuilderConfigLocked()
	b.RebuildJudge(fresh)
	b.UpdateModelOverrides(fresh)
	err := b.RebuildRouter(fresh)
	f.configMu.RUnlock()
	if err != nil {
		f.log().Warn("failed to rebuild the LLM router after a "+displayName+" auth change", "error", err)
	}
}

func (f *FrontendAPI) providerAuthProxyConfig() proxy.Config {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return proxy.Config{}
	}
	return proxy.Config{
		Enabled:    f.config.Proxy.Enabled,
		URL:        config.ExpandEnvVars(f.config.Proxy.URL),
		BypassList: f.config.Proxy.BypassList,
		TLSCertDir: config.ExpandEnvVars(f.config.Proxy.TLSCertDir),
	}
}

func (f *FrontendAPI) providerAuthOutboundHTTPClient(timeout time.Duration) *http.Client {
	client, err := proxy.BuildClient(f.providerAuthProxyConfig(), timeout, f.log())
	if err != nil {
		f.log().Warn("failed to build the subscription-auth outbound proxy client, proceeding without proxy", "error", err)
		return &http.Client{Timeout: timeout}
	}
	if client == nil {
		return &http.Client{Timeout: timeout}
	}
	return client
}

// providerAuthGlobalTLSCertDir resolves the live global proxy posture's
// tls_cert_dir (env references expanded at use time, like every read of the
// global proxy config).
func (f *FrontendAPI) providerAuthGlobalTLSCertDir() string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if f.config == nil {
		return ""
	}
	return config.ExpandEnvVars(f.config.Proxy.TLSCertDir)
}

// providerAuthInstanceOutboundHTTPClient builds the outbound client one
// typed instance's auth traffic rides (ADR-179). A non-empty
// instanceProxyURL is the instance's ONLY dial path: the global proxy
// posture (enabled, URL, bypass list) is ignored for such an instance and
// the process environment's proxy variables are neither consulted nor
// exported — the transport pins its own Proxy function, so routing goes
// strictly through the instance URL. Only the global tls_cert_dir still
// applies: trust anchors are machine posture, not routing. An empty
// instanceProxyURL keeps the historical behavior — the global posture of
// providerAuthOutboundHTTPClient, identical byte for byte.
func (f *FrontendAPI) providerAuthInstanceOutboundHTTPClient(timeout time.Duration, instanceProxyURL string) *http.Client {
	proxyURL := config.ExpandEnvVars(instanceProxyURL)
	if proxyURL == "" {
		return f.providerAuthOutboundHTTPClient(timeout)
	}
	cfg := proxy.Config{
		Enabled:    true,
		URL:        proxyURL,
		TLSCertDir: f.providerAuthGlobalTLSCertDir(),
	}
	client, err := proxy.BuildClient(cfg, timeout, f.log())
	if err != nil {
		// ADR-179, fail-closed: the instance proxy_url is the ONLY dial path
		// of this client — silently riding a direct (or global) client would
		// defeat the strict routing the operator configured. The refusal
		// travels WITH the client: every request fails with the build reason
		// until the posture builds again.
		f.log().Warn("failed to build the subscription-auth outbound proxy client from the instance proxy_url; auth traffic refuses to dial until it builds",
			"error", err)
		return core.MisconfiguredProxyClient(err, timeout)
	}
	if client == nil {
		// Unreachable under BuildClient's contract ((nil, nil) only for a
		// disabled/empty posture); a drift here must fail closed, not dial
		// direct — same refusal shape as the build-error branch above.
		err := errors.New("proxy.BuildClient returned no client for an enabled instance proxy_url")
		f.log().Warn("instance proxy_url client contract violated; auth traffic refuses to dial until it resolves", "error", err)
		return core.MisconfiguredProxyClient(err, timeout)
	}
	return client
}

// pushProviderManagerProxyClientLocked refreshes the token-endpoint client
// from the instance's live proxy posture (ADR-179: an instance proxy_url
// rides its own URL, everyone else the global posture) and records the URL
// the installed client was built from, so a config save that changed it can
// re-push (syncProviderAuthRegistries).
// Caller holds state.mu; installation runs outside it and preserves sequence.
func (f *FrontendAPI) pushProviderManagerProxyClientLocked(state *providerAuthState, desc providerAuthDescriptor) {
	m := state.manager
	if m == nil {
		return
	}
	setter, ok := m.(interface{ SetHTTPClient(*http.Client) })
	if !ok {
		return
	}
	instanceURL := desc.instanceProxyURL()
	client := f.providerAuthInstanceOutboundHTTPClient(30*time.Second, instanceURL)
	state.pushedProxyURL = instanceURL
	state.pushSeq++
	seq := state.pushSeq
	state.mu.Unlock()
	state.pushMu.Lock()
	if seq > state.pushInstalledSeq {
		state.pushInstalledSeq = seq
		setter.SetHTTPClient(client)
	}
	state.pushMu.Unlock()
	state.mu.Lock()
}

func providerAuthIdentity(result *providerauth.SignInResult) *providerauth.Identity {
	if result == nil {
		return nil
	}
	return result.Identity
}

func providerAuthExpiry(result *providerauth.SignInResult) string {
	if result == nil || result.Tokens == nil || result.Tokens.Expiry.IsZero() {
		return ""
	}
	return result.Tokens.Expiry.Format(time.RFC3339)
}

func providerAuthIdentityField(id *providerauth.Identity, get func(*providerauth.Identity) string) string {
	if id == nil {
		return ""
	}
	return get(id)
}

// cascadeProviderSignOut clears the subscription credential and in-memory
// flow state after a config save terminated an instance's oauth usage (the
// instance removed, or its auth mode flipped away from oauth): the same
// cancel-and-join, SignOut and account-invalidation tail signOutProvider
// runs, MINUS the builder seam sync and the router rebuild —
// the UpdateLLMConfig caller holds saveMu across the save and rebuilds once
// at the end (rebuildRouterAfterProviderAuthChange re-enters saveMu and
// would deadlock). Called OUTSIDE configMu under saveMu.
//
// A nil manager means the auth subsystem never initialized on this machine
// (no usable keychain): there is no live flow or credential holder to
// clear, so the deletion proceeds without one — the on-disk credential, if
// any, stays orphaned until a machine where the subsystem works signs it
// out. A SignOut failure fails the whole save (the caller rolls the config
// back), mirroring the region rebind's failure contract.
func (f *FrontendAPI) cascadeProviderSignOut(state *providerAuthState, desc providerAuthDescriptor) error {
	state.mu.Lock()
	m := state.manager
	if m == nil {
		state.mu.Unlock()
		return nil
	}
	// Owning transition (see flowEpoch): the cascaded sign-out takes the
	// instance's terminal ownership even when its flow already cleared
	// inFlight and is inside its dispatch window.
	state.flowEpoch++
	state.mu.Unlock()
	f.cancelProviderAuthFlow(state, desc.displayName, "instance removal proceeded")
	if err := m.SignOut(); err != nil {
		return fmt.Errorf("signing out of %s: %w", desc.displayName, err)
	}
	state.mu.Lock()
	state.lastError = ""
	state.mu.Unlock()
	desc.emit(providerAuthEvent{state: providerAuthEventCancelled})
	return nil
}

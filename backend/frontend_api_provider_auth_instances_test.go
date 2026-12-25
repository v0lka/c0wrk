package backend

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
)

// The per-instance auth registry contract: two subscription instances of
// one provider type run independent auth lifecycles (state, keychain
// record, builder seam entry, event payloads), and an instance the config
// drops leaves both the registry and the seam publication.

// installTwoChatGPTManagers flips the fixture's chatgpt instances to oauth,
// injects one fake manager per instance and runs the startup init.
func installTwoChatGPTManagers(t *testing.T, f *FrontendAPI, primary, secondary *fakeChatGPTManager) {
	t.Helper()
	setChatGPTOAuthMode(t, f)
	f.configMu.Lock()
	f.config.LLM.ChatGPT["work"] = config.ChatGPTConfig{
		Models: []string{"gpt-5.5"},
		Auth:   config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth},
	}
	f.configMu.Unlock()
	f.chatgptAuths.ensure("chatgpt").newManagerFn = func() (chatGPTAuthManager, error) { return primary, nil }
	f.chatgptAuths.ensure("work").newManagerFn = func() (chatGPTAuthManager, error) { return secondary, nil }
	f.Lifecycle().InitChatGPTAuth()
}

// TestProviderAuth_TwoChatGPTInstancesLifecycle pins the independence
// contract: separate sign-ins, separate statuses, separate seam entries and
// event payloads that always name their instance.
func TestProviderAuth_TwoChatGPTInstancesLifecycle(t *testing.T) {
	f, mock, rec := newChatGPTAuthTestAPI(t)
	mc, mw := &fakeChatGPTManager{}, &fakeChatGPTManager{}
	installTwoChatGPTManagers(t, f, mc, mw)

	// Sign the primary instance in; the secondary stays signed out.
	if _, err := f.StartChatGPTSignIn("chatgpt"); err != nil {
		t.Fatalf("StartChatGPTSignIn(chatgpt): %v", err)
	}
	pending := rec.waitForInstanceState(t, "chatgpt", chatgptAuthEventPending)
	if pending.Instance != "chatgpt" {
		t.Fatalf("pending event instance = %q, want chatgpt", pending.Instance)
	}
	success := rec.waitForInstanceState(t, "chatgpt", chatgptAuthEventSuccess)
	if success.Instance != "chatgpt" || success.Email != "user@example.com" {
		t.Fatalf("success event = %+v, want the chatgpt instance's identity", success)
	}

	st := f.GetChatGPTAuthStatus("chatgpt")
	if !st.SignedIn || st.Email != "user@example.com" {
		t.Fatalf("chatgpt status = %+v, want signed in", st)
	}
	if stWork := f.GetChatGPTAuthStatus("work"); stWork.SignedIn || stWork.InFlight {
		t.Fatalf("work status = %+v, want signed out while chatgpt signs in", stWork)
	}
	seam, _ := mock.lastSubscriptionSeam()
	if seam.TokenSources["chatgpt"] == nil || len(seam.TokenSources) != 1 {
		t.Fatalf("seam after chatgpt sign-in = %+v, want exactly the chatgpt source", seam)
	}

	// The secondary signs in independently; both sources coexist.
	if _, err := f.StartChatGPTSignIn("work"); err != nil {
		t.Fatalf("StartChatGPTSignIn(work): %v", err)
	}
	rec.waitForInstanceState(t, "work", chatgptAuthEventSuccess)
	seam, _ = mock.lastSubscriptionSeam()
	if seam.TokenSources["chatgpt"] == nil || seam.TokenSources["work"] == nil || len(seam.TokenSources) != 2 {
		t.Fatalf("seam after both sign-ins = %+v, want both sources", seam)
	}

	// Signing the primary out withdraws only its own source.
	if err := f.SignOutChatGPT("chatgpt"); err != nil {
		t.Fatalf("SignOutChatGPT(chatgpt): %v", err)
	}
	if f.GetChatGPTAuthStatus("chatgpt").SignedIn {
		t.Fatal("chatgpt status remains signed in after sign-out")
	}
	if stWork := f.GetChatGPTAuthStatus("work"); !stWork.SignedIn || stWork.Email != "user@example.com" {
		t.Fatalf("work status after chatgpt sign-out = %+v, want work untouched", stWork)
	}
	seam, _ = mock.lastSubscriptionSeam()
	if seam.TokenSources["work"] == nil || len(seam.TokenSources) != 1 {
		t.Fatalf("seam after chatgpt sign-out = %+v, want exactly the work source", seam)
	}
}

// TestProviderAuth_RemovedInstanceLeavesSeamAndRegistry pins the removal
// contract: the save cascades the removed instance out, the seam publishes
// only the survivors, and the removed name refuses further auth RPCs.
func TestProviderAuth_RemovedInstanceLeavesSeamAndRegistry(t *testing.T) {
	f, mock, rec := newChatGPTAuthTestAPI(t)
	mc := &fakeChatGPTManager{}
	mw := &fakeChatGPTManager{signedIn: true,
		identity: &providerauth.Identity{Email: "work@example.com"}}
	installTwoChatGPTManagers(t, f, mc, mw)

	// Both restored signed in? No — mc starts signed out; sign it in now.
	if _, err := f.StartChatGPTSignIn("chatgpt"); err != nil {
		t.Fatalf("StartChatGPTSignIn(chatgpt): %v", err)
	}
	rec.waitForInstanceState(t, "chatgpt", chatgptAuthEventSuccess)
	rec.waitForInstanceState(t, "work", chatgptAuthEventSuccess) // the restore's correction
	seam, _ := mock.lastSubscriptionSeam()
	if len(seam.TokenSources) != 2 {
		t.Fatalf("seam before removal = %+v, want both sources", seam)
	}

	// The save removes the "work" instance wholesale.
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
		},
	}); err != nil {
		t.Fatalf("UpdateLLMConfig (remove work): %v", err)
	}

	cancelled := rec.waitForInstanceState(t, "work", chatgptAuthEventCancelled)
	if cancelled.Instance != "work" {
		t.Fatalf("cascade event instance = %q, want work", cancelled.Instance)
	}
	if mw.signOutCalls != 1 {
		t.Errorf("removed instance's manager sign-out calls = %d, want 1", mw.signOutCalls)
	}
	if mc.signOutCalls != 0 {
		t.Errorf("survivor's manager sign-out calls = %d, want 0", mc.signOutCalls)
	}
	seam, _ = mock.lastSubscriptionSeam()
	if seam.TokenSources["chatgpt"] == nil || len(seam.TokenSources) != 1 {
		t.Fatalf("seam after removal = %+v, want only the surviving chatgpt source", seam)
	}
	if _, ok := f.chatgptAuths.lookup("work"); ok {
		t.Error("the removed instance's state stayed in the registry")
	}
	st := f.GetChatGPTAuthStatus("work")
	if st.SignedIn || !strings.Contains(st.LastError, "unknown") {
		t.Errorf("status for the removed instance = %+v, want the unknown-instance refusal", st)
	}
}

// TestProviderAuth_RestoreRacingRemovalSignsOut pins the restore-vs-save
// race: a startup restore blocked inside its (unbounded) keychain read
// while a config save removed the instance — the save's cascade saw no
// manager (a nil-manager no-op) and dropped the state — must not install
// the late manager behind the removed instance. The fresh manager is the
// only holder of the restored credential, so it is best-effort signed out;
// no manager is installed, and no event names the removed instance.
func TestProviderAuth_RestoreRacingRemovalSignsOut(t *testing.T) {
	f, _, rec := newChatGPTAuthTestAPI(t)
	mw := &fakeChatGPTManager{signedIn: true,
		identity: &providerauth.Identity{Email: "work@example.com"}}

	// Both instances restore through fakes: the default "chatgpt" state
	// must never reach the real keyring, and "work" blocks inside its
	// construction to hold the restore in the keychain-read window.
	f.chatgptAuths.ensure("chatgpt").newManagerFn = func() (chatGPTAuthManager, error) {
		return &fakeChatGPTManager{}, nil
	}
	f.configMu.Lock()
	f.config.LLM.ChatGPT["work"] = config.ChatGPTConfig{
		Models: []string{"gpt-5.5"},
		Auth:   config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth},
	}
	f.configMu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	f.chatgptAuths.ensure("work").newManagerFn = func() (chatGPTAuthManager, error) {
		close(entered)
		<-release
		return mw, nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Lifecycle().InitChatGPTAuth()
	}()
	<-entered

	// The save, in the window: the config commits the removal and the
	// sync drops the state while the restore is still inside its keychain
	// read.
	f.configMu.Lock()
	delete(f.config.LLM.ChatGPT, "work")
	f.configMu.Unlock()
	f.chatgptAuths.remove("work")

	close(release)
	<-done

	if mw.signOutCalls != 1 {
		t.Errorf("removed instance's manager sign-out calls = %d, want the best-effort 1", mw.signOutCalls)
	}
	if _, ok := f.chatgptAuths.lookup("work"); ok {
		t.Error("the removed instance's state reappeared in the registry")
	}
	if st := f.GetChatGPTAuthStatus("work"); st.SignedIn {
		t.Errorf("status for the removed instance = %+v, want signed out", st)
	}
	for _, pair := range rec.instanceStates() {
		if pair == "work:success" {
			t.Errorf("a success event was emitted for the removed instance; captured: %v", rec.instanceStates())
		}
	}
}

// TestProviderAuth_UnknownInstanceRefused pins the fail-closed addressing:
// auth RPCs refuse empty and unconfigured instance names with an actionable
// error; the status getter reports the refusal in last_error.
func TestProviderAuth_UnknownInstanceRefused(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)

	if _, err := f.StartChatGPTSignIn(""); err == nil || !strings.Contains(err.Error(), "instance") {
		t.Errorf("StartChatGPTSignIn(\"\") err = %v, want the instance-name refusal", err)
	}
	if _, err := f.StartChatGPTSignIn("nope"); err == nil || !strings.Contains(err.Error(), "unknown ChatGPT instance") {
		t.Errorf("StartChatGPTSignIn(nope) err = %v, want the unknown-instance refusal", err)
	}
	if err := f.CancelChatGPTSignIn("nope"); err == nil {
		t.Error("CancelChatGPTSignIn(nope) succeeded, want a refusal")
	}
	if err := f.SignOutChatGPT("nope"); err == nil {
		t.Error("SignOutChatGPT(nope) succeeded, want a refusal")
	}
	if _, err := f.FetchChatGPTModels("nope"); err == nil {
		t.Error("FetchChatGPTModels(nope) succeeded, want a refusal")
	}
	if st := f.GetChatGPTAuthStatus("nope"); st.SignedIn || st.Mode != "" || !strings.Contains(st.LastError, "unknown ChatGPT instance") {
		t.Errorf("status for an unknown instance = %+v, want the zero status naming the refusal", st)
	}
	if _, ok := f.chatgptAuths.lookup("nope"); ok {
		t.Error("a refused RPC invented a registry state")
	}
}

// TestKimi_TwoInstancesIndependentStatus pins the kimi registry contract:
// two instances restore independently, their events name them, and signing
// one out leaves the other intact.
func TestKimi_TwoInstancesIndependentStatus(t *testing.T) {
	f, mock, rec := newKimiAuthTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.Kimi["kimi-eu"] = config.KimiConfig{
		Models: []string{"k3"},
		Auth:   config.KimiAuthConfig{Mode: config.KimiAuthModeOAuth},
	}
	f.configMu.Unlock()
	mk := &fakeChatGPTManager{signedIn: true, identity: &providerauth.Identity{Email: "kimi@example.com"}}
	me := &fakeChatGPTManager{signedIn: true, identity: &providerauth.Identity{Email: "eu@example.com"}}
	f.kimiAuths.ensure("kimi").newManagerFn = func() (chatGPTAuthManager, error) { return mk, nil }
	f.kimiAuths.ensure("kimi-eu").newManagerFn = func() (chatGPTAuthManager, error) { return me, nil }
	f.Lifecycle().InitKimiAuth()

	stK := f.GetKimiAuthStatus("kimi")
	stE := f.GetKimiAuthStatus("kimi-eu")
	if !stK.SignedIn || stK.Email != "kimi@example.com" {
		t.Errorf("kimi status = %+v", stK)
	}
	if !stE.SignedIn || stE.Email != "eu@example.com" {
		t.Errorf("kimi-eu status = %+v", stE)
	}
	successK := rec.waitForInstanceState(t, "kimi", chatgptAuthEventSuccess)
	successE := rec.waitForInstanceState(t, "kimi-eu", chatgptAuthEventSuccess)
	if successK.Email != "kimi@example.com" || successE.Email != "eu@example.com" {
		t.Fatalf("restore events = %+v / %+v, want per-instance identities", successK, successE)
	}
	seam, _ := mock.lastSubscriptionSeam()
	if len(seam.TokenSources) != 2 || seam.TokenSources["kimi"] == nil || seam.TokenSources["kimi-eu"] == nil {
		t.Fatalf("seam = %+v, want both kimi instances", seam)
	}

	if err := f.SignOutKimi("kimi"); err != nil {
		t.Fatalf("SignOutKimi(kimi): %v", err)
	}
	cancelled := rec.waitForInstanceState(t, "kimi", chatgptAuthEventCancelled)
	if cancelled.Instance != "kimi" {
		t.Fatalf("cancelled event instance = %q, want kimi", cancelled.Instance)
	}
	if f.GetKimiAuthStatus("kimi").SignedIn {
		t.Error("kimi remains signed in after sign-out")
	}
	if !f.GetKimiAuthStatus("kimi-eu").SignedIn {
		t.Error("kimi-eu lost its account after kimi's sign-out")
	}
	seam, _ = mock.lastSubscriptionSeam()
	if len(seam.TokenSources) != 1 || seam.TokenSources["kimi-eu"] == nil {
		t.Fatalf("seam after kimi sign-out = %+v, want only kimi-eu", seam)
	}
}

// TestProviderAuth_RemovedAPIKeyInstanceJoinsInFlightFlow pins the removal
// contract for an api_key-mode instance whose sign-in flow is still in
// flight: the save's registry sync concludes the flow (bounded
// cancel-and-join) BEFORE the state leaves the registry — a flow completing
// afterwards would write its keychain record and emit a terminal event for
// an instance the config no longer carries, and re-creating the same
// instance name would restore that orphaned record as a signed-in account.
// No cascade sign-out runs here (the instance is not oauth-mode): the flow
// join is the registry sync's job, and the on-disk credential is
// deliberately left in place.
func TestProviderAuth_RemovedAPIKeyInstanceJoinsInFlightFlow(t *testing.T) {
	f, _, rec := newChatGPTAuthTestAPI(t)
	mc := &fakeChatGPTManager{}
	mw := &fakeChatGPTManager{}
	// The work flow blocks on its context — a consent screen nobody
	// completes — and reports its return through a channel, so the join is
	// observable deterministically (the flow goroutine closes runDone last).
	flowReturned := make(chan struct{})
	mw.signInHook = func(ctx context.Context, opener providerauth.BrowserOpener) (*providerauth.SignInResult, error) {
		defer close(flowReturned)
		if err := opener(defaultSignInURL); err != nil {
			return nil, err
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}

	// "work" keeps the section's api_key default mode (no explicit
	// Auth.Mode), unlike the oauth fixtures the removal-cascade test uses.
	f.configMu.Lock()
	f.config.LLM.ChatGPT["work"] = config.ChatGPTConfig{Models: []string{"gpt-5.5"}}
	f.configMu.Unlock()
	f.chatgptAuths.ensure("chatgpt").newManagerFn = func() (chatGPTAuthManager, error) { return mc, nil }
	f.chatgptAuths.ensure("work").newManagerFn = func() (chatGPTAuthManager, error) { return mw, nil }
	f.Lifecycle().InitChatGPTAuth()

	if _, err := f.StartChatGPTSignIn("work"); err != nil {
		t.Fatalf("StartChatGPTSignIn(work): %v", err)
	}
	rec.waitForInstanceState(t, "work", chatgptAuthEventPending)
	if st := f.GetChatGPTAuthStatus("work"); !st.InFlight {
		t.Fatalf("work status = %+v, want the sign-in in flight", st)
	}

	// The save removes the "work" instance wholesale.
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
		},
	}); err != nil {
		t.Fatalf("UpdateLLMConfig (remove work): %v", err)
	}

	// The save joined the cancelled flow: its goroutine has returned before
	// UpdateLLMConfig did.
	select {
	case <-flowReturned:
	default:
		t.Fatal("the save returned while the work sign-in flow was still running — an in-flight state left the registry unjoined")
	}
	if mw.signInCalls != 1 {
		t.Errorf("work manager sign-in calls = %d, want 1", mw.signInCalls)
	}
	if mw.signOutCalls != 0 {
		t.Errorf("api_key-mode removal signed the credential out: %d calls, want 0", mw.signOutCalls)
	}
	if mc.signInCalls != 0 || mc.signOutCalls != 0 {
		t.Errorf("survivor's manager calls = %d/%d, want untouched", mc.signInCalls, mc.signOutCalls)
	}
	if _, ok := f.chatgptAuths.lookup("work"); ok {
		t.Error("the removed instance's state stayed in the registry")
	}
	if st := f.GetChatGPTAuthStatus("work"); st.SignedIn || st.InFlight || !strings.Contains(st.LastError, "unknown") {
		t.Errorf("status for the removed instance = %+v, want the unknown-instance refusal", st)
	}
	// The cancelled flow's own terminal event: already recorded by the time
	// the save returned (the flow emits it before runDone closes), and the
	// last event work ever produces.
	rec.waitForInstanceState(t, "work", chatgptAuthEventCancelled)
}

// TestUpdateLLMConfig_CascadeRollbackRepersistsRestoredConfig pins the
// rollback's disk-healing half: the cascade windows drop configMu, and a
// configMu-only persisting writer (here SetModelConfig, re-entered from the
// failing sign-out — it takes configMu but not saveMu) can flush the whole
// candidate config to disk inside the window. The rollback must re-persist
// the restored config, or the process ends with memory=previous and
// file=candidate — the removed instance resurrects at the next restart
// while the live routers run the previous state.
func TestUpdateLLMConfig_CascadeRollbackRepersistsRestoredConfig(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)
	mc := &fakeChatGPTManager{}
	mw := &fakeChatGPTManager{signedIn: true}
	mw.signOutHook = func() {
		// Re-enter the unlocked cascade window: persist the whole config —
		// whose LLM sections are the candidate at this point.
		if err := f.SetModelConfig("gpt-5.5", ModelConfigRequest{ContextWindow: 1000, OutputLimit: 1000}); err != nil {
			t.Errorf("in-window SetModelConfig: %v", err)
		}
	}
	mw.signOutErr = errors.New("keychain refused")
	installTwoChatGPTManagers(t, f, mc, mw)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		ChatGPT: map[string]ProviderConfigRequest{
			"chatgpt": {APIKey: maskedAPIKey, Models: &[]string{"gpt-5.5"}},
		},
	})
	if err == nil {
		t.Fatal("expected the failing cascade to fail the whole save")
	}
	if !strings.Contains(err.Error(), `signing out the ChatGPT subscription instance "work"`) {
		t.Fatalf("save error = %v, want it to name the failed cascade", err)
	}
	if mw.signOutCalls != 1 {
		t.Errorf("failing manager sign-out calls = %d, want 1", mw.signOutCalls)
	}

	// Disk was healed: the restored config — work still present under its
	// oauth mode — is what a restart would load.
	disk, err := config.Load(f.configPath)
	if err != nil {
		t.Fatalf("loading the rolled-back config from disk: %v", err)
	}
	work, ok := disk.LLM.ChatGPT["work"]
	if !ok || work.Auth.Mode != config.ChatGPTAuthModeOAuth {
		t.Errorf("disk config after rollback: work = %+v (present %t), want the restored oauth instance", work, ok)
	}
	if disk.LLM.DefaultModel != "chatgpt/gpt-5.5" {
		t.Errorf("disk default_model after rollback = %q, want the restored chatgpt/gpt-5.5", disk.LLM.DefaultModel)
	}

	// Memory agrees with disk.
	f.configMu.Lock()
	_, memOK := f.config.LLM.ChatGPT["work"]
	memModel := f.config.LLM.DefaultModel
	f.configMu.Unlock()
	if !memOK || memModel != "chatgpt/gpt-5.5" {
		t.Errorf("memory after rollback diverges from disk: work present %t, default_model %q", memOK, memModel)
	}
}

// TestProviderAuthStates_RemoveIfIdleLockOrder pins removeIfIdle's lock
// order: the state mutex is taken FIRST and held across the registry delete
// (st.mu → s.mu, the order every ownership re-check under st.mu already
// uses), so it cannot deadlock against an ownership site that holds st.mu
// while reaching owns() → lookup() → s.mu. With the inverted
// (registry-first) order the pair below forms the circular wait —
// removeIfIdle parked on st.mu while holding s.mu, the ownership re-check
// parked on s.mu — that hung every later registry access until restart.
// The bounded watchdog detects the hang; a race run cannot (a deadlock is
// not a race report).
func TestProviderAuthStates_RemoveIfIdleLockOrder(t *testing.T) {
	s := &providerAuthStates{}
	st := s.ensure("x")

	// The ownership site: hold the state lock across the re-check, exactly
	// as startProviderSignIn's owned() guard and the restore's stillOwned()
	// closures do.
	st.mu.Lock()
	ownedDone := make(chan bool, 1)
	go func() {
		ownedDone <- s.owns("x", st)
		st.mu.Unlock()
	}()

	// The vanished-instance withdraw racing it.
	idleDone := make(chan bool, 1)
	go func() {
		idleDone <- s.removeIfIdle("x", st)
	}()

	select {
	case <-ownedDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the ownership re-check deadlocked against removeIfIdle (registry mutex held while waiting for the state mutex)")
	}
	select {
	case removed := <-idleDone:
		if !removed {
			t.Fatal("removeIfIdle refused the idle state it was holding the state lock across")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("removeIfIdle deadlocked against the state lock holder's ownership re-check")
	}
	if _, ok := s.lookup("x"); ok {
		t.Error("the idle state survived removeIfIdle")
	}
}

// TestProviderAuth_RemovedAPIKeyInstanceRestoreKeepsCredential pins the
// restore race's keep-half: an api_key-mode instance removed while its
// restore is still inside the (unbounded) keychain read keeps its on-disk
// credential. The save's dropVanished contract keeps a non-oauth
// instance's credential, and the save's own cascade was a nil-manager
// no-op against the in-flight restore — so the restore's vanish branch
// must not complete a sign-out the removal never asked for: a later
// re-created same-named oauth-mode instance would otherwise find nothing
// to restore, with a log line as the only trace.
func TestProviderAuth_RemovedAPIKeyInstanceRestoreKeepsCredential(t *testing.T) {
	f, _, rec := newChatGPTAuthTestAPI(t)
	mw := &fakeChatGPTManager{signedIn: true,
		identity: &providerauth.Identity{Email: "work@example.com"}}

	f.chatgptAuths.ensure("chatgpt").newManagerFn = func() (chatGPTAuthManager, error) {
		return &fakeChatGPTManager{}, nil
	}
	// "work" keeps the section's api_key default mode (no explicit
	// Auth.Mode) — the exact fixture the oauth twin flips to oauth.
	f.configMu.Lock()
	f.config.LLM.ChatGPT["work"] = config.ChatGPTConfig{Models: []string{"gpt-5.5"}}
	f.configMu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	f.chatgptAuths.ensure("work").newManagerFn = func() (chatGPTAuthManager, error) {
		close(entered)
		<-release
		return mw, nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Lifecycle().InitChatGPTAuth()
	}()
	<-entered

	// The save, in the window: the config commits the removal and the
	// sync drops the state while the restore is still inside its keychain
	// read.
	f.configMu.Lock()
	delete(f.config.LLM.ChatGPT, "work")
	f.configMu.Unlock()
	f.chatgptAuths.remove("work")

	close(release)
	<-done

	if mw.signOutCalls != 0 {
		t.Errorf("api_key-mode removal's restore signed the credential out: %d calls, want 0", mw.signOutCalls)
	}
	if _, ok := f.chatgptAuths.lookup("work"); ok {
		t.Error("the removed instance's state reappeared in the registry")
	}
	for _, pair := range rec.instanceStates() {
		if pair == "work:success" {
			t.Errorf("a success event was emitted for the removed instance; captured: %v", rec.instanceStates())
		}
	}
}

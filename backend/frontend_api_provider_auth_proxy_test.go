package backend

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/providerauth"
)

// The per-instance auth-proxy contract (ADR-179): a typed instance's
// proxy_url is the ONLY dial path of its auth and subscription traffic —
// token endpoints, sign-in flows and the signed-in model catalogs. The
// global proxy posture (enabled, URL, bypass list) is ignored for such an
// instance and the environment's proxy variables are neither consulted nor
// exported; the global tls_cert_dir still applies (trust anchors are
// machine posture, not routing). Typed instances carry no TLS pin — only
// routing. An instance without a proxy_url keeps the historical posture:
// the global proxy config, byte for byte.

// transportProxy resolves the outbound proxy a client's transport pins for
// target: ok is false when the client rides the default transport (direct,
// environment-aware — the no-proxy posture).
func transportProxy(t *testing.T, client *http.Client, target string) (*url.URL, bool) {
	t.Helper()
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		return nil, false
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatalf("building the probe request: %v", err)
	}
	pu, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("transport Proxy(%q): %v", target, err)
	}
	return pu, true
}

// setChatGPTInstanceProxyURL rewrites the fixture instance's proxy_url.
func setChatGPTInstanceProxyURL(t *testing.T, f *FrontendAPI, proxyURL string) {
	t.Helper()
	f.configMu.Lock()
	inst := f.config.LLM.ChatGPT["chatgpt"]
	inst.ProxyURL = proxyURL
	f.config.LLM.ChatGPT["chatgpt"] = inst
	f.configMu.Unlock()
}

// TestProviderAuthInstanceClient_InstanceURLIsTheOnlyDialPath pins the
// strict-routing half: an enabled global proxy with a bypass list is
// IGNORED once the instance carries its own proxy_url — every host,
// bypass-listed ones included, dials through the instance URL.
func TestProviderAuthInstanceClient_InstanceURLIsTheOnlyDialPath(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)
	f.configMu.Lock()
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://global-proxy:3128"
	f.config.Proxy.BypassList = []string{"chatgpt.com", "*.example.com"}
	f.config.LLM.ChatGPT["chatgpt"] = config.ChatGPTConfig{
		Models:   []string{"gpt-5.5"},
		Auth:     config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth},
		ProxyURL: "http://instance-proxy:9",
	}
	f.configMu.Unlock()

	desc := f.chatGPTAuthDescriptor("chatgpt")
	client := f.providerAuthInstanceOutboundHTTPClient(time.Second, desc.instanceProxyURL())

	pu, ok := transportProxy(t, client, "https://chatgpt.com/backend-api/models")
	if !ok || pu == nil {
		t.Fatalf("instance client transport = %v, want a proxy transport pinned to the instance URL", client.Transport)
	}
	if pu.String() != "http://instance-proxy:9" {
		t.Fatalf("proxy for chatgpt.com = %q, want the instance URL (the global posture is ignored)", pu.String())
	}

	// A host on the GLOBAL bypass list is still proxied: the instance URL
	// is the only dial path, the global bypass semantics are out of scope.
	bypassed, ok := transportProxy(t, client, "https://bypassed.example.com/x")
	if !ok || bypassed == nil || bypassed.String() != "http://instance-proxy:9" {
		t.Fatalf("bypass-listed host proxy = %v (ok=%v), want the instance URL (global bypass ignored)", bypassed, ok)
	}
}

// TestProviderAuthInstanceClient_EmptyURLKeepsTheGlobalPosture pins the
// unchanged half: an instance without a proxy_url rides exactly the
// posture providerAuthOutboundHTTPClient always built — the global proxy
// when enabled, the default direct client otherwise.
func TestProviderAuthInstanceClient_EmptyURLKeepsTheGlobalPosture(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)
	desc := f.chatGPTAuthDescriptor("chatgpt")

	// Global proxy disabled, no instance URL: the plain bounded client.
	plain := f.providerAuthInstanceOutboundHTTPClient(time.Second, desc.instanceProxyURL())
	if plain.Transport != nil || plain.Timeout != time.Second {
		t.Fatalf("no proxy anywhere: client = %+v, want the default direct client", plain)
	}
	reference := f.providerAuthOutboundHTTPClient(time.Second)
	if reference.Transport != nil {
		t.Fatalf("the historical no-proxy posture = %+v, want the default transport (nil)", reference.Transport)
	}

	// Global proxy enabled, no instance URL: the global URL — and the
	// instance resolver builds EXACTLY what the global builder builds.
	f.configMu.Lock()
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://global-proxy:3128"
	f.configMu.Unlock()
	pu, ok := transportProxy(t, f.providerAuthInstanceOutboundHTTPClient(time.Second, desc.instanceProxyURL()), "https://chatgpt.com/x")
	if !ok || pu == nil || pu.String() != "http://global-proxy:3128" {
		t.Fatalf("empty instance URL with a global proxy = %v (ok=%v), want the global URL", pu, ok)
	}
	if ref, ok := transportProxy(t, f.providerAuthOutboundHTTPClient(time.Second), "https://chatgpt.com/x"); !ok || ref == nil || ref.String() != "http://global-proxy:3128" {
		t.Fatalf("the historical global posture = %v (ok=%v), want the same global URL", ref, ok)
	}

	// socks5 rides the same resolver untouched.
	if pu, ok := transportProxy(t, f.providerAuthInstanceOutboundHTTPClient(time.Second, "socks5://127.0.0.1:1080"), "https://chatgpt.com/x"); !ok || pu == nil || pu.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks5 instance URL = %v (ok=%v), want socks5://127.0.0.1:1080", pu, ok)
	}

	// ${VAR} references expand at build time, like every read of the
	// global proxy posture.
	t.Setenv("C0WRK_TEST_INSTANCE_PROXY", "http://env-proxy:9")
	if pu, ok := transportProxy(t, f.providerAuthInstanceOutboundHTTPClient(time.Second, "${C0WRK_TEST_INSTANCE_PROXY}"), "https://chatgpt.com/x"); !ok || pu == nil || pu.String() != "http://env-proxy:9" {
		t.Fatalf("env-expanded instance URL = %v (ok=%v), want http://env-proxy:9", pu, ok)
	}

	// A tls_cert_dir that cannot load fails the transport build; the client
	// FAILS CLOSED (ADR-179: the instance URL is the only dial path — a
	// silent direct fallback would defeat the strict routing). Every request
	// through it refuses with the build reason, and the warning is
	// intercepted at its source (the resolver's only expected diagnostic).
	var buf bytes.Buffer
	f.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	t.Cleanup(func() { f.logger = nil })
	f.configMu.Lock()
	f.config.Proxy.TLSCertDir = t.TempDir() + "/missing-certs"
	f.configMu.Unlock()
	fallback := f.providerAuthInstanceOutboundHTTPClient(time.Second, "http://instance-proxy:9")
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(origin.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL, http.NoBody)
	if err != nil {
		t.Fatalf("building the probe request: %v", err)
	}
	if resp, err := fallback.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatal("the unbuildable instance client must refuse to dial (it silently rode a direct connection)")
	} else if !strings.Contains(err.Error(), "provider proxy_url client failed to build") {
		t.Errorf("refusal error %q, want the surfaced build reason", err)
	}
	if fallback.Timeout != time.Second {
		t.Fatalf("refusing client timeout = %v, want the requested bound", fallback.Timeout)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "refuses to dial") {
		t.Fatalf("the transport-build warning was not captured at WARN with the refusal message, log: %q", out)
	}
}

// TestProviderAuthTokenManagerClient_RidesInstanceProxy is the token-client
// injection: the manager construction the restore path performs (the same
// ManagerConfig the production closure assembles, with a memory store
// standing in for the OS keychain) must carry the instance's own transport,
// and the state's push path must re-point and record that URL.
func TestProviderAuthTokenManagerClient_RidesInstanceProxy(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)
	const instanceProxy = "http://instance-proxy:9"
	f.configMu.Lock()
	f.config.LLM.ChatGPT["chatgpt"] = config.ChatGPTConfig{
		Models:   []string{"gpt-5.5"},
		Auth:     config.ChatGPTAuthConfig{Mode: config.ChatGPTAuthModeOAuth},
		ProxyURL: instanceProxy,
	}
	f.configMu.Unlock()

	desc := f.chatGPTAuthDescriptor("chatgpt")
	m, err := providerauth.NewTokenManager(providerauth.ManagerConfig{
		Profile:    desc.profile(),
		Store:      providerauth.NewMemorySecretStore(),
		HTTPClient: f.providerAuthInstanceOutboundHTTPClient(30*time.Second, desc.instanceProxyURL()),
		Logger:     f.log(),
		AgentDir:   f.agentDir,
	})
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	pu, ok := transportProxy(t, m.HTTPClient(), "https://chatgpt.com/x")
	if !ok || pu == nil || pu.String() != instanceProxy {
		t.Fatalf("token manager client = %v (ok=%v), want a transport pinned to %s", m.HTTPClient(), ok, instanceProxy)
	}

	// The push path (restore install, config saves) re-points the same
	// manager and records the URL it built the client from.
	state := f.chatgptAuths.ensure("chatgpt")
	state.mu.Lock()
	state.manager = m
	f.pushProviderManagerProxyClientLocked(state, desc)
	state.mu.Unlock()
	if recorded := state.pushedProxyURL; recorded != instanceProxy {
		t.Fatalf("pushedProxyURL = %q, want %q", recorded, instanceProxy)
	}
	if pu, ok := transportProxy(t, m.HTTPClient(), "https://chatgpt.com/x"); !ok || pu == nil || pu.String() != instanceProxy {
		t.Fatalf("pushed token manager client = %v (ok=%v), want the instance URL still pinned", pu, ok)
	}
}

// proxyCatalogServer is a stand-in for the instance's proxy: it records the
// target host every relayed request carried and answers a catalog payload,
// so a successful parse proves the traffic rode the proxy. hosts lists the
// recorded target hosts.
func proxyCatalogServer(t *testing.T, payload string) (srv *httptest.Server, hosts func() []string) {
	t.Helper()
	var mu sync.Mutex
	var relayed []string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		relayed = append(relayed, r.Host)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), relayed...)
	}
}

// TestFetchChatGPTModels_RidesInstanceProxy exercises the catalog path end
// to end: with a proxy_url configured, FetchChatGPTModels must relay through
// the instance's proxy (the recorded Host is the fake catalog origin) —
// while an enabled but unreachable GLOBAL proxy would have failed the fetch,
// proving the global posture is ignored.
func TestFetchChatGPTModels_RidesInstanceProxy(t *testing.T) {
	srv, hosts := proxyCatalogServer(t, `{"models":[{"slug":"gpt-5.5","visibility":"list","priority":1}]}`)
	f, _, _ := newChatGPTAuthTestAPI(t)
	m := &fakeChatGPTManager{}
	setChatGPTOAuthMode(t, f)
	setChatGPTInstanceProxyURL(t, f, srv.URL)
	// An enabled global proxy pointing at a closed port: any consultation
	// of it (routing OR bypass evaluation) would break the fetch below.
	f.configMu.Lock()
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://127.0.0.1:1"
	f.configMu.Unlock()
	installChatGPTManager(t, f, m)
	m.mu.Lock()
	m.signedIn = true
	m.identity = &providerauth.Identity{Email: "user@example.com", ChatGPTAccountID: "acct-123"}
	m.mu.Unlock()
	f.chatgptAuths.ensure("chatgpt").modelsBaseURLOverride = "http://catalog.example.internal"

	resp, err := f.FetchChatGPTModels("chatgpt")
	if err != nil {
		t.Fatalf("FetchChatGPTModels: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0].Name != "gpt-5.5" {
		t.Fatalf("models = %+v, want exactly gpt-5.5 relayed through the instance proxy", resp.Models)
	}
	if got := hosts(); len(got) != 1 || got[0] != "catalog.example.internal" {
		t.Fatalf("proxied hosts = %v, want exactly [catalog.example.internal]", got)
	}
}

// TestFetchKimiModels_RidesInstanceProxy pins the kimi half of the same
// contract: the signed-in kimi catalog relays through the instance's
// proxy_url, not the global posture.
func TestFetchKimiModels_RidesInstanceProxy(t *testing.T) {
	srv, hosts := proxyCatalogServer(t, `{"data":[{"id":"k3","context_length":262144,"supports_reasoning":true}]}`)
	f, _, _ := newKimiAuthTestAPI(t)
	m := &fakeChatGPTManager{}
	f.configMu.Lock()
	inst := f.config.LLM.Kimi["kimi"]
	inst.ProxyURL = srv.URL
	f.config.LLM.Kimi["kimi"] = inst
	// An enabled global proxy pointing at a closed port: ignored below.
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://127.0.0.1:1"
	f.configMu.Unlock()
	installKimiManager(t, f, m)
	m.mu.Lock()
	m.signedIn = true
	m.identity = &providerauth.Identity{Email: "kimi@example.com"}
	m.mu.Unlock()
	f.kimiAuths.ensure("kimi").modelsBaseURLOverride = "http://catalog.example.internal"

	resp, err := f.FetchKimiModels("kimi")
	if err != nil {
		t.Fatalf("FetchKimiModels: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0].Name != "k3" {
		t.Fatalf("models = %+v, want exactly k3 relayed through the instance proxy", resp.Models)
	}
	if got := hosts(); len(got) != 1 || got[0] != "catalog.example.internal" {
		t.Fatalf("proxied hosts = %v, want exactly [catalog.example.internal]", got)
	}
}

// TestProviderAuthSync_RepushesOnlyOnProxyURLChange pins the save
// discipline: a config save that changes an instance's proxy_url re-points
// its live manager's token client exactly once per change, a save that
// changes nothing re-pushes nothing (an unchanged manager's client is never
// rebuilt), and clearing the URL returns the manager to the global posture.
func TestProviderAuthSync_RepushesOnlyOnProxyURLChange(t *testing.T) {
	f, _, _ := newChatGPTAuthTestAPI(t)
	m := &fakeChatGPTManager{}
	setChatGPTOAuthMode(t, f)
	installChatGPTManager(t, f, m) // the restore pushes once: global posture

	pushed := func() (*http.Client, int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.lastPushedClient, m.pushedClients
	}
	wantProxy := func(want string) {
		t.Helper()
		client, pushes := pushed()
		pu, ok := transportProxy(t, client, "https://chatgpt.com/x")
		if want == "" {
			if ok {
				t.Fatalf("client pins %v, want the global posture (no proxy transport)", pu)
			}
			return
		}
		if !ok || pu == nil || pu.String() != want {
			t.Fatalf("client pins %v (ok=%v, %d pushes), want %s", pu, ok, pushes, want)
		}
	}
	recordedURL := func() string {
		st := f.chatgptAuths.ensure("chatgpt")
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.pushedProxyURL
	}

	wantProxy("") // the install push rode the global posture
	if recorded := recordedURL(); recorded != "" {
		t.Fatalf("pushedProxyURL after install = %q, want \"\"", recorded)
	}

	// A save that sets the URL: exactly one more push, now the instance's.
	setChatGPTInstanceProxyURL(t, f, "http://proxy-a:1")
	f.syncProviderAuthRegistries()
	wantProxy("http://proxy-a:1")
	if recorded := recordedURL(); recorded != "http://proxy-a:1" {
		t.Fatalf("pushedProxyURL = %q, want http://proxy-a:1", recorded)
	}

	// A save that changes nothing: no push at all.
	f.syncProviderAuthRegistries()
	if _, pushes := pushed(); pushes != 2 {
		t.Fatalf("an unchanged save pushed %d times total, want 2 (no re-push)", pushes)
	}

	// A URL change re-points once; clearing returns to the global posture.
	setChatGPTInstanceProxyURL(t, f, "http://proxy-b:2")
	f.syncProviderAuthRegistries()
	wantProxy("http://proxy-b:2")
	setChatGPTInstanceProxyURL(t, f, "")
	f.syncProviderAuthRegistries()
	wantProxy("")
	if _, pushes := pushed(); pushes != 4 {
		t.Fatalf("pushes = %d, want 4 (install, a, b, clear)", pushes)
	}
}

package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
)

// pinFixture is a well-formed (base64 of 32 bytes) pin that matches no real
// certificate.
const pinFixture = "k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g="

func identityExpand(s string) string { return s }

// newModelListServer starts an HTTPS server answering the OpenAI-compatible
// /v1/models listing, and returns it plus the SPKI pin of its certificate.
func newModelListServer(t *testing.T, ids ...string) (srv *httptest.Server, spkiPin string) {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`{"object":"list","data":[`)
	for i, id := range ids {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"id":"` + id + `","object":"model","owned_by":"test"}`)
	}
	sb.WriteString(`]}`)
	body := sb.String()

	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	// Pin-mismatch cases deliberately provoke rejected handshakes.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)

	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("test server presented no certificate")
	}
	return srv, llmtls.SPKIFingerprint(cert)
}

// ---------------------------------------------------------------------------
// Router entries
// ---------------------------------------------------------------------------

// providerEntryFromConfig must attach a pinned client whenever a pin is set
// (ADR-180: the pin is enforced on the EFFECTIVE dial path — a proxied
// handshake included, partially superseding ADR-054 §2 where the pin was
// inert behind a proxy), and a provider with its own proxy_url must get a
// guaranteed non-nil floor client carrying the LLM request timeout — the
// router-level fallback would silently dial the GLOBAL proxy. Without a pin
// and without an own proxy the load-bearing nil stays (the SDK falls back to
// the router-level client, which carries the global proxy transport and the
// long LLM timeout).
func TestProviderEntryFromConfig_PinAndProxyMatrix(t *testing.T) {
	const llmTimeout = 10 * time.Minute
	llmClient := &http.Client{Timeout: llmTimeout}

	globalURL := "http://global.proxy:3128"
	ownURL := "http://own.proxy:3128"
	staticProxy := func(target string) func(*http.Request) (*url.URL, error) {
		return func(*http.Request) (*url.URL, error) { return url.Parse(target) }
	}
	// The global posture as buildLLMHTTPClient composes it for the router:
	// the proxy transport under the LLM request timeout.
	globalShared := buildLLMHTTPClient(&http.Client{Transport: &http.Transport{Proxy: staticProxy(globalURL)}}, 600)
	// A global posture whose bypass list re-arms the pin for llm.lan.
	bypassShared := &http.Client{
		Timeout: llmTimeout,
		Transport: &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
			if proxy.NewBypassMatcher([]string{"llm.lan"}).Matches(req.URL.Hostname()) {
				return nil, nil
			}
			return url.Parse(globalURL)
		}},
	}
	ownClient := &http.Client{Transport: &http.Transport{Proxy: staticProxy(ownURL)}, Timeout: 30 * time.Second}

	tests := []struct {
		name         string
		pin          string
		shared       *http.Client
		ownClient    *http.Client
		wantClient   bool
		wantPinned   bool
		wantTimeout  time.Duration
		wantProxyURL string // "" = direct dial (the Proxy func resolves nil for llm.lan)
	}{
		{"no proxy, pin set", pinFixture, llmClient, nil, true, true, llmTimeout, ""},
		{"no proxy, no pin", "", llmClient, nil, false, false, 0, ""},
		{"global proxy dials, pin set", pinFixture, globalShared, nil, true, true, llmTimeout, globalURL},
		{"global proxy dials, no pin", "", globalShared, nil, false, false, 0, ""},
		{"global proxy bypassed, pin set", pinFixture, bypassShared, nil, true, true, llmTimeout, ""},
		{"own proxy, pin set", pinFixture, globalShared, ownClient, true, true, llmTimeout, ownURL},
		{"own proxy, no pin", "", globalShared, ownClient, true, false, llmTimeout, ownURL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pc := BuilderProviderConfig{
				ProviderType:   "openai",
				APIKey:         "key",
				BaseURL:        "https://llm.lan:8443/v1",
				Models:         []string{"qwen3"},
				TLSFingerprint: tc.pin,
			}

			entry := providerEntryFromConfig("selfhosted", pc, tc.shared, tc.ownClient, 600, llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

			if entry.Name != "selfhosted" || entry.ProviderType != "openai" ||
				entry.APIKey != "key" || entry.BaseURL != "https://llm.lan:8443/v1" {
				t.Errorf("entry identity/credentials wrong: %+v", entry)
			}
			if !tc.wantClient {
				if entry.HTTPClient != nil {
					t.Fatalf("HTTPClient = %p, want nil (the router-level client must dial)", entry.HTTPClient)
				}
				return
			}
			if entry.HTTPClient == nil {
				t.Fatal("HTTPClient = nil, want an explicit client (pin or own-proxy floor)")
			}
			if entry.HTTPClient == tc.shared {
				t.Error("the entry client must be a distinct clone, never the shared client itself")
			}
			if entry.HTTPClient.Timeout != tc.wantTimeout {
				t.Errorf("client Timeout = %v, want %v (the LLM request timeout must be inherited, never the webFetch proxy timeout)",
					entry.HTTPClient.Timeout, tc.wantTimeout)
			}
			ht, ok := entry.HTTPClient.Transport.(*http.Transport)
			if !ok {
				t.Fatalf("Transport = %T, want a concrete *http.Transport (the budget layer is off here)", entry.HTTPClient.Transport)
			}
			if pinned := ht.TLSClientConfig != nil && ht.TLSClientConfig.VerifyPeerCertificate != nil; pinned != tc.wantPinned {
				t.Errorf("pin enforced = %v, want %v", pinned, tc.wantPinned)
			}
			req := &http.Request{URL: &url.URL{Scheme: "https", Host: "llm.lan:8443", Path: "/v1/chat/completions"}}
			resolved, err := ht.Proxy(req)
			if err != nil {
				t.Fatalf("Proxy func: %v", err)
			}
			switch tc.wantProxyURL {
			case "":
				if resolved != nil {
					t.Errorf("Proxy func = %s, want nil (the dial must be direct)", resolved)
				}
			default:
				if resolved == nil || resolved.String() != tc.wantProxyURL {
					t.Errorf("Proxy func = %v, want %s (the transport must carry the effective routing)", resolved, tc.wantProxyURL)
				}
			}
		})
	}
}

// providerEntryFromConfig must expand ${VAR} in credentials like every other
// dial path, and must not invent models.
func TestProviderEntryFromConfig_ExpandsEnvVars(t *testing.T) {
	expand := func(s string) string {
		switch s {
		case "${KEY}":
			return "secret"
		case "${URL}":
			return "https://llm.lan:8443/v1"
		}
		return s
	}
	pc := BuilderProviderConfig{
		ProviderType: "openai",
		APIKey:       "${KEY}",
		BaseURL:      "${URL}",
		Models:       []string{"qwen3"},
	}

	entry := providerEntryFromConfig("selfhosted", pc, nil, nil, 600, llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, expand, nil, nil)

	if entry.APIKey != "secret" {
		t.Errorf("APIKey = %q, want expanded 'secret'", entry.APIKey)
	}
	if entry.BaseURL != "https://llm.lan:8443/v1" {
		t.Errorf("BaseURL = %q, want expanded URL", entry.BaseURL)
	}
	if len(entry.Models) != 1 || entry.Models[0] != "qwen3" {
		t.Errorf("Models = %v, want [qwen3]", entry.Models)
	}
}

// A pinned entry built from a nil shared client must still work (the pin is
// the switch; the shared client is only a source of transport/timeout
// settings).
func TestProviderEntryFromConfig_NilSharedClient(t *testing.T) {
	pc := BuilderProviderConfig{ProviderType: "openai", Models: []string{"m"}, TLSFingerprint: pinFixture}

	entry := providerEntryFromConfig("selfhosted", pc, nil, nil, 600, llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	if entry.HTTPClient == nil {
		t.Fatal("HTTPClient = nil, want a pinned client even without a shared base client")
	}
	if entry.HTTPClient.Transport == nil {
		t.Error("pinned client carries no transport")
	}
}

// ---------------------------------------------------------------------------
// Fetch Models listing
// ---------------------------------------------------------------------------

// newListingBuilder builds a builder around a snapshot global proxy client,
// with the per-provider proxy cache injected directly (the shape
// rebuildProviderProxyClients leaves behind; nil = empty cache).
func newListingBuilder(proxyClient *http.Client, ownClients map[string]providerProxyEntry) *OrchestratorBuilder {
	b := &OrchestratorBuilder{}
	b.proxyClient = proxyClient
	b.providerProxyClients = ownClients
	return b
}

// newConnectProxy starts a minimal HTTP CONNECT proxy: it accepts CONNECT
// requests, dials the target and pipes bytes both ways. It handles exactly
// one CONNECT per connection — the only shape the listing/probe dials issue.
func newConnectProxy(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		target := r.URL.Opaque
		if target == "" {
			target = r.URL.Host
		}
		if target == "" {
			target = r.Host
		}
		upstream, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(r.Context(), "tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			_ = conn.Close()
			_ = upstream.Close()
			return
		}
		go func() {
			_, _ = io.Copy(upstream, conn)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ADR-180, fail-closed: a per-provider proxy client that cannot build (here:
// the global tls_cert_dir is unreadable) must hand out a REFUSING client —
// the provider's dials fail with the build reason at the next dial instead
// of silently riding the global posture — and the refusal must survive the
// llmtls pin-wrapping (the transport stays a *http.Transport, so the derived
// pinned clone keeps the refusing Proxy function).
func TestProviderProxyClientFor_BuildFailureRefusesToDial(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(origin.Close)

	cfg := &BuilderConfig{
		LLM: BuilderLLMConfig{
			ProviderConfigs: map[string]BuilderProviderConfig{
				"selfhosted": {ProviderType: "openai", ProxyURL: "http://127.0.0.1:9", Models: []string{"m"}},
			},
		},
		Proxy: proxy.Config{
			Enabled:    true,
			URL:        origin.URL,                     // a WORKING global posture — the old fail-soft fallback would ride it
			TLSCertDir: t.TempDir() + "/missing-certs", // ...which must not mask the broken provider proxy
		},
		Timeouts:      BuilderTimeoutsConfig{WebFetchProxyTimeout: 5},
		ExpandEnvVars: identityExpand,
	}
	b := &OrchestratorBuilder{}
	// The build failure is an expected diagnostic of this test — intercept it
	// at its source and assert severity, payload and call count.
	var logBuf bytes.Buffer
	b.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	b.rebuildProviderProxyClients(cfg)

	client := b.providerProxyClientFor("selfhosted", "http://127.0.0.1:9", cfg, nil)
	if client == nil {
		t.Fatal("the cache must hold a refusing client for the unbuildable posture (nil = silent global-posture fallback)")
	}
	if out := logBuf.String(); strings.Count(out, "level=WARN") != 1 ||
		!strings.Contains(out, "refuse until the posture builds again") || !strings.Contains(out, "provider=selfhosted") {
		t.Errorf("build-failure diagnostics = %q, want exactly one WARN naming the provider and the refusal", out)
	}
	build := func() *http.Request {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, origin.URL, http.NoBody)
		if err != nil {
			t.Fatalf("building the probe request: %v", err)
		}
		return req
	}
	if resp, err := client.Do(build()); err == nil {
		_ = resp.Body.Close()
		t.Fatal("the unbuildable per-provider client must refuse to dial (it rode the global posture)")
	} else if !strings.Contains(err.Error(), "provider proxy_url client failed to build") {
		t.Errorf("refusal error %q, want the surfaced build reason", err)
	}

	// The pin-wrapped clone keeps the refusal: llmtls clones the
	// *http.Transport (preserving Proxy) instead of replacing it.
	pinned := dialClientForTarget(nil, client, proxy.NewBypassMatcher(nil), origin.URL, pinFixture, nil)
	if resp, err := pinned.Do(build()); err == nil {
		_ = resp.Body.Close()
		t.Fatal("the pinned clone of a refusing client must still refuse (the pin wrap must not re-enable the global posture)")
	} else if !strings.Contains(err.Error(), "provider proxy_url client failed to build") {
		t.Errorf("pinned refusal error %q, want the surfaced build reason", err)
	}
}

// chatGPTListingConfig builds the fixed-provider listing config (no pin —
// api.openai.com has a public certificate).
func chatGPTListingConfig() *BuilderConfig {
	return &BuilderConfig{
		LLM: BuilderLLMConfig{
			ProviderConfigs: map[string]BuilderProviderConfig{
				"chatgpt": {ProviderType: "openai", APIKey: "key", Models: []string{"gpt-4o"}},
			},
		},
		ExpandEnvVars: identityExpand,
	}
}

func listingConfig(providerName, baseURL, pin, providerType string) *BuilderConfig {
	return &BuilderConfig{
		LLM: BuilderLLMConfig{
			ProviderConfigs: map[string]BuilderProviderConfig{
				providerName: {
					ProviderType:   providerType,
					APIKey:         "key",
					BaseURL:        baseURL,
					Models:         []string{"qwen3"},
					TLSFingerprint: pin,
				},
			},
		},
		ExpandEnvVars: identityExpand,
	}
}

// With no proxy, a correct pin lets the Fetch Models listing reach a
// self-signed endpoint — the same reachability the chat path gets.
func TestFetchProviderModels_PinnedListingSucceeds(t *testing.T) {
	srv, pin := newModelListServer(t, "qwen3", "llama-3.1-8b")
	b := newListingBuilder(nil, nil)
	cfg := listingConfig("selfhosted", srv.URL+"/v1", pin, "openai")

	names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
	if err != nil {
		t.Fatalf("pinned listing must succeed: %v", err)
	}
	want := []string{"llama-3.1-8b", "qwen3"} // fetchProviderModels sorts
	if len(names.Models) != len(want) {
		t.Fatalf("names = %v, want %v", names.Models, want)
	}
	for i := range want {
		if names.Models[i] != want[i] {
			t.Errorf("names = %v, want %v", names.Models, want)
			break
		}
	}
}

// A wrong pin must fail closed rather than silently falling back to system
// verification (which would also fail here, but for the wrong reason — the
// assertion checks the mismatch specifically).
func TestFetchProviderModels_WrongPinFailsClosed(t *testing.T) {
	srv, _ := newModelListServer(t, "qwen3")
	b := newListingBuilder(nil, nil)
	cfg := listingConfig("selfhosted", srv.URL+"/v1", pinFixture, "openai")

	names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
	if err == nil {
		t.Fatalf("a mismatching pin must fail the listing; got %v", names)
	}
	if !errors.Is(err, llmtls.ErrPinMismatch) && !strings.Contains(err.Error(), llmtls.ErrPinMismatch.Error()) {
		t.Errorf("error should report a fingerprint mismatch; got %v", err)
	}
}

// With no proxy and no pin the listing uses the SDK default transport, so a
// self-signed endpoint is rejected by system verification — the pre-pin
// behavior, unchanged.
func TestFetchProviderModels_NoPinUsesSystemVerification(t *testing.T) {
	srv, _ := newModelListServer(t, "qwen3")
	b := newListingBuilder(nil, nil)
	cfg := listingConfig("selfhosted", srv.URL+"/v1", "", "openai")

	if _, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg); err == nil {
		t.Error("without a pin a self-signed endpoint must fail system verification")
	}
}

// recordingTransport answers every request with a canned OpenAI model listing
// and counts the calls, standing in for a proxy transport.
type recordingTransport struct {
	calls atomic.Int32
	body  string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(r.body)),
		Request:    req,
	}, nil
}

// ADR-180 inverts the old proxy-wins matrix: while the GLOBAL proxy dials
// (active, host not bypassed) the listing still goes through that proxy, but
// the pin is enforced on the CONNECT-tunneled handshake — a deliberately
// wrong pin fails the listing closed (the old rule let it through inert),
// while the correct pin succeeds. A real CONNECT proxy keeps the pinned
// transport (a concrete *http.Transport) honest: the handshake really
// tunnels.
func TestFetchProviderModels_PinThroughGlobalProxyEnforced(t *testing.T) {
	srv, pin := newModelListServer(t, "qwen3")
	proxySrv := newConnectProxy(t)
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}
	globalClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   30 * time.Second,
	}

	t.Run("wrong pin fails closed through the tunnel", func(t *testing.T) {
		b := newListingBuilder(globalClient, nil)
		cfg := listingConfig("selfhosted", srv.URL+"/v1", pinFixture, "openai")

		if _, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg); err == nil {
			t.Fatal("a mismatching pin must fail the listing even through the proxy")
		} else if !errors.Is(err, llmtls.ErrPinMismatch) && !strings.Contains(err.Error(), llmtls.ErrPinMismatch.Error()) {
			t.Errorf("error should report a fingerprint mismatch; got %v", err)
		}
	})
	t.Run("correct pin succeeds through the tunnel", func(t *testing.T) {
		b := newListingBuilder(globalClient, nil)
		cfg := listingConfig("selfhosted", srv.URL+"/v1", pin, "openai")

		names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
		if err != nil {
			t.Fatalf("pinned listing through the proxy must succeed: %v", err)
		}
		if len(names.Models) != 1 || names.Models[0] != "qwen3" {
			t.Errorf("names = %v, want [qwen3]", names.Models)
		}
	})
}

// A provider's own proxy_url wins STRICTLY (ADR-180): its client carries the
// listing and the global proxy client is never touched — no bypass consulted,
// no global fallback. The recording transports prove which client dialed
// (no pin set here: a pin would layer a concrete transport over the
// recording stand-in; enforcement is proven against a real proxy in
// TestFetchProviderModels_PinThroughGlobalProxyEnforced and the draft test
// below).
func TestFetchProviderModels_OwnProxyWinsStrictly(t *testing.T) {
	setDraftProxy := func(cfg *BuilderConfig, name string) {
		pc := cfg.LLM.ProviderConfigs[name]
		pc.ProxyURL = "http://own.proxy:3128"
		cfg.LLM.ProviderConfigs[name] = pc
	}

	t.Run("openai-compatible", func(t *testing.T) {
		ownRec := &recordingTransport{body: `{"object":"list","data":[{"id":"via-own","object":"model"}]}`}
		globalRec := &recordingTransport{body: `{"object":"list","data":[{"id":"via-global","object":"model"}]}`}
		b := newListingBuilder(&http.Client{Transport: globalRec}, map[string]providerProxyEntry{
			"selfhosted": {url: "http://own.proxy:3128", client: &http.Client{Transport: ownRec}},
		})
		cfg := listingConfig("selfhosted", "https://llm.lan:8443/v1", "", "openai")
		setDraftProxy(cfg, "selfhosted")

		names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
		if err != nil {
			t.Fatalf("listing through the own proxy must succeed: %v", err)
		}
		if len(names.Models) != 1 || names.Models[0] != "via-own" {
			t.Errorf("names = %v, want the own proxy's listing [via-own]", names.Models)
		}
		if globalRec.calls.Load() != 0 {
			t.Error("the global proxy client must not be touched while the provider carries its own proxy_url")
		}
	})
	t.Run("own proxy ignores the global bypass list", func(t *testing.T) {
		ownRec := &recordingTransport{body: `{"object":"list","data":[{"id":"via-own","object":"model"}]}`}
		globalRec := &recordingTransport{body: `{"object":"list","data":[{"id":"via-global","object":"model"}]}`}
		b := newListingBuilder(&http.Client{Transport: globalRec}, map[string]providerProxyEntry{
			"selfhosted": {url: "http://own.proxy:3128", client: &http.Client{Transport: ownRec}},
		})
		cfg := listingConfig("selfhosted", "https://llm.lan:8443/v1", "", "openai")
		setDraftProxy(cfg, "selfhosted")
		// The endpoint is on the GLOBAL bypass list — an own proxy_url is a
		// strict route and must ignore it (ADR-180).
		cfg.Proxy.BypassList = []string{"llm.lan"}

		names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
		if err != nil {
			t.Fatalf("listing through the own proxy must succeed: %v", err)
		}
		if len(names.Models) != 1 || names.Models[0] != "via-own" {
			t.Errorf("names = %v, want the own proxy's listing [via-own]", names.Models)
		}
		if globalRec.calls.Load() != 0 {
			t.Error("the global proxy client (bypass route) must not be touched while the provider carries its own proxy_url")
		}
	})
	t.Run("chatgpt", func(t *testing.T) {
		// gpt-4o survives the chatgpt branch's known-family filter.
		ownRec := &recordingTransport{body: `{"object":"list","data":[{"id":"gpt-4o","object":"model"}]}`}
		globalRec := &recordingTransport{body: `{"object":"list","data":[{"id":"o3-mini","object":"model"}]}`}
		b := newListingBuilder(&http.Client{Transport: globalRec}, map[string]providerProxyEntry{
			"chatgpt": {url: "http://own.proxy:3128", client: &http.Client{Transport: ownRec}},
		})
		cfg := chatGPTListingConfig()
		setDraftProxy(cfg, "chatgpt")

		names, err := b.fetchProviderModels(context.Background(), "chatgpt", cfg)
		if err != nil {
			t.Fatalf("chatgpt listing through its own proxy must succeed: %v", err)
		}
		if len(names.Models) != 1 || names.Models[0] != "gpt-4o" {
			t.Errorf("names = %v, want the own proxy's listing [via-own]", names.Models)
		}
		if globalRec.calls.Load() != 0 {
			t.Error("the global proxy client must not be touched while the provider carries its own proxy_url")
		}
	})
}

// An unsaved draft (or an edited proxy_url missing from the cache) builds a
// one-off client from the cfg value: the listing dials what the form says,
// through the provider's own proxy, with the pin enforced on the tunneled
// handshake (ADR-180). No global proxy exists here — the one-off client is
// the only path, and the wrong-pin leg proves the pin really applies on it.
func TestFetchProviderModels_OwnProxyDraftBuiltAndPinned(t *testing.T) {
	srv, pin := newModelListServer(t, "qwen3")
	proxySrv := newConnectProxy(t)

	t.Run("correct draft pin succeeds through the own tunnel", func(t *testing.T) {
		cfg := listingConfig("selfhosted", srv.URL+"/v1", pin, "openai")
		draft := cfg.LLM.ProviderConfigs["selfhosted"]
		draft.ProxyURL = proxySrv.URL
		cfg.LLM.ProviderConfigs["selfhosted"] = draft
		b := newListingBuilder(nil, nil)

		names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
		if err != nil {
			t.Fatalf("draft own-proxy listing must succeed: %v", err)
		}
		if len(names.Models) != 1 || names.Models[0] != "qwen3" {
			t.Errorf("names = %v, want [qwen3]", names.Models)
		}
	})
	t.Run("wrong draft pin fails closed through the own tunnel", func(t *testing.T) {
		cfg := listingConfig("selfhosted", srv.URL+"/v1", pinFixture, "openai")
		draft := cfg.LLM.ProviderConfigs["selfhosted"]
		draft.ProxyURL = proxySrv.URL
		cfg.LLM.ProviderConfigs["selfhosted"] = draft
		b := newListingBuilder(nil, nil)

		if _, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg); err == nil {
			t.Fatal("a mismatching pin must fail the listing through the own proxy too")
		}
	})
}

// A host on proxy.bypass_list dials directly, so its pin applies even while
// the proxy is active for everyone else (ADR-054: bypass re-arms the pin).
// The pinned direct client must reach the self-signed endpoint that system
// verification — and therefore the proxy route — would reject.
func TestFetchProviderModels_BypassedHostPinnedDirect(t *testing.T) {
	srv, pin := newModelListServer(t, "qwen3")
	b := newListingBuilder(&http.Client{Transport: &http.Transport{}}, nil)
	cfg := listingConfig("selfhosted", srv.URL+"/v1", pin, "openai")
	host, _ := url.Parse(srv.URL)
	cfg.Proxy.BypassList = []string{host.Hostname()}

	names, err := b.fetchProviderModels(context.Background(), "selfhosted", cfg)
	if err != nil {
		t.Fatalf("bypassed pinned listing must succeed: %v", err)
	}
	if len(names.Models) != 1 || names.Models[0] != "qwen3" {
		t.Errorf("names = %v, want [qwen3]", names.Models)
	}
}

// The fixed "chatgpt" provider has no pin key, but it must still honor the
// proxy — the pre-pin code path ignored the proxy entirely here.
func TestFetchProviderModels_ChatGPTHonorsProxy(t *testing.T) {
	rec := &recordingTransport{body: `{"object":"list","data":[{"id":"gpt-4o","object":"model"}]}`}
	proxyClient := &http.Client{Transport: rec, Timeout: 30 * time.Second}
	b := newListingBuilder(proxyClient, nil)
	cfg := chatGPTListingConfig()

	names, err := b.fetchProviderModels(context.Background(), "chatgpt", cfg)
	if err != nil {
		t.Fatalf("chatgpt listing through the proxy must succeed: %v", err)
	}
	if rec.calls.Load() == 0 {
		t.Error("the chatgpt listing bypassed the proxy client")
	}
	if len(names.Models) != 1 || names.Models[0] != "gpt-4o" {
		t.Errorf("names = %v, want [gpt-4o]", names.Models)
	}
}

// ---------------------------------------------------------------------------
// Lazy context-window probe lookup
// ---------------------------------------------------------------------------

// The probe resolves its dial client from the same lookup that finds the
// provider, so the pin must ride along with the base URL and key.
func TestLookupOpenAIProviderBaseURL_CarriesTLSFingerprint(t *testing.T) {
	cfg := &BuilderConfig{
		LLM: BuilderLLMConfig{
			ProviderConfigs: map[string]BuilderProviderConfig{
				"selfhosted": {
					ProviderType:   "openai",
					APIKey:         "pinned-key",
					BaseURL:        "https://llm.lan:8443/v1",
					Models:         []string{"qwen3"},
					TLSFingerprint: pinFixture,
				},
				"plain": {
					ProviderType: "openai",
					APIKey:       "plain-key",
					BaseURL:      "http://127.0.0.1:1234/v1",
					Models:       []string{"llama-3.1-8b"},
				},
			},
		},
		ExpandEnvVars: identityExpand,
	}

	_, pc, base, ok := lookupOpenAIProviderBaseURL(cfg, "qwen3", identityExpand)
	if !ok {
		t.Fatal("expected the pinned provider to match qwen3")
	}
	if base != "https://llm.lan:8443/v1" || identityExpand(pc.APIKey) != "pinned-key" {
		t.Errorf("base=%q key=%q, want the pinned provider's values", base, identityExpand(pc.APIKey))
	}
	if pc.TLSFingerprint != pinFixture {
		t.Errorf("pin = %q, want %q", pc.TLSFingerprint, pinFixture)
	}

	_, pc, _, ok = lookupOpenAIProviderBaseURL(cfg, "llama-3.1-8b", identityExpand)
	if !ok {
		t.Fatal("expected the unpinned provider to match llama-3.1-8b")
	}
	if pc.TLSFingerprint != "" {
		t.Errorf("unpinned provider reported pin %q, want empty", pc.TLSFingerprint)
	}

	if _, _, _, ok := lookupOpenAIProviderBaseURL(cfg, "no-such-model", identityExpand); ok {
		t.Error("an unknown model must not match any provider")
	}
}

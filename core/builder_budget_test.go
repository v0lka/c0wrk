package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmbudget"
	"github.com/v0lka/fl1nt/llmtls"
)

// This file pins the wiring of the adaptive per-model LLM request budget
// (ADR-071) into providerEntryFromConfig: the budget RoundTripper sits on TOP
// of the llmtls pin, the entry
// clones carry Client.Timeout = 0 (arming is the budget transport's job), the
// kill-switch-off posture is byte-for-byte the pre-ADR-071 shape, and the
// per-session BudgetTable is the one shared by the session's UsageTracker
// observer and every entry transport.

// adaptiveWiring returns the enabled wiring with the given table and global
// override — the shape buildRouter derives from an adaptive-on config.
func adaptiveWiring(table *llmbudget.BudgetTable, global time.Duration) llmBudgetWiring {
	return llmBudgetWiring{
		enabled:   true,
		table:     table,
		global:    global,
		overrides: map[string]BuilderModelOverride{},
	}
}

// budgetSpyTransport records what the budget transport handed DOWNWARD. The
// armed clone's context is the only place the client-side deadline is
// observable — the server sees a fresh context of its own — so the spy sits
// directly beneath the budget wrapper (the wiring clones the shared client's
// transport, which is the spy) and timestamps every hand-off.
type budgetSpyTransport struct {
	inner http.RoundTripper

	mu          sync.Mutex
	armedAt     time.Time
	deadline    time.Time
	hasDeadline bool
}

func (s *budgetSpyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.armedAt = time.Now()
	s.deadline, s.hasDeadline = req.Context().Deadline()
	s.mu.Unlock()
	inner := s.inner
	if inner == nil {
		inner = http.DefaultTransport
	}
	return inner.RoundTrip(req)
}

func (s *budgetSpyTransport) observed() (armedAt, deadline time.Time, hasDeadline bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.armedAt, s.deadline, s.hasDeadline
}

// budgetWiringFromConfig gates the wiring: the kill-switch AND a session
// table must both be present, and the global override is carried only when
// positive (0 = "no opinion").
func TestBudgetWiringFromConfig_Gating(t *testing.T) {
	table := llmbudget.NewBudgetTable()
	enabledCfg := &BuilderConfig{
		Timeouts: BuilderTimeoutsConfig{AdaptiveBudgetEnabled: true},
		LLM:      BuilderLLMConfig{Models: map[string]BuilderModelOverride{"m": {RequestTimeout: 60}}},
	}
	if w := budgetWiringFromConfig(enabledCfg, table); !w.enabled || w.table != table || w.global != 0 {
		t.Errorf("adaptive on + table → enabled=%v table=%v global=%v, want enabled with the table and no global", w.enabled, w.table != nil, w.global)
	}
	enabledCfg.Timeouts.LLMRequestTimeout = 300
	if w := budgetWiringFromConfig(enabledCfg, table); w.global != 300*time.Second {
		t.Errorf("global = %v, want the positive override carried as a duration", w.global)
	}
	enabledCfg.Timeouts.LLMRequestTimeout = -5
	if w := budgetWiringFromConfig(enabledCfg, table); w.global != 0 {
		t.Errorf("global = %v, want 0 for a non-positive override (no opinion)", w.global)
	}
	// Kill-switch off → disabled regardless of the table.
	offCfg := &BuilderConfig{Timeouts: BuilderTimeoutsConfig{LLMRequestTimeout: 300}}
	if w := budgetWiringFromConfig(offCfg, table); w.enabled {
		t.Error("kill-switch off must disable the wiring")
	}
	// Builder-level router (nil table) → disabled even with the kill-switch on.
	if w := budgetWiringFromConfig(enabledCfg, nil); w.enabled {
		t.Error("nil table must disable the wiring (no tracker feeds it)")
	}
}

// The legacy 0→600 semantics live at the client layer too: with the kill
// switch off and no opinion configured, the shared client carries the same
// 600 s the pre-ADR-071 default coerced into config.
func TestBuildLLMHTTPClient_ZeroIsLegacySixHundred(t *testing.T) {
	if got := buildLLMHTTPClient(nil, 0).Timeout; got != 600*time.Second {
		t.Errorf("buildLLMHTTPClient(nil, 0).Timeout = %v, want the legacy 600 s", got)
	}
}

// The kill-switch off must leave every entry byte-for-byte as before: no
// budget wrapper anywhere, pinned clients keep their inherited timeout, the
// load-bearing nil survives.
func TestProviderEntryFromConfig_AdaptiveDisabledLeavesEntriesUntouched(t *testing.T) {
	shared := buildLLMHTTPClient(nil, 600)
	pc := BuilderProviderConfig{
		ProviderType:   "openai",
		BaseURL:        "https://llm.lan:8443/v1",
		Models:         []string{"m"},
		TLSFingerprint: pinFixture,
	}
	entry := providerEntryFromConfig("selfhosted", pc, shared, nil, 600,
		llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
	if entry.HTTPClient == nil {
		t.Fatal("HTTPClient = nil, want the pinned client")
	}
	if entry.HTTPClient.Transport == nil || strings.Contains(fmt.Sprintf("%T", entry.HTTPClient.Transport), "llmbudget") {
		t.Errorf("Transport = %T, want the pinned transport with no budget wrapper", entry.HTTPClient.Transport)
	}
	if entry.HTTPClient.Timeout != shared.Timeout {
		t.Errorf("Timeout = %v, want the inherited %v", entry.HTTPClient.Timeout, shared.Timeout)
	}

	// No pin → the load-bearing nil (the SDK falls back to the router client).
	plain := BuilderProviderConfig{ProviderType: "openai", BaseURL: "https://api.example.com/v1", Models: []string{"m"}}
	entry = providerEntryFromConfig("chatgpt", plain, shared, nil, 600,
		llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
	if entry.HTTPClient != nil {
		t.Errorf("HTTPClient = %T, want nil (kill-switch off must not materialize a client)", entry.HTTPClient)
	}
}

// The budget wrapper must keep the pinned transport BENEATH it: llmtls needs
// a concrete *http.Transport under itself, and the pin is the only
// verification the endpoint gets. The entry clone also carries Timeout = 0 —
// arming moved to the budget transport.
func TestProviderEntryFromConfig_AdaptiveWrapsPinUnderBudget(t *testing.T) {
	shared := buildLLMHTTPClient(nil, 600)
	pc := BuilderProviderConfig{
		ProviderType:   "openai",
		BaseURL:        "https://llm.lan:8443/v1",
		Models:         []string{"m"},
		TLSFingerprint: pinFixture,
	}
	control := llmtls.RouterEntryClient(llmtls.ZeroDialPolicy, shared, pc.TLSFingerprint, nil)
	entry := providerEntryFromConfig("selfhosted", pc, shared, nil, 600,
		adaptiveWiring(llmbudget.NewBudgetTable(), 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	if entry.HTTPClient == nil {
		t.Fatal("HTTPClient = nil, want the budget-wrapped pinned client")
	}
	if entry.HTTPClient.Timeout != 0 {
		t.Errorf("Timeout = %v, want 0 (the budget transport arms instead)", entry.HTTPClient.Timeout)
	}
	bt, ok := entry.HTTPClient.Transport.(*llmbudget.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *llmbudget.Transport outermost", entry.HTTPClient.Transport)
	}
	if got, want := fmt.Sprintf("%T", bt.Base()), fmt.Sprintf("%T", control.Transport); got != want {
		t.Errorf("transport beneath the budget = %s, want the pinned transport %s", got, want)
	}
	// The clone must not have mutated the client the control resolution built:
	// the pinned client keeps its inherited timeout.
	if control.Timeout != shared.Timeout {
		t.Errorf("control Timeout = %v, want the untouched %v", control.Timeout, shared.Timeout)
	}
}

// While no pin applies (proxy dials or plain endpoint) the load-bearing nil is
// the pre-adaptive answer — the SDK falls back to RouterConfig.HTTPClient,
// which carries no budget transport. With the kill-switch on, the wiring must
// therefore build an EXPLICIT clone of the shared client that preserves the
// proxy transport and replaces the fixed timeout with the budget arming.
func TestProviderEntryFromConfig_AdaptiveNilPathClonesSharedClient(t *testing.T) {
	proxyTransport := &http.Transport{}
	proxyClient := &http.Client{Transport: proxyTransport}
	shared := buildLLMHTTPClient(proxyClient, 600)
	plain := BuilderProviderConfig{ProviderType: "openai", BaseURL: "https://api.example.com/v1", Models: []string{"m"}}
	entry := providerEntryFromConfig("chatgpt", plain, shared, nil, 600,
		adaptiveWiring(llmbudget.NewBudgetTable(), 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	if entry.HTTPClient == nil {
		t.Fatal("HTTPClient = nil, want an explicit clone (nil would lose the budget arming)")
	}
	if entry.HTTPClient == shared {
		t.Fatal("HTTPClient is the shared client itself — the wiring must clone, never mutate")
	}
	if entry.HTTPClient.Timeout != 0 {
		t.Errorf("Timeout = %v, want 0 (the budget transport arms instead)", entry.HTTPClient.Timeout)
	}
	bt, ok := entry.HTTPClient.Transport.(*llmbudget.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *llmbudget.Transport outermost", entry.HTTPClient.Transport)
	}
	if bt.Base() != http.RoundTripper(proxyTransport) {
		t.Errorf("transport beneath the budget = %T, want the shared proxy transport %T",
			bt.Base(), shared.Transport)
	}
}

// budgetBody builds a chat-completions-shaped request body of ~3000 bytes, so
// est_in = ceil(bytes/3) = 1000 input tokens. The envelope around the padding
// costs 52 bytes ({"model":"m","messages":[{"role":"user","content":"…"}]}),
// and the range check below pins the total.
func budgetBody(t *testing.T) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model": "m",
		"messages": []map[string]string{
			{"role": "user", "content": strings.Repeat("x", 3000-52)},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	if len(body) < 2997 || len(body) > 3003 {
		t.Fatalf("body = %d bytes, want ~3000 so est_in = 1000", len(body))
	}
	return body
}

// A caller that owns its deadline — the one-shot service path
// (serviceLLMRequestTimeout) — must pass through the budget transport without
// a second arming: with the table untrained the transport would otherwise
// replace a 5 s service budget with the 600 s warmup. The spy beneath the
// wrapper must see the caller's own deadline, handed down untouched.
func TestProviderEntryFromConfig_AdaptiveSkipsArmingWhenCallerOwnsDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	spy := &budgetSpyTransport{}
	shared := &http.Client{Timeout: 600 * time.Second, Transport: spy}
	entry := providerEntryFromConfig("chatgpt",
		BuilderProviderConfig{ProviderType: "openai", BaseURL: srv.URL, Models: []string{"m"}},
		shared, nil, 600,
		adaptiveWiring(llmbudget.NewBudgetTable(), 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	callerDeadline, _ := ctx.Deadline()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions",
		bytes.NewReader([]byte(`{"model":"m"}`)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := entry.HTTPClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()

	_, deadline, hasDeadline := spy.observed()
	if !hasDeadline || deadline.Sub(callerDeadline).Abs() > 100*time.Millisecond {
		t.Errorf("handed-down deadline = %v (caller's %v) — the budget transport must pass a caller-owned deadline through untouched, not re-arm (the untrained table would have imposed the 600 s warmup)",
			deadline, callerDeadline)
	}
}

// A positive global llmRequestTimeout is a FIXED override under the
// kill-switch-on regime (ADR-071 D5): the armed deadline is exactly the
// override — not the 600 s warmup of an untrained table.
func TestProviderEntryFromConfig_AdaptiveGlobalOverrideIsFixed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	spy := &budgetSpyTransport{}
	shared := &http.Client{Timeout: 600 * time.Second, Transport: spy}
	entry := providerEntryFromConfig("chatgpt",
		BuilderProviderConfig{ProviderType: "openai", BaseURL: srv.URL, Models: []string{"m"}},
		shared, nil, 600,
		adaptiveWiring(llmbudget.NewBudgetTable(), 120*time.Second), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/v1/chat/completions",
		bytes.NewReader([]byte(`{"model":"m"}`)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := entry.HTTPClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()

	armedAt, deadline, hasDeadline := spy.observed()
	if !hasDeadline {
		t.Fatal("no deadline armed — a fixed global override must still arm")
	}
	if budget := deadline.Sub(armedAt); budget < 110*time.Second || budget > 120*time.Second {
		t.Errorf("armed budget = %v, want the fixed 120 s override (no warmup, no escalation)", budget)
	}
}

// The per-session table is shared BY REFERENCE between the wiring and the
// entry transports: training the table the router was built with must move
// the budgets the (already built) entries arm — warmup 600 s before the first
// samples, the trained budget after.
func TestProviderEntryFromConfig_AdaptiveSharesTheSessionTable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	spy := &budgetSpyTransport{}
	shared := &http.Client{Timeout: 600 * time.Second, Transport: spy}
	table := llmbudget.NewBudgetTable()
	entry := providerEntryFromConfig("chatgpt",
		BuilderProviderConfig{ProviderType: "openai", BaseURL: srv.URL, Models: []string{"m"}},
		shared, nil, 600,
		adaptiveWiring(table, 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)

	do := func(body []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/v1/chat/completions",
			bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := entry.HTTPClient.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_ = resp.Body.Close()
	}

	do([]byte(`{"model":"m"}`))
	if armedAt, deadline, ok := spy.observed(); !ok {
		t.Fatal("no deadline armed on the first request")
	} else if budget := deadline.Sub(armedAt); budget < 590*time.Second || budget > 600*time.Second {
		t.Fatalf("untrained armed budget = %v, want the 600 s warmup", budget)
	}

	// Train past the warmup through the SAME table (as the session's
	// UsageTracker observer would) and re-arm.
	table.Ingest("m", 1000, 500, 700*time.Second)
	table.Ingest("m", 2000, 250, 1100*time.Second)
	table.Ingest("m", 500, 1000, 650*time.Second)
	table.Ingest("m", 1500, 750, 1050*time.Second)
	// The trained budget is size-sensitive, so the re-request carries the
	// same ~3000-byte body the expectation is computed from.
	body := budgetBody(t)
	expected := table.ResolveDeadline(llmbudget.ResolverInput{
		Class:           llmbudget.Classify(srv.URL, ""),
		Key:             "m",
		BodyBytes:       len(body),
		AdaptiveEnabled: true,
	})
	do(body)
	armedAt, deadline, ok := spy.observed()
	if !ok {
		t.Fatal("no deadline armed on the re-request")
	}
	// The transport armed `expected` at the hand-off the spy timestamped.
	if budget := deadline.Sub(armedAt); budget < expected-2*time.Second || budget > expected+time.Second {
		t.Errorf("trained armed budget = %v, want ≈ %v — the entry transport must read the session table, not a private one", budget, expected)
	}
}

// roundTripFunc adapts a function to http.RoundTripper. The attempt stub below
// is built from a closure so its sleep stays inside the synctest bubble's
// literal (virtual clock), never on a helper method outside it.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// budgetIngestCaller must ingest one sample per successful call, keyed by the
// model the provider served, with the duration of the SINGLE provider attempt
// that produced the response — not the whole router call, which may wrap a
// retry and its backoff (ADR-071 D1/D9). The fake inner caller sleeps a long
// "backoff" around a short provider attempt, so the sample's duration has to
// track the attempt: the transport's recorder must win over the caller's clock.
func TestBudgetIngestCallerFeedsTableWithAttemptDuration(t *testing.T) {
	// The provider attempt (20 ms) and the router's retry backoff (200 ms) are
	// ordered on the bubble's VIRTUAL clock, so the recorded sample duration is
	// exactly the attempt with no real time spent and no rounding to the host
	// clock's granularity.
	synctest.Test(t, func(t *testing.T) {
		table := llmbudget.NewBudgetTable()
		const attempt = 20 * time.Millisecond
		tr := llmbudget.NewTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			time.Sleep(attempt)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
			}, nil
		}), llmbudget.TransportOptions{
			Table:           table,
			Class:           llmbudget.ClassRemote,
			Wire:            llmbudget.WireJSONModel,
			ProviderName:    "prov",
			AdaptiveEnabled: true,
		})
		client := &http.Client{Transport: tr}

		inner := &mockLLMCaller{callFn: func(ctx context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			time.Sleep(200 * time.Millisecond) // simulated router retry backoff
			req, err := http.NewRequestWithContext(ctx, http.MethodPost,
				"https://api.example.com/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return &llm.ChatResponse{Model: "m", Usage: llm.TokenUsage{InputTokens: 42, OutputTokens: 7}}, nil
		}}

		caller := &budgetIngestCaller{inner: inner, table: table}
		if _, err := caller.Call(context.Background(), llm.ChatRequest{}); err != nil {
			t.Fatalf("Call: %v", err)
		}

		samples := table.Samples("m")
		if len(samples) != 1 {
			t.Fatalf("ingested samples = %d, want 1 (keyed by the served model)", len(samples))
		}
		if samples[0].Duration >= 100*time.Millisecond {
			t.Fatalf("sample duration = %v, want the ~%v provider attempt, not the router call incl. backoff", samples[0].Duration, attempt)
		}
		if samples[0].Duration <= 0 {
			t.Fatalf("sample duration = %v, want positive", samples[0].Duration)
		}
	})
}

// A failed call ingests nothing (the feed is successful-calls-only); without a
// transport recorder the caller still ingests, falling back to its own
// wall-clock measurement (the adaptive-off / pass-through path).
func TestBudgetIngestCallerSkipsFailureAndFallsBack(t *testing.T) {
	table := llmbudget.NewBudgetTable()
	failing := &budgetIngestCaller{inner: &mockLLMCaller{err: errors.New("upstream down")}, table: table}
	if _, err := failing.Call(context.Background(), llm.ChatRequest{}); err == nil {
		t.Fatal("expected the inner error")
	}
	if got := table.SampleCount("m"); got != 0 {
		t.Fatalf("SampleCount = %d after a failed call, want 0", got)
	}

	// The fallback path measures the call with the caller's clock; the stepping
	// seam makes that a deterministic positive duration (the table drops a
	// non-positive sample), so the mock owes no wall-clock latency.
	fallback := &budgetIngestCaller{
		inner: &mockLLMCaller{callFn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{Model: "m", Usage: llm.TokenUsage{InputTokens: 5, OutputTokens: 5}}, nil
		}},
		table: table,
		now:   steppingClock(50 * time.Millisecond),
	}
	if _, err := fallback.Call(context.Background(), llm.ChatRequest{}); err != nil {
		t.Fatalf("fallback Call: %v", err)
	}
	if got := table.SampleCount("m"); got != 1 {
		t.Fatalf("SampleCount = %d, want 1 on the fallback path", got)
	}
}

// budgetWire picks the gemini URL extraction only when EVERY enabled model of
// the provider carries an explicit google protocol override — local google
// checkpoints are remapped to chat_completions before the entry is built, so
// the JSON wire stays the default.
func TestBudgetWireSelection(t *testing.T) {
	pc := BuilderProviderConfig{ProviderType: "openai", Models: []string{"gemma", "m2"}}
	if got := budgetWire(pc, nil); got != llmbudget.WireJSONModel {
		t.Errorf("no overrides → wire %v, want JSON", got)
	}
	google := string(llm.ProtocolGoogle)
	overrides := map[string]BuilderModelOverride{
		"gemma": {Protocol: google},
		"m2":    {Protocol: google},
	}
	if got := budgetWire(pc, overrides); got != llmbudget.WireURLModel {
		t.Errorf("all-google provider → wire %v, want URL", got)
	}
	overrides["m2"] = BuilderModelOverride{}
	if got := budgetWire(pc, overrides); got != llmbudget.WireJSONModel {
		t.Errorf("mixed provider → wire %v, want JSON (google-wire requests degrade to the provider-level key)", got)
	}
}

// A provider with its own proxy_url (ADR-180) gets a guaranteed non-nil
// floor client carrying the LLM request timeout — never the short
// webFetchProxyTimeout the own proxy client was built with — and the budget
// transport attaches ON TOP of the pin (order pin → budget preserved), with
// the own proxy transport beneath.
func TestProviderEntryFromConfig_OwnProxyFloorAndBudget(t *testing.T) {
	const llmTimeoutSec = 600
	ownTransport := &http.Transport{}
	ownClient := &http.Client{Transport: ownTransport, Timeout: 30 * time.Second}
	shared := buildLLMHTTPClient(nil, llmTimeoutSec)
	pc := BuilderProviderConfig{
		ProviderType: "openai",
		BaseURL:      "https://llm.lan:8443/v1",
		Models:       []string{"m"},
	}

	t.Run("kill-switch off: the non-nil floor carries the LLM timeout", func(t *testing.T) {
		entry := providerEntryFromConfig("selfhosted", pc, shared, ownClient, llmTimeoutSec,
			llmBudgetWiring{}, BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
		if entry.HTTPClient == nil {
			t.Fatal("HTTPClient = nil, want the guaranteed non-nil floor (the router fallback dials the GLOBAL proxy)")
		}
		if entry.HTTPClient.Timeout != llmTimeoutSec*time.Second {
			t.Errorf("Timeout = %v, want the LLM request timeout %vs (never the webFetch proxy timeout)",
				entry.HTTPClient.Timeout, llmTimeoutSec)
		}
		if entry.HTTPClient.Transport != http.RoundTripper(ownTransport) {
			t.Errorf("Transport = %T, want the own proxy transport verbatim", entry.HTTPClient.Transport)
		}
	})

	t.Run("budget on: armed clone over the own transport", func(t *testing.T) {
		entry := providerEntryFromConfig("selfhosted", pc, shared, ownClient, llmTimeoutSec,
			adaptiveWiring(llmbudget.NewBudgetTable(), 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
		if entry.HTTPClient == nil || entry.HTTPClient.Timeout != 0 {
			t.Fatalf("Timeout = %v, want 0 (the budget transport arms instead)", entry.HTTPClient.Timeout)
		}
		bt, ok := entry.HTTPClient.Transport.(*llmbudget.Transport)
		if !ok {
			t.Fatalf("Transport = %T, want *llmbudget.Transport outermost", entry.HTTPClient.Transport)
		}
		if bt.Base() != http.RoundTripper(ownTransport) {
			t.Errorf("transport beneath the budget = %T, want the own proxy transport", bt.Base())
		}
	})

	t.Run("budget on with a pin: pinned transport beneath the budget", func(t *testing.T) {
		pinned := BuilderProviderConfig{ProviderType: "openai", BaseURL: "https://llm.lan:8443/v1", Models: []string{"m"}, TLSFingerprint: pinFixture}
		entry := providerEntryFromConfig("selfhosted", pinned, shared, ownClient, llmTimeoutSec,
			adaptiveWiring(llmbudget.NewBudgetTable(), 0), BuilderSubscriptionAuthConfig{}, identityExpand, nil, nil)
		bt, ok := entry.HTTPClient.Transport.(*llmbudget.Transport)
		if !ok {
			t.Fatalf("Transport = %T, want *llmbudget.Transport outermost", entry.HTTPClient.Transport)
		}
		ht, ok := bt.Base().(*http.Transport)
		if !ok || ht.TLSClientConfig == nil || ht.TLSClientConfig.VerifyPeerCertificate == nil {
			t.Fatalf("transport beneath the budget = %T, want the pinned transport carrying the pin verifier", bt.Base())
		}
	})
}

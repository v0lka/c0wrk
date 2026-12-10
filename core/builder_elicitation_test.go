package core

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/mcpinput"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// elicitationProbe is a recording stand-in for the desktop mcp_input bridge:
// it counts calls, echoes a fixed answer, and remembers the question and the
// context it was called with.
type elicitationProbe struct {
	calls    int
	answer   mcp.ElicitationAnswer
	question mcp.ElicitationQuestion
	callsCtx context.Context
}

func (p *elicitationProbe) fn() mcp.ElicitationFunc {
	return func(ctx context.Context, question mcp.ElicitationQuestion) (mcp.ElicitationAnswer, error) {
		p.calls++
		p.question = question
		p.callsCtx = ctx
		if p.answer.Action != "" {
			return p.answer, nil
		}
		return mcp.ElicitationAnswer{Action: mcp.ElicitationActionAccept, Content: []byte(`{"ok":true}`)}, nil
	}
}

// TestConfigToGatewayConfig_MRTRRoundTrips pins the data half of the seam:
// the round-trip budget rides configToGatewayConfig (the elicitation FUNC
// itself is builder-owned and attached by applyElicitationSeam — see
// TestApplyElicitationSeam_GatedByConfig).
func TestConfigToGatewayConfig_MRTRRoundTrips(t *testing.T) {
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"srv": {Transport: "http", URL: "https://example.com/mcp"},
			},
			MRTR: BuilderMRTRConfig{Enabled: true, MaxRoundTrips: 7},
		},
	}

	gw := configToGatewayConfig(cfg)
	if gw.ElicitationMaxRoundTrips != 7 {
		t.Errorf("GatewayConfig.ElicitationMaxRoundTrips = %d, want 7", gw.ElicitationMaxRoundTrips)
	}
	if gw.ElicitationFunc != nil {
		t.Error("GatewayConfig.ElicitationFunc must stay nil from the pure data conversion — the builder seam attaches it")
	}
}

// TestApplyElicitationSeam_GatedByConfig pins the seam-attachment rule the
// gateway snapshot applies in runMCPInit and ReconfigureMCP alike: the
// builder-owned func is installed only when mcp.mrtr.enabled armed it;
// disabled keeps the nil seam (Layer-1 behavior — an input_required result
// fails with the clean missing-handler error).
func TestApplyElicitationSeam_GatedByConfig(t *testing.T) {
	probe := &elicitationProbe{}
	b := &OrchestratorBuilder{elicitationFunc: probe.fn()}

	enabled := &BuilderConfig{MCP: BuilderMCPConfig{MRTR: BuilderMRTRConfig{Enabled: true}}}
	gw := configToGatewayConfig(enabled)
	b.applyElicitationSeam(&gw, enabled)
	if gw.ElicitationFunc == nil {
		t.Error("ElicitationFunc = nil with mrtr enabled and a builder seam present, want the seam")
	}

	disabled := &BuilderConfig{MCP: BuilderMCPConfig{MRTR: BuilderMRTRConfig{Enabled: false}}}
	gw = configToGatewayConfig(disabled)
	b.applyElicitationSeam(&gw, disabled)
	if gw.ElicitationFunc != nil {
		t.Error("ElicitationFunc != nil with mrtr disabled, want nil (Layer-1 behavior)")
	}

	// Enabled but no host callback injected (a nil ApplicationConfig.MCPInputFunc
	// — e.g. a headless embedder): the seam stays nil, the enabled flag cannot
	// conjure a handler.
	empty := &OrchestratorBuilder{}
	gw = configToGatewayConfig(enabled)
	empty.applyElicitationSeam(&gw, enabled)
	if gw.ElicitationFunc != nil {
		t.Error("ElicitationFunc != nil with no injected callback, want nil")
	}
}

// TestWrapElicitationSilentGate pins the silent-mode degradation: with the
// autonomy posture silent AND the ask_user sub-policy "disable" (the shared
// user-question sub-policy), an elicitation question fails fast with the
// explicit "not available" error instead of blocking an unattended task —
// the same failure ask_user itself takes (nil callback, "ask_user is not
// available in this mode"). Standard posture, and silent with ask_user
// "enable", both pass through to the host bridge.
func TestWrapElicitationSilentGate(t *testing.T) {
	probe := &elicitationProbe{}
	b := &OrchestratorBuilder{registry: tools.NewToolRegistry()}
	fn := b.wrapElicitationSilentGate(probe.fn())
	question := mcp.ElicitationQuestion{Server: "srv", Message: "City?", RequestedSchema: []byte(`{"type":"string"}`)}

	// Standard posture: the bridge is reachable.
	if _, err := fn(context.Background(), question); err != nil {
		t.Fatalf("standard posture: unexpected error %v", err)
	}
	if probe.calls != 1 {
		t.Errorf("probe calls = %d, want 1", probe.calls)
	}

	// Silent + ask_user disable (the default sub-policy): fail fast, no
	// bridge call.
	b.registry.ApplySecurityState(nil, false, tools.AutonomyModeSilent, tools.SilentModeState{AskUser: tools.SilentAskUserDisable})
	_, err := fn(context.Background(), question)
	if err == nil || err.Error() != "mcp_input is not available in this mode" {
		t.Fatalf("silent+disable: err = %v, want the explicit not-available error", err)
	}
	if probe.calls != 1 {
		t.Errorf("probe calls = %d after a silent denial, want unchanged (1)", probe.calls)
	}

	// Silent + ask_user enable: the operator explicitly kept user questions
	// alive — the bridge is reachable again.
	b.registry.ApplySecurityState(nil, false, tools.AutonomyModeSilent, tools.SilentModeState{AskUser: tools.SilentAskUserDisable[0:0] + "enable"})
	if _, err := fn(context.Background(), question); err != nil {
		t.Fatalf("silent+enable: unexpected error %v", err)
	}
	if probe.calls != 2 {
		t.Errorf("probe calls = %d, want 2", probe.calls)
	}

	// A nil seam wraps to nil (never installed).
	if b.wrapElicitationSilentGate(nil) != nil {
		t.Error("wrapElicitationSilentGate(nil) != nil, want nil")
	}
}

// TestNewOrchestratorBuilder_ElicitationSeamStored pins the constructor
// wiring: the desktop callback lands on the builder wrapped with the
// silent-mode gate, so the gateway snapshot (runMCPInit / ReconfigureMCP)
// sees it — the MRTR loop is reachable from EVERY dispatch mode that goes
// through the shared registry (E2S, verifier, subagents: all funnel into
// ToolRegistry.Execute → the MCP gateway), which is what makes the bridge
// self-sufficient inside Execute.
func TestNewOrchestratorBuilder_ElicitationSeamStored(t *testing.T) {
	cfg := &BuilderConfig{ExpandEnvVars: func(s string) string { return s }}
	probe := &elicitationProbe{}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	b, err := NewOrchestratorBuilder(cfg, nil, nil, probe.fn(), quiet)
	if err != nil {
		t.Fatalf("NewOrchestratorBuilder: %v", err)
	}
	t.Cleanup(func() { _ = b.StopGateway() })

	b.mu.RLock()
	seam := b.elicitationFunc
	b.mu.RUnlock()
	if seam == nil {
		t.Fatal("b.elicitationFunc = nil, want the wrapped seam stored at construction")
	}
	answer, err := seam(context.Background(), mcp.ElicitationQuestion{Server: "srv", Message: "City?"})
	if err != nil {
		t.Fatalf("seam call: %v", err)
	}
	if answer.Action != mcp.ElicitationActionAccept {
		t.Errorf("answer.Action = %q, want accept", answer.Action)
	}
	if probe.calls != 1 {
		t.Errorf("probe calls = %d, want 1", probe.calls)
	}
}

// TestElicitationSeam_MirrorsFl1ntLimits pins the cross-seam constant
// agreement: the c0wrk config layer and the fl1nt engine must bound the
// round-trip budget by the SAME ceiling, or a config the backend accepts
// would silently clamp at the engine (or vice versa). fl1nt's
// maxElicitationRoundTripsCeiling is unexported, so this test pins the
// numeric agreement through the mcpinput constants the two layers share —
// the engine-side pin lives in fl1nt's mrtr_test.go.
func TestElicitationSeam_MirrorsFl1ntLimits(t *testing.T) {
	if mcpinput.MaxMaxRoundTrips != 10 {
		t.Errorf("mcpinput.MaxMaxRoundTrips = %d, want 10 (the fl1nt engine clamps the same 10)", mcpinput.MaxMaxRoundTrips)
	}
	if mcpinput.DefaultMaxRoundTrips != 3 {
		t.Errorf("mcpinput.DefaultMaxRoundTrips = %d, want 3 (fl1nt's defaultElicitationMaxRoundTrips)", mcpinput.DefaultMaxRoundTrips)
	}
	// The builder passes the budget through verbatim; fl1nt's resolver
	// (default 3, clamp 10) answers unset/out-of-range — the same figures.
	gw := configToGatewayConfig(&BuilderConfig{MCP: BuilderMCPConfig{MRTR: BuilderMRTRConfig{}}})
	if gw.ElicitationMaxRoundTrips != 0 {
		t.Errorf("unset budget must travel as 0 (fl1nt resolves the default), got %d", gw.ElicitationMaxRoundTrips)
	}
}

// --- The two production gateway-construction call sites ---------------------
//
// applyElicitationSeam has exactly two production call sites — runMCPInit
// (the initial gateway) and ReconfigureMCP (every settings-save rebuild) —
// and the tests above exercise the method in isolation. The two tests below
// pin the SITES through the real builder paths, against a hand-rolled
// modern-era server: the seam's wire signature is the elicitation capability
// declaration on tools/call (the engine declares it only when the gateway
// config carries a non-nil ElicitationFunc), and a full input_required
// round-trip proves the installed seam is genuinely invokable.

// elicitationWireServer is a hand-rolled modern-era JSON-RPC endpoint (the
// task-wire precedent): it negotiates the 2026-07-28 era, serves one tool
// "ask", and answers tools/call per the script — an input_required elicitation
// question until the retry carries the answer, or a plain result when the
// script does not elicit.
type elicitationWireServer struct {
	elicit bool
}

// startElicitationWireServer starts the server and returns its capture
// (tools/call bodies in arrival order, taskWireCapture's shape).
func startElicitationWireServer(t *testing.T, script elicitationWireServer) (*httptest.Server, *taskWireCapture) {
	t.Helper()
	capture := &taskWireCapture{}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var msg struct {
			ID     json.Number `json:"id"`
			Method string      `json:"method"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg.ID == "" || msg.ID.String() == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		id := msg.ID.String()
		switch msg.Method {
		case "server/discover":
			writeTaskWireJSON(w, id, map[string]any{
				"supportedVersions": []string{"2026-07-28"},
				"capabilities":      map[string]any{},
			}, nil)
		case "tools/list":
			writeTaskWireJSON(w, id, map[string]any{
				"tools": []map[string]any{{
					"name":        "ask",
					"description": "asks the server",
					"inputSchema": map[string]any{"type": "object"},
				}},
			}, nil)
		case "tools/call":
			capture.mu.Lock()
			capture.callBodies = append(capture.callBodies, body)
			capture.mu.Unlock()
			if !script.elicit || elicitationWireRetryHasAnswer(body) {
				writeTaskWireJSON(w, id, map[string]any{
					"content": []map[string]any{{"type": "text", "text": "answered:accept"}},
				}, nil)
				return
			}
			// The input_required leg: one form-mode elicitation question,
			// the mcp-go wire shapes (InputRequests marshals {"method",
			// "params"}; ResultType + requestState ride the envelope).
			writeTaskWireJSON(w, id, map[string]any{
				"resultType": "input_required",
				"inputRequests": map[string]any{
					"q1": map[string]any{
						"method": "elicitation/create",
						"params": map[string]any{
							"message": "Which path should the tool read?",
							"requestedSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"path": map[string]any{"type": "string"}},
								"required":   []string{"path"},
							},
						},
					},
				},
				"requestState": "ask-1",
			}, nil)
		case "subscriptions/listen":
			writeTaskWireJSON(w, id, map[string]any{}, nil)
		default:
			writeTaskWireJSON(w, id, nil, map[string]any{"code": -32601, "message": "method not found"})
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, capture
}

// elicitationWireRetryHasAnswer reports whether one captured tools/call
// request already carries the elicitation answer (inputResponses) — the
// retry the MRTR loop sends after the seam answered.
func elicitationWireRetryHasAnswer(body []byte) bool {
	var msg struct {
		Params struct {
			InputResponses json.RawMessage `json:"inputResponses"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		return false
	}
	trimmed := strings.TrimSpace(string(msg.Params.InputResponses))
	return trimmed != "" && trimmed != "null" && trimmed != "{}"
}

// elicitationWireDeclared reports whether one captured tools/call request
// declared the elicitation capability (form mode, no URL mode) — the engine
// declares it ONLY when the gateway config carries a non-nil ElicitationFunc,
// so the declaration is the seam's wire signature.
func elicitationWireDeclared(t *testing.T, body []byte) bool {
	t.Helper()
	var msg struct {
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured tools/call body %s: %v", body, err)
	}
	caps, ok := msg.Params.Meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
	if !ok {
		return false
	}
	elicitation, ok := caps["elicitation"].(map[string]any)
	if !ok {
		return false
	}
	if _, hasForm := elicitation["form"]; !hasForm {
		return false
	}
	if _, hasURL := elicitation["url"]; hasURL {
		t.Fatalf("the client declared URL-mode elicitation: %s", body)
	}
	return true
}

// elicitationWireRetryEchoesState reports whether the retry carried the
// server's opaque requestState verbatim.
func elicitationWireRetryEchoesState(t *testing.T, body []byte) string {
	t.Helper()
	var msg struct {
		Params struct {
			RequestState string `json:"requestState"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured tools/call body %s: %v", body, err)
	}
	return msg.Params.RequestState
}

// elicitationWireBuilderConfig builds the BuilderConfig pointing at the
// hand-rolled server, with the MRTR posture of the caller's choice.
func elicitationWireBuilderConfig(url string, mrtr BuilderMRTRConfig) *BuilderConfig {
	return &BuilderConfig{
		// Production configs always reach the builder with a non-nil
		// expander (ToBuilderConfig sets it; the constructor's defensive
		// default covers only the initial build) — the reconfigure path
		// dereferences it in fl1nt's serverConfigFromEntry.
		ExpandEnvVars: func(s string) string { return s },
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"mrtr-wire": {Transport: "http", URL: url},
			},
			MRTR:  mrtr,
			Tasks: BuilderTasksConfig{Enabled: true},
		},
	}
}

// TestElicitationSeam_RunMCPInitGatewayRoundTrip pins the FIRST production
// call site: runMCPInit must snapshot the builder-owned seam into the
// GatewayConfig it hands StartGateway. The whole MRTR round-trip runs through
// the builder-constructed gateway — the input_required leg reaches the probe
// (the seam is not just present but invokable), the answer travels back on
// the retry under the echoed requestState, and the initial request declared
// the elicitation capability (the declaration exists only with a non-nil
// ElicitationFunc — deleting the runMCPInit call site drops the seam and
// fails this test on every assertion).
func TestElicitationSeam_RunMCPInitGatewayRoundTrip(t *testing.T) {
	live, capture := startElicitationWireServer(t, elicitationWireServer{elicit: true})
	probe := &elicitationProbe{}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	b, err := NewOrchestratorBuilder(elicitationWireBuilderConfig(live.URL,
		BuilderMRTRConfig{Enabled: true, MaxRoundTrips: 2}), nil, nil, probe.fn(), quiet)
	if err != nil {
		t.Fatalf("NewOrchestratorBuilder: %v", err)
	}
	t.Cleanup(func() { _ = b.StopGateway() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.waitMCPReady(ctx); err != nil {
		t.Fatalf("waitMCPReady: %v", err)
	}

	tool, ok := b.registry.Get("ask")
	if !ok {
		for _, st := range b.gateway.Status() {
			t.Logf("gateway status: %+v", st)
		}
		t.Fatal("the gateway did not register the \"ask\" tool")
	}
	result, err := tool.Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("tool Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("the MRTR round-trip failed: %s", result.Content)
	}
	if result.Content != "answered:accept" {
		t.Errorf("tool result = %q, want the post-answer result %q", result.Content, "answered:accept")
	}

	// The seam was genuinely called, with the server's question translated.
	if probe.calls != 1 {
		t.Fatalf("the elicitation probe was called %d times, want 1 (the input_required leg reaches the installed seam)", probe.calls)
	}
	if probe.question.Server != "mrtr-wire" {
		t.Errorf("ElicitationQuestion.Server = %q, want %q", probe.question.Server, "mrtr-wire")
	}
	if probe.question.Message != "Which path should the tool read?" {
		t.Errorf("ElicitationQuestion.Message = %q, want the server's message", probe.question.Message)
	}
	if !strings.Contains(string(probe.question.RequestedSchema), `"path"`) {
		t.Errorf("ElicitationQuestion.RequestedSchema = %s, want the server's schema verbatim", probe.question.RequestedSchema)
	}

	bodies := capture.taskWireCallBodies()
	if len(bodies) != 2 {
		t.Fatalf("the server saw %d tools/call requests, want 2 (initial + the answered retry)", len(bodies))
	}
	if !elicitationWireDeclared(t, bodies[0]) {
		t.Errorf("the initial tools/call did not declare the elicitation capability — the seam missed the runMCPInit gateway: %s", bodies[0])
	}
	if !elicitationWireRetryHasAnswer(bodies[1]) {
		t.Errorf("the retry did not carry the elicitation answer: %s", bodies[1])
	}
	if got := elicitationWireRetryEchoesState(t, bodies[1]); got != "ask-1" {
		t.Errorf("the retry carried requestState %q, want the verbatim %q", got, "ask-1")
	}
}

// TestElicitationSeam_ReconfigureMCPFlipInstallsSeam pins the SECOND
// production call site: ReconfigureMCP must apply the seam to the config it
// hands the gateway rebuild. The flip is the discriminating direction — a
// disabled-to-enabled reconfigure only declares the elicitation capability
// when applyElicitationSeam ran on the rebuilt config (configToGatewayConfig
// never sets the func, and fl1nt's configChanged reconnects on the
// nil⇄non-nil flip, so a stale connection would keep the old wire form).
func TestElicitationSeam_ReconfigureMCPFlipInstallsSeam(t *testing.T) {
	live, capture := startElicitationWireServer(t, elicitationWireServer{elicit: false})
	probe := &elicitationProbe{}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Layer-1 posture: tasks on (the raw path is taken, so the wire form is
	// observable), MRTR off — no elicitation seam.
	b, err := NewOrchestratorBuilder(elicitationWireBuilderConfig(live.URL,
		BuilderMRTRConfig{Enabled: false}), nil, nil, probe.fn(), quiet)
	if err != nil {
		t.Fatalf("NewOrchestratorBuilder: %v", err)
	}
	t.Cleanup(func() { _ = b.StopGateway() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.waitMCPReady(ctx); err != nil {
		t.Fatalf("waitMCPReady: %v", err)
	}

	tool, ok := b.registry.Get("ask")
	if !ok {
		t.Fatal("the gateway did not register the \"ask\" tool")
	}
	if _, err := tool.Execute(ctx, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("pre-flip tool Execute: %v", err)
	}
	bodies := capture.taskWireCallBodies()
	if len(bodies) != 1 {
		t.Fatalf("the server saw %d tools/call requests before the flip, want 1", len(bodies))
	}
	if elicitationWireDeclared(t, bodies[0]) {
		t.Errorf("the Layer-1 request declared the elicitation capability with mrtr disabled: %s", bodies[0])
	}

	// The settings-save flip: MRTR on rides the reconfigure path.
	if err := b.ReconfigureMCP(ctx, elicitationWireBuilderConfig(live.URL,
		BuilderMRTRConfig{Enabled: true, MaxRoundTrips: 2})); err != nil {
		t.Fatalf("ReconfigureMCP: %v", err)
	}

	tool, ok = b.registry.Get("ask")
	if !ok {
		t.Fatal("the reconfigured gateway did not register the \"ask\" tool")
	}
	if _, err := tool.Execute(ctx, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("post-flip tool Execute: %v", err)
	}
	bodies = capture.taskWireCallBodies()
	if len(bodies) != 2 {
		t.Fatalf("the server saw %d tools/call requests, want 2 (one per posture)", len(bodies))
	}
	if !elicitationWireDeclared(t, bodies[1]) {
		t.Errorf("the post-flip tools/call did not declare the elicitation capability — the seam missed the ReconfigureMCP gateway: %s", bodies[1])
	}
	if probe.calls != 0 {
		t.Errorf("the elicitation probe was called %d times, want 0 (the plain script never asks)", probe.calls)
	}
}

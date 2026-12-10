package backend

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/fl1nt/llm"
)

type optimizePromptTestTransport func(*http.Request) (*http.Response, error)

func (f optimizePromptTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOptimizePromptOpenCodeGoWireIdentity(t *testing.T) {
	const (
		baseURL    = "https://opencode.ai/inference/go/openai/v1"
		model      = "fixture-model"
		draft      = "Improve the planner"
		translated = "Refine the planner"
		optimized  = "Add validation to the planner"
		unknown    = "unknown-session"
	)
	stages := []struct {
		name, userText, reply string
	}{
		{name: "extract", userText: draft, reply: `{"translated":"` + translated + `","keywords":["planner"]}`},
		{name: "rewrite", userText: translated, reply: ""},
		{name: "rewrite retry", userText: translated, reply: "### OPTIMIZED_PROMPT_START\n" + optimized + "\n### OPTIMIZED_PROMPT_END"},
	}

	// The direct OpenCode client wraps the default transport. Keep this test
	// serial and intercept all default-client traffic, even if the wrapper regresses.
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	var ids []string
	http.DefaultTransport = optimizePromptTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			defer func() { _ = req.Body.Close() }()
		}
		if req.Method != http.MethodPost || req.URL.String() != baseURL+"/chat/completions" || req.Body == nil {
			return nil, fmt.Errorf("unexpected OptimizePrompt request: %s %s", req.Method, req.URL)
		}
		i := len(ids)
		ids = append(ids, req.Header.Get("X-OpenCode-Session"))
		if i >= len(stages) {
			return nil, fmt.Errorf("unexpected OptimizePrompt request %d", i+1)
		}
		stage := stages[i]
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, fmt.Errorf("decode %s request: %w", stage.name, err)
		}
		if len(body.Messages) < 2 || body.Messages[1].Role != "user" || !strings.Contains(body.Messages[1].Content, stage.userText) {
			return nil, fmt.Errorf("%s request missing user text %q: %+v", stage.name, stage.userText, body.Messages)
		}
		if stage.name == "rewrite retry" && !slices.ContainsFunc(body.Messages[2:], func(msg struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}) bool {
			return strings.Contains(msg.Content, "OPTIMIZED_PROMPT_START")
		}) {
			return nil, fmt.Errorf("%s request missing the retry nudge", stage.name)
		}
		encoded, err := json.Marshal(stage.reply)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"fixture","model":"` + model + `","choices":[{"index":0,"message":{"role":"assistant","content":` + string(encoded) + `},"finish_reason":"stop"}]}`)),
		}, nil
	})

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	builder, err := core.NewOrchestratorBuilder(&core.BuilderConfig{
		LLM: core.BuilderLLMConfig{
			DefaultModel: "fixture/" + model,
			ProviderConfigs: map[string]core.BuilderProviderConfig{
				"fixture": {ProviderType: "openai", APIKey: "fixture-key", BaseURL: baseURL, Models: []string{model}},
			},
			Models: map[string]core.BuilderModelOverride{model: {Protocol: string(llm.ProtocolChatCompletions)}},
		},
		Timeouts: core.BuilderTimeoutsConfig{LLMRequestTimeout: 5},
	}, nil, nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := builder.StopGateway(); err != nil {
			t.Errorf("StopGateway: %v", err)
		}
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `"level":"ERROR"`) || strings.Contains(line, `"level":"WARN"`) && !strings.Contains(line, `"msg":"optimize prompt: rewrite produced no usable output"`) {
				t.Errorf("unexpected builder diagnostic: %s", line)
			}
		}
	})
	if err := builder.WaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	manager := session.NewManager(func(core.Emitter, *slog.Logger, string, string, core.BlackboardFactory, io.Writer, *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}, func(session.Event) {}, t.TempDir())
	manager.SetLogger(logger)
	t.Cleanup(manager.Shutdown)
	live, err := manager.CreateSession("fixture-project", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	api := seedPublishedAPI(&FrontendAPI{app: &Application{builder: builder, manager: manager}})
	dialogueDigest := func(id string) string {
		return fmt.Sprintf("%x", sha256.Sum256([]byte("c0wrk/opencode-go/session/"+id)))
	}
	seen := map[string]bool{dialogueDigest(live.ID): true, dialogueDigest(unknown): true, unknown: true, live.ID: true}
	for _, tc := range []struct {
		name, sessionID, wantID string
	}{
		{name: "live", sessionID: live.ID, wantID: dialogueDigest(live.ID)},
		{name: "empty"},
		{name: "unknown", sessionID: unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids = nil
			got, err := api.OptimizePrompt(draft, tc.sessionID)
			if err != nil {
				t.Fatalf("OptimizePrompt(%q, %q): %v", draft, tc.sessionID, err)
			}
			if got.OptimizedPrompt != optimized || !slices.Equal(got.Keywords, []string{"planner"}) || got.UsedContext {
				t.Errorf("OptimizePrompt(%q, %q) = %+v, want prompt %q, keywords [planner], no context", draft, tc.sessionID, got, optimized)
			}
			if len(ids) != len(stages) {
				t.Fatalf("OptimizePrompt(%q, %q) sent %d requests, want %d (extract, rewrite, rewrite retry)", draft, tc.sessionID, len(ids), len(stages))
			}
			wantID := tc.wantID
			if wantID == "" {
				wantID = ids[0]
				if wantID == "" || seen[wantID] {
					t.Errorf("OptimizePrompt(%q, %q) used %q, want a fresh standalone operation ID", draft, tc.sessionID, wantID)
				}
				seen[wantID] = true
			}
			for i, id := range ids {
				if id != wantID {
					t.Errorf("OptimizePrompt(%q, %q) %s X-OpenCode-Session = %q, want %q", draft, tc.sessionID, stages[i].name, id, wantID)
				}
			}
		})
	}
}

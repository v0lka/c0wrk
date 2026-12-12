package core

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

type goSessionEmitter struct {
	Emitter
	id string
}

func (e goSessionEmitter) SessionID() string { return e.id }

func TestOpenCodeGoSessionScopes(t *testing.T) {
	const model = "manual-model"
	cfg := &BuilderConfig{
		LLM: BuilderLLMConfig{
			DefaultModel: "custom/" + model,
			ProviderConfigs: map[string]BuilderProviderConfig{
				"custom": {ProviderType: "openai", APIKey: "fixture-key", BaseURL: openCodeGoTestURL, Models: []string{model}},
			},
			Models: map[string]BuilderModelOverride{model: {Protocol: string(llm.ProtocolChatCompletions)}},
		},
		Timeouts: BuilderTimeoutsConfig{LLMRequestTimeout: 5}, ExpandEnvVars: identityExpand,
	}
	var ids []string
	var rejectNext bool
	content := "Session identity fixture"
	transport := openCodeGoTestTransport(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		if req.URL.String() != openCodeGoTestURL+"/chat/completions" {
			t.Errorf("unexpected endpoint: %s", req.URL)
		}
		ids = append(ids, req.Header.Get(openCodeGoSessionHeader))
		if rejectNext {
			rejectNext = false
			return openCodeGoTestResponse(http.StatusInternalServerError, `{"error":{"message":"retry fixture"}}`), nil
		}
		encoded, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		return openCodeGoTestResponse(http.StatusOK, fmt.Sprintf(`{"id":"fixture","model":"manual-model","choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, encoded)), nil
	})
	b, err := NewOrchestratorBuilder(cfg, nil, nil, nil, slog.New(slog.NewTextHandler(t.Output(), nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.proxyClient = &http.Client{Transport: transport}
	b.mu.Unlock()
	if err := b.RebuildRouter(cfg); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	workspace := t.TempDir()
	build := func(id string) *Orchestrator {
		t.Helper()
		orch, err := b.Build(cfg, goSessionEmitter{Emitter: &noopEmitter{}, id: id}, b.logger, workspace, workspace, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(orch.Cleanup)
		return orch
	}
	call := func(orch *Orchestrator) {
		t.Helper()
		if _, err := orch.llm.Call(ctx, llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "test"}}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(from int, count int, want string) string {
		t.Helper()
		if got := len(ids) - from; got < count {
			t.Fatalf("got %d HTTP requests, want at least %d", got, count)
		}
		if want == "" {
			want = ids[from]
		}
		if want == "" || slices.ContainsFunc(ids[from:], func(id string) bool { return id != want }) {
			t.Fatalf("want one non-empty ID, got %q; expected %q", ids[from:], want)
		}
		return want
	}

	const source = "source-dialogue"
	orch := build(source)
	rejectNext = true
	call(orch)
	dialogueID := check(0, 2, "")
	if dialogueID == source {
		t.Fatal("transport leaked the internal session ID")
	}
	from := len(ids)
	content = `{"domain":"general","complexity":1,"reasoning":"fixture"}`
	if _, err := orch.router.Route(ctx, "route fixture", nil, nil, nil); err != nil {
		t.Fatalf("Route: %v", err)
	}
	check(from, 1, dialogueID)
	from = len(ids)
	content = `{"summary":"fixture","suggested_action":"retry"}`
	if _, err := orch.reflector.Reflect(ctx, nil, nil, nil); err != nil {
		t.Fatalf("Reflect: %v", err)
	}
	check(from, 1, dialogueID)
	from = len(ids)
	content = "A summary for this conversation"
	if _, err := orch.manualCompactionDeps().Summarize(ctx, "summarize the history"); err != nil {
		t.Fatal(err)
	}
	check(from, 1, dialogueID)
	from = len(ids)
	call(build(source))
	check(from, 1, dialogueID)
	seen := map[string]bool{dialogueID: true}
	unique := func(id string) {
		t.Helper()
		if seen[id] {
			t.Fatalf("ID reused by an independent scope: %q", id)
		}
		seen[id] = true
	}
	for _, id := range []string{"new-dialogue", "fork-dialogue"} {
		from = len(ids)
		call(build(id))
		unique(check(from, 1, ""))
	}
	for _, reqCtx := range []struct {
		associated bool
		want       string
	}{{true, dialogueID}, {false, ""}, {false, ""}} {
		from = len(ids)
		rejectNext = true
		callCtx := ctx
		if reqCtx.associated {
			callCtx = WithOpenCodeGoSession(ctx, source)
		}
		if _, err := b.GenerateTitle(callCtx, "title fixture", nil); err != nil {
			t.Fatal(err)
		}
		got := check(from, 2, reqCtx.want)
		if !reqCtx.associated {
			unique(got)
		}
	}
}

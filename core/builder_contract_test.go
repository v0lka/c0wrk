package core

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

func TestBuilderContractBreakerInExecutorFactories(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v0/models" {
			// This OpenAI-compatible fixture has no LM Studio native endpoint.
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
	}))
	t.Cleanup(server.Close)
	cfg := &BuilderConfig{LLM: BuilderLLMConfig{
		DefaultModel: "test-model",
		Models:       map[string]BuilderModelOverride{"test-model": {ContextWindow: 32768, OutputLimit: 4096}},
		ProviderConfigs: map[string]BuilderProviderConfig{
			"openai": {ProviderType: "openai", BaseURL: server.URL + "/v1", Models: []string{"test-model"}},
		},
	}, ExpandEnvVars: identityExpand}
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	builder, err := NewOrchestratorBuilder(cfg, nil, nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	orch, err := builder.Build(cfg, &noopEmitter{}, logger, "", "", nil, &agent.NoopHITLHandler{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(orch.Cleanup)

	newCaller := func() *mockLLMCaller {
		var responses []*llm.ChatResponse
		for i := 1; i <= 3; i++ {
			responses = append(responses, &llm.ChatResponse{Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID: fmt.Sprintf("call-%d", i), Name: "update_checklist",
					Input: json.RawMessage(fmt.Sprintf(`{"todo_list":"invalid item %d"}`, i)),
				}},
			}})
		}
		return &mockLLMCaller{responses: append(responses, executorFinishResponse("unexpected fourth turn"))}
	}
	assertAbort := func(t *testing.T, caller *mockLLMCaller, output string, steps []agent.Step) {
		t.Helper()
		if len(caller.calls) != 3 || !strings.Contains(output, "failed its input contract 3 times") {
			t.Fatalf("got %d model calls, output %q; want breaker at the third rejection", len(caller.calls), output)
		}
		if len(steps) != 3 || steps[2].Action.ID != "call-3" || steps[2].ErrorKind != sdktools.ToolErrorInvalidCall {
			t.Fatalf("threshold rejection missing from trajectory: %+v", steps)
		}
	}

	t.Run("main conductor", func(t *testing.T) {
		deps := orch.buildConductorDeps(nil, nil)
		caller := newCaller()
		deps.llm = caller
		descriptors := []sdktools.ToolDescriptor{{Name: "update_checklist", Description: "Update progress", Source: "core"}}
		result, err := RunConductor(WithComplexity(t.Context(), 1), "Track progress", conductor.NewMapBlackboard(), descriptors, deps, "")
		if err != nil {
			t.Fatal(err)
		}
		assertAbort(t, caller, result.Output, result.Steps)
	})

	t.Run("delegated executor", func(t *testing.T) {
		deps := orch.buildConductorDeps(nil, nil)
		caller := newCaller()
		deps.llm = caller
		deps.trackingCaller = nil
		launcher := &conductorLauncher{deps: deps}
		ctx := WithComplexity(t.Context(), 1)
		task, err := launcher.buildSubAgentTask(ctx, tools.DelegationTask{ID: "d1", Summary: "Progress", Task: "Track progress"}, tools.NewDelegationRegistry(), &agent.NoopEvents{})
		if err != nil {
			t.Fatal(err)
		}
		result, err := task.Executor.Run(ctx, task.TaskTools, task.CM)
		if err != nil {
			t.Fatal(err)
		}
		assertAbort(t, caller, result.Output, result.Steps)
	})
}

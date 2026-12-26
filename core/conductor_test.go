package core

import (
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/fl1nt/llm"
)

// TestCompactionStrategyForDomain_CodeNeedsNoProject documents why No Project
// (CHAT) sessions no longer rewrite the routing domain from code to general:
// the code domain maps to sliding_window compaction (the default), which
// assumes nothing about a project workspace or vector index — so code-flavored
// CHAT questions can route honestly. The old rewrite also silently CHANGED
// compaction behavior: general escalates to hierarchical at complexity >= 4.
func TestCompactionStrategyForDomain_CodeNeedsNoProject(t *testing.T) {
	for complexity := 1; complexity <= 5; complexity++ {
		if got := compactionStrategyForDomain("code", complexity); got != "sliding_window" {
			t.Errorf("compactionStrategyForDomain(code, %d) = %q, want sliding_window (no project assumptions)", complexity, got)
		}
	}
	if got := compactionStrategyForDomain("general", 4); got != "hierarchical" {
		t.Errorf("compactionStrategyForDomain(general, 4) = %q, want hierarchical (contrast with code)", got)
	}
	if got := compactionStrategyForDomain("research", 1); got != "summarization" {
		t.Errorf("compactionStrategyForDomain(research, 1) = %q, want summarization", got)
	}
}

// TestConductorGuidance_RequestedAgentsOverrideSimpleBand: a simple task with
// /-mentioned subagents must not get the "no delegate needed" band, which
// contradicts the Requested Subagents MUST-delegate directive (router.md).
func TestConductorGuidance_RequestedAgentsOverrideSimpleBand(t *testing.T) {
	const simpleBand = "No checklist, delegate, or plan needed."
	const mustDelegate = "you MUST delegate the corresponding work to those agents"

	for _, tc := range []struct {
		name            string
		complexity      int
		agentsRequested bool
		wantSimple      bool
	}{
		{"simple without mentions", 1, false, true},
		{"simple with mentions", 1, true, false},
		{"zero complexity with mentions", 0, true, false},
		{"complex without mentions", 2, false, false},
		{"complex with mentions", 3, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := conductorGuidanceForComplexity(tc.complexity, tc.agentsRequested)
			if strings.Contains(got, simpleBand) != tc.wantSimple {
				t.Errorf("simple band present = %v, want %v\n%s", !tc.wantSimple, tc.wantSimple, got)
			}
			if strings.Contains(got, mustDelegate) == tc.wantSimple {
				t.Errorf("MUST-delegate clause present = %v, want %v\n%s", tc.wantSimple, !tc.wantSimple, got)
			}
		})
	}
}

// TestRunConductor_RequestedAgentsSelectFullBand checks the wiring: the
// mentions RunConductor reads from ctx reach the guidance it renders.
func TestRunConductor_RequestedAgentsSelectFullBand(t *testing.T) {
	for _, tc := range []struct {
		name       string
		userAgents []string
		wantSimple bool
	}{
		{"no mentions", nil, true},
		{"mentioned subagent", []string{"opus-worker"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
				LLM:            &mockLLMCaller{responses: []*llm.ChatResponse{executorFinishResponse("done")}},
				ToolExec:       createTestRegistryWithDelegate(t),
				ToolRegistry:   createTestRegistryWithDelegate(t),
				TokenCounter:   llm.NewSimpleTokenCounter(),
				ContextFactory: captureContextFactory(&captured),
				Emitter:        &mockEmitter{},
				CircuitBreaker: defaultCircuitBreakerConfig,
			})
			ctx := WithUserAgents(WithComplexity(WithDomain(t.Context(), "general"), 1), tc.userAgents)
			availableTools := createTestRegistryWithDelegate(t).ListFiltered(nil)
			if _, err := o.runConductor(ctx, "hello", conductor.NewMapBlackboard(), availableTools, t.TempDir(), nil, nil, nil, nil, "", "", false); err != nil {
				t.Fatalf("runConductor: %v", err)
			}
			if got := strings.Contains(captured, "No checklist, delegate, or plan needed."); got != tc.wantSimple {
				t.Errorf("simple band in system prompt = %v, want %v", got, tc.wantSimple)
			}
			if got := strings.Contains(captured, "you MUST delegate the corresponding work to those agents"); got == tc.wantSimple {
				t.Errorf("MUST-delegate clause in system prompt = %v, want %v", got, !tc.wantSimple)
			}
			// The band must switch together with the directive it would contradict.
			if got := strings.Contains(captured, "## Requested Subagents"); got == tc.wantSimple {
				t.Errorf("Requested Subagents section in system prompt = %v, want %v", got, !tc.wantSimple)
			}
		})
	}
}

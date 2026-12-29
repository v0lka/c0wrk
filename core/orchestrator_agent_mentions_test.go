package core

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

// TestResume_ReappliesRequestedSubagents: the subagents the task's latest
// request /-mentioned are persisted, and a resume renders the MUST-delegate
// "## Requested Subagents" directive again instead of leaving the Conductor
// to rediscover them.
func TestResume_ReappliesRequestedSubagents(t *testing.T) {
	for _, tc := range []struct {
		name      string
		persisted []string
		want      bool
	}{
		{name: "mentioned", persisted: []string{"acp-worker"}, want: true},
		{name: "none", persisted: nil, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prompts []string
			caller := &mockLLMCaller{callFn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
				var b strings.Builder
				for _, m := range req.Messages {
					b.WriteString(m.Content)
				}
				prompts = append(prompts, b.String())
				return executorFinishResponse("done"), nil
			}}
			o, _, _, _ := newFunnelOrchestrator(t, caller)
			store := &failingMCPStore{}
			o.SetTaskStore(store)
			bb := newUnitLedgerBB("task", store)
			bb.SetOriginalRequest("work")
			o.persistTaskAgentMentions(context.Background(), bb, tc.persisted)

			if _, err := o.Resume(context.Background(), bb, nil, t.TempDir(), nil, nil, ""); err != nil {
				t.Fatalf("Resume = %v, want nil", err)
			}
			if len(prompts) == 0 {
				t.Fatal("Resume made no LLM call")
			}
			got := strings.Contains(prompts[0], "## Requested Subagents") && strings.Contains(prompts[0], "acp-worker")
			if got != tc.want {
				t.Fatalf("resumed Conductor prompt has the requested-subagents directive = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPersistTaskAgentMentions_ReplacesPerRequest: the set belongs to the
// latest request, so a follow-up that mentions no subagent clears it.
func TestPersistTaskAgentMentions_ReplacesPerRequest(t *testing.T) {
	o, _, _, _ := newFunnelOrchestrator(t, &mockLLMCaller{})
	store := &failingMCPStore{}
	o.SetTaskStore(store)
	bb := newUnitLedgerBB("task", store)
	ctx := context.Background()

	o.persistTaskAgentMentions(ctx, bb, []string{"b", "a"})
	if got := o.loadTaskAgentMentions(ctx, bb); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Fatalf("after first request = %v, want [b a]", got)
	}
	o.persistTaskAgentMentions(ctx, bb, nil)
	if got := o.loadTaskAgentMentions(ctx, bb); len(got) != 0 {
		t.Fatalf("after a request without mentions = %v, want empty", got)
	}

	o.SetTaskStore(nil)
	o.persistTaskAgentMentions(ctx, bb, []string{"x"}) // nonpersistent: no-op
	if got := o.loadTaskAgentMentions(ctx, bb); got != nil {
		t.Fatalf("nonpersistent load = %v, want nil", got)
	}
}

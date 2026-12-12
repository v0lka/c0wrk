package core

import (
	"context"
	"github.com/v0lka/c0wrk/core/reflector"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

// TestCoreReflector_CreatesValidReflector pins the NewCore wiring: the
// constructor returns a *reflector.Reflector usable end-to-end with the c0wrk
// reflection prompt. The conductor.Reflector conformance assertion itself lives
// in core/reflector/reflector.go.
func TestCoreReflector_CreatesValidReflector(t *testing.T) {
	mock := &mockLLMCaller{
		callFn: func(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{
				Message:    llm.Message{Role: "assistant", Content: `{"summary":"ok","suggested_action":"retry"}`},
				StopReason: "end_turn",
			}, nil
		},
	}

	r := reflector.NewCore(mock)
	if r == nil {
		t.Fatal("newCoreReflector returned nil")
	}

	// Verify it works end-to-end with c0wrk prompt
	reflection, err := r.Reflect(context.Background(), nil, nil, nil)
	if err != nil {
		t.Fatalf("Reflect failed: %v", err)
	}
	if reflection == nil {
		t.Fatal("expected non-nil reflection")
	}
	if reflection.SuggestedAction != "retry" {
		t.Errorf("expected suggested_action='retry', got %q", reflection.SuggestedAction)
	}
}

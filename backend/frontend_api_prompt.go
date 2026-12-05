package backend

import (
	"context"
	"errors"
	"strings"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/session"
)

// OptimizePrompt rewrites the user's prompt to be more specific and
// actionable, optionally enriched with vector-index codebase context.
func (f *FrontendAPI) OptimizePrompt(prompt, sessionID string) (*OptimizePromptResponse, error) {
	b := f.builder()
	if b == nil {
		return nil, errors.New("application not initialized")
	}

	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return nil, errors.New("prompt is empty")
	}

	// The embedded model must be resident BEFORE this request's budget starts
	// (ADR-066 D13): a cold load is never charged to the request's own
	// timeout, so the worst case is serviceLLMTimeout + the gate's load wait
	// (derived on the constant itself). No-op for other providers; the
	// frontend keeps a spinner and no client-side timeout aborts it. The gate
	// is advised by the RPC's two service keys: when both pins route their
	// calls away from the local model, nothing is warmed or deferred. See
	// specs/domains/embedded-llm.md.
	if err := f.serviceEmbeddedGateInteractive(f.ctx(),
		config.ServiceModelOptimizeExtract, config.ServiceModelOptimizeRewrite); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(f.ctx(), f.serviceLLMTimeout())
	defer cancel()

	if sessionID != "" && f.app != nil && f.app.Manager() != nil && f.app.Manager().HasSession(sessionID) {
		ctx = session.ContextWithSessionID(ctx, sessionID)
	}
	result, err := b.OptimizePrompt(ctx, trimmed)
	if err != nil {
		return nil, err
	}

	return &OptimizePromptResponse{
		OptimizedPrompt: result.OptimizedPrompt,
		Keywords:        result.Keywords,
		UsedContext:     result.UsedContext,
	}, nil
}

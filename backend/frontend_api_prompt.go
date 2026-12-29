package backend

import (
	"context"
	"errors"
	"strings"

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

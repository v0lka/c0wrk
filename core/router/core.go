package router

import (
	"context"

	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/fl1nt/agent"
)

// NewCore builds the c0wrk production router: the c0wrk routing system
// prompt, the recent-message history window (default 10 when <= 0), and the
// host-injected context-sections callback (AGENTS.md content plus, in
// RESEARCH mode, the research-awareness block and the advisory
// skill-matching hints). The sections callback stays host-side because its
// sources are host context. Semantic tool matching stays off — the
// placeholders resolve empty and the essential-tools narrowing is static:
// specs/domains/orchestration/router.md. Merged from the former
// core/router_adapter.go (ADR-142).
func NewCore(caller agent.LLMCaller, historyWindow int, sections func(ctx context.Context) string) *Router {
	return New(caller, Config{
		SystemPrompt:          prompts.RouterSystem,
		HistoryWindow:         historyWindow,
		AppendContextSections: sections,
	})
}

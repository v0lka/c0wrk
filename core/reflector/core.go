package reflector

import (
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/fl1nt/agent"
)

// NewCore wires the Reflector with the c0wrk reflection system prompt
// (specs/contracts/core-sp4rk.md). Merged from the former
// core/reflector_adapter.go (ADR-142).
func NewCore(caller agent.LLMCaller) *Reflector {
	return New(caller, Config{
		SystemPrompt: prompts.ReflectorSystem,
	})
}

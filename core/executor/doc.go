// Package executor is c0wrk's ReAct engine: the executor
// loop with its step limits, circuit breakers and tool-call watchdog, tool
// result caching and truncation, finish-tool handling, verify-on-edit, LLM
// dump/logging/model-override callers, and context propagation for
// LLM-driven agent sessions (ADR-142).
package executor

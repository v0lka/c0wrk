// Package executor is c0wrk's fork of the sp4rk ReAct engine: the executor
// loop with its step limits, circuit breakers and tool-call watchdog, tool
// result caching and truncation, finish-tool handling, verify-on-edit, LLM
// dump/logging/model-override callers, and context propagation for
// LLM-driven agent sessions (ADR-141).
package executor

package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// --- verifierShellWriteIntent (the deterministic write-intent rule) ---

// shellIntentCase is one (command, want refuse?) row for the write-intent
// rule. The acceptance criteria pin the three headline rows: a file-writing
// echo is refused; go test and git status pass.
type shellIntentCase struct {
	name    string
	tool    string
	command string
	refuse  bool
	detail  []string // substrings the refusal detail must name
}

func TestVerifierShellWriteIntent(t *testing.T) {
	cases := []shellIntentCase{
		// The acceptance criterion's refused row: a redirection write.
		{name: "echo redirection", tool: "bash_exec", command: "echo x > file", refuse: true, detail: []string{"file write"}},
		// Other filesystem mutations, however spelled.
		{name: "sed in place", tool: "bash_exec", command: "sed -i 's/a/b/' file.go", refuse: true},
		{name: "rm", tool: "bash_exec", command: "rm file", refuse: true},
		{name: "cp destination", tool: "bash_exec", command: "cp a b", refuse: true},
		{name: "tee", tool: "bash_exec", command: "tee out.txt", refuse: true},
		{name: "unresolvable write target", tool: "bash_exec", command: "echo x > $Y", refuse: true},
		// Metadata mutations surface as FSMeta beyond the "." cwd probe.
		{name: "mkdir", tool: "bash_exec", command: "mkdir d", refuse: true, detail: []string{"metadata"}},
		{name: "touch", tool: "bash_exec", command: "touch f", refuse: true, detail: []string{"metadata"}},
		{name: "chmod", tool: "bash_exec", command: "chmod +x f", refuse: true, detail: []string{"metadata"}},
		// The acceptance criterion's allowed rows.
		{name: "go test", tool: "bash_exec", command: "go test ./...", refuse: false},
		{name: "git status", tool: "bash_exec", command: "git status", refuse: false},
		// Everyday read-only verification shapes.
		{name: "plain echo", tool: "bash_exec", command: "echo hello", refuse: false},
		{name: "git diff", tool: "bash_exec", command: "git diff", refuse: false},
		{name: "rg search", tool: "bash_exec", command: "rg pattern .", refuse: false},
		// PowerShell writes are caught the same way.
		{name: "posh Set-Content", tool: "posh_exec", command: "Set-Content -Path out.txt -Value x", refuse: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input, err := json.Marshal(map[string]string{"command": tc.command, "working_directory": "/ws"})
			if err != nil {
				t.Fatalf("marshal input: %v", err)
			}
			ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), "/ws")
			detail, refuse := verifierShellWriteIntent(ctx, tc.tool, input)
			if refuse != tc.refuse {
				t.Fatalf("verifierShellWriteIntent(%q) refused=%v (detail %q), want %v", tc.command, refuse, detail, tc.refuse)
			}
			for _, want := range tc.detail {
				if !strings.Contains(detail, want) {
					t.Errorf("refusal detail %q must name %q", detail, want)
				}
			}
		})
	}
}

// TestVerifierShellWriteIntent_RecognizedRunnerPasses pins the runner
// exception: with the session roots in context, a recognized test/build
// driver run (go build — an FSWrite-carrying BUILD runner, the analysis's
// WorkspaceScopedVerification marker) passes the guard; without roots the
// same command is refused — the fail-closed direction of the same rule.
func TestVerifierShellWriteIntent_RecognizedRunnerPasses(t *testing.T) {
	input, err := json.Marshal(map[string]string{"command": "go build ./...", "working_directory": "/ws"})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), "/ws")
	if _, refuse := verifierShellWriteIntent(ctx, "bash_exec", input); refuse {
		t.Fatal("a recognized test/build runner over the session roots must pass the guard")
	}
	if _, refuse := verifierShellWriteIntent(context.Background(), "bash_exec", input); !refuse {
		t.Fatal("the same runner without session roots must be refused (the marker cannot establish the driver run — fail-closed)")
	}
}

// TestVerifierShellWriteIntent_AnalysisErrorFailsClosed pins the fail-closed
// convention: an input the deterministic analysis cannot parse is refused,
// never passed through unexamined.
func TestVerifierShellWriteIntent_AnalysisErrorFailsClosed(t *testing.T) {
	detail, refuse := verifierShellWriteIntent(context.Background(), "bash_exec", json.RawMessage(`{"command": 42}`))
	if !refuse {
		t.Fatal("an analysis failure must refuse the command (fail-closed)")
	}
	if !strings.Contains(detail, "failing closed") {
		t.Errorf("refusal detail %q must name the fail-closed cause", detail)
	}
}

// --- verificationReadonlyToolExec (the wrapper) ---

// newReadonlyGuardStubInner builds a fresh recording inner executor so each
// case can assert whether the call reached it.
func newReadonlyGuardStubInner() *stubCatalogToolExec {
	return &stubCatalogToolExec{}
}

func shellInput(t *testing.T, command string) json.RawMessage {
	t.Helper()
	input, err := json.Marshal(map[string]string{"command": command, "working_directory": "/ws"})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	return input
}

// TestVerificationReadonlyToolExec_RefusesWriteCommand pins the wrapper's
// refusal: a write-intent bash command never reaches the inner executor and
// comes back as an actionable read-only error.
func TestVerificationReadonlyToolExec_RefusesWriteCommand(t *testing.T) {
	inner := newReadonlyGuardStubInner()
	g := &verificationReadonlyToolExec{inner: inner}
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), "/ws")

	res, err := g.Execute(ctx, "bash_exec", shellInput(t, "echo x > file"))
	if err != nil {
		t.Fatalf("guard Execute: %v", err)
	}
	if !res.IsError {
		t.Fatalf("refusal must be an error result, got %+v", res)
	}
	for _, want := range []string{"read-only verification guard", "file write", "never mutate", "bash_exec"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("refusal %q must name %q", res.Content, want)
		}
	}
	if inner.lastCtx != nil {
		t.Error("a refused command must never reach the inner executor")
	}
}

// TestVerificationReadonlyToolExec_PassesSafeCommands pins the positive
// paths: the acceptance criteria's go test / git status, a read-only non-
// shell tool name, and the passthrough helpers.
func TestVerificationReadonlyToolExec_PassesSafeCommands(t *testing.T) {
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), "/ws")
	for _, tc := range []struct {
		name    string
		tool    string
		command string
	}{
		{name: "go test", tool: "bash_exec", command: "go test ./..."},
		{name: "git status", tool: "bash_exec", command: "git status"},
		{name: "read-only non-shell tool", tool: "read_file", command: "irrelevant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := newReadonlyGuardStubInner()
			g := &verificationReadonlyToolExec{inner: inner}
			res, err := g.Execute(ctx, tc.tool, shellInput(t, tc.command))
			if err != nil {
				t.Fatalf("guard Execute: %v", err)
			}
			if res.IsError {
				t.Fatalf("a safe command must pass through, got %+v", res)
			}
			if inner.lastCtx == nil {
				t.Fatal("a safe command must reach the inner executor")
			}
		})
	}
}

// TestVerificationReadonlyToolExec_MetadataPassthrough pins the interface
// passthrough: source/untrusted/cache questions forward to the inner
// executor unchanged.
func TestVerificationReadonlyToolExec_MetadataPassthrough(t *testing.T) {
	inner := newReadonlyGuardStubInner()
	g := &verificationReadonlyToolExec{inner: inner}
	if got := g.GetToolSource("bash_exec"); got != "core" {
		t.Errorf("GetToolSource = %q, want the inner's answer", got)
	}
	if g.IsToolUntrusted("bash_exec") {
		t.Error("IsToolUntrusted must forward the inner's answer")
	}
	if got := g.CacheStrategy(context.Background(), "bash_exec", nil); got != sdktools.CacheModeDefault {
		t.Errorf("CacheStrategy = %v, want the inner's answer", got)
	}
}

// --- defaultGoalVerifier: the guard is wired end-to-end ---

// recordingToolExecSpy is a transparent agent.ToolExecutor that records every
// call the layers ABOVE it dispatched (name, input, result) — placed BELOW
// the verifier's guard stack, it observes exactly what the guard let through
// to the registry.
type recordingToolExecSpy struct {
	inner agent.ToolExecutor
	calls []recordedSpyCall
}

type recordedSpyCall struct {
	name   string
	input  json.RawMessage
	result sdktools.ToolResult
}

func (s *recordingToolExecSpy) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	res, err := s.inner.Execute(ctx, name, input)
	s.calls = append(s.calls, recordedSpyCall{name: name, input: input, result: res})
	return res, err
}

func (s *recordingToolExecSpy) GetToolSource(name string) string { return s.inner.GetToolSource(name) }
func (s *recordingToolExecSpy) IsToolUntrusted(name string) bool {
	return s.inner.IsToolUntrusted(name)
}
func (s *recordingToolExecSpy) CacheStrategy(ctx context.Context, name string, input json.RawMessage) sdktools.CacheMode {
	return s.inner.CacheStrategy(ctx, name, input)
}

// verifierGuardE2ERun runs one defaultGoalVerifier pass whose first turn
// calls the shell tool with the given command, returning the spy BELOW the
// verifier's guard stack (what actually dispatched to the registry) and the
// number of LLM calls the pass made (the loop must continue past the tool
// result — a refusal is a tool observation, not a crash).
func verifierGuardE2ERun(t *testing.T, command string) (spy *recordingToolExecSpy, llmCalls int) {
	t.Helper()
	// The shell tool the mock LLM calls must match the name the mock test
	// registry registers: createTestRegistry's shell mock is the fixed
	// ToolBashExec (the pre-existing suite-wide convention — a mock NAME, not
	// the real platform shell), so the platform-aware activeShellToolName
	// (posh_exec on Windows) would dispatch to a name the registry never
	// registered. The guard under test recognizes BOTH shell names on every
	// platform and the write-intent analysis picks its dialect by name, so
	// the wiring under test is exercised identically on every platform; the
	// platform naming itself is pinned by the shellname tests and the
	// Windows-specific registry suites.
	shellTool := ToolBashExec
	caller := &mockLLMCaller{responses: []*llm.ChatResponse{
		{
			Message: llm.Message{
				Role:      "assistant",
				Content:   "checking",
				ToolCalls: []llm.ToolCall{{ID: "c1", Name: shellTool, Input: shellInput(t, command)}},
			},
			StopReason: "tool_use",
		},
		// Verifier turn 2: the verdict — a pass cannot finish without one
		// (ADR-159's no-verdict finish guard bounces a verdict-less finish), so
		// the declaring executor routes it to the real tool and the pass's
		// closing finish is accepted.
		verifierConfirmDeclaration("v1"),
		executorFinishResponse("done"),
	}}
	spy = &recordingToolExecSpy{inner: createTestRegistry()}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		LLM:            caller,
		ToolExec:       verifierDeclaringExec{ToolExecutor: spy},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", VerifyClause: "y"}
	deps := o.buildConductorDeps(nil, nil)
	if _, err := o.defaultGoalVerifier(context.Background(), gs, nil, "verify it", "", conductor.NewMapBlackboard(), verifierFixtureDescriptors(), deps); err != nil {
		t.Fatalf("defaultGoalVerifier: %v", err)
	}
	return spy, len(caller.calls)
}

// TestDefaultGoalVerifier_ReadonlyGuardRefusesShellWrite is the end-to-end
// acceptance criterion: inside a real verification pass, a bash command with
// write intent never dispatches to the registry (the guard refuses it), and
// the pass continues to a second LLM turn — the refusal is a tool
// observation, not a crash.
func TestDefaultGoalVerifier_ReadonlyGuardRefusesShellWrite(t *testing.T) {
	spy, llmCalls := verifierGuardE2ERun(t, "echo x > file")
	if len(spy.calls) != 0 {
		t.Errorf("a write-intent command must never dispatch below the guard, got %v", spy.calls)
	}
	if llmCalls < 2 {
		t.Errorf("the verifier pass must continue past the refusal (a tool observation), got %d LLM calls", llmCalls)
	}
}

// TestDefaultGoalVerifier_ReadonlyGuardPassesTestRunner is the positive
// counterpart: a test command flows through the guard to the registry's bash
// tool and the run continues normally.
func TestDefaultGoalVerifier_ReadonlyGuardPassesTestRunner(t *testing.T) {
	spy, llmCalls := verifierGuardE2ERun(t, "go test ./...")
	if len(spy.calls) != 1 || spy.calls[0].name != ToolBashExec {
		t.Fatalf("the go test command must dispatch to the registry's bash tool exactly once, got %v", spy.calls)
	}
	if spy.calls[0].result.IsError || !strings.Contains(spy.calls[0].result.Content, "PASSED:Build succeeded") {
		t.Errorf("the registry's bash tool must have executed, got %+v", spy.calls[0].result)
	}
	if llmCalls < 2 {
		t.Errorf("the verifier pass must continue past the tool result, got %d LLM calls", llmCalls)
	}
}

// TestDefaultGoalVerifier_DelegationGrantClampedEndToEnd pins the grant
// clamp on the production path: a re_derivation verifier delegates a task
// with NO tools field (the default full grant), and the subagent's
// ADVERTISED toolset — its actual LLM request — carries no write-group tool:
// Launch saw the verifier's sink, set the verification-delegation mark, and
// resolveTaskTools clamped the default grant to the verification set. The
// registry does register a local_write tool (write_file), so its presence in
// any request would mean the clamp failed.
func TestDefaultGoalVerifier_DelegationGrantClampedEndToEnd(t *testing.T) {
	caller := &mockLLMCaller{responses: []*llm.ChatResponse{
		// Verifier turn 1: delegate del_1 (re_derivation mode grants delegate).
		{
			Message: llm.Message{
				Role:    "assistant",
				Content: "re-deriving",
				ToolCalls: []llm.ToolCall{{ID: "c1", Name: "delegate", Input: json.RawMessage(
					`{"tasks":[{"id":"del_1","summary":"re-run the process","task":"re-run the process read-only"}]}`)}},
			},
			StopReason: "tool_use",
		},
		// Subagent del_1's only LLM call: finish.
		executorFinishResponse("clean"),
		// Verifier turn 2: the verdict (ADR-159 — a pass cannot finish without
		// one), then the accepted finish.
		verifierConfirmDeclaration("v1"),
		executorFinishResponse("done"),
	}}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		LLM:            caller,
		ToolExec:       verifierDeclaringExec{ToolExecutor: createTestRegistryWithDelegate(t)},
		ToolRegistry:   createTestRegistryWithDelegate(t),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the design is sound",
		VerifyClause:     "a fresh re-derivation comes back clean",
		VerificationMode: goal.VerificationModeReDerivation,
	}
	deps := o.buildConductorDeps(nil, nil)
	// A non-zero complexity so the delegation's default step budget lets the
	// subagent run its single finish turn (the production goal-loop context
	// always carries one).
	ctx := WithComplexity(context.Background(), 4)
	if _, err := o.defaultGoalVerifier(ctx, gs, nil, "verify it", "", conductor.NewMapBlackboard(), verifierFixtureDescriptors(), deps); err != nil {
		t.Fatalf("defaultGoalVerifier: %v", err)
	}

	// Exactly one request is the SUBAGENT's (its advertised set is the clamp's
	// observable); scan every request so a regression cannot hide in indexing.
	subagentRequests := 0
	for i, c := range caller.calls {
		names := make(map[string]struct{}, len(c.Tools))
		for _, td := range c.Tools {
			names[td.Name] = struct{}{}
		}
		if _, has := names["write_file"]; has {
			t.Errorf("request %d advertises the write-group tool write_file — the verification delegation grant must be clamped", i)
		}
		// The verifier's own requests advertise delegate; the subagent's does
		// not (resolveTaskTools strips conductor-only names for every
		// subagent) — use that to identify the subagent leg.
		if _, has := names["delegate"]; !has && len(c.Tools) > 0 {
			subagentRequests++
			// The execute-group shell tool kept here is the mock registry's
			// own name (createTestRegistryWithDelegate's fixed ToolBashExec —
			// a mock NAME, not the platform shell), which is exactly what the
			// clamp resolves against.
			if _, has := names[ToolBashExec]; !has {
				t.Errorf("the subagent request must keep the execute-group shell tool (the verification set includes execute), got %v", names)
			}
		}
	}
	if subagentRequests == 0 {
		t.Fatal("no subagent LLM request was observed — the delegation did not run")
	}
}

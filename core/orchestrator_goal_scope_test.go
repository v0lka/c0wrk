package core

// Change-scope tests (step_3): the counting wrapper's mutation trace and
// shell flag (the anti-spin count must stay untouched), the scope
// computation's union and incompleteness flag (git unavailable + shell use),
// the loop-level threading into the verification gate, and the
// forced-escalation mode resolution. The git-half plumbing against a real
// repository lives in core/workspace/turnscope_test.go (core cannot import
// that package).

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// executeTraced runs one call through a counting wrapper over the noop
// executor and returns the wrapper (for counter reads).
func executeTraced(ctx context.Context, t *testing.T, name, input string) *countingToolExec {
	t.Helper()
	counter := &turnUsageCounter{}
	wrapped := &countingToolExec{inner: &noopToolExec{}, counter: counter}
	if _, err := wrapped.Execute(ctx, name, json.RawMessage(input)); err != nil {
		t.Fatalf("Execute(%q) returned error: %v", name, err)
	}
	return wrapped
}

// expectedTracedPath expresses resolveGoalScopePath's contract for a fixture
// path via the platform's own filepath primitives: a platform-absolute input
// stays verbatim; anything else resolves against the workspace. On Windows a
// POSIX-shaped "/abs/…" path is volume-relative — not absolute — so it joins
// the workspace exactly like "rel/out.md" does on every platform; pinning
// the Unix literals verbatim would fail there.
func expectedTracedPath(ws, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(ws, path)
}

// TestCountingToolExec_TracesMutationsAndShellUse pins the wrapper's trace
// half: mutation tools record {tool, path} with relative paths resolved
// against the call's workspace, shell tools set the bash flag, non-mutation
// tools and malformed inputs record nothing — while the anti-spin count
// still counts EVERY Execute call.
func TestCountingToolExec_TracesMutationsAndShellUse(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)

	counter := &turnUsageCounter{}
	wrapped := &countingToolExec{inner: &noopToolExec{}, counter: counter}
	calls := []struct {
		name  string
		input string
	}{
		{"write_file", `{"path":"rel/out.md","content":"x"}`},
		{"edit_file", `{"path":"/abs/file.go","old_string":"a","new_string":"b"}`},
		{"delete_file", `{"path":"/abs/gone.txt"}`},
		{"create_directory", `{"path":"rel/dir"}`},
		{"bash_exec", `{"command":"ls"}`},
		{"posh_exec", `{"command":"ls"}`},
		{"read_file", `{"path":"/abs/other.txt"}`},
		{"write_file", `{not json`},
		{"write_file", `{"content":"no path"}`},
	}
	for _, call := range calls {
		if _, err := wrapped.Execute(ctx, call.name, json.RawMessage(call.input)); err != nil {
			t.Fatalf("Execute(%q) returned error: %v", call.name, err)
		}
	}

	// The anti-spin tally: every call counts, traced or not.
	if got := counter.toolCalls.Load(); got != int64(len(calls)) {
		t.Fatalf("toolCalls = %d, want %d (the anti-spin count must count every Execute call)", got, len(calls))
	}
	if !counter.shellUsed.Load() {
		t.Error("shellUsed = false, want true after bash_exec/posh_exec calls")
	}

	want := []tracedMutation{
		{Tool: "write_file", Path: expectedTracedPath(ws, "rel/out.md")},
		{Tool: "edit_file", Path: expectedTracedPath(ws, "/abs/file.go")},
		{Tool: "delete_file", Path: expectedTracedPath(ws, "/abs/gone.txt")},
		{Tool: "create_directory", Path: expectedTracedPath(ws, "rel/dir")},
	}
	got := counter.mutationTrace()
	if len(got) != len(want) {
		t.Fatalf("mutationTrace() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("mutationTrace()[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestCountingToolExec_TraceWithoutWorkspace pins the no-workspace shape: a
// relative path stays relative (Cleaned), the trace still records the call.
func TestCountingToolExec_TraceWithoutWorkspace(t *testing.T) {
	wrapped := executeTraced(context.Background(), t, "write_file", `{"path":"rel/out.md","content":"x"}`)
	trace := wrapped.counter.mutationTrace()
	if len(trace) != 1 || trace[0].Path != filepath.Clean("rel/out.md") {
		t.Fatalf("mutationTrace() = %v, want one write_file entry with the relative path, Cleaned to the platform's separators", trace)
	}
}

// stubGitScopeProbe is the injected GoalGitScopeProbe stand-in: Snapshot
// returns ok on every call, snapA on the first and snapB after; Changed
// returns the preset list.
type stubGitScopeProbe struct {
	ok      bool
	calls   int
	snapA   GoalGitSnapshot
	snapB   GoalGitSnapshot
	changed []string
}

func (p *stubGitScopeProbe) Snapshot(context.Context, string) (GoalGitSnapshot, bool) {
	p.calls++
	if p.calls == 1 {
		return p.snapA, p.ok
	}
	return p.snapB, p.ok
}

func (p *stubGitScopeProbe) Changed(GoalGitSnapshot, GoalGitSnapshot) []string {
	return p.changed
}

// scopeTestHarness assembles the computeGoalTurnScope inputs: an
// orchestrator with the stub probe, the baseline taken under ctx, and a
// counter carrying one write_file mutation plus (optionally) a shell call.
func scopeTestHarness(ctx context.Context, t *testing.T, probe GoalGitScopeProbe, useBash bool) (goalGitBaseline, *turnUsageCounter) {
	t.Helper()
	o := newGoalTestOrchestrator()
	o.SetGoalGitScopeProbe(probe)
	counter := &turnUsageCounter{}
	wrapped := &countingToolExec{inner: &noopToolExec{}, counter: counter}
	if _, err := wrapped.Execute(ctx, "write_file", json.RawMessage(`{"path":"notes.md","content":"hi"}`)); err != nil {
		t.Fatalf("write_file trace call failed: %v", err)
	}
	if useBash {
		if _, err := wrapped.Execute(ctx, "bash_exec", json.RawMessage(`{"command":"echo hi"}`)); err != nil {
			t.Fatalf("bash_exec trace call failed: %v", err)
		}
	}
	return o.takeGoalGitBaseline(ctx), counter
}

// TestComputeGoalTurnScope_NonGitTraceOnly — the non-git fallback: git
// reports unusable, so the scope is the mutation trace alone, and WITHOUT
// shell use it is complete.
func TestComputeGoalTurnScope_NonGitTraceOnly(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)
	probe := &stubGitScopeProbe{ok: false}
	baseline, counter := scopeTestHarness(ctx, t, probe, false)

	o := newGoalTestOrchestrator()
	o.SetGoalGitScopeProbe(probe)
	scope := o.computeGoalTurnScope(ctx, baseline, counter)

	if scope.GitUsable {
		t.Error("GitUsable = true, want false (probe reported git unusable)")
	}
	if scope.Incomplete {
		t.Error("Incomplete = true, want false (trace-only scope without shell use is complete)")
	}
	if scope.BashUsed {
		t.Error("BashUsed = true, want false")
	}
	want := filepath.Join(ws, "notes.md")
	if len(scope.Paths) != 1 || scope.Paths[0] != want {
		t.Errorf("Paths = %v, want [%s] (the scope is the tool trace)", scope.Paths, want)
	}
	if len(scope.GitPaths) != 0 {
		t.Errorf("GitPaths = %v, want empty", scope.GitPaths)
	}
}

// TestComputeGoalTurnScope_BashPlusNonGitIncomplete — the acceptance
// criterion's escalation flag: bash used while git could not observe the
// workspace leaves the scope incomplete (shell-driven mutations are
// untraceable); with git usable the same bash use stays complete.
func TestComputeGoalTurnScope_BashPlusNonGitIncomplete(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)

	// bash + git unavailable → incomplete.
	probe := &stubGitScopeProbe{ok: false}
	baseline, counter := scopeTestHarness(ctx, t, probe, true)
	o := newGoalTestOrchestrator()
	o.SetGoalGitScopeProbe(probe)
	scope := o.computeGoalTurnScope(ctx, baseline, counter)
	if !scope.BashUsed {
		t.Fatal("BashUsed = false, want true")
	}
	if !scope.Incomplete {
		t.Error("Incomplete = false, want true (shell used while git is unavailable — the forced-escalation flag)")
	}

	// bash + git usable → complete.
	gitPath := filepath.Join(ws, "src", "main.go")
	probeGit := &stubGitScopeProbe{ok: true, changed: []string{gitPath}}
	baselineGit, counterGit := scopeTestHarness(ctx, t, probeGit, true)
	oGit := newGoalTestOrchestrator()
	oGit.SetGoalGitScopeProbe(probeGit)
	scopeGit := oGit.computeGoalTurnScope(ctx, baselineGit, counterGit)
	if !scopeGit.GitUsable {
		t.Fatal("GitUsable = false, want true")
	}
	if scopeGit.Incomplete {
		t.Error("Incomplete = true, want false (git observed the turn; shell use is covered)")
	}
}

// TestComputeGoalTurnScope_UnionDedup — the scope is git ∪ trace, deduped.
func TestComputeGoalTurnScope_UnionDedup(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)
	gitPath := filepath.Join(ws, "git-only.go")
	bothPath := filepath.Join(ws, "notes.md")
	probe := &stubGitScopeProbe{ok: true, changed: []string{gitPath, bothPath}}
	baseline, counter := scopeTestHarness(ctx, t, probe, false)

	o := newGoalTestOrchestrator()
	o.SetGoalGitScopeProbe(probe)
	scope := o.computeGoalTurnScope(ctx, baseline, counter)

	want := []string{gitPath, bothPath}
	if len(scope.Paths) != len(want) {
		t.Fatalf("Paths = %v, want %v", scope.Paths, want)
	}
	for i, p := range want {
		if scope.Paths[i] != p {
			t.Errorf("Paths[%d] = %q, want %q (git paths first, traced paths deduped in)", i, scope.Paths[i], p)
		}
	}
}

// TestRunGoalTurns_ThreadsScopeToVerifier — the loop-level wiring: a turn
// that writes a file and uses the shell in a workspace git cannot observe
// runs under independent verification, and the verifier receives the turn's
// scope via the context with Incomplete set and the traced path in Paths.
func TestRunGoalTurns_ThreadsScopeToVerifier(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)

	o := newVerificationTestOrchestrator()
	o.toolExec = &noopToolExec{}
	o.SetGoalGitScopeProbe(&stubGitScopeProbe{ok: false})
	var captured *goalTurnScope
	o.goalVerifier = func(vctx context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		captured = goalTurnScopeFrom(vctx)
		return &tools.VerificationOutcome{Confirmed: true, Reason: "scope seen"}, nil
	}

	runner := func(tctx context.Context, _ int, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, deps conductorDeps) (int, *conductor.ExecutionResult, error) {
		if _, err := deps.toolExec.Execute(tctx, "write_file", json.RawMessage(`{"path":"notes.md","content":"hi"}`)); err != nil {
			return 0, nil, err
		}
		if _, err := deps.toolExec.Execute(tctx, "bash_exec", json.RawMessage(`{"command":"echo hi"}`)); err != nil {
			return 0, nil, err
		}
		return 2, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "done"}, nil
	}

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", VerificationMode: goal.VerificationModeExecutable}
	bb := conductor.NewMapBlackboard()
	result, _ := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, gs, runner)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (the confirming verifier should terminate the goal)", result.Status, goal.StatusMet)
	}
	if captured == nil {
		t.Fatal("the verifier received no turn scope in its context")
	}
	if !captured.Incomplete || !captured.BashUsed {
		t.Errorf("scope flags = (incomplete=%v, bash=%v), want (true, true): shell used while git cannot observe the workspace", captured.Incomplete, captured.BashUsed)
	}
	if captured.Root != ws {
		t.Errorf("scope.Root = %q, want the workspace root %q", captured.Root, ws)
	}
	want := filepath.Join(ws, "notes.md")
	found := false
	for _, p := range captured.Paths {
		if p == want {
			found = true
		}
	}
	if !found {
		t.Errorf("scope.Paths = %v, want it to contain the traced write path %q", captured.Paths, want)
	}
}

// TestGoalVerificationPassModeForTurn — the pass-mode decision: the FIRST
// adjudication of the chain (an empty rejection journal) and an escalated
// pass (an incomplete or absent scope) resolve to full; a repeat adjudication
// over a complete scope resolves to delta.
func TestGoalVerificationPassModeForTurn(t *testing.T) {
	first := &goal.GoalState{}
	rejected := &goal.GoalState{Rejections: []goal.GoalRejection{{Attempt: 1, Reason: "nope"}}}
	completeCtx := withGoalTurnScope(context.Background(), &goalTurnScope{Incomplete: false})
	incompleteCtx := withGoalTurnScope(context.Background(), &goalTurnScope{Incomplete: true})

	cases := []struct {
		name string
		gs   *goal.GoalState
		ctx  context.Context
		want string
	}{
		{"first adjudication, no scope", first, context.Background(), goal.VerificationPassFull},
		{"first adjudication, complete scope", first, completeCtx, goal.VerificationPassFull},
		{"first adjudication, incomplete scope", first, incompleteCtx, goal.VerificationPassFull},
		{"repeat, complete scope", rejected, completeCtx, goal.VerificationPassDelta},
		{"repeat, no scope", rejected, context.Background(), goal.VerificationPassFull},
		{"repeat, incomplete scope (escalation)", rejected, incompleteCtx, goal.VerificationPassFull},
	}
	for _, tc := range cases {
		if got := goalVerificationPassModeForTurn(tc.ctx, tc.gs); got != tc.want {
			t.Errorf("%s: goalVerificationPassModeForTurn = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestGoalVerificationModeForTurn — the forced-escalation decision: an
// incomplete scope escalates every non-re_derivation mode to re_derivation;
// a complete or absent scope never escalates.
func TestGoalVerificationModeForTurn(t *testing.T) {
	executable := &goal.GoalState{VerificationMode: goal.VerificationModeExecutable}
	reDerivation := &goal.GoalState{VerificationMode: goal.VerificationModeReDerivation}
	empty := &goal.GoalState{}
	incompleteCtx := withGoalTurnScope(context.Background(), &goalTurnScope{Incomplete: true})
	completeCtx := withGoalTurnScope(context.Background(), &goalTurnScope{Incomplete: false})

	cases := []struct {
		name      string
		gs        *goal.GoalState
		ctx       context.Context
		wantMode  string
		wantForcd bool
	}{
		{"no scope", executable, context.Background(), goal.VerificationModeExecutable, false},
		{"complete scope", executable, completeCtx, goal.VerificationModeExecutable, false},
		{"incomplete scope escalates", executable, incompleteCtx, goal.VerificationModeReDerivation, true},
		{"incomplete scope, empty mode", empty, incompleteCtx, goal.VerificationModeReDerivation, true},
		{"already re_derivation", reDerivation, incompleteCtx, goal.VerificationModeReDerivation, false},
	}
	for _, tc := range cases {
		mode, forced := goalVerificationModeForTurn(tc.ctx, tc.gs)
		if mode != tc.wantMode || forced != tc.wantForcd {
			t.Errorf("%s: goalVerificationModeForTurn = (%q, %v), want (%q, %v)", tc.name, mode, forced, tc.wantMode, tc.wantForcd)
		}
	}
}

// scopeCarryRunner simulates one goal-loop turn whose tool calls flow through
// the loop's own counting wrapper (deps.toolExec — the same path production
// turns trace on): each entry names the mutation path to trace before the
// turn's declared outcome. Pause/cancel/finish are the loop's three
// turn-runner outcomes.
func scopeCarryRunner(path string, status conductor.ExecutionStatus) func(context.Context, int, string, conductor.Blackboard, []sdktools.ToolDescriptor, string, []llm.Message, conductorDeps) (int, *conductor.ExecutionResult, error) {
	return func(ctx context.Context, _ int, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, deps conductorDeps) (int, *conductor.ExecutionResult, error) {
		if _, err := deps.toolExec.Execute(ctx, "write_file", json.RawMessage(`{"path":`+strconv.Quote(path)+`,"content":"x"}`)); err != nil {
			return 0, nil, err
		}
		return 1, &conductor.ExecutionResult{Status: status, Output: "done"}, nil
	}
}

// TestRunGoalTurns_ScopeCarriedAcrossMidTurnPause pins the pause/resume
// contract of the change scope: a turn paused mid-flight carries its partial
// scope (here: the pre-pause write path) on the goal state, and the resumed
// continuation's verification gate adjudicates the MERGED scope — pre-pause
// AND post-resume paths — instead of the post-resume half alone. Without the
// carry the gate would weigh a wrongly partial (often empty) scope, and a
// delta pass frames that as a reject signal.
func TestRunGoalTurns_ScopeCarriedAcrossMidTurnPause(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)

	o := newVerificationTestOrchestrator()
	o.toolExec = &noopToolExec{}
	o.SetGoalGitScopeProbe(&stubGitScopeProbe{ok: false})
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", VerificationMode: goal.VerificationModeExecutable}
	bb := conductor.NewMapBlackboard()

	result, paused := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, gs, scopeCarryRunner("pre-pause.md", conductor.ExecutionStatusPaused))
	if !paused || result.Status != goal.StatusActive {
		t.Fatalf("first invocation: paused=%v Status=%q, want paused=true Status=active", paused, result.Status)
	}
	if result.TurnScopeCarry == nil {
		t.Fatal("the mid-turn pause left no turn-scope carry, want one holding the pre-pause segment")
	}
	if len(result.TurnScopeCarry.Paths) != 1 || result.TurnScopeCarry.Paths[0] != filepath.Join(ws, "pre-pause.md") {
		t.Fatalf("carry.Paths = %v, want [pre-pause.md resolved under the workspace]", result.TurnScopeCarry.Paths)
	}

	var captured *goalTurnScope
	o.goalVerifier = func(vctx context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		captured = goalTurnScopeFrom(vctx)
		return &tools.VerificationOutcome{Confirmed: true, Reason: "scope seen"}, nil
	}
	final, _ := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, result, scopeCarryRunner("post-resume.md", conductor.ExecutionStatusSuccess), withResumeContinuation())

	if final.Status != goal.StatusMet {
		t.Fatalf("Status after resume = %q, want met", final.Status)
	}
	if captured == nil {
		t.Fatal("the verifier received no turn scope in its context")
	}
	wantPaths := map[string]bool{
		filepath.Join(ws, "pre-pause.md"):   false,
		filepath.Join(ws, "post-resume.md"): false,
	}
	for _, p := range captured.Paths {
		if _, known := wantPaths[p]; known {
			wantPaths[p] = true
		}
	}
	for p, seen := range wantPaths {
		if !seen {
			t.Errorf("merged scope.Paths = %v, want it to contain the carried pre-pause path %q (and the fresh one)", captured.Paths, p)
		}
	}
	if final.TurnScopeCarry != nil {
		t.Errorf("TurnScopeCarry = %+v after the consumed carry, want nil", final.TurnScopeCarry)
	}
}

// TestRunGoalTurns_ScopeCarriedAcrossVerificationPause pins the verifier-side
// carry: a pause INSIDE the verification pass (after the gate already
// computed the turn's scope) carries that scope, and the re-run adjudication
// on resume merges it with whatever the re-run turn does — the re-run's
// fresh baseline postdates the adjudicated turn's work and would otherwise
// report an empty scope for it.
func TestRunGoalTurns_ScopeCarriedAcrossVerificationPause(t *testing.T) {
	ws := t.TempDir()
	ctx := sdktools.WithWorkspacePathNoProbe(context.Background(), ws)

	o := newVerificationTestOrchestrator()
	o.toolExec = &noopToolExec{}
	o.SetGoalGitScopeProbe(&stubGitScopeProbe{ok: false})
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", VerificationMode: goal.VerificationModeExecutable}
	bb := conductor.NewMapBlackboard()

	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		return nil, agent.ErrPaused
	}
	result, paused := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, gs, scopeCarryRunner("fix.md", conductor.ExecutionStatusSuccess))
	if !paused || result.Status != goal.StatusActive {
		t.Fatalf("first invocation: paused=%v Status=%q, want paused=true Status=active", paused, result.Status)
	}
	if result.TurnScopeCarry == nil {
		t.Fatal("the paused verification left no turn-scope carry, want the gate's already-computed scope")
	}
	if len(result.TurnScopeCarry.Paths) != 1 || result.TurnScopeCarry.Paths[0] != filepath.Join(ws, "fix.md") {
		t.Fatalf("carry.Paths = %v, want [fix.md resolved under the workspace]", result.TurnScopeCarry.Paths)
	}

	var captured *goalTurnScope
	o.goalVerifier = func(vctx context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		captured = goalTurnScopeFrom(vctx)
		return &tools.VerificationOutcome{Confirmed: true, Reason: "scope seen"}, nil
	}
	final, _ := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, result, scopeCarryRunner("recheck.md", conductor.ExecutionStatusSuccess), withResumeContinuation())

	if final.Status != goal.StatusMet {
		t.Fatalf("Status after resume = %q, want met", final.Status)
	}
	if captured == nil {
		t.Fatal("the verifier received no turn scope in its context")
	}
	seenCarried, seenFresh := false, false
	for _, p := range captured.Paths {
		if p == filepath.Join(ws, "fix.md") {
			seenCarried = true
		}
		if p == filepath.Join(ws, "recheck.md") {
			seenFresh = true
		}
	}
	if !seenCarried || !seenFresh {
		t.Errorf("merged scope.Paths = %v, want BOTH the carried adjudicated-turn path and the re-run path", captured.Paths)
	}
	if final.TurnScopeCarry != nil {
		t.Errorf("TurnScopeCarry = %+v after the consumed carry, want nil", final.TurnScopeCarry)
	}
}

// TestMergeGoalTurnScopes pins the merge itself: paths deduplicate (carried
// first, then fresh), the flags OR, and Incomplete is conservative — the
// merged-flags recompute OR the segments' own incompleteness, so an
// incomplete segment keeps the whole merged scope incomplete (its
// shell-driven mutations are invisible to the fresh half: the post-resume
// baseline is taken after them), while two complete halves merge complete.
func TestMergeGoalTurnScopes(t *testing.T) {
	carried := &goalTurnScope{
		Paths:     []string{"/ws/a.go", "/ws/b.go"},
		BashUsed:  true,
		GitUsable: false,
	}
	carried.Incomplete = true
	fresh := &goalTurnScope{
		Paths:     []string{"/ws/b.go", "/ws/c.go"},
		BashUsed:  false,
		GitUsable: true,
	}

	merged := mergeGoalTurnScopes(carried, fresh)
	want := []string{"/ws/a.go", "/ws/b.go", "/ws/c.go"}
	if len(merged.Paths) != len(want) {
		t.Fatalf("merged.Paths = %v, want %v", merged.Paths, want)
	}
	for i, p := range want {
		if merged.Paths[i] != p {
			t.Errorf("merged.Paths[%d] = %q, want %q", i, merged.Paths[i], p)
		}
	}
	if !merged.BashUsed || !merged.GitUsable {
		t.Errorf("merged flags = (bash=%v, git=%v), want (true, true)", merged.BashUsed, merged.GitUsable)
	}
	if !merged.Incomplete {
		t.Error("merged.Incomplete = false, want true (the carried half is incomplete — its shell-driven mutations are invisible to the fresh half's post-resume baseline)")
	}

	incomplete := mergeGoalTurnScopes(carried, &goalTurnScope{Paths: []string{"/ws/d.go"}})
	if !incomplete.Incomplete {
		t.Error("merged.Incomplete = false, want true (the carried half used the shell in a git-unobservable workspace)")
	}

	// The fresh half's own incompleteness survives a git-usable carried half:
	// the fresh segment's shell mutations are invisible to the carried half's
	// pre-pause snapshots too.
	freshIncomplete := mergeGoalTurnScopes(
		&goalTurnScope{Paths: []string{"/ws/a.go"}, GitUsable: true},
		&goalTurnScope{Paths: []string{"/ws/e.go"}, BashUsed: true, Incomplete: true},
	)
	if !freshIncomplete.Incomplete {
		t.Error("merged.Incomplete = false, want true (the fresh half used the shell while git could not observe it)")
	}

	// Two complete halves merge complete.
	complete := mergeGoalTurnScopes(
		&goalTurnScope{Paths: []string{"/ws/a.go"}, BashUsed: true, GitUsable: true},
		&goalTurnScope{Paths: []string{"/ws/c.go"}, GitUsable: true},
	)
	if complete.Incomplete {
		t.Error("merged.Incomplete = true, want false (both halves are complete)")
	}

	if mergeGoalTurnScopes(nil, fresh) != fresh || mergeGoalTurnScopes(carried, nil) != carried {
		t.Error("a nil half must yield the other half verbatim")
	}
}

package core

// Regression tests for review rev_c2b findings [1]-[4] (see
// specs/domains/review.md for the review-mode domain):
//   - [1] repeated failed resumes keep the stored history in the
//     [user:request, failed] shape dropFailedExchangeTail matches;
//   - [2]/[4-goal] a resumed goal task still resolves its image content
//     blocks from the conversation history; the wave's outcome reaches the
//     goal turn only through the SUBSTITUTED pending step (ADR-158 §2), and
//     nothing leaks into HandleResult.Output;
//   - [3]/[4-plan] the substituted execute_plan report lists a step that was
//     already successful before the wave as completed by its EARLIER result —
//     the step is not re-run and no "settled by the system" line exists;
//   - [2-registry] the settled-delegation replay (registry.Register, no spec
//     sink) still resolves dependencies for relaunched paused delegates, and
//     the replayed unit is reported in the pending call's substituted result.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// TestResume_RepeatedFailuresKeepFailedExchangeShape verifies finding [1]:
// every failed resume re-collapses the stored history to exactly one
// [user:request, failed] exchange, so dropFailedExchangeTail (the
// injection-time mirror used by the NEXT resume) keeps matching no matter how
// many times a resume fails. Regression: the failure branch used to append an
// assistant-only note, so from the second failed resume on the tail read
// [user:req, failed1, failed2, …] and never matched.
func TestResume_RepeatedFailuresKeepFailedExchangeShape(t *testing.T) {
	mockLLM := &mockLLMCaller{err: errors.New("conductor LLM unavailable")}
	o := newHistoryTestOrchestrator(mockLLM)

	// Simulate the restored history of a FAILED task: the user message plus
	// the recorded failure note (recordConversationOutcome's failure branch,
	// or the backend's identical reconstruction from the message store).
	o.SetConversationHistory([]llm.Message{
		{Role: "user", Content: "long running task"},
		{Role: "assistant", Content: HistoryNoteFailed("first attempt failed")},
	})
	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("long running task")

	for attempt := 1; attempt <= 3; attempt++ {
		if _, err := o.Resume(context.Background(), bb, nil, "", nil, nil, ""); err == nil {
			t.Fatalf("failed resume %d: expected an error", attempt)
		}
		history := o.ConversationHistory()
		if len(history) != 2 {
			t.Fatalf("after failed resume %d: history has %d messages, want exactly 2 ([user, failed]): %+v", attempt, len(history), history)
		}
		if history[0].Role != "user" || history[0].Content != "long running task" {
			t.Fatalf("after failed resume %d: history[0] = %+v, want the original user request", attempt, history[0])
		}
		if history[1].Role != "assistant" || !strings.HasPrefix(history[1].Content, historyNoteFailedPrefix) {
			t.Fatalf("after failed resume %d: history[1] = %+v, want a failure note", attempt, history[1])
		}
	}

	// The next resume's injection-time mirror must match the tail exactly:
	// the failed exchange is dropped so the model never sees the same
	// request twice with stale failure markers in between.
	if dropped := dropFailedExchangeTail(o.ConversationHistory(), "long running task"); len(dropped) != 0 {
		t.Fatalf("dropFailedExchangeTail left %d messages, want the failed exchange dropped: %+v", len(dropped), dropped)
	}
}

// TestResume_FailedResumeAfterPauseKeepsLoneUserAnchored verifies the
// companion edge of finding [1]: when the restored history carries only the
// user message (a paused or crash-interrupted task whose outcome was never
// recorded), a failed resume records [user:request, failed] without
// duplicating the user message.
func TestResume_FailedResumeAfterPauseKeepsLoneUserAnchored(t *testing.T) {
	mockLLM := &mockLLMCaller{err: errors.New("conductor LLM unavailable")}
	o := newHistoryTestOrchestrator(mockLLM)

	o.SetConversationHistory([]llm.Message{
		{Role: "user", Content: "paused task"},
	})
	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("paused task")

	if _, err := o.Resume(context.Background(), bb, nil, "", nil, nil, ""); err == nil {
		t.Fatal("expected the resumed task to fail")
	}

	history := o.ConversationHistory()
	if len(history) != 2 {
		t.Fatalf("history has %d messages, want exactly 2 ([user, failed]): %+v", len(history), history)
	}
	if history[0].Role != "user" || history[0].Content != "paused task" {
		t.Fatalf("history[0] = %+v, want the original user request (not duplicated)", history[0])
	}
	if history[1].Role != "assistant" || !strings.HasPrefix(history[1].Content, historyNoteFailedPrefix) {
		t.Fatalf("history[1] = %+v, want a failure note", history[1])
	}
	if dropped := dropFailedExchangeTail(history, "paused task"); len(dropped) != 0 {
		t.Fatalf("dropFailedExchangeTail left %d messages, want the failed exchange dropped", len(dropped))
	}
}

// goalTurnVisionRecorder is a goal-turn runner stand-in that records each
// turn's message and content blocks, then pauses the goal loop — so
// resumeGoalLoop's output falls back to the original request (no verdict
// reason exists), exactly the path that must not leak the wave summary.
type goalTurnVisionRecorder struct {
	mu       sync.Mutex
	messages []string
	blocks   [][]llm.ContentBlock
	seeds    [][]agent.Step
}

func (r *goalTurnVisionRecorder) run(
	_ context.Context,
	_ int,
	message string,
	_ conductor.Blackboard,
	_ []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	deps conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	r.mu.Lock()
	r.messages = append(r.messages, message)
	r.blocks = append(r.blocks, deps.contentBlocks)
	r.seeds = append(r.seeds, deps.resumeSteps)
	r.mu.Unlock()
	return 0, &conductor.ExecutionResult{Status: conductor.ExecutionStatusPaused}, nil
}

func (r *goalTurnVisionRecorder) snapshot() (messages []string, blocks [][]llm.ContentBlock) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...), append([][]llm.ContentBlock(nil), r.blocks...)
}

func (r *goalTurnVisionRecorder) seeded() [][]agent.Step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]agent.Step(nil), r.seeds...)
}

// TestResumeWave_GoalLoopVisionBlocksWithSubstitutedStep verifies finding [4]
// (goal-loop half): a vision-bearing goal task that pauses with a paused
// delegate resumes through the wave — whose outcome is substituted into the
// checkpoint's pending delegate step (ADR-158 §2) — and the resumed goal
// turns still receive the image content blocks from the conversation history
// (the bare original request as the message), with nothing leaking into
// HandleResult.Output.
func TestResumeWave_GoalLoopVisionBlocksWithSubstitutedStep(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave (before the goal loop's first turn): del_1 finishes.
		{respond: executorFinishResponse("del_1 done")},
	}}

	emitter := &launchRecorder{}
	o := newWaveOrchestrator(t, caller, emitter, nil)
	recStore := &specRecordingStore{}
	o.SetTaskStore(recStore)
	recorder := &goalTurnVisionRecorder{}
	o.goalTurnRunner = recorder.run

	bb := newDelegSpecBB("task-goal-vision", recStore)
	bb.SetOriginalRequest("reach the goal")
	// A paused delegate checkpoint + its persisted spec: the wave settles it
	// and the outcome is substituted into the pending delegate step the
	// checkpoint carries (the image lookup must still resolve against the
	// ORIGINAL request, never the substituted observation).
	bb.SetStepResult("del_1", "", agent.ErrPaused, nil)
	bb.specs = []coretools.DelegationSpec{{
		Task: coretools.DelegationTask{ID: "del_1", Summary: "s", Task: "do work"},
	}}
	resumeSteps := []agent.Step{{
		Thought: "delegating",
		Action:  llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_1","summary":"s","task":"do work"}]}`)},
		Pending: true,
	}}

	// The restored history carries the ORIGINAL request with image content
	// blocks (what convertChatMessagesToLLM rebuilds for a vision task).
	o.SetConversationHistory([]llm.Message{{
		Role:    "user",
		Content: "reach the goal",
		ContentBlocks: []llm.ContentBlock{
			{Type: "text", Text: "reach the goal"},
			{Type: "image", ImageB64: "aGVsbG8=", MediaType: "image/png"},
		},
	}})

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "reach the goal"}
	plansDir := t.TempDir()
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)

	res, err := o.Resume(ctx, bb, nil, plansDir, resumeSteps, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res == nil {
		t.Fatal("Resume returned a nil result")
	}

	msgs, blocks := recorder.snapshot()
	if len(msgs) != 1 {
		t.Fatalf("goal turns run = %d, want 1", len(msgs))
	}
	// The turn message is the bare original request (attachment-augmented only).
	if !strings.Contains(msgs[0], "reach the goal") {
		t.Errorf("goal turn message lacks the original request: %q", msgs[0])
	}
	assertNoPauseText(t, "goal turn message", msgs[0])
	// …and the image lookup must still resolve against the ORIGINAL request
	// (the history's user message never carries the task message).
	if len(blocks) != 1 || len(blocks[0]) == 0 {
		t.Fatalf("resumed goal turn received no content blocks — the image lookup missed (blocks=%v)", blocks)
	}
	hasImage := false
	for _, blk := range blocks[0] {
		if blk.Type == "image" {
			hasImage = true
		}
	}
	if !hasImage {
		t.Errorf("resumed goal turn content blocks carry no image block: %+v", blocks[0])
	}

	// The paused goal (no verdict reason) falls back to the clean original
	// request — nothing about the wave may leak into the task output.
	if res.Output != "reach the goal" {
		t.Errorf("Resume output = %q, want the original request", res.Output)
	}
	assertNoPauseText(t, "Resume output", res.Output)

	// The goal turn's seed carries the checkpoint with the pending delegate
	// step SUBSTITUTED: the settled del_1 outcome, marker cleared.
	seeds := recorder.seeded()
	if len(seeds) != 1 || len(seeds[0]) != 1 {
		t.Fatalf("goal turn seeds = %d (first of %d steps), want 1 turn seeded with the 1-step checkpoint", len(seeds), len(seeds[0]))
	}
	step := seeds[0][0]
	if step.Pending {
		t.Errorf("the seeded delegate step still carries the pending marker: %+v", step)
	}
	for _, want := range []string{"### del_1", "Status: completed", "del_1 done"} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("the seeded delegate observation lacks %q:\n%s", want, step.Observation)
		}
	}
	assertNoPauseText(t, "goal turn seeded delegate observation", step.Observation)
}

// TestResumeWave_SubstitutionReportsPreWaveSuccessfulStepsByEarlierResult
// verifies finding [3] under the substitution protocol: a plan step that was
// already successful BEFORE the wave is skipped by the plan DAG engine (never
// re-run — the script has no LLM call for it) and the pending execute_plan
// step's substituted report lists it as completed BY ITS EARLIER RESULT. The
// task message stays the bare request: no "settled by the system" line exists
// any more.
func TestResumeWave_SubstitutionReportsPreWaveSuccessfulStepsByEarlierResult(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: s2 runs (s1 is skipped — already successful).
		{respond: executorFinishResponse("s2 done")},
		// The resumed conductor's ONLY LLM call: finish.
		{respond: executorFinishResponse("all done")},
	}}

	emitter := &launchRecorder{}
	rec := &cmRecorder{}
	o := newWaveOrchestrator(t, caller, emitter, rec)
	recStore := &specRecordingStore{}
	o.SetTaskStore(recStore)

	bb := newDelegSpecBB("task-wave-skip-summary", recStore)
	bb.SetOriginalRequest("build the widget")
	bb.SetPlan(&conductor.Plan{Steps: []conductor.PlanStep{
		{ID: "s1", Summary: "Do the groundwork", Description: "What: groundwork\nHow: tools\nWhere: repo\nAcceptance Criteria: done"},
		{ID: "s2", Summary: "Wrap up", Description: "What: wrap\nHow: tools\nWhere: repo\nAcceptance Criteria: done", DependsOn: []string{"s1"}},
	}})
	// s1 succeeded in an earlier run; s2 never ran. The checkpoint ends with
	// the interrupted execute_plan call as a pending step.
	bb.SetStepResult("s1", "s1 done", nil, nil)
	resumeSteps := []agent.Step{{
		Thought: "running the plan",
		Action:  llm.ToolCall{ID: "c1", Name: "execute_plan", Input: json.RawMessage(`{}`)},
		Pending: true,
	}}

	plansDir := t.TempDir()
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 2)

	res, err := o.Resume(ctx, bb, nil, plansDir, resumeSteps, nil, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}

	// The wave ran s2 to completion; s1 kept its earlier result.
	for _, step := range []struct{ id, want string }{{"s1", "s1 done"}, {"s2", "s2 done"}} {
		sr, ok := bb.GetStepResult(step.id)
		if !ok || sr.Error != nil || sr.FullOutput != step.want {
			t.Fatalf("%s after resume = %+v (ok=%v), want successful %q", step.id, sr, ok, step.want)
		}
	}

	// The conductor's task message is the bare request; the substituted
	// execute_plan step reports BOTH steps completed — s1 by its earlier
	// result (the arm skipped it: no LLM call was served for it), s2 by the
	// wave's run.
	cms := rec.snapshot()
	if len(cms) == 0 {
		t.Fatal("no context managers recorded")
	}
	conductorCM := cms[len(cms)-1]
	if task := conductorCM.taskDefinition; task != "build the widget" {
		t.Errorf("conductor task message = %q, want the bare original request", task)
	}
	assertNoPauseText(t, "conductor task message", conductorCM.taskDefinition)
	step := seededStep(t, conductorCM, "execute_plan")
	if step.Pending {
		t.Errorf("substituted execute_plan step still carries the pending marker: %+v", step)
	}
	for _, want := range []string{
		"Plan execution completed — 2 step(s) succeeded.",
		"[s1] Do the groundwork — completed", "s1 done",
		"[s2] Wrap up — completed", "s2 done",
	} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("substituted execute_plan observation lacks %q:\n%s", want, step.Observation)
		}
	}
	assertNoPauseText(t, "substituted execute_plan observation", step.Observation)

	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

// TestResumeWave_SettledReplayResolvesDependencies verifies finding [2]
// (registry): the settled-delegation replay — which registers settled specs
// via registry.Register (no spec sink) and immediately completes them — still
// feeds dependency resolution, so a relaunched paused delegate whose
// dependency settled in the prior run launches instead of failing with
// "dependencies could not be satisfied". Settled delegations are never
// relaunched, and the pending call's substituted result reports each by its
// own outcome (the replayed child by its earlier result, the relaunched
// parent by the wave's).
func TestResumeWave_SettledReplayResolvesDependencies(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: the relaunched del_parent finishes (its dependency del_child
		// was settled in the prior run and replayed into the registry).
		{respond: executorFinishResponse("parent done")},
		// The resumed conductor's ONLY LLM call: finish.
		{respond: executorFinishResponse("all done")},
	}}

	emitter := &launchRecorder{}
	rec := &cmRecorder{}
	o := newWaveOrchestrator(t, caller, emitter, rec)
	recStore := &specRecordingStore{}
	o.SetTaskStore(recStore)

	bb := newDelegSpecBB("task-wave-settled", recStore)
	bb.SetOriginalRequest("delegate the work")
	// del_child settled (completed) in the prior run; del_parent paused with
	// a dependency on it.
	bb.SetStepResult("del_child", "child done", nil, nil)
	bb.SetStepResult("del_parent", "", agent.ErrPaused, nil)
	bb.specs = []coretools.DelegationSpec{
		{Task: coretools.DelegationTask{ID: "del_child", Summary: "child work", Task: "do child work"}},
		{Task: coretools.DelegationTask{ID: "del_parent", Summary: "parent work", Task: "do parent work", DependsOn: []string{"del_child"}}},
	}
	// The checkpoint's pending delegate call named both units.
	resumeSteps := []agent.Step{{
		Thought: "delegating",
		Action: llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(
			`{"tasks":[{"id":"del_child","summary":"child work","task":"do child work"},{"id":"del_parent","summary":"parent work","task":"do parent work","depends_on":["del_child"]}]}`)},
		Pending: true,
	}}

	plansDir := t.TempDir()
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)

	res, err := o.Resume(ctx, bb, nil, plansDir, resumeSteps, nil, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}

	// The parent launched and completed — the replayed settled child
	// satisfied its dependency.
	sr, ok := bb.GetStepResult("del_parent")
	if !ok || sr.Error != nil || sr.FullOutput != "parent done" {
		t.Fatalf("del_parent after resume = %+v (ok=%v), want completed with output (dependency resolved via the settled replay)", sr, ok)
	}
	if n := emitter.launchCount("del_parent"); n != 1 {
		t.Errorf("SubAgentLaunch for del_parent = %d, want 1 (the wave relaunch)", n)
	}
	if n := emitter.launchCount("del_child"); n != 0 {
		t.Errorf("SubAgentLaunch for del_child = %d, want 0 (settled delegations are never relaunched)", n)
	}

	// The substituted delegate result reports both units by their own
	// outcome — the replayed child by its earlier result, the relaunched
	// parent by the wave's — in call order, exactly a live call's shape; the
	// task message stays the bare request.
	cms := rec.snapshot()
	if len(cms) == 0 {
		t.Fatal("no context managers recorded")
	}
	conductorCM := cms[len(cms)-1]
	if task := conductorCM.taskDefinition; task != "delegate the work" {
		t.Errorf("conductor task message = %q, want the bare original request", task)
	}
	assertNoPauseText(t, "conductor task message", conductorCM.taskDefinition)
	step := seededStep(t, conductorCM, "delegate")
	if step.Pending {
		t.Errorf("substituted delegate step still carries the pending marker: %+v", step)
	}
	obs := step.Observation
	for _, want := range []string{"### del_child", "child done", "### del_parent", "parent done"} {
		if !strings.Contains(obs, want) {
			t.Errorf("substituted delegate observation lacks %q:\n%s", want, obs)
		}
	}
	if strings.Count(obs, "Status: completed") != 2 {
		t.Errorf("substituted delegate observation must report exactly two completed units:\n%s", obs)
	}
	if strings.Index(obs, "### del_child") > strings.Index(obs, "### del_parent") {
		t.Errorf("substituted delegate observation is not in call order:\n%s", obs)
	}
	assertNoPauseText(t, "substituted delegate observation", obs)

	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

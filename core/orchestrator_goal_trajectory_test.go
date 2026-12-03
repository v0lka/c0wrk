package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
	sdkagent "github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/sp4rk/orchestration"
)

// ----------------------------------------------------------------------------
// runGoalTurns accumulated-trajectory tests (step_2)
//
// The iterations of one goal run share ONE GROWING context window: the entry
// snapshot (prior session dialogue) plus the goal run's accumulated
// trajectory (every finished iteration's final answer, every verifier verdict
// message, and a step-limited iteration's partial progress). These tests
// capture the conversation history each mock iteration receives (the
// deps.conversationHistory the Conductor would thread into the LLM request)
// and assert on its CONTENT.
// ----------------------------------------------------------------------------

// historyRecordingRunner wraps a turn-runner function, recording the deps
// each turn received (the conversation-history slice IS what
// buildConductorDeps threads into ConductorConfig.ConversationHistory — the
// LLM request's prior dialogue).
type historyRecordingRunner struct {
	inner     func(ctx context.Context, turn int, message string, bb orchestration.Blackboard, availableTools []sdktools.ToolDescriptor, plansDir string, conversationHistory []llm.Message, deps conductorDeps) (toolCallCount int, result *orchestration.ExecutionResult, err error)
	histories [][]llm.Message
}

func (r *historyRecordingRunner) run(
	ctx context.Context,
	turn int,
	message string,
	bb orchestration.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	conversationHistory []llm.Message,
	deps conductorDeps,
) (int, *orchestration.ExecutionResult, error) {
	r.histories = append(r.histories, deps.conversationHistory)
	return r.inner(ctx, turn, message, bb, availableTools, plansDir, conversationHistory, deps)
}

// historyText concatenates a history slice for content assertions.
func historyText(hist []llm.Message) string {
	var b strings.Builder
	for _, m := range hist {
		b.WriteString(m.Role)
		b.WriteString(":")
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// TestRunGoalTurns_SecondIterationSeesFirstAnswerAndVerdict verifies the
// headline criterion: the second iteration's context contains the FIRST
// iteration's final answer (its finish report) AND the verifier's verdict
// message — the feedback that directs the retry.
func TestRunGoalTurns_SecondIterationSeesFirstAnswerAndVerdict(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{
				Confirmed:  false,
				Reason:     "tests still fail",
				Evidence:   []goal.GoalEvidence{{Type: goal.EvidenceTypeCommand, Ref: "go test ./...", Summary: "2 failing"}},
				DeclaredAt: time.Now(),
			}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"first final report", "second final report"},
		turnCalls:    []int{3, 3},
	}
	runner := &historyRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := orchestration.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met (second claim confirmed)", result.Status)
	}
	if len(runner.histories) != 2 {
		t.Fatalf("iterations run = %d, want 2", len(runner.histories))
	}

	// Iteration 1 sees the bare entry snapshot (nothing accumulated yet).
	if got := historyText(runner.histories[0]); got != "" {
		t.Errorf("iteration 1 history = %q, want empty (nothing accumulated yet)", got)
	}

	// Iteration 2 sees iteration 1's final answer AND the verdict message, in
	// order (answer, then verdict feedback), as a user message (the
	// review-loop feedback pattern).
	second := historyText(runner.histories[1])
	if !strings.Contains(second, "first final report") {
		t.Errorf("iteration 2 history missing iteration 1's final answer: %q", second)
	}
	if !strings.Contains(second, "rejected attempt 1") {
		t.Errorf("iteration 2 history missing the verdict message: %q", second)
	}
	if !strings.Contains(second, "tests still fail") {
		t.Errorf("iteration 2 history missing the verifier's reason: %q", second)
	}
	if !strings.Contains(second, "go test ./...") {
		t.Errorf("iteration 2 history missing the evidence reference: %q", second)
	}
	roles := make([]string, 0, len(runner.histories[1]))
	for _, m := range runner.histories[1] {
		roles = append(roles, m.Role)
	}
	if strings.Join(roles, ",") != "assistant,user" {
		t.Errorf("iteration 2 history roles = %v, want [assistant user] (answer, verdict)", roles)
	}
}

// TestRunGoalTurns_StepLimitIterationContinuesAccumulatedContext verifies the
// amnesia is eliminated for step-limited iterations: after a finish+reject
// (iteration 1), a step-limited WORKING iteration (2) continues the
// accumulated context, contributes its own partial progress, and the next
// finished iteration (3) sees everything accumulated so far.
func TestRunGoalTurns_StepLimitIterationContinuesAccumulatedContext(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "not done yet", DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "done", DeclaredAt: time.Now()}, nil
	}

	mock := &mockGoalTurnRunner{
		// Turn 1 finishes (rejected); turn 2 step-limits with real work; turn
		// 3 finishes (confirmed).
		turnFinishes: []string{"first report", "", "third report"},
		turnCalls:    []int{3, 4, 2},
	}
	runner := &historyRecordingRunner{inner: mock.run}
	// Give turn 2 a partial output by making its (absent) finish entry carry
	// output through the mock's default — the mock returns a bare result for
	// non-finish turns, so drive the partial through execResult instead:
	// override via onTurn is not possible; the loop reads execResultOutput of
	// the bare result (""), so the partial-progress path is exercised in
	// TestRunGoalTurns_StepLimitPartialOutputAccumulates below with a custom
	// runner.
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := orchestration.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if len(runner.histories) != 3 {
		t.Fatalf("iterations run = %d, want 3", len(runner.histories))
	}

	// Iteration 2 (the step-limited one) RECEIVES the accumulated context —
	// the amnesia (every iteration re-seeing the bare entry snapshot) is gone.
	second := historyText(runner.histories[1])
	if !strings.Contains(second, "first report") {
		t.Errorf("step-limited iteration missing the prior answer: %q", second)
	}
	if !strings.Contains(second, "rejected attempt 1") {
		t.Errorf("step-limited iteration missing the verdict message: %q", second)
	}

	// Iteration 3 sees the same accumulation (the step-limited iteration did
	// not reset it).
	third := historyText(runner.histories[2])
	if !strings.Contains(third, "first report") || !strings.Contains(third, "rejected attempt 1") {
		t.Errorf("iteration 3 lost the accumulated context: %q", third)
	}
}

// TestRunGoalTurns_StepLimitPartialOutputAccumulates verifies a step-limited
// iteration's own partial progress lands in the growing context window: two
// consecutive step-limited WORKING iterations are not amnesiac about each
// other.
func TestRunGoalTurns_StepLimitPartialOutputAccumulates(t *testing.T) {
	o := newVerificationTestOrchestrator()
	o.goalVerifier = confirmingVerifierFn

	// Custom runner: two working step-limited turns each carrying a partial
	// output, then a finish.
	runner := &historyRecordingRunner{inner: func(_ context.Context, n int, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, _ conductorDeps) (int, *orchestration.ExecutionResult, error) {
		if n < 3 {
			return 2, &orchestration.ExecutionResult{Status: orchestration.ExecutionStatusPartial, Output: "partial " + string(rune('A'+n))}, nil
		}
		return 2, &orchestration.ExecutionResult{Status: orchestration.ExecutionStatusSuccess, Output: "done"}, nil
	}}

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := orchestration.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if len(runner.histories) != 3 {
		t.Fatalf("iterations run = %d, want 3", len(runner.histories))
	}
	second := historyText(runner.histories[1])
	if !strings.Contains(second, "partial B") {
		t.Errorf("iteration 2 missing iteration 1's partial progress: %q", second)
	}
	if !strings.Contains(second, "step limit") {
		t.Errorf("iteration 2's accumulated entry should be marked as partial progress: %q", second)
	}
}

// TestRunGoalTurns_ResumeRestoresTrajectoryAndJournal verifies the resume
// contract: a goal state restored from persistence (carrying the accumulated
// trajectory and the rejection journal) seeds the FIRST resumed iteration
// with that context, and the journal drives both the anti-spin rule and the
// progress line counts.
func TestRunGoalTurns_ResumeRestoresTrajectoryAndJournal(t *testing.T) {
	// Round-trip a goal state through JSON the way PersistGoalState and
	// LoadGoalState do — proving the journal and the trajectory survive the
	// persistence boundary.
	original := &goal.GoalState{
		Status:     goal.StatusActive,
		Condition:  "ship it",
		TurnCount:  2,
		Rejections: []goal.GoalRejection{{Attempt: 2, Reason: "rejected before the pause"}},
		Conversation: []llm.Message{
			{Role: "assistant", Content: "answer one"},
			{Role: "user", Content: "The independent verifier rejected attempt 2: rejected before the pause."},
		},
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal goal state: %v", err)
	}
	restored := &goal.GoalState{}
	if err := json.Unmarshal(raw, restored); err != nil {
		t.Fatalf("unmarshal goal state: %v", err)
	}
	if len(restored.Rejections) != 1 || restored.Rejections[0].Attempt != 2 {
		t.Fatalf("journal did not survive the round-trip: %+v", restored.Rejections)
	}
	if len(restored.Conversation) != 2 || restored.Conversation[1].Content == "" {
		t.Fatalf("trajectory did not survive the round-trip: %+v", restored.Conversation)
	}

	// A FINISH with zero working tool calls right after the restored rejection
	// (attempt == TurnCount: the resume entry continues the interrupted turn
	// without re-charging it) is still a spin — the journal drives the
	// anti-spin rule across the persistence boundary.
	o := newVerificationTestOrchestrator()
	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"resubmitted without work"},
		turnCalls:    []int{0},
	}
	runner := &historyRecordingRunner{inner: mock.run}
	bb := orchestration.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, restored, runner.run)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want blocked_idle (journal drives the anti-spin rule across a resume)", result.Status)
	}
	if len(runner.histories) != 1 {
		t.Fatalf("iterations run = %d, want 1", len(runner.histories))
	}
	// The first resumed iteration SAW the restored trajectory.
	first := historyText(runner.histories[0])
	if !strings.Contains(first, "answer one") || !strings.Contains(first, "rejected attempt 2") {
		t.Errorf("resumed iteration missing the restored trajectory: %q", first)
	}
}

// TestRunGoalTurns_JournalDrivesProgressLine verifies the rejection count
// rendered into the executor prompt ("rejected K") grows with the journal and
// survives a resume: with one journaled rejection the line reads "rejected 1".
func TestRunGoalTurns_JournalDrivesProgressLine(t *testing.T) {
	gs := &goal.GoalState{
		Condition: "ship it",
		TurnCount: 2,
		Rejections: []goal.GoalRejection{
			{Attempt: 1, Reason: "first"},
			{Attempt: 2, Reason: "second"},
		},
	}
	got := renderGoalModeProgress(gs)
	if !strings.Contains(got, "rejected 2") {
		t.Errorf("progress line = %q, want the journal length (2) rendered", got)
	}
}

// goalVerdictCaptureEmitter records GoalVerdict emissions.
type goalVerdictCaptureEmitter struct {
	mockEmitter
	verdicts []map[string]any
}

func (m *goalVerdictCaptureEmitter) GoalVerdict(data map[string]any) {
	m.verdicts = append(m.verdicts, data)
}

// goalStatusCaptureEmitter records GoalStatus AND GoalVerdict emissions — the
// blocked-branch tests assert both the goal_status snapshot's verification
// marker and the goal_verdict payload.
type goalStatusCaptureEmitter struct {
	mockEmitter
	statuses []map[string]any
	verdicts []map[string]any
}

func (m *goalStatusCaptureEmitter) GoalStatus(data map[string]any) {
	m.statuses = append(m.statuses, data)
}

func (m *goalStatusCaptureEmitter) GoalVerdict(data map[string]any) {
	m.verdicts = append(m.verdicts, data)
}

// TestRunGoalTurns_BlockedVerdictHaltsResumableWithMessage pins the blocked
// mapping: a verifier verdict of Blocked (unachievable as formulated) HALTS
// the loop as resumable-blocked (blocked_idle — not terminal, the user can
// resume after addressing the blocker) with the verdict message — appended to
// the accumulated trajectory, emitted as goal_verdict (verdict "blocked"), and
// reflected in the goal_status marker + LastVerdict. The blocked verdict is
// NOT journaled as a rejection (the journal counts rejected "met" claims).
func TestRunGoalTurns_BlockedVerdictHaltsResumableWithMessage(t *testing.T) {
	emitter := &goalStatusCaptureEmitter{}
	o := newVerificationTestOrchestrator()
	o.emitter = emitter
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		return &tools.VerificationOutcome{
			Blocked:    true,
			Reason:     "the condition requires deploying to an external cluster the workspace cannot reach",
			Evidence:   []goal.GoalEvidence{{Type: goal.EvidenceTypeQualitative, Ref: "deploy step", Summary: "no credentials exist in the workspace"}},
			DeclaredAt: time.Now(),
		}, nil
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"final report claiming the deploy happened"},
		turnCalls:    []int{3},
	}
	runner := &historyRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "deploy to prod"}
	bb := orchestration.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	// Resumable-blocked completion: blocked_idle is not terminal.
	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want blocked_idle (resumable-blocked)", result.Status)
	}
	if result.Status.IsTerminal() {
		t.Fatalf("blocked completion must be resumable, not terminal")
	}
	if mock.calls != 1 {
		t.Fatalf("iterations run = %d, want 1 (the blocked verdict halts the loop)", mock.calls)
	}

	// The verdict message rides the trajectory as a user message — a resumed
	// run sees WHY the goal was judged unachievable.
	if len(result.Conversation) != 2 {
		t.Fatalf("Conversation = %d entries, want 2 (answer + blocked verdict message)", len(result.Conversation))
	}
	if result.Conversation[0].Role != "assistant" || result.Conversation[0].Content != "final report claiming the deploy happened" {
		t.Errorf("Conversation[0] = %+v, want the finish answer", result.Conversation[0])
	}
	if result.Conversation[1].Role != "user" {
		t.Errorf("Conversation[1].Role = %q, want user (verdict message)", result.Conversation[1].Role)
	}
	if !strings.Contains(result.Conversation[1].Content, "BLOCKED") ||
		!strings.Contains(result.Conversation[1].Content, "external cluster") ||
		!strings.Contains(result.Conversation[1].Content, "user action is required") {
		t.Errorf("blocked verdict message = %q, want the unachievability reason and the user-action note", result.Conversation[1].Content)
	}

	// The blocked verdict is NOT a journal rejection.
	if len(result.Rejections) != 0 {
		t.Errorf("Rejections = %+v, want none (blocked is not a rejection of the claim)", result.Rejections)
	}

	// LastVerdict carries the blocked status + reason (the goal_status verdict
	// field reads it).
	if result.LastVerdict == nil || result.LastVerdict.Status != "blocked" || !strings.Contains(result.LastVerdict.Reason, "external cluster") {
		t.Errorf("LastVerdict = %+v, want status blocked with the reason", result.LastVerdict)
	}

	// goal_verdict: exactly one emission, verdict "blocked", text = message.
	if len(emitter.verdicts) != 1 {
		t.Fatalf("GoalVerdict emissions = %d, want 1", len(emitter.verdicts))
	}
	if emitter.verdicts[0]["verdict"] != "blocked" {
		t.Errorf("goal_verdict verdict = %v, want blocked", emitter.verdicts[0]["verdict"])
	}
	if text, _ := emitter.verdicts[0]["text"].(string); !strings.Contains(text, "external cluster") {
		t.Errorf("goal_verdict text = %q, want the blocked message", text)
	}

	// goal_status: the halted snapshot carries verification marker "blocked".
	var blockedMarker bool
	for _, s := range emitter.statuses {
		if s["verification"] == "blocked" && s["status"] == "blocked_idle" {
			blockedMarker = true
		}
	}
	if !blockedMarker {
		t.Errorf("no goal_status snapshot carried (status=blocked_idle, verification=blocked); snapshots: %+v", emitter.statuses)
	}

	// RESUME: a resumed run's first iteration sees the blocked verdict message
	// — the completion is resumable with the assessment in context. The
	// resume entry (resumeGoalLoop) re-activates a blocked_idle goal before
	// the turn loop's `for gs.Status == active` guard enters; mirror that.
	// The resumed loop continues the turn counter (first resumed turn = 2),
	// so the mock's 1-based slices carry a placeholder at index 0.
	o.goalVerifier = confirmingVerifierFn
	result.Status = goal.StatusActive
	resumedMock := &mockGoalTurnRunner{
		turnFinishes: []string{"", "resumed work after the blocker was addressed"},
		turnCalls:    []int{0, 2},
	}
	resumed := &historyRecordingRunner{inner: resumedMock.run}
	confirmResult, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, result, resumed.run)
	if confirmResult.Status != goal.StatusMet {
		t.Fatalf("resumed run Status = %q, want met", confirmResult.Status)
	}
	first := historyText(resumed.histories[0])
	if !strings.Contains(first, "final report claiming the deploy happened") || !strings.Contains(first, "BLOCKED") {
		t.Errorf("resumed iteration missing the blocked trajectory: %q", first)
	}
}

// TestRunGoalTurns_RejectContinuesThenBlockedHalts pins the fork between
// reject and blocked in one trajectory: a rejected claim CONTINUES the loop
// (a second iteration runs, sees the rejection), while the blocked verdict
// HALTS it — and the two verdict messages land in the trajectory in order,
// with only the rejection journaled.
func TestRunGoalTurns_RejectContinuesThenBlockedHalts(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "the deploy never happened", DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Blocked: true, Reason: "the target cluster is outside the workspace's control", DeclaredAt: time.Now()}, nil
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"first report", "second report"},
		turnCalls:    []int{3, 3},
	}
	runner := &historyRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "deploy to prod"}

	result, _ := o.runGoalTurns(context.Background(), "msg", orchestration.NewMapBlackboard(), nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want blocked_idle", result.Status)
	}
	if mock.calls != 2 {
		t.Fatalf("iterations run = %d, want 2 (reject continues; blocked halts)", mock.calls)
	}
	// The second iteration saw the FIRST verdict's rejection — reject
	// continues the loop.
	second := historyText(runner.histories[1])
	if !strings.Contains(second, "rejected attempt 1") || !strings.Contains(second, "the deploy never happened") {
		t.Errorf("iteration 2 missing the rejection feedback: %q", second)
	}
	// Only the rejection is journaled; the blocked verdict is not.
	if len(result.Rejections) != 1 || result.Rejections[0].Reason != "the deploy never happened" {
		t.Errorf("Rejections = %+v, want exactly the first (rejected) verdict", result.Rejections)
	}
	// The trajectory ends with the blocked verdict message after the second
	// answer.
	last := result.Conversation[len(result.Conversation)-1]
	if !strings.Contains(last.Content, "BLOCKED") || !strings.Contains(last.Content, "outside the workspace's control") {
		t.Errorf("trajectory tail = %q, want the blocked verdict message", last.Content)
	}
}

// TestRunGoalTurns_RejectionEmitsPersistentVerdictMessage verifies the
// verifier's rejection is emitted as the dedicated goal_verdict event — the
// payload the session persister stores as a chat row (role goal_verdict,
// metadata kind goal_verdict) so the verdict is visible in the chat after a
// restart.
func TestRunGoalTurns_RejectionEmitsPersistentVerdictMessage(t *testing.T) {
	emitter := &goalVerdictCaptureEmitter{}
	o := newVerificationTestOrchestrator()
	o.emitter = emitter
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		return &tools.VerificationOutcome{
			Confirmed:  false,
			Reason:     "the build is red",
			Evidence:   []goal.GoalEvidence{{Type: goal.EvidenceTypeCommand, Ref: "make test", Summary: "fails"}},
			DeclaredAt: time.Now(),
		}, nil
	}

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"done"},
		turnCalls:    []int{2},
	}
	gs := &goal.GoalState{
		Status:    goal.StatusActive,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 1},
		CreatedAt: time.UnixMilli(1724073600000),
	}
	bb := orchestration.NewMapBlackboard()
	o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if len(emitter.verdicts) != 1 {
		t.Fatalf("GoalVerdict emissions = %d, want exactly 1", len(emitter.verdicts))
	}
	v := emitter.verdicts[0]
	if v["kind"] != "goal_verdict" {
		t.Errorf("payload kind = %v, want goal_verdict", v["kind"])
	}
	if v["attempt"] != 1 {
		t.Errorf("payload attempt = %v, want 1", v["attempt"])
	}
	if v["verdict"] != "not_met" {
		t.Errorf("payload verdict = %v, want not_met", v["verdict"])
	}
	// The goal-run identity stamp rides the payload: attempt numbers reset
	// per goal run, so the frontend's deterministic verdict-card id keys on
	// created_at AND attempt (a second goal run's same-attempt card must
	// never overwrite the first run's).
	if v["created_at"] != gs.CreatedAt.UnixMilli() {
		t.Errorf("payload created_at = %v, want %d (the goal run's identity stamp)", v["created_at"], gs.CreatedAt.UnixMilli())
	}
	text, _ := v["text"].(string)
	if !strings.Contains(text, "rejected attempt 1") || !strings.Contains(text, "the build is red") {
		t.Errorf("payload text = %q, want the verdict message carrying the reason", text)
	}
	if !strings.Contains(text, "make test") {
		t.Errorf("payload text = %q, want the evidence reference", text)
	}
}

// TestRunGoalTurns_VerifyOnEditArmedOnGoalTurns verifies the verify-on-edit
// suppression is lifted: a goal-loop turn keeps the runner the mode gate
// resolved (a CODE-task orchestrator with a configured runner arms it — the
// runner is config-authored, never model-authored; the CHAT gate still
// suppresses in verifyOnEditForMode itself).
func TestRunGoalTurns_VerifyOnEditArmedOnGoalTurns(t *testing.T) {
	o := newVerificationTestOrchestrator()
	o.verifyOnEdit = func(context.Context) sdkagent.EditVerifyResult {
		return sdkagent.EditVerifyResult{}
	}

	var armed []bool
	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"done"},
		turnCalls:    []int{2},
	}
	base := runner.run
	runner2 := func(ctx context.Context, turn int, msg string, bb orchestration.Blackboard, tl []sdktools.ToolDescriptor, pd string, hist []llm.Message, deps conductorDeps) (int, *orchestration.ExecutionResult, error) {
		armed = append(armed, deps.verifyOnEdit != nil)
		return base(ctx, turn, msg, bb, tl, pd, hist, deps)
	}

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	o.runGoalTurns(context.Background(), "msg", orchestration.NewMapBlackboard(), nil, "", nil, gs, runner2)

	if len(armed) == 0 {
		t.Fatal("no goal turn ran")
	}
	for i, a := range armed {
		if !a {
			t.Errorf("goal turn %d deps.verifyOnEdit armed = false, want true (suppression lifted; the CHAT mode gate lives in verifyOnEditForMode)", i+1)
		}
	}
}

// TestGoalRejectionEvidenceFallback verifies the synthesized rejection keeps
// the claimed verdict's evidence when the verifier supplied none.
func TestGoalRejectionEvidenceFallback(t *testing.T) {
	o := newVerificationTestOrchestrator()
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ orchestration.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		// A rejected outcome with no reason and no evidence.
		return &tools.VerificationOutcome{Confirmed: false, DeclaredAt: time.Now()}, nil
	}
	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"done"},
		turnCalls:    []int{2},
	}
	gs := &goal.GoalState{
		Status:    goal.StatusActive,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 1},
	}
	o.runGoalTurns(context.Background(), "msg", orchestration.NewMapBlackboard(), nil, "", nil, gs, runner.run)

	if len(gs.Rejections) != 1 {
		t.Fatalf("Rejections = %+v, want one entry", gs.Rejections)
	}
	if gs.Rejections[0].Reason != goalVerifierDefaultRejectReason {
		t.Errorf("Reason = %q, want the synthesized default", gs.Rejections[0].Reason)
	}
}

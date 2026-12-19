package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/strutil"
	"github.com/v0lka/fl1nt/tools"
)

// loopAction is a typed enum so helpers can signal control flow back to the main loop.
type loopAction int

const (
	actionNone     loopAction = iota // no special action
	actionContinue                   // continue outer loop (skip to next stepNum)
	actionBreak                      // break outer loop (exit Run)
	actionReturn                     // return result
)

// batchIndexBase is the base multiplier for batch sub-call indices.
// Each batch call's sub-calls start at (callIdx+1)*batchIndexBase in
// processBatchTool, so they cannot collide with standalone tool call
// indices (which are sequential, 0..N-1 within a response) — including
// when the batch is the response's first call, whose sub-calls would
// otherwise land exactly on the standalone range.
const batchIndexBase = 10000

// runState holds all loop-local state for a single Run invocation.
type runState struct {
	stepNum                   int
	allSteps                  []Step
	implicitFinishNudgeCount  int
	toolCallSyntaxNudgeCount  int
	wrapUpNudgeAttempted      bool
	reactiveCompactAttempted  bool
	preCompactionNudgeEmitted bool
	// truncationParseHintEmitted latches the one-shot truncation→parse-error
	// remedy within a single response: several failed calls must not each
	// append the hint. Reset at every processToolCalls entry (per response).
	truncationParseHintEmitted bool
	pendingVerifyEdit          bool // a successful file edit awaits verify-on-edit (debounce flag)
	nearServerLimitLatched     bool // rising-edge latch for the context_near_server_limit diagnostic
	unlimitedSteps             bool
	effectiveMaxSteps          int
	finishResult               *ExecutorResult
	// pendingFinishAnswer holds the answer of the most recent guard-passed
	// finish whose only interception was checklist hygiene (Enf-1/Enf-2):
	// the model declared completion, the finish guard approved it, and the
	// gate merely asked for a checklist retry it may not get steps for. If
	// the budget then runs out at the step-limit boundary (deny, or an
	// OnStepLimit callback error), this answer completes the run gracefully
	// instead of a partial, empty-output result — see
	// gracefulCompletionAtBoundary. A later finish-guard rejection clears
	// it, so a superseded completion declaration can never salvage past
	// the guard's preconditions; the salvage itself additionally re-checks
	// the guard and the mutation precondition against the final state, so
	// preconditions that change after the record (delegations launched by
	// the nudged follow-up work, a still-unmet mutation requirement) cannot
	// promote a gate-enforced failure to a success.
	pendingFinishAnswer      string
	stepStartTime            time.Time
	circuitBreakerTriggered  bool
	responseGroup            int64
	checklistAvailable       bool
	checklistStaleNudgeCount int
	assistantStreamed        bool // the current response's text was delivered live as AssistantChunk deltas
	// assistantStreamOpen/assistantStreamText mirror the Events consumer's
	// open live stream: text deltas append to the builder and open the flag;
	// a terminator (AssistantDone) closes it. A Run must never return with
	// the stream open — the consumer's accumulator would leak its text into
	// the NEXT Run (see finalizeAssistantStream).
	assistantStreamOpen bool
	assistantStreamText strings.Builder
	// assistantStreamUsageIn/Out accumulate the usage of the COMPLETED
	// responses whose text is in the open stream mirror, so the Run-exit
	// finalizer's AssistantDone reports what the streamed text actually
	// cost. A response aborted mid-stream contributes nothing — its usage
	// never arrives, and the finalizer reports the sum of what did.
	assistantStreamUsageIn  int
	assistantStreamUsageOut int
}

// handleStepLimitBoundary handles the step-limit boundary logic (when stepNum > effectiveMaxSteps).
func (e *Executor) handleStepLimitBoundary(ctx context.Context, state *runState, cw ContextManager) loopAction {
	if state.unlimitedSteps || state.stepNum <= state.effectiveMaxSteps {
		return actionNone
	}
	// At the boundary: when we've just exceeded effectiveMaxSteps
	resp, err := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, "")
	if err != nil {
		// Treat callback errors as deny - exit cleanly without propagating
		// the error. A recorded intercepted-finish answer completes the run
		// gracefully first: the checklist retry the gate asked for no
		// longer fits the budget, so the answer is better than a partial.
		if e.gracefulCompletionAtBoundary(ctx, state) {
			return actionReturn
		}
		state.finishResult = &ExecutorResult{
			Output:   "",
			Steps:    state.allSteps,
			Finished: false,
		}
		return actionReturn
	}
	switch resp {
	case StepLimitAllowOnce:
		state.effectiveMaxSteps++ // allow exactly one more
		// Inject nudge for LLM
		nudgeStep := Step{
			UserNudge: "[System] The user granted you exactly ONE additional tool call iteration. " +
				"Use it wisely to wrap up your work. The user may deny further extensions.",
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
	case StepLimitAllowMore:
		// Grant a full batch of iterations equal to the configured step budget.
		grant := e.maxSteps
		if grant < 1 {
			grant = 1
		}
		state.effectiveMaxSteps += grant
		// Inject nudge for LLM
		nudgeStep := Step{
			UserNudge: fmt.Sprintf(
				"[System] The user granted you %d additional tool call iterations. "+
					"Continue making progress on your task. The user may deny further extensions if you exceed this budget.",
				grant),
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
	case StepLimitAllowAlways:
		state.unlimitedSteps = true
		// Inject nudge for LLM
		nudgeStep := Step{
			UserNudge: "[System] The user granted you unlimited tool call iterations for this step. " +
				"You have the freedom to make as many tool calls as needed to complete your work.",
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
	case StepLimitDeny:
		// The host denied an extension: the checklist retry the gate asked
		// for can no longer fit the budget, so a recorded intercepted-finish
		// answer completes the run gracefully instead of a partial,
		// empty-output result. Without a pending answer the deny stays a
		// resumable checkpoint exactly as before.
		if e.gracefulCompletionAtBoundary(ctx, state) {
			return actionReturn
		}
		return actionBreak
	default:
		return actionBreak
	}
	return actionNone
}

// gracefulCompletionAtBoundary completes the run with the answer of an
// earlier, guard-passed finish that was intercepted by a checklist gate
// (Enf-1/Enf-2), when the step budget has now run out at the step-limit
// boundary — the host denied an extension or the OnStepLimit callback
// failed. The checklist retry the gate asked for can no longer fit the
// budget, so the recorded answer ends the run as a successful completion
// (Finished=true) instead of a partial, empty-output result: the model did
// declare completion, the finish guard approved it, and the guard and
// mutation preconditions still hold at salvage time (see below). The open
// checklist items are closed by the same autocompleteChecklistAtFinish
// helper the acceptance path uses, and a verification left pending by the
// intercepted final response group is flushed into the output exactly as
// an accepted finish would carry it. Returns true when the run was
// completed gracefully; false leaves the caller's deny/abort behavior
// unchanged — a deny without a salvageable answer stays a resumable
// checkpoint.
//
// The record's approvals are valid at record time, not forever, so the
// salvage re-checks both stateful preconditions against the final state:
//
//   - The finish guard runs again (e.g. the Conductor's pending-async-
//     delegations join gate): the nudged follow-up work can launch async
//     delegations after the intercept, and completing the run past the
//     guard would abandon that background work under a success status. A
//     guard rejection clears the record, mirroring the finish path.
//   - The mutation precondition: the gate's one-shot nudge stops
//     intercepting after its first attempt, which lets a later Enf record
//     sit ahead of a still-unmet precondition — and the acceptance path
//     would reject the very same finish as Finished=false with an abort
//     reason. Salvaging past it would bypass the mutation gate, so the
//     salvage refuses while mutationRequired is set and no successful
//     mutating tool has executed. Once a mutation has executed,
//     hasMutatingToolExecuted stays true for the rest of the run and the
//     check is inert.
//
// Deliberately NOT applied at the circuit-breaker call sites of OnStepLimit
// (truncation, parse errors, fruitless loops, …): those denials abort a run
// whose model output is pathological, so salvaging an answer there would
// dress up a failure as a success.
func (e *Executor) gracefulCompletionAtBoundary(ctx context.Context, state *runState) bool {
	answer := state.pendingFinishAnswer
	if answer == "" {
		return false
	}
	if e.mutationRequired && !e.hasMutatingToolExecuted(state) {
		return false
	}
	if e.finishGuard != nil {
		if guardErr := e.finishGuard(ctx); guardErr != nil {
			state.pendingFinishAnswer = ""
			return false
		}
	}
	// Flush any verification left pending by the intercepted final response
	// group (see flushPendingVerifyOnEdit): the salvage is a terminal return,
	// so a verification dropped here is lost for good — the executor.md
	// invariant flushes every pending run before a finish returns control.
	if note := e.flushPendingVerifyOnEdit(ctx, state); note != "" {
		answer += "\n\n" + note
	}
	state.pendingFinishAnswer = ""
	e.emitter.ExecutorDiagnostic(state.stepNum, "graceful_completion_at_boundary", map[string]any{
		"output_len": len(answer),
	})
	e.autocompleteChecklistAtFinish(ctx, state)
	state.finishResult = &ExecutorResult{
		Output:   answer,
		Steps:    state.allSteps,
		Finished: true,
	}
	return true
}

// contextServerLimitWarnFraction is the fraction of the model's advertised
// context window at which the executor warns that the real request size is
// approaching the server's KV-cache limit. Fires before the engine rejects the
// request with a context-exceeded error, giving the host a chance to compact.
const contextServerLimitWarnFraction = 0.9

// callLLMWithReactiveCompaction calls the LLM and handles reactive compaction on context-exceeded errors.
func (e *Executor) callLLMWithReactiveCompaction(ctx context.Context, state *runState, cw ContextManager, toolDefs []llm.ToolDefinition) (*llm.ChatResponse, loopAction, error) {
	// Build messages from context window
	messages := cw.BuildPrompt()

	// Create chat request
	req := llm.ChatRequest{
		Messages:        messages,
		Tools:           toolDefs,
		MaxTokens:       cw.OutputLimit(),
		ReasoningEffort: e.reasoningEffort,
		// The main agent loop: the only call class entitled to the full
		// vendor sampling preset.
		CallPurpose: llm.CallPurposeExecutor,
	}

	// Opt-in streaming: when enabled and assistant events are not suppressed,
	// ask the provider to stream text deltas and forward each one to the host
	// as an AssistantChunk as it arrives. state.assistantStreamed records
	// whether any delta actually arrived, so the finalization can emit only
	// AssistantDone (not a duplicate full-text chunk) — and falls back to a
	// single chunk when the provider ignored the hook (degraded streaming).
	state.assistantStreamed = false
	if e.streaming && !e.suppressAssistantEvents {
		req.DeltaSink = func(d llm.StreamDelta) error {
			if d.Text == "" {
				return nil
			}
			state.assistantStreamed = true
			state.assistantStreamOpen = true
			state.assistantStreamText.WriteString(d.Text)
			e.emitter.AssistantChunk(d.Text)
			return nil
		}
	}

	// Call LLM
	resp, err := e.llm.Call(ctx, req)
	if err != nil {
		// Reactive retry is allowed ONLY while nothing was delivered live:
		// once a text delta reached the host (state.assistantStreamed), a
		// retry would stream a second, divergent answer into the SAME
		// AssistantChunk channel — the visible text of the failed attempt
		// would mix with the new one and AssistantDone would describe only
		// the last attempt. The router already refuses its own retries past
		// a delivered delta (deltaGuard); this guard extends the same rule
		// to the executor's compaction-driven retry. The error is returned
		// to the caller instead.
		if isContextExceededError(err) && state.assistantStreamed {
			e.emitter.ExecutorDiagnostic(state.stepNum, "reactive_compaction_skipped_streamed", map[string]any{"error": err.Error()})
			return nil, actionNone, err
		}
		if isContextExceededError(err) && !state.reactiveCompactAttempted {
			state.reactiveCompactAttempted = true
			if result := cw.Compact(ctx); result != nil {
				e.emitter.ContextCompaction(result.BeforePercent, result.AfterPercent, e.planStepID)
			}
			e.emitter.ExecutorDiagnostic(state.stepNum, "reactive_compaction_api_error", map[string]any{"error": err.Error()})
			return nil, actionContinue, nil
		}
		return nil, actionNone, err
	}

	if resp == nil {
		return nil, actionNone, fmt.Errorf("llm returned empty response at step %d", state.stepNum)
	}

	// A response whose text was delivered live leaves the stream mirror
	// open (a tool-call turn carries no terminator): record its usage so
	// the Run-exit finalizer's AssistantDone reports what the streamed
	// text actually cost. The implicit-finish path closes the mirror
	// (discarding the accumulated sum) after emitting its own terminator,
	// which carries the FINAL response's usage only — so the two
	// terminators are not usage-equivalent when the open stream spanned
	// more than one response; the summed accounting is the finalizer's
	// alone, and the implicit-finish turn keeps the last response's
	// numbers, matching the pre-streaming event shape.
	if state.assistantStreamed {
		state.assistantStreamUsageIn += resp.Usage.InputTokens
		state.assistantStreamUsageOut += resp.Usage.OutputTokens
	}

	// Signal proximity to the server's KV-cache limit based on the real
	// API-reported input tokens (which include tool schemas, system prompt,
	// and full message history). This is independent of the budget-based fill
	// percentage — a soft estimate that excludes tool schemas and framing —
	// and fires when the true request size approaches the advertised context
	// window, giving the host a chance to compact before the engine rejects
	// the request with a context-exceeded error.
	//
	// Rising-edge latch: the condition can hold on every step for the rest
	// of the run (output-heavy models cross the fraction early), so the
	// diagnostic is emitted only on the transition into the condition and
	// re-arms once a subsequent call drops back below it (e.g. after a
	// compaction). This preserves the diagnostic's meaning — each emission
	// marks a genuine new approach to the limit — without burying other
	// diagnostics under per-step repeats.
	if sp, ok := cw.(ContextWindowSizeProvider); ok {
		if window := sp.ContextWindowSize(); window > 0 && resp.Usage.InputTokens > 0 {
			estimated := resp.Usage.InputTokens + cw.OutputLimit()
			if nearLimit := float64(estimated) >= float64(window)*contextServerLimitWarnFraction; nearLimit {
				if !state.nearServerLimitLatched {
					state.nearServerLimitLatched = true
					e.emitter.ExecutorDiagnostic(state.stepNum, "context_near_server_limit", map[string]any{
						"input_tokens":   resp.Usage.InputTokens,
						"output_limit":   cw.OutputLimit(),
						"context_window": window,
						"estimated":      estimated,
					})
				}
			} else {
				state.nearServerLimitLatched = false
			}
		}
	}

	// The pending user interjection (resume-with-nudge) was delivered to the
	// model on this successful LLM call. Retire it now so it no longer appears
	// in subsequent BuildPrompt calls. Consuming here — rather than in
	// BuildPrompt itself — preserves the nudge across a reactive-compaction
	// retry: the first BuildPrompt/Call fails with context-exceeded (nudge
	// survives), Compact runs, and the second BuildPrompt/Call still carries
	// the nudge until it succeeds here. A ContextManager without the
	// InterjectionConsumer capability is left untouched (graceful degradation).
	if ic, ok := cw.(InterjectionConsumer); ok {
		ic.ConsumePendingUserInterjection()
	}

	return resp, actionNone, nil
}

// hasMutatingToolExecuted checks whether any mutating tool (write_file,
// edit_file, create_directory, delete_file, delete_directory) was
// successfully executed during this step. It scans the accumulated steps
// for Action.Name in the mutatingTools set, ignoring steps that carry
// an error observation (rejected calls, circuit-breaker intercepts).
// isSuccessfulMutationStep reports whether a single step executed a mutating
// tool successfully: the action is a mutating tool, the call was not rejected
// by HITL ("[Tool call rejected" observation), and the tool did not report an
// error (ToolResult.IsError, e.g. a non-matching edit_file or a write_file to
// an invalid path made no real change).
//
// Centralized so the two mutation-detection helpers —
// hasMutatingToolExecuted (full-history scan) and recentSuccessfulMutation
// (lookback-window scan) — share one definition of "successful mutation"
// instead of duplicating the mutating-tools + rejected + failed checks.
func isSuccessfulMutationStep(s Step) bool {
	if s.Action.Name == "" {
		return false
	}
	if _, ok := mutatingTools[s.Action.Name]; !ok {
		return false
	}
	if strings.HasPrefix(s.Observation, "[Tool call rejected") {
		return false
	}
	if s.IsError {
		return false
	}
	return true
}

// hasMutatingToolExecuted checks whether any mutating tool (write_file,
// edit_file, create_directory, delete_file, delete_directory) was
// successfully executed during this step by scanning the accumulated steps.
func (e *Executor) hasMutatingToolExecuted(state *runState) bool {
	for _, s := range state.allSteps {
		if isSuccessfulMutationStep(s) {
			return true
		}
	}
	return false
}

// recentSuccessfulMutation reports whether a mutating tool was successfully
// executed within the last `lookback` tool-call steps. It scans state.allSteps
// backwards, skipping steps without an Action.Name (nudges) so only real tool
// calls count toward the window. Used by the wrap-up nudge to distinguish
// active progress (encourage continuation, preserving the path to OnStepLimit)
// from a stalled task (wrap up and finish).
func (e *Executor) recentSuccessfulMutation(state *runState, lookback int) bool {
	seen := 0
	for i := len(state.allSteps) - 1; i >= 0 && seen < lookback; i-- {
		s := state.allSteps[i]
		if s.Action.Name == "" {
			continue // skip nudge-only steps
		}
		seen++
		if isSuccessfulMutationStep(s) {
			return true
		}
	}
	return false
}

// hasChecklistUpdate reports whether update_checklist was successfully called
// at least once during this execution.
func (e *Executor) hasChecklistUpdate(state *runState) bool {
	for _, s := range state.allSteps {
		if s.Action.Name == "update_checklist" && !s.IsError {
			return true
		}
	}
	return false
}

// isProductiveCall reports whether a step's tool call counts as productive
// work. It excludes nudges (empty-Action steps), the finish terminator, and
// update_checklist (a bookkeeping/meta call rather than task progress). The
// trivial-step gate and the staleness counter share this single definition so
// that a checklist update — successful or not — never inflates "productive"
// work.
func isProductiveCall(name string) bool {
	switch name {
	case "", "finish", "update_checklist":
		return false
	default:
		return true
	}
}

// countProductiveToolCalls returns the number of productive tool calls
// (see isProductiveCall) executed so far. Used to determine whether a step is
// trivial enough to skip the checklist gate.
func (e *Executor) countProductiveToolCalls(state *runState) int {
	count := 0
	for _, s := range state.allSteps {
		if isProductiveCall(s.Action.Name) {
			count++
		}
	}
	return count
}

// lastChecklistUnchecked returns the number of unchecked items in the most
// recent successful update_checklist call. Returns 0 if there is no checklist
// or all items are checked.
func (e *Executor) lastChecklistUnchecked(state *runState) int {
	for i := len(state.allSteps) - 1; i >= 0; i-- {
		s := state.allSteps[i]
		if s.Action.Name != "update_checklist" || s.IsError || s.Observation == "" {
			continue
		}
		m := checklistDoneRe.FindStringSubmatch(s.Observation)
		if len(m) == 3 {
			done, _ := strconv.Atoi(m[1])
			total, _ := strconv.Atoi(m[2])
			return total - done
		}
		return 0
	}
	return 0
}

// lastChecklistUpdateIndex returns the index in state.allSteps of the most
// recent successful update_checklist step, or -1 if there is none. It is used
// to measure how stale the checklist is (productive calls since the last
// update) and to locate the previous checklist when diffing for batched
// updates.
func (e *Executor) lastChecklistUpdateIndex(state *runState) int {
	for i := len(state.allSteps) - 1; i >= 0; i-- {
		s := state.allSteps[i]
		if s.Action.Name == "update_checklist" && !s.IsError {
			return i
		}
	}
	return -1
}

// productiveCallsSinceLastChecklistUpdate counts productive tool calls
// (see isProductiveCall) made after the most recent successful
// update_checklist, so an update resets the staleness counter to zero. When no
// checklist update has happened yet it counts over all steps; callers gate on
// hasChecklistUpdate before relying on the post-update window.
func (e *Executor) productiveCallsSinceLastChecklistUpdate(state *runState) int {
	startIdx := e.lastChecklistUpdateIndex(state) + 1
	count := 0
	for i := startIdx; i < len(state.allSteps); i++ {
		if isProductiveCall(state.allSteps[i].Action.Name) {
			count++
		}
	}
	return count
}

// handleChecklistStalenessNudge injects a proactive mid-step nudge when the
// agent has gone too long without updating its checklist. It re-arms after
// each update_checklist (the counter is "calls since last update") and is
// capped at checklistStaleNudgeCap per step to avoid nudge fatigue. Only runs
// once a checklist exists (hasChecklistUpdate) and only when the gate is
// enabled and the tool is available.
func (e *Executor) handleChecklistStalenessNudge(state *runState, cw ContextManager) {
	if !e.checklistGateEnabled || !state.checklistAvailable || !e.hasChecklistUpdate(state) {
		return
	}
	if state.checklistStaleNudgeCount >= checklistStaleNudgeCap {
		return
	}
	sinceUpdate := e.productiveCallsSinceLastChecklistUpdate(state)
	if sinceUpdate < checklistStalenessThreshold {
		return
	}
	state.checklistStaleNudgeCount++
	nudgeStep := Step{
		UserNudge: fmt.Sprintf(executorChecklistStaleNudge, sinceUpdate),
	}
	state.allSteps = append(state.allSteps, nudgeStep)
	cw.AddStep(nudgeStep)
	e.emitter.ExecutorDiagnostic(state.stepNum, "checklist_stale_nudge", map[string]any{
		"calls_since_update": sinceUpdate,
		"nudge_count":        state.checklistStaleNudgeCount,
	})
}

// checklistItemsFromInput parses the todo_list field from an update_checklist
// tool-call JSON input and returns its items. Returns nil on any parse error.
func checklistItemsFromInput(input json.RawMessage) []TodoItem {
	var params struct {
		TodoList string `json:"todo_list"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil
	}
	// Replay successful calls with the same string-encoded array form the builtin accepts.
	todoList := params.TodoList
	if trimmed := strings.TrimSpace(todoList); strings.HasPrefix(trimmed, "[") {
		var lines []string
		if err := json.Unmarshal([]byte(trimmed), &lines); err != nil {
			return nil
		}
		todoList = strings.Join(lines, "\n")
	}
	return ParseTodoItems(todoList)
}

// checklistStepIDFromInput parses the optional step_id field from an
// update_checklist tool-call JSON input — the same resolution the tool
// itself applies (explicit input step_id first, execution-context fallback),
// so the auto-close writes its close to the step the checklist was actually
// persisted under rather than assuming the context's step. Returns "" when
// the input carries no explicit step id.
func checklistStepIDFromInput(input json.RawMessage) string {
	var params struct {
		StepID string `json:"step_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return ""
	}
	return params.StepID
}

// autocompleteChecklistAtFinish closes any unchecked items of the last
// checklist when finish is accepted with items still open — either because
// the Enf-2 nudge stood down on the budget edge, or because the model
// ignored the nudge and its second finish was accepted. It mirrors Enf-2's
// notion of "the last checklist" (the most recent successful update_checklist
// call) and rebuilds the full item list from that call's input; when the
// input cannot be parsed there is no full list to re-emit and the auto-close
// is skipped rather than partially applied, leaving a failed update_checklist
// call untouched. The close goes through the same StepTodoUpdateFunc seam the
// update_checklist tool uses — the callback emits the live StepTodoUpdate
// event and replaces the persisted row, so a reload reproduces the
// all-checked terminal state. The target step ID resolves exactly like the
// tool: the located call's explicit step_id input when present, else the
// execution-context step ID (empty for a plan-less Conductor checklist), so
// a divergent explicit id cannot leave the dirty row behind while the close
// lands on a parallel one. A
// nil callback (no host seam installed) is a no-op. The close runs only while
// the checklist gate is enabled: it exists to finish what a gate nudge
// demanded or stood down on, and a disabled gate never sanctions this
// host-visible rewrite of open items.
func (e *Executor) autocompleteChecklistAtFinish(ctx context.Context, state *runState) {
	if !e.checklistGateEnabled {
		return
	}
	unchecked := e.lastChecklistUnchecked(state)
	if unchecked <= 0 {
		return
	}
	updateFn := StepTodoUpdateFuncFromContext(ctx)
	if updateFn == nil {
		return
	}
	var items []TodoItem
	capturedStepID := ""
	for i := len(state.allSteps) - 1; i >= 0; i-- {
		s := state.allSteps[i]
		if s.Action.Name != "update_checklist" || s.IsError || s.Observation == "" {
			continue
		}
		items = checklistItemsFromInput(s.Action.Input)
		capturedStepID = checklistStepIDFromInput(s.Action.Input)
		break
	}
	if len(items) == 0 {
		return
	}
	// Target resolution mirrors the update_checklist tool exactly: the
	// located call's explicit step_id input when present, else the execution
	// context's step ID — so the close lands on the step the checklist was
	// actually persisted under, never on a parallel row.
	target := capturedStepID
	if target == "" {
		target = StepIDFromContext(ctx)
	}
	closed := make([]TodoItem, len(items))
	for i, item := range items {
		item.Checked = true
		closed[i] = item
	}
	updateFn(target, closed)
	e.emitter.ExecutorDiagnostic(state.stepNum, "checklist_autocompleted_at_finish", map[string]any{
		"unchecked": unchecked,
		"items":     len(items),
	})
}

// checklistBatchingSuffix inspects the just-completed update_checklist call
// (input is its raw JSON input) against the previous checklist in state and
// returns an LLM-facing suffix that either reinforces a single-item update or
// warns about a batched multi-item update. It returns "" when this is the first
// update for the step or no items transitioned from unchecked to checked.
//
// newlyChecked counts only items that were unchecked in the previous list and
// are checked now (set-diff by text), so adding genuinely new pre-checked items
// does not trigger a false-positive warning. The current update_checklist step
// is not appended to allSteps yet, so lastChecklistUpdateIndex returns the
// previous update (or -1 when this is the initialization call).
func (e *Executor) checklistBatchingSuffix(state *runState, input json.RawMessage) string {
	prevIdx := e.lastChecklistUpdateIndex(state)
	if prevIdx < 0 {
		return "" // first update — initialization, never a batch
	}
	prevItems := checklistItemsFromInput(state.allSteps[prevIdx].Action.Input)
	currItems := checklistItemsFromInput(input)
	if len(currItems) == 0 {
		return ""
	}
	prevPresent := make(map[string]bool, len(prevItems))
	prevChecked := make(map[string]bool, len(prevItems))
	for _, it := range prevItems {
		prevPresent[it.Text] = true
		prevChecked[it.Text] = it.Checked
	}
	newlyChecked := 0
	for _, it := range currItems {
		if it.Checked && prevPresent[it.Text] && !prevChecked[it.Text] {
			newlyChecked++
		}
	}
	if newlyChecked <= 0 {
		return ""
	}
	if newlyChecked == 1 {
		return checklistBatchPositiveSuffix
	}
	e.emitter.ExecutorDiagnostic(state.stepNum, "checklist_batched_update", map[string]any{
		"newly_checked": newlyChecked,
	})
	return fmt.Sprintf(checklistBatchWarningFmt, newlyChecked)
}

// emitAssistantEvents emits the final assistant output for a completed response.
// When the response text was already streamed live (state.assistantStreamed),
// only AssistantDone is emitted — the deltas were the chunks. Otherwise the full
// text is emitted as a single AssistantChunk, preserving the non-streaming
// behavior exactly (including the provider-degraded case where streaming was
// requested but the provider delivered no deltas).
func (e *Executor) emitAssistantEvents(state *runState, output string, resp *llm.ChatResponse) {
	if e.suppressAssistantEvents {
		return
	}
	if !state.assistantStreamed {
		e.emitter.AssistantChunk(output)
	}
	e.emitter.AssistantDone(output, resp.Usage.InputTokens, resp.Usage.OutputTokens)
	// The terminator closed the Events consumer's live stream (its
	// accumulator resets on AssistantDone); mirror that here so the Run-exit
	// finalizer knows nothing is left open.
	e.closeAssistantStream(state)
}

// closeAssistantStream marks the live assistant stream closed after a
// terminator (AssistantDone) has been emitted for it. Idempotent.
func (e *Executor) closeAssistantStream(state *runState) {
	state.assistantStreamOpen = false
	state.assistantStreamText.Reset()
	state.assistantStreamUsageIn = 0
	state.assistantStreamUsageOut = 0
}

// finalizeAssistantStream closes any still-open live assistant stream at the
// end of a Run: a successful explicit finish (whose answer travels in the
// ExecutorResult, not in an implicit assistant response) and the error /
// pause / step-limit exits would otherwise leave the Events consumer's
// accumulator holding this Run's text, and the NEXT Run over the same
// consumer would append to it — cross-Run pollution. The terminator carries
// exactly what the open stream accumulated, including the usage of the
// responses that produced it; a response aborted mid-stream contributes no
// usage (it never completed, so none is attributable).
func (e *Executor) finalizeAssistantStream(state *runState) {
	if e.suppressAssistantEvents || !state.assistantStreamOpen {
		return
	}
	text := state.assistantStreamText.String()
	in, out := state.assistantStreamUsageIn, state.assistantStreamUsageOut
	e.closeAssistantStream(state)
	e.emitter.AssistantDone(text, in, out)
}

// handleImplicitFinish handles the "no tool calls" branches: syntax-nudge → finish-nudge → implicit finish.
//
// The model can enter a failure-mode where it prints tool-call syntax
// (```bash_exec, ```read_file) as text instead of emitting a tool_use block.
// This is NOT a legitimate finish — the model is stuck. DetectToolCallSyntaxInContent
// catches this; we apply a dedicated nudge up to 3 times, then abort with
// Finished=false so the caller (subagent) treats it as a failure, not a success.
//
// For the general "no tool calls with end_turn" case, a text-only end_turn is
// always treated as a deliberate conversational turn: the model chose to respond
// with text instead of using tools. This is the expected behavior for
// conversational skills (explore, etc.) where the agent asks clarifying questions
// and yields control to the user. The text is emitted as a permanent assistant
// message via AssistantChunk/AssistantDone (when not suppressed), and the
// executor returns Finished=true so the orchestrator waits for the next user
// message.
//
// For "no tool calls but NOT end_turn" (max_tokens, stop_sequence), the model
// did not intentionally stop — we nudge up to 2 times before accepting an
// implicit finish.
func (e *Executor) handleImplicitFinish(ctx context.Context, resp *llm.ChatResponse, thought string, state *runState, cw ContextManager, hasTools bool) (*ExecutorResult, loopAction) {
	// Failure-mode: model printed tool-call syntax as text. This is not an
	// implicit finish — the model is stuck. Apply a dedicated nudge up to 3
	// times, then abort. Applies regardless of stop_reason (end_turn or not).
	if hasTools && DetectToolCallSyntaxInContent(thought) {
		if state.toolCallSyntaxNudgeCount < 3 {
			state.toolCallSyntaxNudgeCount++
			nudgeStep := Step{
				Thought:          thought,
				UserNudge:        executorToolCallSyntaxNudge,
				ReasoningContent: resp.Message.ReasoningContent,
				ReasoningItems:   resp.Message.ReasoningItems,
				ThinkingBlocks:   resp.Message.ThinkingBlocks,
				TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			}
			state.allSteps = append(state.allSteps, nudgeStep)
			cw.AddStep(nudgeStep)
			e.emitter.ExecutorDiagnostic(state.stepNum, "tool_call_syntax_nudge", map[string]any{"reason": "tool_call_syntax_as_text", "attempt": state.toolCallSyntaxNudgeCount})
			return nil, actionContinue
		}
		e.emitter.ExecutorDiagnostic(state.stepNum, "tool_call_syntax_abort", map[string]any{"attempts": state.toolCallSyntaxNudgeCount})
		return &ExecutorResult{
			Output:   "Aborted: model repeatedly printed tool-call syntax as text instead of using tool_use blocks",
			Steps:    state.allSteps,
			Finished: false,
		}, actionNone
	}

	// Check for implicit finish (no tool calls with end_turn).
	//
	// A text-only end_turn is always accepted as a deliberate finish — the
	// model chose to respond with text. This allows conversational skills
	// (explore, etc.) to ask questions and yield control to the user.
	// The "model printed tool-call syntax as text" failure mode is already
	// caught by DetectToolCallSyntaxInContent above.
	if resp.StopReason == "end_turn" {
		// Finish nudge: require explicit finish tool call before accepting completion
		// Only needed in plan-step execution where output needs structured capture
		if e.suppressAssistantEvents && !e.finishNudgeAttempted {
			e.finishNudgeAttempted = true
			nudgeStep := Step{
				Thought:          thought,
				UserNudge:        executorFinishNudge,
				ReasoningContent: resp.Message.ReasoningContent,
				ReasoningItems:   resp.Message.ReasoningItems,
				ThinkingBlocks:   resp.Message.ThinkingBlocks,
				TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			}
			state.allSteps = append(state.allSteps, nudgeStep)
			cw.AddStep(nudgeStep)
			e.emitter.ExecutorDiagnostic(state.stepNum, "executor_finish_nudge", map[string]any{"reason": "implicit_finish_without_tool"})
			return nil, actionContinue // retry — LLM should now call finish explicitly
		}

		step := Step{
			Thought:          thought,
			ReasoningContent: resp.Message.ReasoningContent,
			ReasoningItems:   resp.Message.ReasoningItems,
			ThinkingBlocks:   resp.Message.ThinkingBlocks,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		}
		state.allSteps = append(state.allSteps, step)

		e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))

		// Flush any verification still pending from an intercepted response
		// group (see flushPendingVerifyOnEdit) so the note is recorded in the
		// final output rather than dropped at the implicit finish.
		output := thought
		if note := e.flushPendingVerifyOnEdit(ctx, state); note != "" {
			output = thought + "\n\n" + note
		}

		e.emitAssistantEvents(state, output, resp)

		return &ExecutorResult{
			Output:   output,
			Steps:    state.allSteps,
			Finished: true,
		}, actionNone
	}

	// No tool calls but not end_turn — apply nudge if attempts remain
	if hasTools && state.implicitFinishNudgeCount < 2 {
		state.implicitFinishNudgeCount++
		nudgeStep := Step{
			Thought:          thought,
			UserNudge:        executorNudge,
			ReasoningContent: resp.Message.ReasoningContent,
			ReasoningItems:   resp.Message.ReasoningItems,
			ThinkingBlocks:   resp.Message.ThinkingBlocks,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		e.emitter.ExecutorDiagnostic(state.stepNum, "executor_nudge", map[string]any{"reason": "no_tools_no_end_turn_on_step_1", "attempt": state.implicitFinishNudgeCount})
		return nil, actionContinue
	}

	// Finish nudge: require explicit finish tool call before accepting completion
	// Only needed in plan-step execution where output needs structured capture
	if e.suppressAssistantEvents && !e.finishNudgeAttempted {
		e.finishNudgeAttempted = true
		nudgeStep := Step{
			Thought:          thought,
			UserNudge:        executorFinishNudge,
			ReasoningContent: resp.Message.ReasoningContent,
			ReasoningItems:   resp.Message.ReasoningItems,
			ThinkingBlocks:   resp.Message.ThinkingBlocks,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		e.emitter.ExecutorDiagnostic(state.stepNum, "executor_finish_nudge", map[string]any{"reason": "implicit_finish_without_tool"})
		return nil, actionContinue // retry — LLM should now call finish explicitly
	}

	// No tool calls but not end_turn — treat as implicit finish anyway
	step := Step{
		Thought:          thought,
		ReasoningContent: resp.Message.ReasoningContent,
		ReasoningItems:   resp.Message.ReasoningItems,
		ThinkingBlocks:   resp.Message.ThinkingBlocks,
		TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
	}
	state.allSteps = append(state.allSteps, step)

	e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))

	// Flush any verification still pending from an intercepted response
	// group (see flushPendingVerifyOnEdit) so the note is recorded in the
	// final output rather than dropped at the implicit finish.
	output := thought
	if note := e.flushPendingVerifyOnEdit(ctx, state); note != "" {
		output = thought + "\n\n" + note
	}

	e.emitAssistantEvents(state, output, resp)

	return &ExecutorResult{
		Output:   output,
		Steps:    state.allSteps,
		Finished: true,
	}, actionNone
}

// handleTruncationStopReason handles the max_tokens stop reason with tool calls.
func (e *Executor) handleTruncationStopReason(ctx context.Context, resp *llm.ChatResponse, thought string, state *runState, cw ContextManager) (*ExecutorResult, loopAction) {
	truncAction := resp.Message.ToolCalls[0]
	e.emitter.ToolCall(state.stepNum, 0, truncAction.Name, string(truncAction.Input), e.tools.GetToolSource(truncAction.Name))

	e.consecutiveTruncationCount++
	if e.circuitBreaker.TruncationAbortThreshold > 0 && e.consecutiveTruncationCount >= e.circuitBreaker.TruncationAbortThreshold {
		e.emitter.ExecutorDiagnostic(state.stepNum, "truncation_abort", map[string]any{"tool": truncAction.Name, "consecutive": e.consecutiveTruncationCount})
		abortReason := fmt.Sprintf("Tool '%s' output was truncated %d times consecutively by max output token limit", truncAction.Name, e.consecutiveTruncationCount)
		slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
		if slErr == nil {
			switch slResp {
			case StepLimitAllowOnce, StepLimitAllowMore:
				e.consecutiveTruncationCount = 0
				reprieve := "granted you ONE more chance"
				if slResp == StepLimitAllowMore {
					reprieve = "let you continue"
				}
				nudgeStep := Step{
					Thought: thought,
					// The reprieve step is the ONLY step materialized for
					// this response (the loop continues without running
					// processToolCalls; it renders standalone, where
					// buildStandaloneMessages reads its items directly), so
					// the response's reasoning must ride it — the same carry
					// the truncation_detected branch below uses — or the
					// encrypted reasoning chain is lost for the truncated
					// turn.
					ReasoningItems:   resp.Message.ReasoningItems,
					ThinkingBlocks:   resp.Message.ThinkingBlocks,
					ReasoningContent: resp.Message.ReasoningContent,
					UserNudge: "[System] The user acknowledged the truncation circuit breaker and " + reprieve + ". " +
						"You MUST use smaller operations to avoid hitting the output token limit.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))
				return nil, actionContinue
			case StepLimitAllowAlways:
				e.consecutiveTruncationCount = 0
				e.circuitBreaker.TruncationAbortThreshold = 1 << 30 // disable
				// Same standalone reasoning carry as the allow-once reprieve
				// above: the response's only materialized step.
				nudgeStep := Step{
					Thought:          thought,
					ReasoningItems:   resp.Message.ReasoningItems,
					ThinkingBlocks:   resp.Message.ThinkingBlocks,
					ReasoningContent: resp.Message.ReasoningContent,
					UserNudge: "[System] The user has overridden the truncation circuit breaker. " +
						"You may continue, but try to produce smaller outputs.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))
				return nil, actionContinue
			default:
				// StepLimitDeny or empty — fall through to abort
			}
		}
		return &ExecutorResult{
			Output:   fmt.Sprintf("Aborted: tool '%s' output was truncated %d times consecutively by max output token limit", truncAction.Name, e.consecutiveTruncationCount),
			Steps:    state.allSteps,
			Finished: false,
		}, actionNone
	}

	truncObs := fmt.Sprintf(truncationMessage, truncAction.Name)
	e.emitter.ExecutorDiagnostic(state.stepNum, "truncation_detected", map[string]any{"tool": truncAction.Name, "consecutive": e.consecutiveTruncationCount})

	step := Step{
		Thought: thought,
		// This step is the ONLY step materialized for its response (the loop
		// continues; processToolCalls never runs for it), so it is the step
		// BuildPrompt consumes reasoning items from — it renders standalone
		// (ResponseGroup 0), where buildStandaloneMessages reads its items
		// directly, not via a groupSteps[0] slot. The response's items must
		// ride it or the encrypted reasoning chain is silently lost for
		// every max_tokens-truncated tool-call turn.
		ReasoningItems:   resp.Message.ReasoningItems,
		ThinkingBlocks:   resp.Message.ThinkingBlocks,
		ReasoningContent: resp.Message.ReasoningContent,
		Action:           truncAction,
		Observation:      truncObs,
		// IsError marks this as a non-result: the tool call was NOT executed
		// (it was truncated by the max output token limit). This prevents the
		// mutation gate from counting an unexecuted write_file/edit_file as a
		// successful mutation (silent false success). Mirrors the HITL-reject path.
		IsError:    true,
		ErrorKind:  tools.ToolErrorExecution,
		TokensUsed: resp.Usage.InputTokens + resp.Usage.OutputTokens,
	}
	state.allSteps = append(state.allSteps, step)
	cw.AddStep(step)
	emitToolResultWithKind(e.emitter, state.stepNum, 0, len(truncObs), truncObs, true, tools.ToolErrorExecution)
	e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))
	return nil, actionContinue
}

// appendPendingStep records a tool call interrupted by a cooperative pause as
// the checkpoint's pending tail (ADR-160 §2; see Error Handling in
// specs/domains/orchestration/executor.md). The step carries what the
// completed path would have recorded — the action and, when carriesResponse
// is true (the response's first materialized step), the thought, reasoning
// and signed thinking blocks — plus the response's token usage and group id,
// with Pending set and no observation: the resume wave substitutes one
// before the trajectory is seeded or persisted, so nothing about the pause
// is written into the model's context. Appended to the result trajectory and
// the ContextWindow like every other step.
func (e *Executor) appendPendingStep(state *runState, cw ContextManager, resp *llm.ChatResponse, thought string, action llm.ToolCall, responseGroup int64, carriesResponse bool) {
	var stepThought, stepReasoning string
	var stepReasoningItems []llm.ReasoningItem
	var stepThinkingBlocks []llm.ThinkingBlock
	if carriesResponse {
		stepThought = thought
		stepReasoning = resp.Message.ReasoningContent
		stepReasoningItems = resp.Message.ReasoningItems
		stepThinkingBlocks = resp.Message.ThinkingBlocks
	}
	step := Step{
		Thought:          stepThought,
		ReasoningContent: stepReasoning,
		ReasoningItems:   stepReasoningItems,
		ThinkingBlocks:   stepThinkingBlocks,
		Action:           action,
		Pending:          true,
		TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		ResponseGroup:    responseGroup,
	}
	state.allSteps = append(state.allSteps, step)
	cw.AddStep(step)
}

// processToolCalls processes the entire tool call loop including all circuit breakers.
func (e *Executor) processToolCalls(ctx context.Context, resp *llm.ChatResponse, thought string, state *runState, cw ContextManager) (*ExecutorResult, loopAction, error) {
	toolCalls := resp.Message.ToolCalls

	// Generate ResponseGroup ID for multi-call responses
	var responseGroup int64
	if len(toolCalls) > 1 {
		e.responseGroupCounter++
		responseGroup = e.responseGroupCounter
	}
	state.responseGroup = responseGroup

	state.finishResult = nil
	state.circuitBreakerTriggered = false
	// The truncation→parse-error remedy is one-shot per response: a fresh
	// response starts with a clean latch (see processSingleToolCall).
	state.truncationParseHintEmitted = false

	for callIdx, action := range toolCalls {
		result, act, err := e.processSingleToolCall(ctx, action, callIdx, toolCalls, resp, thought, state, cw)
		if err != nil {
			// Propagate any result alongside the error so a cooperative pause
			// observed mid-tool-call can carry its resumable checkpoint up to
			// Run (which preserves it for ErrPaused). For every other error
			// the result is nil and Run discards it as before.
			return result, actionNone, err
		}
		if result != nil {
			return result, actionNone, nil
		}
		if act == actionBreak {
			break
		}
	} // end tool call loop

	// Finalize the step before returning a terminal result.
	if state.finishResult != nil {
		e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))
		return state.finishResult, actionNone, nil
	}

	return nil, actionNone, nil
}

// processSingleToolCall handles a single tool call within the tool call loop.
// It returns:
//   - (*ExecutorResult, actionNone, nil): caller should return the result immediately
//   - (nil, actionBreak, nil): caller should break the loop
//   - (nil, actionNone, nil): caller should continue to the next iteration
//   - (nil, actionNone, err): caller should propagate the error
func (e *Executor) processSingleToolCall(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	toolCalls []llm.ToolCall,
	resp *llm.ChatResponse,
	thought string,
	state *runState,
	cw ContextManager,
) (*ExecutorResult, loopAction, error) {
	responseGroup := state.responseGroup

	// --- Batch meta-tool: execute sub-calls sequentially ---
	// Must be FIRST — batch is intercepted before ToolCall emission so no
	// phantom "batch" tool card appears in the frontend.
	if action.Name == tools.ToolBatch {
		return e.processBatchTool(ctx, action, callIdx, toolCalls, resp, thought, state, cw)
	}
	// --- End batch handling ---

	// Check for finish tool (also before ToolCall emission). The terminal
	// handling is shared with the batch meta-tool's sub-call loop
	// (handleFinishCall below) so a finish wrapped inside a batch terminates
	// the run exactly as a direct one does — guards included. Dispatching a
	// batched finish to the registry instead would record its answer as an
	// ordinary tool observation, silently swallow the completion signal, and
	// keep the loop running past the model's answer.
	if action.Name == "finish" {
		return nil, e.handleFinishCall(ctx, action, callIdx, callIdx, callIdx == 0, resp, thought, responseGroup, state, cw), nil
	}

	// Emit tool call (AFTER batch/finish checks — meta-tools handle their own events).
	// For tool_result_read: display as "original_tool (cached)" in chat UI, and
	// carry the original call's args (fragment window overlaid) so the card
	// title shows the real file path / URL instead of the bare tool name.
	toolDisplayName, toolDisplayInput := action.Name, string(action.Input)
	if base, in, ok := e.resolveToolResultReadDisplay(action.Name, action.Input); ok {
		toolDisplayName, toolDisplayInput = base+" (cached)", in
	}
	toolCallID := emitToolCallWithID(e.emitter, state.stepNum, callIdx, toolDisplayName, toolDisplayInput, e.tools.GetToolSource(action.Name))

	// --- Circuit breaker: detect repeated identical tool calls ---
	// Placed AFTER batch/finish checks so meta-tools aren't subject to
	// repeat-detection — processBatchTool handles per-sub-call circuit breakers.
	if loopAct, execResult, err := e.checkRepeatIdenticalTool(ctx, action, callIdx, thought, resp, state, cw); loopAct != actionNone || execResult != nil {
		return execResult, loopAct, err
	}
	// --- End circuit breaker ---

	// --- HITL: allow consumer to intercept/modify tool calls ---
	input := action.Input
	if decision, decErr := e.hitl.OnToolCall(ctx, action.Name, input); decErr != nil {
		return nil, actionNone, fmt.Errorf("HITL handler error for tool %q: %w", action.Name, decErr)
	} else if decision != nil && !decision.Allow {
		reason := decision.Reason
		if reason == "" {
			reason = "rejected by user"
		}
		obs := fmt.Sprintf("[Tool call rejected: %s]", reason)
		// A successful edit earlier in this response group may have left
		// verification pending. When the rejected call is the final sibling,
		// flush it now while ctx is still live so a pause/cancel/step-limit at
		// the next boundary cannot discard the verification result.
		obs = e.runVerifyOnEditHook(ctx, action.Name, true, callIdx == len(toolCalls)-1, state, obs)
		emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(obs), obs, true, tools.ToolErrorExecution)
		// The rejected first call's step materializes as groupSteps[0]: the
		// response's reasoning (content and items — the encrypted chain a
		// stateless Responses backend re-emits) and its signed thinking
		// blocks must ride it, exactly as the executed path would carry
		// them. Gated like the reasoning fields: a rejected callIdx >= 1
		// must not duplicate the first materialized step's signature-bearing
		// blocks (the renderer reads groupSteps[0] only, but the step — and
		// any persistence built from it — would carry a duplicate).
		var rejectReasoningItems []llm.ReasoningItem
		rejectReasoning := ""
		var rejectThinkingBlocks []llm.ThinkingBlock
		if callIdx == 0 {
			rejectReasoning = resp.Message.ReasoningContent
			rejectReasoningItems = resp.Message.ReasoningItems
			rejectThinkingBlocks = resp.Message.ThinkingBlocks
		}
		step := Step{
			Thought:          thought,
			ReasoningContent: rejectReasoning,
			ReasoningItems:   rejectReasoningItems,
			ThinkingBlocks:   rejectThinkingBlocks,
			Action:           action,
			Observation:      obs,
			IsError:          true,
			ErrorKind:        tools.ToolErrorExecution,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			ResponseGroup:    responseGroup,
		}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)
		state.circuitBreakerTriggered = true
		return nil, actionNone, nil
	} else if decision != nil && len(decision.ModifiedInput) > 0 {
		input = decision.ModifiedInput
	}

	// --- Executor short-circuit cache: replay identical whitelisted discovery calls ---
	// An identical-input repeat of a whitelisted pure discovery tool
	// (shortCircuitCacheableTools) is served from the cache — cached
	// observation + "[unchanged since turn N]" — when no non-whitelisted tool
	// has executed since the cached result. Placed AFTER the repeat circuit
	// breaker (which still counts this call toward its thresholds, so a
	// consecutive identical loop is still nudged/aborted as before) and AFTER
	// HITL (so the key reflects the input that actually executes — a
	// HITL-modified input must not resolve an entry stored under the model's
	// original request). The replay skips execution and the truncation
	// pipeline entirely; see replayShortCircuitObservation.
	if _, cacheable := shortCircuitCacheableTools[action.Name]; cacheable {
		if entry, ok := e.lookupShortCircuitCache(action.Name, input); ok {
			if act := e.replayShortCircuitObservation(ctx, entry, action, callIdx, thought, resp, state, cw); act != actionNone {
				return nil, act, nil
			}
			return nil, actionNone, nil
		}
	}
	// --- End executor short-circuit cache ---

	// Execute the tool (task context should already be set by the caller)
	// Inject tool result cache into context so tool_result_read can access it.
	// Also inject per-tool truncation config for num_lines enforcement.
	execCtx := withToolCallID(ctx, toolCallID, action.Name, input)
	if e.toolCache != nil {
		execCtx = WithToolResultCache(execCtx, e.toolCache)
		execCtx = WithPerToolTruncation(execCtx, e.perToolTruncation)
	}
	result, err := e.executeToolCall(execCtx, action.Name, input)
	if err != nil {
		// Every arm below abandons the tool: its detached goroutine may still
		// be running, so treat the tool's side effects as having possibly
		// occurred even though the run does not record its step (the pause
		// arm is the one exception: it records the call as a pending step).
		// The whole short-circuit cache is invalidated for the same reason:
		// an abandoned execution must not leave a whitelisted observation
		// replayable as "[unchanged]" (mirrors the non-whitelisted
		// invalidation contract).
		e.shortCircuitCache = nil
		//
		// Cooperative pause observed while the tool was in flight: the tool
		// blocked long enough for the pause checker to trip at a watchdog
		// tick, or the tool itself reported the sentinel — an orchestration
		// tool (delegate/execute_plan) whose sub-results paused returns
		// agent.ErrPaused instead of a result (ADR-160 §2). Return the same
		// resumable, unfinished checkpoint the step-boundary pause produces
		// (see the boundary case in Run), so a paused task can be resumed
		// from state.allSteps. Because this arm returns a checkpoint, flush
		// a verification still pending from an earlier successful edit in
		// this group first — the checkpoint carries no pendingVerifyEdit, so
		// a resumed run would otherwise never verify the edit
		// (flushPendingVerifyOnEditAtCheckpoint).
		if isPauseError(err) {
			e.flushPendingVerifyOnEditAtCheckpoint(ctx, state)
			// ADR-160 §2: the interrupted call is part of the checkpoint —
			// the model's decision must survive the pause. Recorded as the
			// pending tail for the resume wave to substitute.
			e.appendPendingStep(state, cw, resp, thought, action, responseGroup, callIdx == 0)
			return &ExecutorResult{Steps: state.allSteps, Finished: false}, actionNone, ErrPaused
		}
		// A tool that exceeded its per-call ceiling: surface an error naming
		// the tool (errors.Is-matchable against ErrToolTimeout). This arm
		// returns no checkpoint, so a pending verification is deliberately NOT
		// flushed: with no consumer the note would be discarded, so running the
		// command would be pure wasted work.
		if isToolTimeoutError(err) {
			return nil, actionNone, fmt.Errorf("tool %q: %w", action.Name, ErrToolTimeout)
		}
		// Infrastructure error (including context cancellation/deadline): also
		// returns no checkpoint, so no verification is flushed (see above).
		return nil, actionNone, err
	}

	// Short-circuit cache bookkeeping for the completed execution: a
	// non-whitelisted tool invalidates the whole replay cache (its side
	// effects must be treated as having possibly occurred), a whitelisted
	// error evicts its own key (a cached success must not keep replaying
	// while the tool transiently fails). The replayable observation itself is
	// stored after processToolResult below.
	e.shortCircuitNoteExecution(action.Name, input, result.IsError)

	observation := result.Content
	e.repeat.lastIsError = result.IsError

	// Determine if the tool output is from an untrusted external source
	// for prompt injection defense wrapping in BuildPrompt().
	isUntrusted := e.tools.IsToolUntrusted(action.Name)

	// --- Fruitless result detector: consecutive minimal-result calls ---
	if loopAct, execResult, err := e.checkFruitlessResult(ctx, action, callIdx, observation, result, state, cw); loopAct != actionNone || execResult != nil {
		return execResult, loopAct, err
	}
	// --- End fruitless result detector ---

	// --- Same-tool repetition detector: same tool, varied args, similar results ---
	if loopAct, execResult, err := e.checkSameToolRepetition(ctx, action, callIdx, observation, result, state, cw); loopAct != actionNone || execResult != nil {
		return execResult, loopAct, err
	}
	// --- End same-tool repetition detector ---

	// Ensure non-empty observation for tool messages (OpenAI API requirement)
	if observation == "" {
		observation = "(no output)"
	}

	// --- Parse error tracker ---
	var parseAction loopAction
	var parseResult *ExecutorResult
	observation, parseAction, parseResult, err = e.checkParseErrors(ctx, action, callIdx, observation, result, state, cw)
	if err != nil {
		return nil, actionNone, err
	}
	if parseAction != actionNone {
		return parseResult, parseAction, nil
	}
	if parseResult != nil {
		return parseResult, actionNone, nil
	}
	// --- End parse error tracker ---

	// --- Validation error tracker (schema rejections) ---
	// A schema rejection is not a parse failure: the JSON parsed fine but
	// violates the tool's input schema (missing required parameter, wrong
	// type, unknown parameter). Tracked separately so both loops can trip
	// their own breakers without masking each other.
	{
		obs, valAction, valResult, valErr := e.checkValidationErrors(ctx, action, callIdx, observation, result, state, cw)
		if valErr != nil {
			return nil, actionNone, valErr
		}
		observation = obs
		if valAction != actionNone {
			return valResult, valAction, nil
		}
		if valResult != nil {
			return valResult, actionNone, nil
		}
	}
	// --- End validation error tracker ---

	observation, contractLimit := e.trackContractRejection(action, observation, result, state.stepNum)

	// Truncation parse-failure capture: a response that hit the
	// output-token limit can be cut off mid-tool-call, leaving the
	// arguments' JSON truncated — the registry reports exactly that as a
	// parse-error invalid_call (tools.ParseInputError renders the
	// parseInputErrorPrefix prefix). The prefix is checked here, BEFORE the
	// truncation pipeline may rewrite the observation; the remedy itself is
	// appended after ToolResult emission below (LLM context only).
	truncParseHintDue := resp.TruncatedByTokenLimit &&
		result.IsError &&
		result.ErrorKind == tools.ToolErrorInvalidCall &&
		strings.HasPrefix(observation, parseInputErrorPrefix)

	// Stage 1 + 2: truncation, caching, token budget (shared helper).
	// Pass the EFFECTIVE input (post-HITL modification): the cache entry's
	// file-backed metadata (FilePath/FileBacked) and display args must
	// describe the call that actually executed — a HITL-rewritten path read
	// by the tool — not the model's original request, or tool_result_read
	// would stream from a file the tool never read.
	var cacheHash string
	observation, cacheHash = e.processToolResult(execCtx, observation, result.Content, action.Name, input, cw)

	// Short-circuit cache store: the observation is now FINAL (truncation
	// notices and cache-hash nudges included), so a successful whitelisted
	// call becomes replayable verbatim — preserving the cache-on-truncate
	// invariant on replay without re-running the truncation pipeline.
	e.shortCircuitStoreResult(action.Name, input, state.stepNum, observation, cacheHash, result.IsError)

	// Verify-on-edit hook: after the last call of a group containing at
	// least one successful write_file/edit_file, run the configured
	// verification command once and append its output as a system note.
	// Runs BEFORE ToolResult emission so both the frontend and the LLM
	// context see the verification output.
	observation = e.runVerifyOnEditHook(ctx, action.Name, result.IsError, contractLimit || callIdx == len(toolCalls)-1, state, observation)

	// Emit tool result, carrying the result's typed error class (invalid_call
	// for a schema/parse/lookup rejection, execution for a tool that ran and
	// failed, "" for an unclassified error or a success) plus the result's
	// image blocks when it returned any (screenshots, rendered previews).
	emitToolResultFull(e.emitter, state.stepNum, callIdx, len(observation), observation, result.IsError, result.ErrorKind, result.Images)

	// Truncation parse-failure remedy: appended AFTER ToolResult emission
	// intentionally — the emitted event stays clean, only the LLM-bound
	// observation is enriched (same pattern as the pre-compaction nudge
	// below). At most one per response even with several failed calls
	// (truncationParseHintEmitted latch, reset per response in
	// processToolCalls).
	if truncParseHintDue && !state.truncationParseHintEmitted {
		state.truncationParseHintEmitted = true
		observation += "\n\n" + truncationParseHint
	}

	// Pre-compaction nudge: warn LLM when context pressure enters danger zone.
	// NOTE: The nudge is appended AFTER ToolResult emission intentionally — it is
	// only for LLM context (stored in Step.Observation), not for frontend display.
	// Only on the last tool call in the response, so the nudge appears once at the end.
	if callIdx == len(toolCalls)-1 && e.preWarningPercent > 0 && !state.preCompactionNudgeEmitted {
		fill := cw.CheckFill()
		if fill.Status == "ok" && fill.Percent >= float64(e.preWarningPercent) {
			if vulnerable := cw.VulnerableOutputs(); len(vulnerable) > 0 {
				observation += "\n\n" + formatPreCompactionNudge(fill.Percent, vulnerable)
				state.preCompactionNudgeEmitted = true
				e.emitter.ExecutorDiagnostic(state.stepNum, "pre_compaction_nudge", map[string]any{
					"fill_percent":     fill.Percent,
					"vulnerable_count": len(vulnerable),
				})
			}
		}
	}

	// Checklist batching detector: when an update_checklist call marks more
	// than one previously-unchecked item complete at once (and it is not the
	// first update for the step), append a correction to the observation;
	// exactly one newly-checked item earns brief reinforcement. Like the
	// pre-compaction nudge this is appended AFTER ToolResult emission and is
	// for LLM context only (it does not appear as a separate frontend message).
	if e.checklistGateEnabled && state.checklistAvailable &&
		action.Name == "update_checklist" && !result.IsError {
		if suffix := e.checklistBatchingSuffix(state, action.Input); suffix != "" {
			observation += "\n\n" + suffix
		}
	}

	// Create step - only first tool call in the group carries the Thought
	stepThought := ""
	stepReasoning := ""
	var stepReasoningItems []llm.ReasoningItem
	var stepThinkingBlocks []llm.ThinkingBlock
	if callIdx == 0 {
		stepThought = thought
		stepReasoning = resp.Message.ReasoningContent
		stepReasoningItems = resp.Message.ReasoningItems
		// Same gate as the reasoning fields: the signed thinking blocks are
		// carried by the group's first materialized step only — a later
		// sibling copying them would persist duplicate signature-bearing
		// blocks (the renderer reads groupSteps[0] only; a lone multi-block
		// step renders standalone and would emit the same signed pair twice).
		stepThinkingBlocks = resp.Message.ThinkingBlocks
	}
	step := Step{
		Thought:          stepThought,
		ReasoningContent: stepReasoning,
		ReasoningItems:   stepReasoningItems,
		ThinkingBlocks:   stepThinkingBlocks,
		Action:           action,
		Observation:      observation,
		IsUntrusted:      isUntrusted,
		IsError:          result.IsError,
		ErrorKind:        result.ErrorKind,
		CacheHash:        cacheHash,
		Images:           result.Images,
		TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		ResponseGroup:    responseGroup,
	}
	state.allSteps = append(state.allSteps, step)

	// Add step to context window
	cw.AddStep(step)

	if contractLimit {
		return nil, e.handleContractRejectionLimit(ctx, action.Name, state, cw), nil
	}

	// Stop-tool terminator: a successful call to a host-designated stop tool
	// ends the run HERE (Finished=true, the call's observation as the output)
	// instead of continuing to the next step. See Executor.stopTools /
	// SetStopTools. The helper also applies the finish guard, so a stop tool
	// cannot bypass the pending-async-join gate.
	if act := e.stopToolTermination(ctx, action.Name, observation, thought, result.IsError, resp, state, cw); act != actionNone {
		return nil, act, nil
	}

	return nil, actionNone, nil
}

// handleFinishCall processes the inline finish tool call — the terminal path
// shared by the standalone dispatch (processSingleToolCall) and the batch
// meta-tool's sub-call loop (processBatchTool). Sharing it guarantees a
// finish wrapped inside a batch terminates the run with the same guards,
// gates, and bookkeeping as a direct finish — setting state.finishResult and
// stopping the loop — instead of being dispatched to the registry as an
// ordinary tool, which would record the answer as a plain observation,
// silently swallow the completion signal, and bypass the guard/mutation/
// checklist gates (the same reason stopToolTermination is shared: batching a
// terminator must not defeat it).
//
// callIdx is the finish call's position in the response's tool-call array;
// emitIdx is the emitter index for the ToolResult event (the standalone
// index, or the batch sub-call's offset space); firstMaterialized reports
// whether no earlier step of this response has been materialized yet. The
// response's thought and reasoning ride the steps this helper appends only
// when firstMaterialized is true — then the step is the response's only
// materialized step and buildStandaloneMessages reads its thought/items
// directly; with earlier materialized steps the first step already carries
// them, and a copy would duplicate the assistant turn and re-emit the same
// reasoning-item IDs to the backend.
//
// It always returns actionBreak: after setting state.finishResult on
// acceptance, and after installing a gate nudge (guard/mutation/checklist)
// that asks the model to retry.
func (e *Executor) handleFinishCall(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	emitIdx int,
	firstMaterialized bool,
	resp *llm.ChatResponse,
	thought string,
	responseGroup int64,
	state *runState,
	cw ContextManager,
) loopAction {
	// Finish guard: allow the caller (e.g. the Conductor) to reject
	// finish when preconditions are not met (e.g. pending async
	// delegations). If the guard returns an error, inject a nudge and
	// retry instead of accepting finish.
	if e.finishGuard != nil {
		if guardErr := e.finishGuard(ctx); guardErr != nil {
			// The nudge renders standalone (ResponseGroup 0). Carry the
			// response's thought and reasoning items exactly when finish is
			// the response's FIRST materialized call — then this nudge is
			// the response's only materialized step, and
			// buildStandaloneMessages reads its thought and items directly,
			// so the assistant turn and the encrypted chain survive. With
			// earlier materialized steps, the first step already carries
			// them, and a copy here would duplicate the assistant turn and
			// re-emit the same reasoning-item IDs to the backend.
			var nudgeItems []llm.ReasoningItem
			var nudgeThinkingBlocks []llm.ThinkingBlock
			nudgeThought := ""
			if firstMaterialized {
				nudgeItems = resp.Message.ReasoningItems
				nudgeThinkingBlocks = resp.Message.ThinkingBlocks
				nudgeThought = thought
			}
			nudgeStep := Step{
				Thought:        nudgeThought,
				UserNudge:      guardErr.Error(),
				ReasoningItems: nudgeItems,
				ThinkingBlocks: nudgeThinkingBlocks,
				TokensUsed:     resp.Usage.InputTokens + resp.Usage.OutputTokens,
			}
			state.allSteps = append(state.allSteps, nudgeStep)
			cw.AddStep(nudgeStep)
			e.emitter.ExecutorDiagnostic(state.stepNum, "finish_guard_rejected", map[string]any{"reason": guardErr.Error()})
			// A guard-rejected finish invalidates any earlier intercepted
			// completion declaration: salvaging it at the budget boundary
			// would end the run past the very precondition the guard just
			// enforced (e.g. pending async delegations).
			state.pendingFinishAnswer = ""
			return actionBreak // retry — the guard rejection is a nudge, not an error
		}
	}

	// Parse answer from input
	var params struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal(action.Input, &params); err != nil {
		params.Answer = string(action.Input) // fallback
	}

	// Emit finishing event so the frontend can show "Finishing..." status
	// instead of "Running tool: finish".
	e.emitter.Finishing(state.stepNum, params.Answer)

	// Mutation gate: if this step requires mutations, check whether any
	// mutating tool was successfully executed. If not, inject a nudge on
	// the first attempt and reject finish. On the second attempt, accept
	// finish but mark the step as not finished (Finished: false) so the
	// orchestrator triggers reflection/replan instead of recording success.
	if e.mutationRequired && !e.hasMutatingToolExecuted(state) && !e.mutationNudgeAttempted {
		e.mutationNudgeAttempted = true
		// Same first-materialized-carry rule as the finish-guard nudge above.
		var nudgeItems []llm.ReasoningItem
		var nudgeThinkingBlocks []llm.ThinkingBlock
		nudgeThought := ""
		if firstMaterialized {
			nudgeItems = resp.Message.ReasoningItems
			nudgeThinkingBlocks = resp.Message.ThinkingBlocks
			nudgeThought = thought
		}
		nudgeStep := Step{
			Thought:        nudgeThought,
			UserNudge:      executorMutationNudge,
			ReasoningItems: nudgeItems,
			ThinkingBlocks: nudgeThinkingBlocks,
			TokensUsed:     resp.Usage.InputTokens + resp.Usage.OutputTokens,
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		e.emitter.ExecutorDiagnostic(state.stepNum, "mutation_gate_nudge", map[string]any{
			"reason": "finish_without_mutation",
		})
		return actionBreak // retry — LLM should now make changes or justify
	}

	// Budget edge: both checklist gates below nudge by injecting a retry,
	// and a retry costs a step. They stand down on the step the current
	// budget ends on (stepNum == effectiveMaxSteps — after an AllowOnce
	// grant that step is itself the granted one; AllowMore-granted steps
	// below the new budget keep the gates active), so finishing with a
	// missing or dirty checklist cannot spend budget the run no longer has;
	// finish is accepted directly and open checklist items are auto-closed
	// in the acceptance path below. With unlimited steps a retry always
	// fits, so the gates stay active.
	budgetAllowsChecklistNudge := state.unlimitedSteps || state.stepNum < state.effectiveMaxSteps

	// Checklist gate (Enf-1): a non-trivial step must have at least one
	// update_checklist call. Trivial steps (≤ checklistTrivialThreshold
	// productive tool calls) are exempt. The gate is a soft nudge: after
	// one attempt, finish is accepted regardless.
	if e.checklistGateEnabled && state.checklistAvailable &&
		budgetAllowsChecklistNudge &&
		!e.hasChecklistUpdate(state) &&
		e.countProductiveToolCalls(state) > checklistTrivialThreshold &&
		!e.checklistMissingNudgeAttempted {
		e.checklistMissingNudgeAttempted = true
		// Same first-materialized-carry rule as the finish-guard nudge above.
		var nudgeItems []llm.ReasoningItem
		var nudgeThinkingBlocks []llm.ThinkingBlock
		nudgeThought := ""
		if firstMaterialized {
			nudgeItems = resp.Message.ReasoningItems
			nudgeThinkingBlocks = resp.Message.ThinkingBlocks
			nudgeThought = thought
		}
		nudgeStep := Step{
			Thought:        nudgeThought,
			UserNudge:      executorChecklistMissingNudge,
			ReasoningItems: nudgeItems,
			ThinkingBlocks: nudgeThinkingBlocks,
			TokensUsed:     resp.Usage.InputTokens + resp.Usage.OutputTokens,
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		e.emitter.ExecutorDiagnostic(state.stepNum, "checklist_gate_nudge", map[string]any{
			"reason": "finish_without_checklist",
		})
		// The guard already approved this completion; record its answer so
		// a budget deny at the boundary can complete the run with it
		// instead of a partial, empty-output result.
		state.pendingFinishAnswer = params.Answer
		return actionBreak // retry — LLM should call update_checklist or justify
	}

	// Checklist gate (Enf-2): if the last checklist has unchecked items,
	// nudge the agent to complete them or explicitly justify skipping.
	// Stands down on the budget edge (see budgetAllowsChecklistNudge above);
	// an accepted finish auto-closes the open items below instead.
	if e.checklistGateEnabled && state.checklistAvailable &&
		budgetAllowsChecklistNudge &&
		!e.checklistUncheckedNudgeAttempted {
		if unchecked := e.lastChecklistUnchecked(state); unchecked > 0 {
			e.checklistUncheckedNudgeAttempted = true
			// Same first-materialized-carry rule as the finish-guard nudge above.
			var nudgeItems []llm.ReasoningItem
			var nudgeThinkingBlocks []llm.ThinkingBlock
			nudgeThought := ""
			if firstMaterialized {
				nudgeItems = resp.Message.ReasoningItems
				nudgeThinkingBlocks = resp.Message.ThinkingBlocks
				nudgeThought = thought
			}
			nudgeStep := Step{
				Thought:        nudgeThought,
				UserNudge:      fmt.Sprintf(executorChecklistUncheckedNudge, unchecked),
				ReasoningItems: nudgeItems,
				ThinkingBlocks: nudgeThinkingBlocks,
				TokensUsed:     resp.Usage.InputTokens + resp.Usage.OutputTokens,
			}
			state.allSteps = append(state.allSteps, nudgeStep)
			cw.AddStep(nudgeStep)
			e.emitter.ExecutorDiagnostic(state.stepNum, "checklist_unchecked_nudge", map[string]any{
				"reason":    "finish_with_unchecked_checklist",
				"unchecked": unchecked,
			})
			// The guard already approved this completion; record its answer
			// so a budget deny at the boundary can complete the run with it
			// instead of a partial, empty-output result.
			state.pendingFinishAnswer = params.Answer
			return actionBreak // retry — LLM should complete or justify
		}
	}

	stepThought := ""
	stepReasoning := ""
	var stepReasoningItems []llm.ReasoningItem
	var stepThinkingBlocks []llm.ThinkingBlock
	if firstMaterialized {
		stepThought = thought
		stepReasoning = resp.Message.ReasoningContent
		stepReasoningItems = resp.Message.ReasoningItems
		// Same gate as the reasoning fields (see the executed path in
		// processSingleToolCall): blocks ride the response's first
		// materialized step only.
		stepThinkingBlocks = resp.Message.ThinkingBlocks
	}
	step := Step{
		Thought:          stepThought,
		ReasoningContent: stepReasoning,
		ReasoningItems:   stepReasoningItems,
		ThinkingBlocks:   stepThinkingBlocks,
		Action:           action,
		TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
		ResponseGroup:    responseGroup,
	}
	state.allSteps = append(state.allSteps, step)

	// Verify-on-edit hook: when the model finishes in the same response
	// group as an edit, the pending verification still runs and its note
	// is attached to the finish observation (and the final output) so the
	// verification result is recorded rather than silently dropped. Finish
	// terminates the run, so it is always the last call of its response.
	params.Answer = e.runVerifyOnEditHook(ctx, action.Name, false, true, state, params.Answer)

	// finish is never an error result: no class to carry.
	emitToolResultWithKind(e.emitter, state.stepNum, emitIdx, len(params.Answer), params.Answer, false, "")

	// If mutation gate was triggered (nudge attempted) but still no mutation,
	// mark as not finished so the orchestrator treats this as a failure.
	// Output keeps the model's answer (it is a genuine answer, just without a
	// mutation); AbortReason carries a short, structured cause so consumers
	// that surface a failure reason (RunSubAgent) don't mistake the answer
	// prose for the abort cause.
	finished := true
	abortReason := ""
	if e.mutationRequired && !e.hasMutatingToolExecuted(state) {
		finished = false
		abortReason = "finish rejected: required mutation was not performed"
		e.emitter.ExecutorDiagnostic(state.stepNum, "mutation_gate_rejected", map[string]any{
			"reason": "finish_without_mutation_after_nudge",
		})
	}

	// Auto-close: an accepted finish must not leave the last checklist
	// dirty. When the Enf-2 nudge stood down on the budget edge (above), or
	// the model ignored it and the second finish was accepted, close the
	// open items here through the same StepTodoUpdateFunc seam the
	// update_checklist tool uses — the callback emits the live event and
	// replaces the persisted row, so a reload reproduces the terminal state.
	// A step that did not genuinely finish (mutation-gate rejection →
	// Finished=false) keeps its truthful unchecked items for the replan.
	if finished {
		e.autocompleteChecklistAtFinish(ctx, state)
	}

	state.finishResult = &ExecutorResult{
		Output:      params.Answer,
		Steps:       state.allSteps,
		Finished:    finished,
		AbortReason: abortReason,
	}
	return actionBreak // stop processing further tool calls
}

// stopToolTermination decides whether a just-executed tool call is a
// host-designated stop tool that must end the run — the "turn terminator"
// distinct from the inline finish tool (see Executor.stopTools / SetStopTools).
//
// It returns actionNone when the call is not a successful stop tool (the caller
// continues the loop as usual). Otherwise it either terminates the run — setting
// state.finishResult with Finished=true and the call's observation as the output
// — or, when the installed finish guard rejects the termination, injects the
// guard's nudge step and returns actionBreak so the caller retries the action
// (the run does NOT terminate). The guard mirrors the finish path: a stop tool
// is a terminal boundary exactly like finish, so it must not bypass the
// pending-async-delegation join gate (that gate exists precisely to stop
// background work from being silently abandoned — a goal turn that ends on a
// verdict while subagents are still running would otherwise re-open exactly that
// failure mode). The mutation and checklist gates, by contrast, are NOT applied
// here: a stop tool is a host-declared turn terminator, not a model-authored
// finish (see SetStopTools).
//
// A FAILED stop-tool call (isError) never terminates the run; the caller returns
// the error observation to the model as usual.
//
// Shared by processSingleToolCall and processBatchTool so a stop tool terminates
// the run whether the model calls it standalone or inside a batch.
func (e *Executor) stopToolTermination(
	ctx context.Context,
	toolName, observation, thought string,
	isError bool,
	resp *llm.ChatResponse,
	state *runState,
	cw ContextManager,
) loopAction {
	if isError {
		return actionNone
	}
	if _, stop := e.stopTools[toolName]; !stop {
		return actionNone
	}

	if e.finishGuard != nil {
		if guardErr := e.finishGuard(ctx); guardErr != nil {
			nudgeStep := Step{
				// Thought deliberately NOT carried: the stop-tool step itself
				// was already appended by the caller (carrying the response's
				// thought whenever it is the response's first materialized
				// step), so this nudge is never the response's first
				// materialized step — a copy here would render a duplicate
				// standalone assistant turn ahead of the guard nudge.
				//
				// ReasoningItems deliberately NOT carried for the same
				// reason: the step for the stop tool itself was already
				// appended (carrying the response's items whenever it is the
				// group's first step), or an earlier sibling already carries
				// them as groupSteps[0] — this nudge renders standalone
				// (ResponseGroup 0), so a copy here would re-emit the same
				// reasoning-item IDs to the backend.
				UserNudge:  guardErr.Error(),
				TokensUsed: resp.Usage.InputTokens + resp.Usage.OutputTokens,
			}
			state.allSteps = append(state.allSteps, nudgeStep)
			cw.AddStep(nudgeStep)
			e.emitter.ExecutorDiagnostic(state.stepNum, "stop_tool_guard_rejected", map[string]any{"tool": toolName, "reason": guardErr.Error()})
			return actionBreak // retry — the guard rejection is a nudge, not a termination
		}
	}

	e.emitter.ExecutorDiagnostic(state.stepNum, "stop_tool_terminated", map[string]any{"tool": toolName})
	state.finishResult = &ExecutorResult{
		Output:   observation,
		Steps:    state.allSteps,
		Finished: true,
		// Summary carries the model's own final text (the assistant message for
		// the response that made the call). A stop tool has no `answer` argument
		// like finish, so Output alone would be only the tool's short
		// confirmation; Summary preserves the turn's modeled output for callers
		// that need it (the goal loop seeds the independent verifier from it).
		Summary: thought,
	}
	return actionBreak
}

// maxBatchRejectionExcerpt bounds the verbatim input excerpt embedded per
// sub-call in a batch pre-flight rejection. The excerpt shows the model its
// own wrong arguments next to the schema digest so it can diff the two and
// fix the resend; oversized payloads are cut on a UTF-8 rune boundary with
// an explicit marker so a truncated value is never mistaken for the whole.
const maxBatchRejectionExcerpt = 600

// truncateBatchInputExcerpt renders a batch sub-call's raw input for a
// pre-flight rejection observation: the verbatim payload, bounded to
// maxBatchRejectionExcerpt bytes and cut back to a UTF-8 rune boundary
// (tool arguments routinely carry non-ASCII text) with a "...(truncated)"
// marker appended when the cut fires.
func truncateBatchInputExcerpt(input json.RawMessage) string {
	s := string(input)
	if len(s) <= maxBatchRejectionExcerpt {
		return s
	}
	end := maxBatchRejectionExcerpt
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "...(truncated)"
}

// processBatchTool handles the batch meta-tool by executing each sub-call
// sequentially through the full tool execution pipeline.
func (e *Executor) processBatchTool(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	toolCalls []llm.ToolCall,
	resp *llm.ChatResponse,
	thought string,
	state *runState,
	cw ContextManager,
) (*ExecutorResult, loopAction, error) {
	responseGroup := state.responseGroup

	// Parse batch input.
	var batchInput struct {
		Calls []struct {
			Tool  string          `json:"tool"`
			Input json.RawMessage `json:"input"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(action.Input, &batchInput); err != nil {
		obs := fmt.Sprintf("batch parse error: %v", err)
		e.emitter.ToolCall(state.stepNum, callIdx, action.Name, string(action.Input), e.tools.GetToolSource(action.Name))
		emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(obs), obs, true, tools.ToolErrorInvalidCall)
		// The reasoning carry is deliberately UNGATED: safe whether or not
		// this step ends up first — buildGroupedMessages reads items only
		// from groupSteps[0] and ignores a non-first step's items, so a
		// later-call batch's carry is inert, while a first-call batch (or a
		// standalone one) NEEDS it as the group's only source of the
		// response's items.
		step := Step{
			Thought:          thought,
			ReasoningContent: resp.Message.ReasoningContent,
			ReasoningItems:   resp.Message.ReasoningItems,
			ThinkingBlocks:   resp.Message.ThinkingBlocks,
			Action:           action,
			Observation:      obs,
			IsError:          true,
			ErrorKind:        tools.ToolErrorInvalidCall,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			ResponseGroup:    responseGroup,
		}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)
		return nil, actionNone, nil
	}

	// Empty calls array — emit a result instead of silently doing nothing.
	if len(batchInput.Calls) == 0 {
		obs := "batch: no calls provided (empty calls array)"
		e.emitter.ToolCall(state.stepNum, callIdx, action.Name, string(action.Input), e.tools.GetToolSource(action.Name))
		// An empty batch violates the meta-tool's own input contract before
		// any sub-call runs — the same invalid-call class as a parse error.
		emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(obs), obs, true, tools.ToolErrorInvalidCall)
		// Ungated reasoning carry — same read-only-when-not-first rationale
		// as the parse-error branch above: needed when this step is the
		// group's first, inert otherwise.
		step := Step{
			Thought:          thought,
			ReasoningContent: resp.Message.ReasoningContent,
			ReasoningItems:   resp.Message.ReasoningItems,
			ThinkingBlocks:   resp.Message.ThinkingBlocks,
			Action:           action,
			Observation:      obs,
			IsError:          true,
			ErrorKind:        tools.ToolErrorInvalidCall,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			ResponseGroup:    responseGroup,
		}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)
		return nil, actionNone, nil
	}

	// Whole-batch repeat detection: the batch meta-call itself (its name plus
	// the full calls array) is the dedup key, tracked in the batch namespace
	// so the per-sub-call updates inside the loop below cannot reset it
	// between two identical batches. A model resending the same batch — valid
	// or rejected by pre-flight — rides the same nudge/reprieve/abort ladder
	// as a repeated standalone call. The batch-level tool card is emitted
	// only when the breaker intercepts (valid batches deliberately stay
	// card-free), keeping the emitted ToolResult paired with a ToolCall.
	if loopAct, execResult, err := e.checkBatchRepeatIdentical(ctx, action, callIdx, thought, resp, state, cw, func() {
		e.emitter.ToolCall(state.stepNum, callIdx, action.Name, string(action.Input), e.tools.GetToolSource(action.Name))
	}); loopAct != actionNone || execResult != nil {
		return execResult, loopAct, err
	}

	// Pre-flight: validate EVERY sub-call input BEFORE executing anything.
	// A batch carrying structurally invalid sub-call input must not execute a
	// valid prefix: the prefix's side effects would land, the model would
	// never learn the invalid tail was skipped, and resending the batch would
	// double-execute the prefix. Instead, ONE aggregated rejection lists
	// every offending index with its rendered reason and a truncated
	// verbatim excerpt of the model's own input (so it can diff its args
	// against the schema digest) — each carrying the schema digest
	// (required parameters, types, minimal example) — and nothing
	// runs. Validation mirrors exactly what the registry's Execute enforces
	// per sub-call (category-aware key admission), so a batch that passes
	// pre-flight cannot fail validation later. When the tool source does not
	// expose schema validation (test fakes), pre-flight is skipped fail-open
	// and per-call validation remains the only gate.
	if validator, ok := e.tools.(batchInputValidator); ok {
		rejections := make([]string, 0, len(batchInput.Calls))
		for i, sub := range batchInput.Calls {
			// A nested batch is handled by its own guard inside the loop
			// below (an implementation-internal message, not a schema
			// matter); skip it here so the aggregate stays purely about
			// schema violations.
			if sub.Tool == tools.ToolBatch {
				continue
			}
			if err := validator.ValidateInput(sub.Tool, sub.Input); err != nil {
				rejections = append(rejections, fmt.Sprintf("- calls[%d] (%q): %v\n  your input: %s",
					i, sub.Tool, err, truncateBatchInputExcerpt(sub.Input)))
			}
		}
		if len(rejections) > 0 {
			obs := fmt.Sprintf("batch rejected: no sub-call was executed because %d of %d sub-call inputs failed schema validation. Fix the calls listed below and resend the ENTIRE batch.\n%s",
				len(rejections), len(batchInput.Calls), strings.Join(rejections, "\n"))
			e.emitter.ToolCall(state.stepNum, callIdx, action.Name, string(action.Input), e.tools.GetToolSource(action.Name))
			// The rejection is itself a validation signature: run it through
			// the validation circuit breaker so a model looping on DIFFERENT
			// invalid batches still trips a breaker even though no two
			// batches are identical. The repeat tracker's error-lowering is
			// deliberately NOT armed here — the validation breaker owns
			// rejection escalation, keeping the batch rhythm at the
			// configured nudge/abort counts. It carries the invalid-call class
			// because every sub-call was rejected on its input shape before
			// anything ran.
			rejection := tools.InvalidCallResult("%s", obs)
			obs, valAct, valResult, valErr := e.checkValidationErrors(ctx, action, callIdx, obs, rejection, state, cw)
			if valErr != nil {
				return nil, actionNone, valErr
			}
			if valAct != actionNone {
				return valResult, valAct, nil
			}
			if valResult != nil {
				return valResult, actionNone, nil
			}
			emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(obs), obs, true, rejection.ErrorKind)
			// Ungated reasoning carry — same read-only-when-not-first
			// rationale as the parse-error branch above: needed when this
			// step is the group's first, inert otherwise.
			step := Step{
				Thought:          thought,
				ReasoningContent: resp.Message.ReasoningContent,
				ReasoningItems:   resp.Message.ReasoningItems,
				ThinkingBlocks:   resp.Message.ThinkingBlocks,
				Action:           action,
				Observation:      obs,
				IsError:          true,
				ErrorKind:        rejection.ErrorKind,
				TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
				ResponseGroup:    responseGroup,
			}
			state.allSteps = append(state.allSteps, step)
			cw.AddStep(step)
			return nil, actionNone, nil
		}
	}

	// Use unique index space for batch sub-calls to avoid collisions
	// with standalone tool call indices in the emitter's localToolIDs map.
	// The +1 keeps the batch space entirely above the standalone range
	// (0..N-1) even when the batch is the response's FIRST call
	// (callIdx == 0): a base of callIdx*batchIndexBase would put that
	// batch's sub-calls at 0, 1, 2, … — colliding with any sibling call
	// emitted at its own standalone position.
	baseIdx := (callIdx + 1) * batchIndexBase

	for subIdx, sub := range batchInput.Calls {
		effectiveIdx := baseIdx + subIdx
		// The ID must be unique across the whole conversation history: these
		// steps are replayed to the API as assistant tool_calls matched with
		// tool results by ID, and duplicate IDs (e.g. from two batch calls in
		// different steps) can cause provider-side 400 errors. Include the
		// step number and the batch call index to guarantee uniqueness.
		subCall := llm.ToolCall{
			ID:    fmt.Sprintf("batch_%d_%d_sub_%d", state.stepNum, callIdx, subIdx),
			Name:  sub.Tool,
			Input: sub.Input,
		}

		// Explicit nested-batch guard — produce a clear error rather than
		// letting the registry return an implementation-internal message.
		if subCall.Name == tools.ToolBatch {
			obs := "error: batch cannot be nested inside another batch call"
			batchedName := "batch (batched)"
			e.emitter.ToolCall(state.stepNum, effectiveIdx, batchedName, string(sub.Input), e.tools.GetToolSource(sub.Tool))
			emitToolResultWithKind(e.emitter, state.stepNum, effectiveIdx, len(obs), obs, true, tools.ToolErrorInvalidCall)
			// The first step of the batch group carries the response's
			// thought and reasoning items (see the success path below) — a
			// rejected FIRST sub-call still materializes as groupSteps[0],
			// so the assistant turn and the encrypted reasoning chain must
			// ride it. Later sub-calls gate the thought exactly like the
			// success path: with a lone batch (ResponseGroup 0) every
			// sub-call step renders standalone, so an ungated copy here
			// would emit the response's thought twice.
			var guardReasoningItems []llm.ReasoningItem
			var guardThinkingBlocks []llm.ThinkingBlock
			guardReasoning := ""
			guardThought := ""
			if subIdx == 0 && callIdx == 0 {
				guardReasoning = resp.Message.ReasoningContent
				guardReasoningItems = resp.Message.ReasoningItems
				guardThought = thought
				guardThinkingBlocks = resp.Message.ThinkingBlocks
			}
			step := Step{
				Thought:          guardThought,
				ReasoningContent: guardReasoning,
				ReasoningItems:   guardReasoningItems,
				ThinkingBlocks:   guardThinkingBlocks,
				Action:           subCall,
				Observation:      obs,
				IsUntrusted:      false,
				IsError:          true,
				ErrorKind:        tools.ToolErrorInvalidCall,
				TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
				ResponseGroup:    responseGroup,
			}
			state.allSteps = append(state.allSteps, step)
			cw.AddStep(step)
			continue
		}

		// A finish sub-call is a terminator exactly like the standalone
		// path's: intercept it BEFORE any dispatch or emission so the
		// completion signal is honored — via the shared handleFinishCall,
		// with the same finish guard / mutation / checklist gates — instead
		// of being executed as an ordinary tool. Dispatching it to the
		// registry would record the answer as a plain observation, set
		// neither Finished nor Output, and keep the run going past the
		// model's final answer. firstMaterialized is true only when no
		// earlier sub-call (or earlier sibling call) has materialized a
		// step for this response yet — only then may the response's
		// thought/reasoning ride the steps the helper appends.
		if subCall.Name == "finish" {
			return nil, e.handleFinishCall(ctx, subCall, callIdx, effectiveIdx, callIdx == 0 && subIdx == 0, resp, thought, responseGroup, state, cw), nil
		}

		// Emit tool call with "(batched)" suffix. A tool_result_read sub-call is
		// resolved against the cache the same way standalone calls are, so the
		// card reads "original_tool (batched)" with the original args rather
		// than "tool_result_read (batched)" with hash-only args.
		batchedName, batchedInput := sub.Tool+" (batched)", string(sub.Input)
		if base, in, ok := e.resolveToolResultReadDisplay(sub.Tool, sub.Input); ok {
			batchedName, batchedInput = base+" (batched)", in
		}
		toolCallID := emitToolCallWithID(e.emitter, state.stepNum, effectiveIdx, batchedName, batchedInput, e.tools.GetToolSource(sub.Tool))

		// Circuit breaker: repeat identical tool call.
		if loopAct, execResult, err := e.checkRepeatIdenticalTool(ctx, subCall, effectiveIdx, thought, resp, state, cw); loopAct != actionNone || execResult != nil {
			return execResult, loopAct, err
		}

		execCtx := ctx
		// --- HITL: allow consumer to intercept/modify batch sub-calls ---
		var result tools.ToolResult
		var execErr error
		subInput := subCall.Input
		if decision, decErr := e.hitl.OnToolCall(ctx, subCall.Name, subInput); decErr != nil {
			result = tools.ToolResult{Content: fmt.Sprintf("HITL handler error for tool %q: %v", subCall.Name, decErr), IsError: true, ErrorKind: tools.ToolErrorExecution}
		} else if decision != nil {
			if !decision.Allow {
				reason := decision.Reason
				if reason == "" {
					reason = "rejected by user"
				}
				obs := fmt.Sprintf("[Tool call rejected: %s]", reason)
				// Match standalone calls: if this rejected sub-call closes the
				// response group, flush verification pending from an earlier edit
				// before a terminal boundary can discard it.
				lastCallInGroup := subIdx == len(batchInput.Calls)-1 && callIdx == len(toolCalls)-1
				obs = e.runVerifyOnEditHook(ctx, subCall.Name, true, lastCallInGroup, state, obs)
				emitToolResultWithKind(e.emitter, state.stepNum, effectiveIdx, len(obs), obs, true, tools.ToolErrorExecution)
				// The first step of the batch group carries the response's
				// thought and reasoning (see the success path below): a
				// rejected FIRST sub-call still materializes as
				// groupSteps[0], so the assistant turn and the encrypted
				// reasoning chain must ride it. Later sub-calls gate the
				// thought exactly like the success path: with a lone batch
				// (ResponseGroup 0) every sub-call step renders standalone,
				// so an ungated copy here would emit the response's thought
				// twice.
				var rejectReasoningItems []llm.ReasoningItem
				var guardThinkingBlocks []llm.ThinkingBlock
				rejectReasoning := ""
				rejectThought := ""
				if subIdx == 0 && callIdx == 0 {
					rejectReasoning = resp.Message.ReasoningContent
					rejectReasoningItems = resp.Message.ReasoningItems
					rejectThought = thought
					guardThinkingBlocks = resp.Message.ThinkingBlocks
				}
				step := Step{
					Thought:          rejectThought,
					ReasoningContent: rejectReasoning,
					ReasoningItems:   rejectReasoningItems,
					ThinkingBlocks:   guardThinkingBlocks,
					Action:           subCall,
					Observation:      obs,
					IsUntrusted:      false,
					IsError:          true,
					ErrorKind:        tools.ToolErrorExecution,
					TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
					ResponseGroup:    responseGroup,
				}
				state.allSteps = append(state.allSteps, step)
				cw.AddStep(step)
				state.circuitBreakerTriggered = true
				continue
			}
			if len(decision.ModifiedInput) > 0 {
				subInput = decision.ModifiedInput
			}
		}
		if !result.IsError && result.Content == "" {
			// Bind the emitter's ID to this invocation only after HITL allows it.
			execCtx = withToolCallID(ctx, toolCallID, subCall.Name, subInput)
			if e.toolCache != nil {
				execCtx = WithToolResultCache(execCtx, e.toolCache)
				execCtx = WithPerToolTruncation(execCtx, e.perToolTruncation)
			}
			result, execErr = e.executeToolCall(execCtx, subCall.Name, subInput)
		}
		if execErr != nil {
			// Every returning arm below abandons the sub-call's tool: its
			// detached goroutine may still be running, so treat the tool's side
			// effects as having possibly occurred even though the run does not
			// record its step (the pause arm is the one exception: it records
			// the sub-call as a pending step). The whole short-circuit cache is
			// invalidated for the same reason (mirrors the standalone path's
			// abandon handling).
			e.shortCircuitCache = nil
			//
			// Cooperative pause observed while the sub-call's tool was in
			// flight: return the resumable, unfinished checkpoint (mirroring
			// the step-boundary pause and the single-call path above). Because
			// this arm returns a checkpoint, flush a verification still pending
			// from an earlier successful edit in this group first — the
			// checkpoint carries no pendingVerifyEdit, so a resumed run would
			// otherwise never verify the edit
			// (flushPendingVerifyOnEditAtCheckpoint).
			if isPauseError(execErr) {
				e.flushPendingVerifyOnEditAtCheckpoint(ctx, state)
				// ADR-160 §2: the interrupted sub-call is the checkpoint's
				// pending tail; the siblings completed above stay recorded.
				e.appendPendingStep(state, cw, resp, thought, subCall, responseGroup, subIdx == 0 && callIdx == 0)
				return &ExecutorResult{Steps: state.allSteps, Finished: false}, actionNone, ErrPaused
			}
			// Per-call ceiling exceeded: surface an error naming the tool. This
			// arm returns no checkpoint, so a pending verification is
			// deliberately NOT flushed (no consumer would see the note).
			if isToolTimeoutError(execErr) {
				return nil, actionNone, fmt.Errorf("tool %q: %w", subCall.Name, ErrToolTimeout)
			}
			// Context cancellation/deadline: propagate rather than swallow as
			// an error result, so a cancelled run stops promptly. Also returns
			// no checkpoint, so no verification is flushed.
			if isContextError(execErr) {
				return nil, actionNone, execErr
			}
			// Infrastructure error — capture as error result, continue.
			result = tools.ToolResult{Content: fmt.Sprintf("error executing %q: %v", subCall.Name, execErr), IsError: true, ErrorKind: tools.ToolErrorExecution}
		}

		// Short-circuit cache bookkeeping for the completed sub-call — same
		// contract as the standalone path: non-whitelisted execution (even an
		// infra-error-converted one, whose side effects may have occurred)
		// invalidates the whole replay cache; a whitelisted error evicts its
		// own key. HITL rejections never reach this line (nothing executed).
		e.shortCircuitNoteExecution(subCall.Name, subInput, result.IsError)

		observation := result.Content
		e.repeat.lastIsError = result.IsError

		// Fruitless result detector.
		if loopAct, execResult, err := e.checkFruitlessResult(ctx, subCall, effectiveIdx, observation, result, state, cw); loopAct != actionNone || execResult != nil {
			return execResult, loopAct, err
		}

		// Same-tool repetition detector.
		if loopAct, execResult, err := e.checkSameToolRepetition(ctx, subCall, effectiveIdx, observation, result, state, cw); loopAct != actionNone || execResult != nil {
			return execResult, loopAct, err
		}

		// Validation error tracker (schema rejections, e.g. a HITL-modified
		// input the registry still rejects). Batch pre-flight normally
		// rejects invalid inputs before this loop ever runs them, so this
		// site mostly sees post-HITL rejections.
		observation, valAction, valResult, valErr := e.checkValidationErrors(ctx, subCall, effectiveIdx, observation, result, state, cw)
		if valErr != nil {
			return nil, actionNone, valErr
		}
		if valAction != actionNone {
			return valResult, valAction, nil
		}
		if valResult != nil {
			return valResult, actionNone, nil
		}

		// Ensure non-empty observation (OpenAI API requirement).
		if observation == "" {
			observation = "(no output)"
		}

		isUntrusted := e.tools.IsToolUntrusted(subCall.Name)

		// Stage 1 + 2: truncation, caching, token budget (shared helper).
		// Pass the EFFECTIVE input (post-HITL modification), mirroring the
		// standalone path: the cache metadata must describe the call that
		// actually executed.
		var batchCacheHash string
		observation, batchCacheHash = e.processToolResult(execCtx, observation, result.Content, subCall.Name, subInput, cw)

		// Short-circuit cache store — the observation is now FINAL; see the
		// standalone path's store comment.
		e.shortCircuitStoreResult(subCall.Name, subInput, state.stepNum, observation, batchCacheHash, result.IsError)

		// Verify-on-edit hook (debounced per response group): runs once at
		// the last sub-call of the last batch call when any edit succeeded.
		// Before emission so frontend + LLM context both see it.
		observation = e.runVerifyOnEditHook(ctx, subCall.Name, result.IsError, subIdx == len(batchInput.Calls)-1 && callIdx == len(toolCalls)-1, state, observation)

		// Emit tool result, carrying the result's typed error class plus the
		// image blocks when it returned any.
		emitToolResultFull(e.emitter, state.stepNum, effectiveIdx, len(observation), observation, result.IsError, result.ErrorKind, result.Images)

		// Pre-compaction nudge for last sub-call (only for LLM context, after emission).
		if subIdx == len(batchInput.Calls)-1 && callIdx == len(toolCalls)-1 && e.preWarningPercent > 0 && !state.preCompactionNudgeEmitted {
			fill := cw.CheckFill()
			if fill.Status == "ok" && fill.Percent >= float64(e.preWarningPercent) {
				if vulnerable := cw.VulnerableOutputs(); len(vulnerable) > 0 {
					observation += "\n\n" + formatPreCompactionNudge(fill.Percent, vulnerable)
					state.preCompactionNudgeEmitted = true
					e.emitter.ExecutorDiagnostic(state.stepNum, "pre_compaction_nudge", map[string]any{
						"fill_percent":     fill.Percent,
						"vulnerable_count": len(vulnerable),
					})
				}
			}
		}

		// Create step — only first sub-call in the first response group call carries thought.
		stepThought := ""
		stepReasoning := ""
		var stepReasoningItems []llm.ReasoningItem
		var stepThinkingBlocks []llm.ThinkingBlock
		if subIdx == 0 && callIdx == 0 {
			stepThought = thought
			stepReasoning = resp.Message.ReasoningContent
			// Mirror the standalone tool-call path: the response's reasoning
			// items (including the EncryptedContent a stateless Responses
			// backend attaches for cross-turn reasoning) ride the FIRST step
			// of the batch group, so the next BuildPrompt re-emits them via
			// the assistant message and convertToResponsesInput round-trips
			// the encrypted payload. Dropping them here would silently lose
			// the reasoning chain for every batched turn. The signed
			// thinking blocks ride the same gate — in particular a lone
			// batch (ResponseGroup 0) renders every sub-call step
			// standalone, so an ungated copy would put the same signed pair
			// on the wire twice.
			stepReasoningItems = resp.Message.ReasoningItems
			stepThinkingBlocks = resp.Message.ThinkingBlocks
		}
		step := Step{
			Thought:          stepThought,
			ReasoningContent: stepReasoning,
			ReasoningItems:   stepReasoningItems,
			ThinkingBlocks:   stepThinkingBlocks,
			Action:           subCall,
			Observation:      observation,
			IsUntrusted:      isUntrusted,
			IsError:          result.IsError,
			ErrorKind:        result.ErrorKind,
			CacheHash:        batchCacheHash,
			Images:           result.Images,
			TokensUsed:       resp.Usage.InputTokens + resp.Usage.OutputTokens,
			ResponseGroup:    responseGroup,
		}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)

		// Stop-tool terminator: a successful stop-tool sub-call ends the run
		// from within the batch too, exactly as it would standalone — otherwise
		// batching the call (a common model habit) would silently defeat the
		// turn boundary the host installed and let the agent keep working past
		// its verdict. Shares the standalone path's logic, including the finish
		// guard.
		if act := e.stopToolTermination(ctx, subCall.Name, observation, thought, result.IsError, resp, state, cw); act != actionNone {
			return nil, act, nil
		}
	}

	return nil, actionNone, nil
}

// processToolResult applies Stage 1 (per-tool truncation + caching +
// fragmentation nudge) and Stage 2 (token-budget truncation preserving
// the Stage 1 nudge). Shared by processSingleToolCall and processBatchTool
// to avoid duplicated pipeline logic. Returns the processed observation and
// the ToolResultCache hash. The hash is empty only when there is no tool
// cache, or when neither stage truncates a non-cacheable tool (small results
// stay out of the cache). ANY truncation — for cacheable OR non-cacheable
// tools — caches the full result and yields a non-empty hash so the LLM can
// recover the dropped content via tool_result_read.
func (e *Executor) processToolResult(
	execCtx context.Context,
	observation string,
	fullResult string,
	toolName string,
	input json.RawMessage,
	cw ContextManager,
) (processedObservation, cacheHash string) {
	// --- Stage 1: Per-tool truncation + optional caching ---
	truncated, wasTruncated := e.applyPerToolTruncation(observation, toolName)
	if wasTruncated {
		observation = truncated
	}

	// Stage-1 recovery nudge, if one was built below. It is kept in this
	// variable and re-appended AFTER the Stage-2 budget truncation instead
	// of being appended now and re-discovered by string search: a tool
	// result whose own body embeds the nudge sentinel (e.g. a read_file of
	// a file that captured a truncated output) would make a whole-string
	// search split the observation at the embedded copy — re-applying the
	// body verbatim around a no-op budget and dropping the hash from the
	// recovery hint. Tracking the nudge we ourselves just built removes the
	// fragility entirely.
	var stage1Nudge string

	if e.toolCache != nil {
		if _, isNonCacheable := e.nonCacheableTools[toolName]; !isNonCacheable {
			// Cacheable tool: eagerly store the full result so the LLM can
			// retrieve it via tool_result_read at any time.
			meta := e.buildCacheMeta(execCtx, toolName, input)
			cacheHash = e.toolCache.Store(toolName, fullResult, meta)

			if wasTruncated {
				maxSliceHint := 0
				if e.perToolTruncation != nil {
					if cfg, ok := e.perToolTruncation[toolName]; ok {
						maxSliceHint = cfg.MaxLines
					}
				}
				stage1Nudge = FormatFragmentationNudge(cacheHash, toolName, maxSliceHint)
			} else if meta.FileBacked {
				// File-backed entries (read_file) get a nudge even without
				// Stage 1 truncation — tool_result_read serves the token-economy
				// use case (LLM reads fragments on demand), not just truncation
				// recovery.
				stage1Nudge = formatFileBackedNudge(cacheHash)
			}
		} else {
			// Non-cacheable tool: skip EAGER caching, but if the result will be
			// truncated at either stage, cache the full result on demand
			// (cache-on-truncate) so the LLM can retrieve the dropped portion
			// via tool_result_read. This decouples "eager caching" from
			// "retrieval availability": nonCacheableTools no longer implies the
			// result becomes permanently inaccessible when truncated. Small
			// non-truncated results stay out of the cache (optimization kept).
			stage2WillTruncate := e.willBudgetTruncate(observation, cw)
			if wasTruncated || stage2WillTruncate {
				meta := e.buildCacheMeta(execCtx, toolName, input)
				cacheHash = e.toolCache.Store(toolName, fullResult, meta)
				if wasTruncated {
					maxSliceHint := 0
					if e.perToolTruncation != nil {
						if cfg, ok := e.perToolTruncation[toolName]; ok {
							maxSliceHint = cfg.MaxLines
						}
					}
					stage1Nudge = FormatFragmentationNudge(cacheHash, toolName, maxSliceHint)
				}
			}
		}
	}

	// --- Stage 2: Token-budget truncation (Stage 1 nudge preserved) ---
	// Suppress the Stage‑2 hash hint when a Stage-1 nudge carrying the cache
	// hash will be re-appended — avoids redundant "Use tool_result_read…"
	// instructions.
	budgetHash := cacheHash
	if stage1Nudge != "" {
		budgetHash = ""
	}
	observation = e.applyToolResultBudget(observation, cw, toolName, budgetHash)
	observation += stage1Nudge

	processedObservation = observation
	return
}

// checkRepeatIdenticalTool detects repeated identical tool calls and applies
// the repeat circuit breaker: nudge the LLM or abort the step based on thresholds.
// Tracks e.repeat — the namespace shared by standalone tool calls and batch
// sub-calls (the same call executed in either shape is the same repeat).
func (e *Executor) checkRepeatIdenticalTool(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	thought string,
	resp *llm.ChatResponse,
	state *runState,
	cw ContextManager,
) (loopAction, *ExecutorResult, error) {
	return e.checkRepeatIdenticalTracked(ctx, action, callIdx, thought, resp, state, cw, &e.repeat, nil)
}

// checkBatchRepeatIdentical is checkRepeatIdenticalTool for WHOLE batch
// meta-calls: the dedup key is the batch call's own full input (name plus the
// compacted calls array), tracked in the batch namespace so the per-sub-call
// updates inside the batch loop cannot reset the count between two identical
// batches. Identical batches count whether pre-flight later rejects them or
// they execute — the repeat breaker measures the resend pattern, not the
// outcome. emitToolCall, nil at the standalone/sub-call sites (which already
// emitted the card), is invoked by the core ONLY when the breaker intercepts,
// so the emitted ToolResult stays paired with a ToolCall event while valid
// batches remain card-free.
func (e *Executor) checkBatchRepeatIdentical(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	thought string,
	resp *llm.ChatResponse,
	state *runState,
	cw ContextManager,
	emitToolCall func(),
) (loopAction, *ExecutorResult, error) {
	return e.checkRepeatIdenticalTracked(ctx, action, callIdx, thought, resp, state, cw, &e.batchRepeat, emitToolCall)
}

// batchEnvelopeInput mirrors the batch meta-tool's input schema (the same
// shape processBatchTool parses).
type batchEnvelopeInput struct {
	Calls []struct {
		Tool string `json:"tool"`
	} `json:"calls"`
}

// wholeBatchRepeatExempt reports whether action is a WHOLE batch meta-call
// whose every sub-call targets a repeat-exempt tool (the wait pollers). A
// batch re-issued with byte-identical input is the multi-delegation join
// poll — the same healthy pattern the standalone exemption exists for — so
// the batch namespace must not accumulate it either: the exemption keys on
// the sub-call tool names, which the action.Name check in
// checkRepeatIdenticalTracked cannot see for a batch (its name is "batch").
// A batch mixing an exempt tool with any non-exempt tool stays breaker-armed
// — the non-exempt sub-calls are what the detector exists for. An
// unparseable or empty envelope is not exempt; the batch pre-flight rejects
// it on its own path.
func wholeBatchRepeatExempt(action llm.ToolCall) bool {
	if action.Name != tools.ToolBatch {
		return false
	}
	var env batchEnvelopeInput
	if err := json.Unmarshal(action.Input, &env); err != nil {
		return false
	}
	if len(env.Calls) == 0 {
		return false
	}
	for _, call := range env.Calls {
		if _, exempt := repeatExemptTools[call.Tool]; !exempt {
			return false
		}
	}
	return true
}

// checkRepeatIdenticalTracked is the shared repeat-breaker core behind
// checkRepeatIdenticalTool and checkBatchRepeatIdentical, parameterized by
// the tracking namespace and the optional lazy ToolCall emitter.
func (e *Executor) checkRepeatIdenticalTracked(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	thought string,
	resp *llm.ChatResponse,
	state *runState,
	cw ContextManager,
	track *repeatTracker,
	emitToolCall func(),
) (loopAction, *ExecutorResult, error) {
	responseGroup := state.responseGroup
	// Repeat-exempt tools (the wait pollers) never trip the identical-repeat
	// breaker: re-issuing the same call IS their usage pattern. A WHOLE batch
	// meta-call whose every sub-call is a wait poller is exempt too
	// (wholeBatchRepeatExempt): the batch namespace keys the whole call on
	// its own input, so an identical batch-of-waits join poll would otherwise
	// accumulate here despite the per-name exemption. Reset the tracker so
	// the next non-exempt identical call starts from a fresh count rather
	// than inheriting the poll's — mirroring the same-tool exemption's reset
	// in checkSameToolRepetition.
	if _, exempt := repeatExemptTools[action.Name]; exempt || wholeBatchRepeatExempt(action) {
		track.count = 0
		track.lastKey = ""
		track.lastIsError = false
		return actionNone, nil, nil
	}
	toolKey := action.Name + ":" + compactJSON(action.Input)
	if toolKey == track.lastKey {
		track.count++
	} else {
		track.count = 1
		track.lastKey = toolKey
		track.lastIsError = false
	}

	// Use lower thresholds when the previous identical call produced an error.
	// Guard against zero-value (disabled) thresholds to prevent integer underflow.
	nudgeThreshold := e.circuitBreaker.RepeatNudgeThreshold
	abortThreshold := e.circuitBreaker.RepeatAbortThreshold
	if track.lastIsError {
		if e.circuitBreaker.RepeatNudgeThreshold > 0 {
			nudgeThreshold = e.circuitBreaker.RepeatNudgeThreshold - 1
		}
		if e.circuitBreaker.RepeatAbortThreshold > 0 {
			abortThreshold = e.circuitBreaker.RepeatAbortThreshold - 1
		}
	}

	if abortThreshold > 0 && track.count >= abortThreshold {
		if emitToolCall != nil {
			emitToolCall()
		}
		e.emitter.ExecutorDiagnostic(state.stepNum, "repeated_tool_call_abort", map[string]any{"tool": action.Name, "repeat_count": track.count})
		abortReason := fmt.Sprintf("Tool '%s' called %d times consecutively with identical arguments", action.Name, track.count)
		slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
		if slErr == nil {
			switch slResp {
			case StepLimitAllowOnce, StepLimitAllowMore:
				track.count = 0
				reprieve := "granted you ONE more chance"
				if slResp == StepLimitAllowMore {
					reprieve = "let you continue"
				}
				nudgeStep := Step{
					UserNudge: "[System] The user acknowledged the circuit breaker and " + reprieve + ". " +
						"You MUST change your approach immediately — do NOT repeat the same tool call.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			case StepLimitAllowAlways:
				track.count = 0
				e.circuitBreaker.RepeatAbortThreshold = 1 << 30 // disable
				nudgeStep := Step{
					UserNudge: "[System] The user has overridden the circuit breaker. You may continue, " +
						"but try to vary your approach to avoid repeating the same failing pattern.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			default:
				// StepLimitDeny or empty — fall through to abort
			}
		}
		if state.circuitBreakerTriggered {
			return actionBreak, nil, nil
		}
		abortMsg := fmt.Sprintf("Aborted: tool '%s' called %d times consecutively with identical arguments", action.Name, track.count)
		emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(abortMsg), abortMsg, true, tools.ToolErrorExecution)
		return actionNone, &ExecutorResult{
			Output:   abortMsg,
			Steps:    state.allSteps,
			Finished: false,
		}, nil
	}

	if nudgeThreshold > 0 && track.count >= nudgeThreshold {
		if emitToolCall != nil {
			emitToolCall()
		}
		nudgeMsg := repeatNudgeMessage
		if track.lastIsError {
			nudgeMsg = repeatErrorNudgeMessage
		}
		e.emitter.ExecutorDiagnostic(state.stepNum, "repeated_tool_call_nudge", map[string]any{"tool": action.Name, "repeat_count": track.count})
		emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(nudgeMsg), nudgeMsg, true, tools.ToolErrorExecution)
		stepThought := ""
		stepReasoning := ""
		var stepReasoningItems []llm.ReasoningItem
		var stepThinkingBlocks []llm.ThinkingBlock
		if callIdx == 0 {
			stepThought = thought
			stepReasoning = resp.Message.ReasoningContent
			// The intercepted first call's step materializes as groupSteps[0]:
			// the response's reasoning items (the encrypted chain a stateless
			// Responses backend re-emits) must ride it, exactly as the executed
			// path would carry them. The signed thinking blocks ride the same
			// gate (a callIdx >= 1 intercept must not duplicate the first
			// materialized step's blocks).
			stepReasoningItems = resp.Message.ReasoningItems
			stepThinkingBlocks = resp.Message.ThinkingBlocks
		}
		step := Step{
			Thought:          stepThought,
			ReasoningContent: stepReasoning,
			ReasoningItems:   stepReasoningItems,
			ThinkingBlocks:   stepThinkingBlocks,
			Action:           action,
			Observation:      nudgeMsg,
			// IsError marks this as a non-result: the tool call was NOT executed
			// (it was intercepted by the repeat-identical circuit breaker). This
			// prevents the mutation gate from counting an unexecuted mutating tool
			// as a successful mutation. Mirrors the HITL-reject path.
			IsError:       true,
			ErrorKind:     tools.ToolErrorExecution,
			TokensUsed:    resp.Usage.InputTokens + resp.Usage.OutputTokens,
			ResponseGroup: responseGroup,
		}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)
		state.circuitBreakerTriggered = true
		return actionBreak, nil, nil
	}

	return actionNone, nil, nil
}

// checkValidationErrors is the validation counterpart of checkParseErrors:
// it counts consecutive tool results whose content is a schema-validation
// rejection — the registry's pre-dispatch validator, the batch pre-flight
// aggregate (which embeds the same rendered errors), or a registry-validated
// batch sub-call — and applies the same ladder: threshold reached →
// diagnostic → OnStepLimit reprieve → abort. Unlike parse errors the count is
// NOT keyed per tool: the measured failure ("cannot produce schema-valid
// input") is tool-agnostic, and per-tool keying would let a model rotate
// tools while looping on invalid inputs indefinitely. Below the threshold the
// observation gains the validation nudge (schema digest); the tracker resets
// on the next successful (non-error) result.
func (e *Executor) checkValidationErrors(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	observation string,
	result tools.ToolResult,
	state *runState,
	cw ContextManager,
) (augmentedObservation string, nextAction loopAction, execResult *ExecutorResult, err error) {
	if result.IsError && isValidationError(observation) {
		e.consecutiveValidationErrorCount++

		if e.circuitBreaker.ValidationErrorAbortThreshold > 0 && e.consecutiveValidationErrorCount >= e.circuitBreaker.ValidationErrorAbortThreshold {
			e.emitter.ExecutorDiagnostic(state.stepNum, "validation_error_abort", map[string]any{"tool": action.Name, "consecutive_validation_errors": e.consecutiveValidationErrorCount})
			emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(observation), observation, true, tools.ToolErrorInvalidCall)
			abortReason := fmt.Sprintf("Tool inputs failed schema validation %d times consecutively", e.consecutiveValidationErrorCount)
			slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
			if slErr == nil {
				switch slResp {
				case StepLimitAllowOnce, StepLimitAllowMore:
					e.consecutiveValidationErrorCount = 0
					reprieve := "granted you ONE more chance"
					if slResp == StepLimitAllowMore {
						reprieve = "let you continue"
					}
					nudgeStep := Step{
						UserNudge: "[System] The user acknowledged the validation circuit breaker and " + reprieve + ". " +
							"You MUST fix your tool call arguments to satisfy each tool's input schema — " +
							"required parameters present, correct names, correct JSON types.",
					}
					state.allSteps = append(state.allSteps, nudgeStep)
					cw.AddStep(nudgeStep)
					state.circuitBreakerTriggered = true
				case StepLimitAllowAlways:
					e.consecutiveValidationErrorCount = 0
					e.circuitBreaker.ValidationErrorAbortThreshold = 1 << 30 // disable
					nudgeStep := Step{
						UserNudge: "[System] The user has overridden the validation circuit breaker. " +
							"You may continue, but fix your tool call arguments to satisfy each tool's input schema.",
					}
					state.allSteps = append(state.allSteps, nudgeStep)
					cw.AddStep(nudgeStep)
					state.circuitBreakerTriggered = true
				default:
					// StepLimitDeny or empty — fall through to abort
				}
			}
			if state.circuitBreakerTriggered {
				return observation, actionBreak, nil, nil
			}
			return observation, actionNone, &ExecutorResult{
				Output:   fmt.Sprintf("Aborted: tool inputs failed schema validation %d times consecutively", e.consecutiveValidationErrorCount),
				Steps:    state.allSteps,
				Finished: false,
			}, nil
		}

		e.emitter.ExecutorDiagnostic(state.stepNum, "validation_error_nudge", map[string]any{
			"tool":                          action.Name,
			"consecutive_validation_errors": e.consecutiveValidationErrorCount,
		})
		observation += "\n\n" + fmt.Sprintf(validationErrorNudgeFmt, e.consecutiveValidationErrorCount)
	} else if !result.IsError {
		// Reset the tracker on successful execution
		e.consecutiveValidationErrorCount = 0
	}

	return observation, actionNone, nil, nil
}

// trackContractRejection counts builtin contract errors; other errors are neutral.
func (e *Executor) trackContractRejection(action llm.ToolCall, observation string, result tools.ToolResult, stepNum int) (string, bool) {
	if !result.IsError {
		e.contractRejectTool = ""
		e.contractRejectCount = 0
		return observation, false
	}
	if result.ErrorKind != tools.ToolErrorInvalidCall || isParseError(observation) ||
		isValidationError(observation) || isToolNotFound(observation) {
		return observation, false
	}
	if action.Name != e.contractRejectTool {
		e.contractRejectTool = action.Name
		e.contractRejectCount = 0
	}
	e.contractRejectCount++
	if threshold := e.circuitBreaker.ContractRejectAbortThreshold; threshold > 0 && e.contractRejectCount >= threshold {
		return observation, true
	}
	e.emitter.ExecutorDiagnostic(stepNum, "contract_reject_nudge", map[string]any{
		"tool": action.Name, "contract_reject_count": e.contractRejectCount,
	})
	return observation + "\n\n" + formatContractRejectNudge(action.Name, action.Input, observation, e.contractRejectCount), false
}

func (e *Executor) handleContractRejectionLimit(ctx context.Context, tool string, state *runState, cw ContextManager) loopAction {
	e.emitter.ExecutorDiagnostic(state.stepNum, "contract_reject_abort", map[string]any{
		"tool": tool, "contract_reject_count": e.contractRejectCount,
	})
	reason := fmt.Sprintf("Tool '%s' failed its input contract %d times", tool, e.contractRejectCount)
	decision, err := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, reason)
	var nudge string
	if err == nil {
		switch decision {
		case StepLimitAllowOnce, StepLimitAllowMore:
			reprieve := "granted you ONE more chance"
			if decision == StepLimitAllowMore {
				reprieve = "let you continue"
			}
			nudge = "[System] The user acknowledged the contract-rejection circuit breaker and " + reprieve + ". " +
				"You MUST fix your tool call arguments to satisfy the tool's documented input contract."
		case StepLimitAllowAlways:
			e.circuitBreaker.ContractRejectAbortThreshold = 0
			nudge = "[System] The user has overridden the contract-rejection circuit breaker. " +
				"You may continue, but fix your tool call arguments to satisfy the tool's input contract."
		}
	}
	if nudge != "" {
		e.contractRejectCount = 0
		step := Step{UserNudge: nudge}
		state.allSteps = append(state.allSteps, step)
		cw.AddStep(step)
		state.circuitBreakerTriggered = true
	} else {
		state.finishResult = &ExecutorResult{
			Output: fmt.Sprintf("Aborted: tool '%s' failed its input contract %d times", tool, e.contractRejectCount),
			Steps:  state.allSteps,
		}
	}
	return actionBreak
}

// formatContractRejectNudge renders the contract-rejection nudge: the
// escalating count, the tool's own rejection text and a rune-bounded excerpt
// of the raw arguments as sent, so the model can see what actually arrived
// (same quoting discipline as formatParseErrorNudge).
func formatContractRejectNudge(tool string, rawInput json.RawMessage, rejection string, count int) string {
	rejectionExcerpt := strutil.TruncateUTF8(strings.TrimSpace(rejection), contractRejectNudgeRejectionMax)
	if strings.TrimSpace(rejectionExcerpt) == "" {
		rejectionExcerpt = "(empty)"
	}
	rawExcerpt := strutil.TruncateUTF8(string(rawInput), contractRejectNudgeRawMax)
	if strings.TrimSpace(rawExcerpt) == "" {
		rawExcerpt = "(empty)"
	}
	return fmt.Sprintf(contractRejectNudgeFmt, tool, count, rejectionExcerpt, contractRejectNudgeRawMax, rawExcerpt)
}

// loopObservationLen sizes a tool result the way the loop detectors must
// see it: the textual observation the step carries plus every image block's
// payload — the result's full model-context footprint. An image-channel
// result (MCP conversion moves the payload out of Content into Images) is
// substantial content the model actually sees, not an empty answer:
// sizing on len(observation) alone false-positives the fruitless and
// same-tool circuit breakers on a legitimate screenshot-style tool burst.
func loopObservationLen(observation string, result tools.ToolResult) int {
	n := len(observation)
	for _, img := range result.Images {
		n += len(img.ImageB64)
	}
	return n
}

// checkFruitlessResult detects consecutive tool calls that return empty or
// minimal (non-error) results, then applies the fruitless circuit breaker.
func (e *Executor) checkFruitlessResult(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	observation string,
	result tools.ToolResult,
	state *runState,
	cw ContextManager,
) (loopAction, *ExecutorResult, error) {
	isError := result.IsError
	fruitlessMaxLen := e.circuitBreaker.FruitlessMaxResultLen
	if fruitlessMaxLen == 0 {
		fruitlessMaxLen = 32 // default
	}
	// Skip exempt tools (mutating tools, meta-tools) whose short successful
	// results are legitimate in bursts and must not be counted as fruitless.
	if _, exempt := circuitBreakerExemptTools[action.Name]; exempt {
		e.consecutiveFruitlessCount = 0
		return actionNone, nil, nil
	}
	// The judgment measures the result's FULL footprint (text + image
	// channel): an image-only result is substantial content the model
	// actually sees, not an empty answer — see loopObservationLen.
	isFruitless := !isError && loopObservationLen(observation, result) <= fruitlessMaxLen
	if isFruitless {
		e.consecutiveFruitlessCount++
	} else if !isError {
		// Reset on non-fruitless, non-error result
		e.consecutiveFruitlessCount = 0
	}

	// Check fruitless thresholds (skip if threshold is 0 = disabled)
	if e.circuitBreaker.FruitlessAbortThreshold > 0 && e.consecutiveFruitlessCount >= e.circuitBreaker.FruitlessAbortThreshold {
		e.emitter.ExecutorDiagnostic(state.stepNum, "fruitless_abort", map[string]any{"consecutive": e.consecutiveFruitlessCount})
		// The re-emitted observation is the tool's OWN result (the abort does
		// not synthesise a new payload), so it routes through the richest
		// seam carrying that result's own images and class — same contract as
		// the primary emission and the same-tool breaker below.
		emitToolResultFull(e.emitter, state.stepNum, callIdx, len(observation), observation, isError, synthesizedErrorKind(isError, tools.ToolErrorExecution), result.Images)
		abortReason := fmt.Sprintf("%d consecutive tool calls returned empty or minimal results", e.consecutiveFruitlessCount)
		slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
		if slErr == nil {
			switch slResp {
			case StepLimitAllowOnce, StepLimitAllowMore:
				e.consecutiveFruitlessCount = 0
				e.fruitlessNudgeAttempted = false
				reprieve := "granted you ONE more chance"
				if slResp == StepLimitAllowMore {
					reprieve = "let you continue"
				}
				nudgeStep := Step{
					UserNudge: "[System] The user acknowledged the fruitless-results circuit breaker and " + reprieve + ". " +
						"Try a fundamentally different approach to find the information you need.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			case StepLimitAllowAlways:
				e.consecutiveFruitlessCount = 0
				e.fruitlessNudgeAttempted = false
				e.circuitBreaker.FruitlessAbortThreshold = 0 // disable
				nudgeStep := Step{
					UserNudge: "[System] The user has overridden the fruitless-results circuit breaker. " +
						"You may continue searching, but consider varying your approach.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			default:
				// StepLimitDeny or empty — fall through to abort
			}
		}
		if state.circuitBreakerTriggered {
			return actionBreak, nil, nil
		}
		return actionNone, &ExecutorResult{
			Output:   fmt.Sprintf("Aborted: %d consecutive tool calls returned empty or minimal results", e.consecutiveFruitlessCount),
			Steps:    state.allSteps,
			Finished: false,
		}, nil
	}

	if e.circuitBreaker.FruitlessNudgeThreshold > 0 && e.consecutiveFruitlessCount >= e.circuitBreaker.FruitlessNudgeThreshold && !e.fruitlessNudgeAttempted {
		e.fruitlessNudgeAttempted = true
		e.emitter.ExecutorDiagnostic(state.stepNum, "fruitless_nudge", map[string]any{"consecutive": e.consecutiveFruitlessCount})
		// Re-emission of the tool's OWN result — carry its images through the
		// richest seam (see the fruitless abort site).
		emitToolResultFull(e.emitter, state.stepNum, callIdx, len(observation), observation, false, "", result.Images)
		nudgeStep := Step{
			UserNudge: fmt.Sprintf(executorFruitlessNudge, e.consecutiveFruitlessCount),
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		state.circuitBreakerTriggered = true
		return actionBreak, nil, nil
	}

	return actionNone, nil, nil
}

// checkSameToolRepetition detects repetitive calls to the same tool with
// varied arguments but similar-sized results, excluding tools in
// circuitBreakerExemptTools (store_fact, mutating tools, meta-tools) whose
// short similarly-sized successful results are legitimate in bursts.
func (e *Executor) checkSameToolRepetition(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	observation string,
	result tools.ToolResult,
	state *runState,
	cw ContextManager,
) (loopAction, *ExecutorResult, error) {
	// Skip exempt tools: it's legitimate to call them many times in a row
	// with similarly-sized (short) successful results (e.g. batch file edits
	// each returning "successfully edited file", or consecutive store_fact /
	// update_checklist confirmations).
	if _, exempt := circuitBreakerExemptTools[action.Name]; exempt {
		// Reset tracker so the next non-exempt tool starts fresh.
		e.sameToolConsecutiveCount = 0
		e.sameToolLastName = ""
		e.sameToolLastResultLen = 0
		e.sameToolLastResultIsError = false
		return actionNone, nil, nil
	}
	// Same footprint contract as the fruitless detector: the similarity
	// judgment covers the image channel too, so varied screenshots do not
	// read as "same-size results" merely because their captions match.
	resultLen := loopObservationLen(observation, result)
	sizeDelta := e.circuitBreaker.SameToolResultSizeDelta
	if sizeDelta == 0 {
		sizeDelta = 64 // default
	}
	// Calculate absolute difference without importing math
	lenDiff := resultLen - e.sameToolLastResultLen
	if lenDiff < 0 {
		lenDiff = -lenDiff
	}

	// Retry-after-fix is legitimate: when the previous tracked call to this
	// tool returned an error and the CURRENT call succeeds, the agent is
	// iterating (call failed → arguments fixed → retried). A successful
	// retry must not count the prior error as "similar results" loop
	// evidence — reset the chain so the retry-after-fix pattern starts
	// fresh. Consecutive FAILING calls are not a retry-after-fix: they fall
	// through to the regular same-tool accounting below, so varied-argument
	// error loops (e.g. repeatedly failing builds) still accumulate toward
	// the nudge/abort thresholds.
	switch {
	case e.sameToolLastResultIsError && !result.IsError:
		e.sameToolConsecutiveCount = 1
		e.sameToolLastName = action.Name
		e.sameToolLastResultLen = resultLen
	case action.Name == e.sameToolLastName && lenDiff <= sizeDelta:
		e.sameToolConsecutiveCount++
		e.sameToolLastResultLen = resultLen
	default:
		e.sameToolConsecutiveCount = 1
		e.sameToolLastName = action.Name
		e.sameToolLastResultLen = resultLen
	}
	e.sameToolLastResultIsError = result.IsError

	// Check same-tool thresholds (skip if threshold is 0 = disabled)
	if e.circuitBreaker.SameToolRepeatAbortThreshold > 0 && e.sameToolConsecutiveCount >= e.circuitBreaker.SameToolRepeatAbortThreshold {
		e.emitter.ExecutorDiagnostic(state.stepNum, "same_tool_repeat_abort", map[string]any{"tool": action.Name, "consecutive": e.sameToolConsecutiveCount})
		// The re-emitted observation is the tool's OWN result (the abort does
		// not synthesise a new payload), so it carries that result's own
		// class: invalid_call survives a same-tool abort of typed
		// argument-contract errors (the remedy is still fix-the-arguments), a
		// legacy zero-kind error stays "" (the host renders execution), a
		// non-error result carries no class.
		// The re-emitted observation is the tool's OWN result (the abort does
		// not synthesise a new payload), so it routes through the richest
		// seam carrying that result's own images and class.
		emitToolResultFull(e.emitter, state.stepNum, callIdx, len(observation), observation, result.IsError, result.ErrorKind, result.Images)
		abortReason := fmt.Sprintf("Tool '%s' called %d times in a row with different arguments but similar results", action.Name, e.sameToolConsecutiveCount)
		slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
		if slErr == nil {
			switch slResp {
			case StepLimitAllowOnce, StepLimitAllowMore:
				e.sameToolConsecutiveCount = 0
				e.sameToolNudgeAttempted = false
				reprieve := "granted you ONE more chance"
				if slResp == StepLimitAllowMore {
					reprieve = "let you continue"
				}
				nudgeStep := Step{
					UserNudge: "[System] The user acknowledged the same-tool circuit breaker and " + reprieve + ". " +
						"Try a completely different tool or approach instead of repeating the same tool.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			case StepLimitAllowAlways:
				e.sameToolConsecutiveCount = 0
				e.sameToolNudgeAttempted = false
				e.circuitBreaker.SameToolRepeatAbortThreshold = 0 // disable
				nudgeStep := Step{
					UserNudge: "[System] The user has overridden the same-tool circuit breaker. " +
						"You may continue, but consider using different tools or approaches.",
				}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				state.circuitBreakerTriggered = true
			default:
				// StepLimitDeny or empty — fall through to abort
			}
		}
		if state.circuitBreakerTriggered {
			return actionBreak, nil, nil
		}
		return actionNone, &ExecutorResult{
			Output:   fmt.Sprintf("Aborted: tool '%s' called %d times in a row with different arguments but similar results", action.Name, e.sameToolConsecutiveCount),
			Steps:    state.allSteps,
			Finished: false,
		}, nil
	}

	if e.circuitBreaker.SameToolRepeatNudgeThreshold > 0 && e.sameToolConsecutiveCount >= e.circuitBreaker.SameToolRepeatNudgeThreshold && !e.sameToolNudgeAttempted {
		e.sameToolNudgeAttempted = true
		e.emitter.ExecutorDiagnostic(state.stepNum, "same_tool_repeat_nudge", map[string]any{"tool": action.Name, "consecutive": e.sameToolConsecutiveCount})
		// Re-emission of the tool's OWN result — carry its images through the
		// richest seam (see the same-tool abort site).
		emitToolResultFull(e.emitter, state.stepNum, callIdx, len(observation), observation, false, "", result.Images)
		nudgeStep := Step{
			UserNudge: fmt.Sprintf(executorSameToolRepeatNudge, action.Name, e.sameToolConsecutiveCount),
		}
		state.allSteps = append(state.allSteps, nudgeStep)
		cw.AddStep(nudgeStep)
		state.circuitBreakerTriggered = true
		return actionBreak, nil, nil
	}

	return actionNone, nil, nil
}

// formatParseErrorNudge builds the parse-error nudge appended to a tool
// observation. Beyond the generic advice it carries concrete diagnostics so
// the model can correct the format instead of retrying blindly: the parse
// error itself and a truncated excerpt of the raw model output that produced it.
func formatParseErrorNudge(rawInput json.RawMessage, observation string, count int) string {
	errDesc := strutil.TruncateUTF8(strings.TrimSpace(observation), parseErrorNudgeErrPrefix)
	rawExcerpt := strutil.TruncateUTF8(string(rawInput), parseErrorNudgeRawPrefix)
	if strings.TrimSpace(rawExcerpt) == "" {
		rawExcerpt = "(empty)"
	}
	return fmt.Sprintf(parseErrorNudgeFmt, count, errDesc, parseErrorNudgeRawPrefix, rawExcerpt)
}

// checkParseErrors detects consecutive parse errors for the same tool and
// applies the parse-error circuit breaker (abort with step limit override, or nudge).
// Returns the potentially-augmented observation string.
func (e *Executor) checkParseErrors(
	ctx context.Context,
	action llm.ToolCall,
	callIdx int,
	observation string,
	result tools.ToolResult,
	state *runState,
	cw ContextManager,
) (augmentedObservation string, nextAction loopAction, execResult *ExecutorResult, err error) {
	if result.IsError && isParseError(observation) {
		if action.Name == e.consecutiveParseErrorTool {
			e.consecutiveParseErrorCount++
		} else {
			e.consecutiveParseErrorTool = action.Name
			e.consecutiveParseErrorCount = 1
		}

		if e.circuitBreaker.ParseErrorAbortThreshold > 0 && e.consecutiveParseErrorCount >= e.circuitBreaker.ParseErrorAbortThreshold {
			e.emitter.ExecutorDiagnostic(state.stepNum, "parse_error_abort", map[string]any{"tool": action.Name, "consecutive_parse_errors": e.consecutiveParseErrorCount})
			emitToolResultWithKind(e.emitter, state.stepNum, callIdx, len(observation), observation, true, tools.ToolErrorInvalidCall)
			abortReason := fmt.Sprintf("Tool '%s' failed to parse input %d times consecutively", action.Name, e.consecutiveParseErrorCount)
			slResp, slErr := e.hitl.OnStepLimit(ctx, state.stepNum, state.effectiveMaxSteps, abortReason)
			if slErr == nil {
				switch slResp {
				case StepLimitAllowOnce, StepLimitAllowMore:
					e.consecutiveParseErrorCount = 0
					reprieve := "granted you ONE more chance"
					if slResp == StepLimitAllowMore {
						reprieve = "let you continue"
					}
					nudgeStep := Step{
						UserNudge: "[System] The user acknowledged the parse-error circuit breaker and " + reprieve + ". " +
							"You MUST fix your tool call arguments — they are malformed. Try a simpler approach.",
					}
					state.allSteps = append(state.allSteps, nudgeStep)
					cw.AddStep(nudgeStep)
					state.circuitBreakerTriggered = true
				case StepLimitAllowAlways:
					e.consecutiveParseErrorCount = 0
					e.circuitBreaker.ParseErrorAbortThreshold = 1 << 30 // disable
					nudgeStep := Step{
						UserNudge: "[System] The user has overridden the parse-error circuit breaker. " +
							"You may continue, but fix your tool call argument formatting.",
					}
					state.allSteps = append(state.allSteps, nudgeStep)
					cw.AddStep(nudgeStep)
					state.circuitBreakerTriggered = true
				default:
					// StepLimitDeny or empty — fall through to abort
				}
			}
			if state.circuitBreakerTriggered {
				return observation, actionBreak, nil, nil
			}
			return observation, actionNone, &ExecutorResult{
				Output:   fmt.Sprintf("Aborted: tool '%s' failed to parse input %d times consecutively", action.Name, e.consecutiveParseErrorCount),
				Steps:    state.allSteps,
				Finished: false,
			}, nil
		}

		e.emitter.ExecutorDiagnostic(state.stepNum, "parse_error_nudge", map[string]any{
			"tool":                     action.Name,
			"consecutive_parse_errors": e.consecutiveParseErrorCount,
		})
		observation += "\n\n" + formatParseErrorNudge(action.Input, observation, e.consecutiveParseErrorCount)
	} else if !result.IsError {
		// Reset parse error tracker on successful execution
		e.consecutiveParseErrorTool = ""
		e.consecutiveParseErrorCount = 0
	}

	return observation, actionNone, nil, nil
}

// handleWrapUpNudge emits the wrap-up nudge when approaching the budget limit.
func (e *Executor) handleWrapUpNudge(state *runState, cw ContextManager) {
	// Wrap-up nudge: warn LLM when approaching budget limit
	// Only applies when the budget is large enough for the nudge to be meaningful.
	if state.effectiveMaxSteps > 3 && state.stepNum >= state.effectiveMaxSteps-3 && !state.wrapUpNudgeAttempted {
		state.wrapUpNudgeAttempted = true
		remaining := state.effectiveMaxSteps - state.stepNum
		// If the agent has been actively making progress (a successful mutating
		// call within the recent lookback window), use the continuation-oriented
		// nudge instead of the wrap-up nudge. This avoids pressuring the agent
		// into a premature finish and keeps the path to OnStepLimit open: if it
		// keeps working past the budget, the user is asked to extend it.
		mode := "default"
		wrapUpMsg := fmt.Sprintf(executorWrapUpNudge, remaining)
		if e.recentSuccessfulMutation(state, wrapUpActiveLookback) {
			mode = "active_progress"
			wrapUpMsg = fmt.Sprintf(executorWrapUpNudgeActive, remaining)
		}
		wrapUpStep := Step{
			UserNudge: wrapUpMsg,
		}
		state.allSteps = append(state.allSteps, wrapUpStep)
		cw.AddStep(wrapUpStep)
		e.emitter.ExecutorDiagnostic(state.stepNum, "executor_wrapup_nudge", map[string]any{
			"remaining": remaining,
			"mode":      mode,
		})
	}
}

// handleCompactionAfterStep handles post-step compaction logic.
func (e *Executor) handleCompactionAfterStep(ctx context.Context, cw ContextManager, state *runState) (loopAction, error) {
	// Check for compaction using threshold-based logic
	fill := cw.CheckFill()

	// Emit context fill status
	e.emitter.ContextFill(fill.Percent, fill.Used, fill.Max, fill.Status, e.planStepID)

	switch fill.Status {
	case "compact", "warning":
		if result := cw.Compact(ctx); result != nil {
			e.emitter.ContextCompaction(result.BeforePercent, result.AfterPercent, e.planStepID)
		}
		state.reactiveCompactAttempted = false
		state.preCompactionNudgeEmitted = false
	case "emergency":
		if result := cw.Compact(ctx); result != nil {
			e.emitter.ContextCompaction(result.BeforePercent, result.AfterPercent, e.planStepID)
		}
		state.reactiveCompactAttempted = false
		state.preCompactionNudgeEmitted = false
	case "reject":
		if fill.Max <= 0 {
			// Distinct from a genuine over-fill: the usable budget itself is
			// non-positive (window ≤ output limit + safety margin), so no
			// amount of compaction can recover — fail with a message that
			// names the actual cause instead of "100% of 0 tokens".
			return actionNone, fmt.Errorf("context budget is %d usable tokens before any content: the model's context window is too small for the configured output limit and safety margin (and the tool-schema reserve); compaction cannot recover", fill.Max)
		}
		if !state.reactiveCompactAttempted {
			state.reactiveCompactAttempted = true
			if result := cw.Compact(ctx); result != nil {
				e.emitter.ContextCompaction(result.BeforePercent, result.AfterPercent, e.planStepID)
			}
			state.preCompactionNudgeEmitted = false
			return actionContinue, nil
		}
		return actionNone, fmt.Errorf("context window full after reactive compaction (%.1f%% of %d tokens)", fill.Percent, fill.Max)
	default:
		// Reset the flag on successful step completion so future steps can attempt reactive compaction
		state.reactiveCompactAttempted = false
	}
	return actionNone, nil
}

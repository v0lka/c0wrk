package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/strutil"
	"github.com/v0lka/fl1nt/tools"
)

const executorNudge = "[System] You have tools available that can help answer this request. Before finishing, try using relevant tools to discover the answer. Do NOT say you cannot determine something without first attempting to use your tools."

const executorToolCallSyntaxNudge = "[System] You printed a tool call as text in your response instead of invoking it through the tool_use block — either a fenced code block (e.g. ```bash_exec) or a JSON object (e.g. {\"answer\": \"...\"}). This is an error — tools must be called via the tool_use mechanism, not typed as text. Re-issue your tool call correctly using the tool_use block."

// toolCallSyntaxRe matches a fenced code block at the start of a line whose
// language tag looks like a built-in tool name (lowercase words joined by
// underscores, e.g. ```bash_exec, ```read_file, ```edit_file). When the model
// enters a failure-mode where it "prints" a tool invocation as prose instead
// of emitting a tool_use block, this pattern is a reliable signal.
var toolCallSyntaxRe = regexp.MustCompile("(?m)^\\s*```\\w+_\\w+")

// jsonToolCallNameKeys are the key names that carry a tool name in a printed
// tool-call JSON envelope. The OpenAI nested form ({"function": {...}}) is
// handled separately so a plain "function" field cannot false-positive.
var jsonToolCallNameKeys = [...]string{"name", "tool"}

// jsonToolCallArgKeys are the argument-container key names used by the common
// tool-call JSON envelopes (Anthropic "arguments", a bare "args",
// generic "parameters"/"input"). A bare JSON object that pairs a tool-name key
// with one of these is a printed tool call, not an answer.
var jsonToolCallArgKeys = [...]string{"arguments", "args", "parameters", "input"}

// jsonToolCallServiceKeys are the envelope keys that merely decorate a printed
// tool call (a call id, a block type, an array index). They are NOT
// name/argument keys, so they do not by themselves make an object a leak; but
// when they accompany a name/argument pair, they do not turn it back into a
// legitimate answer either.
var jsonToolCallServiceKeys = [...]string{"id", "type", "index"}

// DetectToolCallSyntaxInContent reports whether content contains tool-call
// syntax printed as text — a failure-mode sign where the model "types" a tool
// invocation instead of emitting a proper tool_use block. Two shapes are
// recognized:
//
//   - a fenced code block whose language tag looks like a built-in tool name
//     (e.g. ```bash_exec, ```read_file);
//   - a JSON tool-call envelope printed as the whole response — the finish
//     tool's arguments ({"answer": "..."}), or a name/arguments envelope
//     ({"name": "read_file", "arguments": {...}}, {"tool": "...",
//     "args": {...}}, an OpenAI-style {"function": {"name": ..., "arguments":
//     ...}}), optionally wrapped in a single ```json fence.
//
// Callers use this to avoid treating such output as a legitimate "implicit
// finish" (which would surface the raw tool-call text as the final answer).
// The JSON check is deliberately strict — the ENTIRE trimmed content must be a
// single JSON object in one of those shapes — so a genuine answer that merely
// embeds a JSON snippet, or a JSON answer whose shape is not tool-call-like, is
// not misclassified. The residual trade-off is deliberate: a lone two-key
// {"name":…,"arguments":…} object cannot be told apart from a genuine
// tool-schema/API-payload answer without the registered tool list, so it is
// treated as a leak. The envelope may carry only the name/argument pair plus
// known service keys (id/type/index); a multi-field answer with any other key
// that merely contains such a pair is not flagged.
func DetectToolCallSyntaxInContent(content string) bool {
	if toolCallSyntaxRe.MatchString(content) {
		return true
	}
	return looksLikeJSONToolCall(content)
}

// looksLikeJSONToolCall reports whether content is a lone JSON tool-call
// envelope printed as text. See DetectToolCallSyntaxInContent for the shapes.
func looksLikeJSONToolCall(content string) bool {
	trimmed := stripSingleCodeFence(strings.TrimSpace(content))
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return false
	}
	// Finish-tool arguments leak: the sole field is a string "answer".
	if len(obj) == 1 {
		if raw, ok := obj["answer"]; ok {
			var answer string
			return json.Unmarshal(raw, &answer) == nil
		}
	}
	// Generic tool-call envelope: a tool-name key paired with an
	// argument-container key, the name a string. A lone two-key envelope is
	// indistinguishable from a genuine tool-schema/API-payload answer without
	// consulting the registered tool list, so it stays classified as a leak —
	// the deliberate trade-off documented on DetectToolCallSyntaxInContent. A
	// multi-field envelope is ALSO a leak when every key beyond the pair is a
	// known service key (id/type/index) that merely decorates a printed call —
	// e.g. Anthropic's {"type":"tool_use","id":"toolu_01","name":"read_file",
	// "input":{…}} — while any unrelated extra key keeps a legitimate
	// multi-field answer such as {"name":"report","summary":"…","parameters":…}
	// from being mistaken for a leaked call.
	var nameVal, argVal json.RawMessage
	for _, k := range jsonToolCallNameKeys {
		if v, ok := obj[k]; ok {
			nameVal = v
		}
	}
	for _, k := range jsonToolCallArgKeys {
		if v, ok := obj[k]; ok {
			argVal = v
		}
	}
	if nameVal != nil && argVal != nil && jsonKeysAllToolCallRelated(obj) {
		var name string
		if json.Unmarshal(nameVal, &name) == nil {
			return true
		}
	}
	// OpenAI-style nesting: {"function": {"name": ..., "arguments": ...}}.
	if raw, ok := obj["function"]; ok {
		var fn map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fn); err == nil {
			return hasAnyKey(fn, []string{"name"}) && hasAnyKey(fn, jsonToolCallArgKeys[:])
		}
	}
	return false
}

// jsonKeysAllToolCallRelated reports whether every key of obj belongs to a
// printed tool-call envelope: a tool-name key, an argument-container key, or a
// known service key. It keeps a legitimate multi-field answer that merely
// happens to carry a name/argument pair (e.g. {"name":"report","summary":"…"})
// from being read as a leaked call, while still flagging an envelope padded
// with service keys (id/type/index).
func jsonKeysAllToolCallRelated(obj map[string]json.RawMessage) bool {
	for k := range obj {
		if !jsonKeyIsToolCallRelated(k) {
			return false
		}
	}
	return true
}

// jsonKeyIsToolCallRelated reports whether k is a tool-name, argument-container,
// or service key of a printed tool-call envelope.
func jsonKeyIsToolCallRelated(k string) bool {
	for _, n := range jsonToolCallNameKeys {
		if k == n {
			return true
		}
	}
	for _, a := range jsonToolCallArgKeys {
		if k == a {
			return true
		}
	}
	for _, svc := range jsonToolCallServiceKeys {
		if k == svc {
			return true
		}
	}
	return false
}

// hasAnyKey reports whether obj has at least one of the given keys.
func hasAnyKey(obj map[string]json.RawMessage, keys []string) bool {
	for _, k := range keys {
		if _, ok := obj[k]; ok {
			return true
		}
	}
	return false
}

// stripSingleCodeFence removes one leading/trailing Markdown code fence
// (e.g. ```json … ```) and returns the trimmed inner text. Non-fenced input is
// returned unchanged (still trimmed). Both the multi-line form and the
// single-line form (```json {…}```) are unwrapped, so a one-line fenced JSON
// tool-call leak is not missed.
func stripSingleCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	body := strings.TrimPrefix(s, "```")
	if nl := strings.IndexByte(body, '\n'); nl >= 0 {
		body = body[nl+1:]
	} else {
		// Single-line fence: drop the optional language tag (a leading run of
		// tag characters) so the body is whatever follows it.
		i := 0
		for i < len(body) && isFenceTagByte(body[i]) {
			i++
		}
		body = body[i:]
	}
	if idx := strings.LastIndex(body, "```"); idx >= 0 {
		body = body[:idx]
	}
	return strings.TrimSpace(body)
}

// isFenceTagByte reports whether b may appear in a Markdown fence language tag
// (e.g. "json", "go", "c++"), so a single-line fence's tag can be skipped.
func isFenceTagByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '_' || b == '-' || b == '+' || b == '#' || b == '.'
}

// defaultNonCacheableTools is the set of fl1nt-provided tool names whose results
// are skipped for EAGER caching — internal meta-tools or tiny outputs where
// caching the result up-front adds overhead with no benefit.
//
// INVARIANT — truncation ALWAYS caches on demand and yields a hash. No tool,
// cacheable or non-cacheable, is ever truncated without a retrieval path: the
// dropped portion is recoverable via tool_result_read. "Non-cacheable" here
// means "not cached UNLESS truncated", NEVER "permanently inaccessible on
// truncation". When a non-cacheable result is truncated at Stage 1 (per-tool
// line/byte limit) or Stage 2 (token budget), processToolResult performs
// cache-on-truncate (ToolResultCache.Store) and embeds the resulting hash in the
// truncation notice/fragmentation nudge so the LLM can re-read the full result.
// Only small, NON-truncated non-cacheable results stay out of the cache
// (optimization preserved).
//
// This set contains only tools that fl1nt itself provides. Consumers that
// register additional non-cacheable tools (e.g. application-layer meta-tools
// like delegate, declare_plan, reflect) should add them via
// Executor.AddNonCacheableTools.
var defaultNonCacheableTools = map[string]struct{}{
	"tool_result_read":  {},
	"finish":            {},
	"read_step_output":  {},
	"list_step_outputs": {},
	"read_final_result": {},
	"read_attachment":   {},
	"store_fact":        {},
	"search_facts":      {},
	"update_checklist":  {},
	tools.ToolBatch:     {},
}

// executorWrapUpNudge is injected when the agent approaches the step budget
// without evidence of recent productive mutations. It recommends wrapping up
// but — unlike a hard "finish NOW" imperative — leaves the door open to keep
// working: the agent may continue, in which case the user is asked (via
// OnStepLimit) to grant additional iterations when the limit is reached.
const executorWrapUpNudge = "[System] You are running low on tool call iterations. You have %d iteration(s) remaining. Prioritize wrapping up your work: summarize your findings and call finish, and do not start new explorations. However, if your task is still in progress and you genuinely need more iterations to complete it, you may continue working instead of finishing — the user will be asked to grant additional iterations if you exceed the limit."

// executorWrapUpNudgeActive is injected when the agent approaches the step
// budget but its recent steps show active progress (successful mutating tool
// calls). Instead of pressuring the agent to finish prematurely, it encourages
// continuing so the work in progress can be completed. This preserves the path
// to OnStepLimit: if the agent keeps working past the budget, the user is asked
// whether to extend it, rather than the agent being nudged to abandon the task.
const executorWrapUpNudgeActive = "[System] You are running low on tool call iterations. You have %d iteration(s) remaining, but your recent steps show active progress (successful file changes). Continue completing the work in progress rather than abandoning it. If you need more iterations beyond the limit, keep working — the user will be asked to grant additional iterations when you reach the limit, and you can call finish once the task is done. Do not finish prematurely."

// Trade-off note (intentional): softening the wrap-up nudges above — replacing
// a hard "finish NOW" imperative with a recommendation that leaves the door
// open to keep working — deliberately shifts the final enforcement of the step
// budget onto OnStepLimit. As a consequence, for tasks with active mutations
// the agent is more likely to continue past the budget, which raises the
// frequency at which the user is prompted (via OnStepLimit) to grant
// additional iterations. This is an accepted trade-off: it avoids prematurely
// aborting productive work at the cost of more step-limit prompts. OnStepLimit
// remains the hard stop — AutoApprove governs only tool-call confirmations,
// not the step limit — so runaway execution is bounded by the user's choice at
// the limit prompt.

const executorFinishNudge = "[System] You must call the finish tool to complete your task. Simply responding with text does not count as completion. Call the finish tool now with your final answer."

// executorMutationNudge is injected when a step flagged as requiring mutations
// (e.g. a coder step with domain=code) calls finish without having executed any
// mutating tool. This catches the "false success" pattern where the agent reads
// extensively but finishes without making the required code changes.
const executorMutationNudge = "[System] You are finishing a step that requires code modifications, but you have not made any file changes (no write_file, edit_file, create_directory, delete_file, or delete_directory calls). If the task genuinely requires no changes, explain why explicitly in your finish answer. Otherwise, make the required changes NOW before calling finish."

// executorChecklistMissingNudge is injected when a non-trivial step finishes
// without ever calling update_checklist. The checklist tracks sub-tasks within
// a step and gives the user visibility into progress; skipping it on
// non-trivial steps is treated as an incomplete workflow.
const executorChecklistMissingNudge = "[System] You are finishing a non-trivial step without having called update_checklist. A checklist tracks the sub-tasks of your current step and gives the user visibility into progress. Call update_checklist now with the sub-tasks for this step (mark completed ones as '- [x]'), then continue. If this step is genuinely trivial, explain why in your finish answer."

// executorChecklistUncheckedNudge is injected when the last checklist has
// unchecked items at finish time. The agent must either complete them or
// explicitly justify skipping them.
const executorChecklistUncheckedNudge = "[System] Your last checklist has %d unchecked item(s). Either complete the remaining work, or call update_checklist again with all relevant items checked and explain in your finish answer why any were skipped."

// checklistDoneRe extracts the "N/M done" progress from an update_checklist
// tool result (e.g. "Checklist updated: 2/5 done" or "Checklist updated for
// step_3: 2/5 done").
var checklistDoneRe = regexp.MustCompile(`(\d+)/(\d+)\s+done`)

// checklistTrivialThreshold is the maximum number of productive tool calls
// (excluding finish, nudges, and update_checklist — see isProductiveCall) a
// step may have before the checklist gate activates. Steps at or below this
// threshold are considered trivial and do not require a checklist.
const checklistTrivialThreshold = 2

// checklistStalenessThreshold is the number of productive tool calls (excluding
// finish, update_checklist, and nudges) the agent may make after its most
// recent successful update_checklist before a staleness nudge is injected
// mid-step, prompting it to mark progress incrementally rather than batching
// many checks near the end.
const checklistStalenessThreshold = 3

// checklistStaleNudgeCap bounds the number of staleness nudges injected during a
// single step. The nudge re-arms after each update_checklist, but without a cap
// a very long step would be flooded with reminders (nudge fatigue), which makes
// the model ignore them. Two nudges per step keeps the signal rare but weighty.
const checklistStaleNudgeCap = 2

// executorChecklistStaleNudge is injected mid-step when the agent has made
// several productive tool calls since its last update_checklist. It prompts the
// agent to mark any completed sub-task now and to keep updates incremental (one
// item per call) so progress stays visible throughout the step.
const executorChecklistStaleNudge = "[System] You have made %d tool calls since your last update_checklist. If you have completed any sub-task in that time, call update_checklist now to mark it done. Update ONE item at a time (do not batch several items in a single call) so your progress stays visible to the user throughout the step."

// checklistBatchPositiveSuffix reinforces a single incremental checklist update
// (exactly one previously-unchecked item newly checked).
const checklistBatchPositiveSuffix = "[System] Good — one item marked complete. Keep updating the checklist right after each piece of work, one item at a time."

// checklistBatchWarningFmt is appended to an update_checklist tool result when
// the call marked several previously-unchecked items complete at once. It names
// the count so the model understands the magnitude of the batch.
const checklistBatchWarningFmt = "[System] You just marked %d items complete in a single update_checklist call. Update the checklist incrementally — one item per call, immediately after completing each sub-task — so progress stays visible throughout the step. Do not batch multiple items in one call."

// wrapUpActiveLookback is the number of recent tool-call steps examined by the
// wrap-up nudge to detect active progress (successful mutating calls). When a
// mutation was made within this window, the active wrap-up nudge is used,
// which encourages continuation instead of pressuring the agent to finish —
// preserving the path to the step-limit confirmation (OnStepLimit).
const wrapUpActiveLookback = 5

// mutatingTools is the set of tool names that constitute a filesystem mutation.
// The mutation gate checks whether any of these were successfully executed before
// accepting finish on a step flagged as mutation-required.
var mutatingTools = map[string]struct{}{
	"write_file":       {},
	"edit_file":        {},
	"create_directory": {},
	"delete_file":      {},
	"delete_directory": {},
}

// circuitBreakerExemptTools are excluded from the fruitless-result and
// same-tool-repeat detectors. These tools legitimately produce short,
// similarly-sized successful results in bursts (e.g. batch file edits each
// returning "successfully edited file", or consecutive update_checklist /
// set_step_status confirmations). Counting them as "fruitless" or "repetitive"
// triggers false aborts during normal batch workflows.
//
// store_fact is already handled separately in checkSameToolRepetition and is
// included here for symmetry so checkFruitlessResult also skips it.
//
// The wait tools (wait, wait_for_one, wait_for_all) are exempt because a
// polling wait on a long-running delegation legitimately returns the same
// short "still pending" observation many times in a row until the awaited
// work completes — that is the tool doing its job, not a loop. They are also
// exempt from the identical-repeat detector (repeatExemptTools), since the
// SAME call (same ids) is exactly how a model polls.
var circuitBreakerExemptTools = map[string]struct{}{
	"write_file":       {},
	"edit_file":        {},
	"create_directory": {},
	"delete_file":      {},
	"delete_directory": {},
	"update_checklist": {},
	"set_step_status":  {},
	"store_fact":       {},
	"wait":             {},
	"wait_for_one":     {},
	"wait_for_all":     {},
}

// repeatExemptTools are excluded from the identical-repeat detector
// (checkRepeatIdenticalTracked). For these tools, re-issuing the exact same
// call is the intended usage pattern, not a stuck loop: the wait tools are
// polled with the same ids until the awaited delegations complete, so the
// repeat breaker would otherwise nudge/abort a healthy poll. The exemption
// extends to a WHOLE batch meta-call whose every sub-call targets one of
// these tools (wholeBatchRepeatExempt in executor_run.go): an identical
// batch-of-waits re-issue is the multi-delegation join poll, and the batch
// namespace keys whole batches on their own input, which the per-name check
// cannot see; a batch mixing an exempt tool with a non-exempt one stays
// armed. The tracker is RESET on an exempt call (like the same-tool
// exemption in checkSameToolRepetition) so a following non-exempt identical
// call starts from a fresh count instead of inheriting the poll's. Like
// circuitBreakerExemptTools this set is a fixed engine policy, not a host
// knob.
var repeatExemptTools = map[string]struct{}{
	"wait":         {},
	"wait_for_one": {},
	"wait_for_all": {},
}

// shortCircuitCacheableTools is the whitelist of pure, idempotent discovery
// tools whose identical-input repeats the executor may serve from the
// executor-level short-circuit cache (agent/executor_shortcircuit_cache.go)
// instead of re-executing: an identical repeat returns the cached, fully
// processed observation with an "[unchanged since turn N]" flag as long as NO
// non-whitelisted tool has executed since the cached result AND the repeat
// happens within the SAME response — Run drops the whole cache at every turn
// boundary (the top of each Run-loop iteration), so a repeat from a later
// response always re-executes. Every execution of any other tool invalidates
// the whole cache (conservative staleness mitigation — the whitelist stays
// narrow by design; adding a tool here is a claim that the tool is a pure
// read with no observable side effects).
//
// The same-response bound is load-bearing: these tools observe state that can
// change WITHOUT any tool execution in this loop — a completing async
// subagent writes its step output to the blackboard, a parallel subagent
// stores facts, background indexing updates the project list. Across
// responses such a change is invisible to the no-execution invalidation
// rule, so a cross-response replay could serve a stale "[unchanged]"
// observation asserting the opposite of reality. Within one response the
// siblings execute back-to-back synchronously (no LLM call in between), which
// is the window the cache deliberately keeps.
//
// This is an executor caching optimization, not a tool-policy construct: it
// changes nothing about capability groups, security policies, or HITL
// interception (which all still run on the ORIGINAL execution; a replay is
// only ever served for an input that already executed and passed them).
var shortCircuitCacheableTools = map[string]struct{}{
	"list_projects":     {},
	"list_step_outputs": {},
	"read_step_output":  {},
	"search_facts":      {},
}

// Circuit-breaker nudge messages. Kept as Go constants because they use fmt.Sprintf
// with runtime values that would require a template engine if moved to markdown.
const (
	repeatNudgeMessage = "[System] You have called the same tool with identical arguments " +
		"multiple times in a row. Identical calls always produce identical results — " +
		"this is an infinite loop. Change your approach: use different arguments, a " +
		"different tool, or call finish if the task cannot be completed."

	repeatErrorNudgeMessage = "[System] The previous call to this tool with " +
		"identical arguments returned an error, and you are repeating it unchanged — " +
		"it will fail the same way. Retrying after you have genuinely fixed the failing " +
		"argument is legitimate and will not be flagged; repeating identical arguments is not. " +
		"Fix the failing argument, use a different tool, or call finish if the task " +
		"cannot be completed."

	truncationMessage = "[System] Your tool call to '%s' was NOT executed because your output " +
		"was cut off by the model's maximum output token limit. The tool call arguments are " +
		"incomplete/truncated. You MUST use a different approach that produces smaller output — " +
		"for example, break large file writes into multiple smaller operations, use read_file " +
		"with line ranges instead of reading entire files, or reduce the content size."

	// truncationParseHint is the bounded one-shot remedy appended to a
	// parse-error invalid_call observation when the response that carried
	// the call was truncated by the output-token limit: the arguments were
	// most likely cut off mid-JSON, so repeating them verbatim would fail
	// the same way. Fixed text (no interpolation); appended AFTER the
	// ToolResult emission so only the LLM-bound observation carries it —
	// see processSingleToolCall.
	truncationParseHint = "[System] Your previous response hit the output-token limit and was cut off, " +
		"so this call's arguments arrived truncated and could not be parsed as valid JSON. " +
		"Do NOT repeat the same arguments. Re-issue this call with a substantially smaller payload " +
		"(shorter content, fewer items) or split the work across several smaller tool calls."

	// parseInputErrorPrefix is the documented prefix of tools.ParseInputError
	// (tools/tool.go): the observation shape that distinguishes a JSON parse
	// failure from every other invalid_call rejection (schema rejections
	// render as `input for "TOOL" is invalid...` instead).
	parseInputErrorPrefix = "failed to parse input:"

	parseErrorNudgeFmt = "[System] This tool has now failed to parse input %d times in a row. " +
		"The arguments you are generating are malformed.\n" +
		"Parse error: %s\n" +
		"Your raw output as received (truncated to ~%d chars): %s\n" +
		"Respond with ONLY a valid JSON tool call — no prose before or after it, no markdown code fences. " +
		"Try a completely different approach: reduce the size of your arguments, use a different tool, " +
		"or break the operation into smaller steps."

	validationErrorNudgeFmt = "[System] Tool input has been rejected by schema validation %d times in a row. " +
		"Each rejection names the offending parameter, the required parameters with their types, and a minimal " +
		"example of a valid call. Rebuild the call to match that schema exactly — required parameters present, " +
		"correct names, correct JSON types, no invented parameters — or use a different tool."

	// contractRejectNudgeFmt is for builtin contract errors, not parse or schema errors.
	contractRejectNudgeFmt = "[System] Tool '%s' has rejected your call arguments %d times " +
		"(invalid_call: the arguments are well-formed JSON but violate the tool's own input contract).\n" +
		"The tool's rejection: %s\n" +
		"Raw arguments as sent (truncated to ~%d chars): %s\n" +
		"Fix every problem the rejection names before retrying, use a different tool, " +
		"or call finish if the task cannot be completed."

	executorFruitlessNudge = "[System] Your last %d tool calls returned empty or minimal results. Continuing to search with different parameters is unlikely to yield new information. Summarize what you have found so far and call the finish tool."

	executorSameToolRepeatNudge = "[System] You have called '%s' %d times in a row with different arguments but consistently similar results. Varying arguments alone is not narrowing the results. Refine the formulation of your query to target different information, or use a different tool. If the information likely does not exist, summarize your findings and call the finish tool."
)

// Parse-error nudge excerpt limits. The parse-error nudge quotes the parse
// error itself and a prefix of the model's raw output so the model can see
// what actually arrived and correct the format. Both cuts are rune-safe
// (strutil.TruncateUTF8).
const (
	// parseErrorNudgeErrPrefix caps the parse-error description quoted in the nudge.
	parseErrorNudgeErrPrefix = 200
	// parseErrorNudgeRawPrefix caps the raw model output quoted in the nudge.
	parseErrorNudgeRawPrefix = 300
	// contractRejectNudgeRejectionMax caps the tool's own rejection text
	// quoted in the contract-rejection nudge.
	contractRejectNudgeRejectionMax = 200
	// contractRejectNudgeRawMax caps the raw arguments quoted in the
	// contract-rejection nudge.
	contractRejectNudgeRawMax = 300
)

// Executor runs the ReAct loop: Thought → Action → Observation.
//
// Concurrency: Executor.Run must NOT be called concurrently on the same instance.
// Each Executor handles a single execution at a time. The orchestrator creates
// a fresh Executor per step to enforce this.
type Executor struct {
	llm                     LLMCaller
	tools                   ToolExecutor
	tokenCounter            llm.TokenCounter
	maxSteps                int
	emitter                 Events // event emitter (uses NoopEvents if nil)
	suppressAssistantEvents bool   // if true, don't emit AssistantChunk/AssistantDone
	streaming               bool   // if true, stream LLM text deltas live as AssistantChunk events (opt-in)
	toolResultBudget        ToolResultBudget
	circuitBreaker          CircuitBreakerConfig
	hitl                    HITLHandler // human-in-the-loop hooks (uses NoopHITLHandler if nil)

	// Verify-on-edit hook: mechanical verification (tests/linter) after
	// successful file edits. Set via SetVerifyOnEdit; nil disables it.
	verifyOnEdit    EditVerifyRunner
	verifyOnEditCap int
	// verifyOnEditCheckpointBudget bounds the verify-on-edit flush at a pause
	// checkpoint (flushPendingVerifyOnEditAtCheckpoint), independent of the
	// runner's own ceiling, so a pause stays prompt. Zero selects
	// defaultVerifyOnEditCheckpointBudget (the same defensive-default pattern
	// as toolWatchdogInterval); tests lower it directly.
	verifyOnEditCheckpointBudget time.Duration

	// Tool result caching and per-tool truncation (Stage 1).
	toolCache         *ToolResultCache
	perToolTruncation map[string]ToolTruncationConfig

	// shortCircuitCache memoizes the FINAL processed observations of
	// successful whitelisted discovery tools (shortCircuitCacheableTools)
	// for the duration of the CURRENT response, keyed by tool name +
	// compacted input. An identical-input repeat among the response's
	// sibling calls is replayed with an "[unchanged since turn N]" flag
	// instead of being re-executed; every non-whitelisted execution
	// invalidates the whole map, and Run clears it at every turn boundary
	// (so a repeat from a later response — and any fresh or resumed Run —
	// always starts empty). Nil until the first whitelisted result is
	// stored. Executor.Run is single-goroutine per instance, so no locking.
	shortCircuitCache map[string]shortCircuitEntry

	// nonCacheableTools is the set of tool names whose results are NOT cached.
	// Initialized from defaultNonCacheableTools in NewExecutor; extended via
	// AddNonCacheableTools by consumers that register additional meta-tools.
	nonCacheableTools map[string]struct{}

	// Circuit breaker: detect repeated identical tool calls. Two namespaces
	// of the same tracker: repeat covers standalone tool calls and batch
	// sub-calls; batchRepeat covers WHOLE batch meta-calls (the batch call's
	// own full input as the dedup key). Separate namespaces are load-bearing:
	// the per-sub-call updates inside a batch would otherwise clobber the
	// batch-level key every turn, resetting the batch-level count before two
	// identical batches could ever accumulate.
	repeat      repeatTracker // standalone calls + batch sub-calls
	batchRepeat repeatTracker // whole batch meta-calls

	// Validation error tracker: detect consecutive schema-validation
	// rejections (registry pre-dispatch, batch pre-flight aggregate).
	// Tool-agnostic by design — see CircuitBreakerConfig.
	consecutiveValidationErrorCount int

	// Truncation tracker: detect consecutive max_tokens responses with tool calls
	consecutiveTruncationCount int

	// Parse error tracker: detect consecutive parse failures on the same tool
	consecutiveParseErrorTool  string
	consecutiveParseErrorCount int

	// Contract-rejection tracker: detect consecutive builtin-level invalid_call
	// rejections on the same tool — ErrorKind=invalid_call results that are
	// neither parse failures nor schema-validation rejections, i.e. a
	// builtin's own argument contract rejecting the input. Keyed per tool
	// like parse errors: the failing contract belongs to one tool, and a
	// model fixing tool A while failing tool B's contract is legitimate
	// iteration, not one escalating streak. Legacy ErrorResult (ErrorKind "")
	// is deliberately not counted — its class is unspecified.
	contractRejectTool  string
	contractRejectCount int

	// Fruitless result tracker: detect consecutive minimal-result calls
	consecutiveFruitlessCount int
	fruitlessNudgeAttempted   bool

	// Same-tool repetition tracker: detect same tool with varied args but similar results.
	// sameToolLastResultIsError records whether the previous tracked call to the
	// same tool failed: an error result followed by a retry with changed
	// arguments is legitimate iteration (retry-after-fix), not loop evidence.
	sameToolConsecutiveCount  int
	sameToolLastName          string
	sameToolLastResultLen     int
	sameToolLastResultIsError bool
	sameToolNudgeAttempted    bool

	// Finish nudge tracker: ensure explicit finish tool call before accepting implicit finish
	finishNudgeAttempted bool

	// Mutation gate: when true, finish is rejected if no mutating tool was
	// successfully executed during this step. Prevents "false success" where
	// the agent reads extensively but finishes without making required changes.
	mutationRequired       bool
	mutationNudgeAttempted bool

	// Checklist gate: when enabled (default), a non-trivial step that finishes
	// without ever calling update_checklist, or with unchecked items in its last
	// checklist, receives a nudge before finish is accepted. Improves checklist
	// adoption and incremental updates. Can be disabled via SetChecklistGateEnabled.
	checklistGateEnabled             bool
	checklistMissingNudgeAttempted   bool
	checklistUncheckedNudgeAttempted bool

	// Multi-tool-call response group counter
	responseGroupCounter int64

	// Plan-step context for structured logging
	planStepID    string // e.g. "step_3" (empty if not plan mode)
	planStepIndex int    // 1-based position in plan (0 if not plan mode)
	planStepTotal int    // total steps in plan (0 if not plan mode)

	// Reasoning effort for LLM calls (empty = no reasoning control)
	reasoningEffort string

	// Pre-compaction nudge: context fill % that triggers store_fact warning (0 = disabled)
	preWarningPercent int

	// FinishGuard is an optional callback invoked before finish is accepted.
	// If it returns a non-nil error, finish is rejected with a nudge containing
	// the error message. Used by the Conductor to prevent abandoning pending
	// async delegations.
	finishGuard func(ctx context.Context) error

	// stopTools names ordinary (host-registered) tool calls that TERMINATE the
	// ReAct loop when they execute successfully — a "turn terminator" distinct
	// from the inline finish tool. When a call to one of these tools succeeds,
	// the run ends with Finished=true (the tool's observation becomes the run
	// output) instead of continuing to the next step. It exists so a host can
	// model an explicit control-plane hand-off: e.g. a goal loop's per-turn
	// working run ends the moment the agent declares its goal status, so the
	// turn boundary (and the loop's turn budget) is enforced by the executor
	// rather than relying on the model to stop calling tools. A failed call to
	// a stop tool never terminates the run. Set via SetStopTools; nil (default)
	// keeps the previous behavior — every ordinary tool keeps the loop running.
	stopTools map[string]struct{}

	// resumeSteps holds pre-existing ReAct steps used to resume an executor
	// from a checkpoint. When non-empty, Run seeds the run state with these
	// steps so the step counter continues from len(steps)+1 and the full
	// trajectory (seeded + new steps) is synced to the TrajectoryStore. The
	// caller is responsible for seeding the ContextManager with the same steps
	// (e.g. via memory.ContextWindow.SeedSteps) so they appear in BuildPrompt.
	// Zero-value (nil/empty) restores the default fresh-start behavior.
	resumeSteps []Step

	// pauseChecker, when non-nil, is invoked at every step boundary in Run
	// (after the context-cancellation check). A true return causes Run to stop
	// cooperatively, returning the trajectory so far and the ErrPaused
	// sentinel. Since the tool-call watchdog, it is ALSO polled while a tool
	// call is in flight — on this executor's toolWatchdogInterval ticker (see
	// executeToolCall) — so a long tool reaches its pause checkpoint without
	// waiting for the step boundary; keep it cheap and idempotent. Set via
	// WithPauseChecker or SetPauseChecker. Nil disables pausing (default,
	// backward-compatible behavior).
	pauseChecker func(context.Context) bool

	// toolCallTimeout bounds a single tool call. When positive, executeToolCall
	// abandons its wait for e.tools.Execute after this duration and returns
	// ErrToolTimeout (wrapped with the tool name by the dispatch site), so a
	// stuck tool cannot block the ReAct loop indefinitely. Zero (the default)
	// disables the bound, preserving the pre-watchdog behavior. Set via
	// WithToolCallTimeout or SetToolCallTimeout. Tools named in
	// toolCallTimeoutExempt are never bounded (see that field), and neither
	// are MCP-sourced calls (isMCPToolCall): the MCP engine bounds those with
	// its own budgets, and this generic ceiling's default (300s) sits below
	// the documented 15m/30m elicitation/task budgets.
	toolCallTimeout time.Duration

	// toolCallTimeoutExempt names the tools exempt from toolCallTimeout. They
	// are interactive/long-running orchestration tools that block inside
	// Execute by design — on a human (a confirmation card, ask_user, a plan or
	// goal approval) or on sub-work (a blocking delegate, a synchronously
	// executed plan) — and must not fail the whole run when the ceiling fires.
	// Defaulted to defaultToolCallTimeoutExemptTools in NewExecutor; hosts may
	// extend or replace it via SetToolCallTimeoutExempt. The wait tools are
	// exempt regardless of this field (see alwaysExemptWaitTools) — a
	// replacement or cleared set can never hand them to the ceiling.
	toolCallTimeoutExempt map[string]struct{}

	// toolWatchdogInterval is this executor's pause-poll cadence for a tool
	// call in flight (see executeToolCall). It is defaulted to
	// defaultToolWatchdogInterval in NewExecutor and lives on the instance —
	// never in package state — so shortening it for a test cannot change the
	// real cadence for the rest of the package. Set via the unexported
	// withToolWatchdogInterval option.
	toolWatchdogInterval time.Duration

	// userMessageSource, when non-nil, is invoked at every step boundary in
	// Run, immediately after the pause check and before the LLM call. A
	// non-empty return is appended to the trajectory as a nudge-only step
	// (Step{UserNudge}) and pushed to the ContextManager, so it renders as a
	// {role:user} message in the very next BuildPrompt — the same landing spot
	// as a resume-with-nudge interjection. The source is expected to DRAIN its
	// backing queue on return (one message is delivered per boundary). Set via
	// WithUserMessageSource or SetUserMessageSource. Nil disables live user
	// message injection (default, backward-compatible behavior).
	userMessageSource func(context.Context) string

	logger *slog.Logger
}

// executorOptions holds the optional configuration for an Executor. The zero
// value is a valid starting point; NewExecutor applies sensible defaults
// (NoopEvents, NoopHITLHandler, DefaultCircuitBreakerConfig) before applying
// caller-supplied options.
type executorOptions struct {
	tokenCounter            llm.TokenCounter
	emitter                 Events
	suppressAssistantEvents bool
	streaming               bool
	toolResultBudget        ToolResultBudget
	circuitBreaker          CircuitBreakerConfig
	hitl                    HITLHandler
	resumeSteps             []Step
	pauseChecker            func(context.Context) bool
	toolCallTimeout         time.Duration
	watchdogInterval        time.Duration
	userMessageSource       func(context.Context) string
}

// Option configures an Executor created by NewExecutor. Only types from this
// package can implement Option because apply is unexported.
type Option interface {
	apply(*executorOptions)
}

// Compile-time verification that every option type implements Option.
var (
	_ Option = tokenCounterOption{}
	_ Option = eventsOption{}
	_ Option = suppressAssistantEventsOption(false)
	_ Option = toolResultBudgetOption{}
	_ Option = circuitBreakerOption{}
	_ Option = hitlOption{}
	_ Option = resumeStepsOption{}
	_ Option = pauseCheckerOption{}
	_ Option = toolCallTimeoutOption{}
	_ Option = watchdogIntervalOption{}
	_ Option = userMessageSourceOption{}
)

type tokenCounterOption struct{ Counter llm.TokenCounter }

func (o tokenCounterOption) apply(opts *executorOptions) { opts.tokenCounter = o.Counter }

// WithTokenCounter sets the token counter used for context-fill tracking.
func WithTokenCounter(counter llm.TokenCounter) Option {
	return tokenCounterOption{Counter: counter}
}

type eventsOption struct{ Emitter Events }

func (o eventsOption) apply(opts *executorOptions) { opts.emitter = o.Emitter }

// WithEvents sets the event emitter. If nil, NewExecutor substitutes
// NoopEvents so downstream code never needs nil checks.
func WithEvents(emitter Events) Option { return eventsOption{Emitter: emitter} }

type suppressAssistantEventsOption bool

func (o suppressAssistantEventsOption) apply(opts *executorOptions) {
	opts.suppressAssistantEvents = bool(o)
}

// WithSuppressAssistantEvents disables AssistantChunk/AssistantDone events.
// Set to true for plan-step executors to avoid duplicate assistant messages
// when the orchestrator handles the final output.
func WithSuppressAssistantEvents(suppress bool) Option {
	return suppressAssistantEventsOption(suppress)
}

type streamingOption bool

func (o streamingOption) apply(opts *executorOptions) { opts.streaming = bool(o) }

// WithStreaming enables live streaming of the LLM's text output: text deltas
// are forwarded to the event emitter as AssistantChunk events as they arrive
// from the provider, instead of a single chunk emitted after the response is
// complete. It is opt-in and off by default; when off, behavior is unchanged.
//
// Streaming needs a provider that honors ChatRequest.DeltaSink (the OpenAI Chat
// Completions and Anthropic Messages paths do). A provider that does not stream
// simply ignores the hook, and the executor falls back to emitting the full
// text as one AssistantChunk — so enabling streaming is always safe. Streaming
// is skipped when assistant events are suppressed
// (WithSuppressAssistantEvents(true)).
func WithStreaming(stream bool) Option { return streamingOption(stream) }

type toolResultBudgetOption struct{ Budget ToolResultBudget }

func (o toolResultBudgetOption) apply(opts *executorOptions) { opts.toolResultBudget = o.Budget }

// WithToolResultBudget sets the tool result truncation budget.
func WithToolResultBudget(budget ToolResultBudget) Option {
	return toolResultBudgetOption{Budget: budget}
}

type circuitBreakerOption struct{ Config CircuitBreakerConfig }

func (o circuitBreakerOption) apply(opts *executorOptions) { opts.circuitBreaker = o.Config }

// WithCircuitBreaker sets the circuit breaker thresholds. When omitted,
// NewExecutor uses DefaultCircuitBreakerConfig.
func WithCircuitBreaker(cfg CircuitBreakerConfig) Option {
	return circuitBreakerOption{Config: cfg}
}

type hitlOption struct{ Handler HITLHandler }

func (o hitlOption) apply(opts *executorOptions) { opts.hitl = o.Handler }

// WithHITL sets the human-in-the-loop handler. If nil, NewExecutor substitutes
// NoopHITLHandler.
func WithHITL(handler HITLHandler) Option { return hitlOption{Handler: handler} }

type resumeStepsOption struct{ Steps []Step }

func (o resumeStepsOption) apply(opts *executorOptions) { opts.resumeSteps = o.Steps }

// WithResumeSteps seeds the executor with pre-existing ReAct steps so that Run
// continues from where it left off instead of starting fresh. The step counter
// starts at len(steps)+1 and the full trajectory (seeded plus new steps) is
// synced to the TrajectoryStore so tools such as reflect see the complete
// history.
//
// The caller is responsible for seeding the ContextManager with the same steps
// (e.g. via memory.ContextWindow.SeedSteps) so they are rendered as assistant
// +tool messages in BuildPrompt — the executor itself does not push the
// resumed steps into the context manager. Pass nil or an empty slice (or omit
// the option) to restore the default fresh-start behavior.
//
// Budget: the seeded steps are PRIOR work — the step budget counts only NEW
// steps. The effective limit becomes maxSteps+len(steps) while the step
// counter continues from len(steps)+1, so a resumed run gets a full maxSteps
// of new iterations and the step-limit HITL boundary fires exactly maxSteps
// new steps in, regardless of how long the seeded trajectory is.
func WithResumeSteps(steps []Step) Option {
	return resumeStepsOption{Steps: steps}
}

type pauseCheckerOption struct{ Checker func(context.Context) bool }

func (o pauseCheckerOption) apply(opts *executorOptions) { opts.pauseChecker = o.Checker }

// WithPauseChecker installs a cooperative pause signal checked at every step
// boundary in Run, immediately after the context-cancellation check. When the
// checker returns true at the top of an iteration, Run returns the trajectory
// collected so far — including the last completed tool result — together with
// the sentinel ErrPaused and Finished: false. A nil/omitted checker means the
// loop never pauses on its own (the default, fully backward-compatible
// behavior). The checker must be safe to call from the Run goroutine and
// should be cheap and idempotent; it is invoked once per step boundary AND,
// while a tool call is in flight, polled on the toolWatchdogInterval ticker
// (see executeToolCall). It is also consulted on a mid-run context.Canceled:
// a cancellation with a tripped signal is the pause manifesting through an
// abandoned ancestor context and checkpoints as ErrPaused instead of failing
// (see pauseManifestedAsCancel).
func WithPauseChecker(checker func(context.Context) bool) Option {
	return pauseCheckerOption{Checker: checker}
}

type toolCallTimeoutOption struct{ Timeout time.Duration }

func (o toolCallTimeoutOption) apply(opts *executorOptions) { opts.toolCallTimeout = o.Timeout }

// WithToolCallTimeout installs the per-tool-call ceiling at construction time.
// When positive, executeToolCall abandons its wait for a tool that exceeds the
// duration and Run returns an error wrapping ErrToolTimeout (naming the tool),
// so a stuck tool cannot block the ReAct loop indefinitely. A zero value (the
// default, fully backward-compatible behavior) disables the bound. See
// DefaultToolCallTimeout for the recommended value.
func WithToolCallTimeout(timeout time.Duration) Option {
	return toolCallTimeoutOption{Timeout: timeout}
}

type watchdogIntervalOption struct{ Interval time.Duration }

func (o watchdogIntervalOption) apply(opts *executorOptions) { opts.watchdogInterval = o.Interval }

// withToolWatchdogInterval overrides the executor's pause-poll cadence (see
// toolWatchdogInterval). It is unexported on purpose: the cadence is an
// internal detail, and keeping the seam on the instance means a test cannot
// leak a shortened cadence into production or into a parallel test. A
// non-positive duration is ignored and the default applies.
func withToolWatchdogInterval(interval time.Duration) Option {
	return watchdogIntervalOption{Interval: interval}
}

type userMessageSourceOption struct{ Source func(context.Context) string }

func (o userMessageSourceOption) apply(opts *executorOptions) { opts.userMessageSource = o.Source }

// WithUserMessageSource installs a live user-message source polled at every
// step boundary in Run, immediately after the pause check and before the LLM
// call. A non-empty return is appended to the trajectory as a nudge-only step
// (Step{UserNudge}) and pushed to the ContextManager, so it lands as a
// {role:user} message in the very next LLM request. The source drains its
// backing queue on return (at most one message is delivered per boundary).
// A nil/omitted source disables the injection (the default, fully
// backward-compatible behavior). The source must be safe to call from the Run
// goroutine and must be cheap; it is invoked once per step.
func WithUserMessageSource(source func(context.Context) string) Option {
	return userMessageSourceOption{Source: source}
}

// NewExecutor creates a new Executor.
//
// llmRouter, toolRegistry, and maxSteps are required. Optional configuration
// is supplied via Option values (see WithTokenCounter, WithEvents,
// WithSuppressAssistantEvents, WithToolResultBudget, WithCircuitBreaker, and
// WithHITL). Defaults: nil emitter → NoopEvents, nil HITL → NoopHITLHandler,
// circuit breaker → DefaultCircuitBreakerConfig.
func NewExecutor(llmRouter LLMCaller, toolRegistry ToolExecutor, maxSteps int, opts ...Option) *Executor {
	o := executorOptions{
		circuitBreaker: DefaultCircuitBreakerConfig(),
	}
	for _, opt := range opts {
		opt.apply(&o)
	}
	// Use NoopEvents if nil to avoid nil checks throughout the code.
	if o.emitter == nil {
		o.emitter = &NoopEvents{}
	}
	if o.hitl == nil {
		o.hitl = &NoopHITLHandler{}
	}
	if o.watchdogInterval <= 0 {
		o.watchdogInterval = defaultToolWatchdogInterval
	}
	return &Executor{
		llm:                     llmRouter,
		tools:                   toolRegistry,
		tokenCounter:            o.tokenCounter,
		maxSteps:                maxSteps,
		emitter:                 o.emitter,
		suppressAssistantEvents: o.suppressAssistantEvents,
		streaming:               o.streaming,
		toolResultBudget:        o.toolResultBudget,
		circuitBreaker:          o.circuitBreaker,
		hitl:                    o.hitl,
		checklistGateEnabled:    true,
		nonCacheableTools:       copyNonCacheableTools(defaultNonCacheableTools),
		resumeSteps:             o.resumeSteps,
		pauseChecker:            o.pauseChecker,
		toolCallTimeout:         o.toolCallTimeout,
		toolCallTimeoutExempt:   copyToolNameSet(defaultToolCallTimeoutExemptTools),
		toolWatchdogInterval:    o.watchdogInterval,
		userMessageSource:       o.userMessageSource,
	}
}

// SetLogger sets the logger for the executor.
func (e *Executor) SetLogger(l *slog.Logger) { e.logger = l }

// SetReasoningEffort sets the reasoning effort for LLM calls.
func (e *Executor) SetReasoningEffort(effort string) { e.reasoningEffort = effort }

// SetStreaming enables or disables live streaming of the LLM's text output
// (see WithStreaming).
func (e *Executor) SetStreaming(stream bool) { e.streaming = stream }

// SetMutationRequired configures the mutation gate. When true, the executor
// will not accept a finish call unless at least one mutating tool (write_file,
// edit_file, create_directory, delete_file, delete_directory) was successfully
// executed during this step. A nudge is injected on the first attempt; on the
// second attempt the step is marked as not finished (Finished: false).
func (e *Executor) SetMutationRequired(required bool) { e.mutationRequired = required }

// SetChecklistGateEnabled enables or disables the checklist gate. When enabled
// (the default), a non-trivial step that finishes without having called
// update_checklist, or whose last checklist has unchecked items, receives a
// nudge prompting the agent to maintain or complete its checklist. The gate is
// a soft nudge: after one nudge attempt, finish is accepted regardless.
func (e *Executor) SetChecklistGateEnabled(enabled bool) { e.checklistGateEnabled = enabled }

// SetPreWarningPercent sets the context fill percentage that triggers the pre-compaction
// store_fact nudge. When fill reaches this threshold (but is below the compaction trigger),
// a warning listing vulnerable tool outputs is appended to the observation.
func (e *Executor) SetPreWarningPercent(percent int) { e.preWarningPercent = percent }

// SetFinishGuard sets an optional callback invoked before finish is accepted.
// If the callback returns a non-nil error, finish is rejected with a nudge
// containing the error message. Used by the Conductor to prevent
// abandoning pending async delegations.
func (e *Executor) SetFinishGuard(fn func(ctx context.Context) error) { e.finishGuard = fn }

// SetStopTools marks ordinary tool names that terminate the ReAct loop when
// they execute successfully (see the stopTools field). A successful call to any
// listed tool ends the run with Finished=true, using the call's observation as
// the run output — a terminal boundary driven by a host-registered tool rather
// than the inline finish tool. The installed finish guard (SetFinishGuard) is
// consulted exactly as it is for finish; the mutation and checklist gates are
// NOT applied on this path, because a stop tool is a host-declared turn
// terminator rather than a model-authored finish. A failed call to a stop tool
// does not terminate the run. Passing no names (or only empty strings) clears
// the set and restores the default behavior.
func (e *Executor) SetStopTools(names ...string) {
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		if n != "" {
			m[n] = struct{}{}
		}
	}
	if len(m) == 0 {
		e.stopTools = nil
		return
	}
	e.stopTools = m
}

// SetPauseChecker installs a cooperative pause signal checked at every step
// boundary in Run (immediately after the context-cancellation check). When the
// checker returns true, Run returns the trajectory so far together with the
// ErrPaused sentinel. Pass nil to clear a previously installed checker and
// restore the default non-pausing behavior. Must be called before Run. A
// canceled context with a tripped checker checkpoints as ErrPaused too — the
// pause's abandonment manifestation (see pauseManifestedAsCancel).
func (e *Executor) SetPauseChecker(fn func(context.Context) bool) { e.pauseChecker = fn }

// SetToolCallTimeout installs the per-tool-call ceiling. When positive,
// executeToolCall abandons its wait for a tool that exceeds the duration and
// Run returns an error wrapping ErrToolTimeout (wrapped with the tool name), so
// a stuck tool cannot block the ReAct loop indefinitely — pause and cancel
// remain observable while the tool is in flight. A zero value (the default)
// disables the bound and restores the pre-watchdog behavior. Tools named in the
// exemption set (see SetToolCallTimeoutExempt) are never bounded. See
// DefaultToolCallTimeout for the recommended value. Must be called before Run.
func (e *Executor) SetToolCallTimeout(timeout time.Duration) { e.toolCallTimeout = timeout }

// SetToolCallTimeoutExempt replaces the set of tool names exempt from the
// per-tool-call ceiling (see SetToolCallTimeout). These are the interactive /
// long-running orchestration tools that block on a human or on sub-work by
// design — ask_user, declare_plan, propose_goal, a blocking delegate, a
// synchronously executed plan — and must not fail the whole run when the
// ceiling fires. Passing no names (or only empty strings) clears the
// exemption so every ordinary tool is bounded again. The wait tools
// (wait, wait_for_one, wait_for_all) are NOT governed by this set — they are
// exempt unconditionally, because parking the loop on a wall-clock wait is
// their entire purpose and no replacement, not even a cleared map, may hand
// them to the ceiling (see alwaysExemptWaitTools). Must be called before Run.
func (e *Executor) SetToolCallTimeoutExempt(names ...string) {
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		if n != "" {
			m[n] = struct{}{}
		}
	}
	if len(m) == 0 {
		e.toolCallTimeoutExempt = nil
		return
	}
	e.toolCallTimeoutExempt = m
}

// isToolCallTimeoutExempt reports whether name is exempt from the per-tool-call
// ceiling. The wait tools are exempt unconditionally (alwaysExemptWaitTools) —
// their wall-clock parking is their entire purpose — so they stay exempt even
// when the instance set was replaced or cleared; every other name comes from
// the instance set alone.
func (e *Executor) isToolCallTimeoutExempt(name string) bool {
	if _, ok := alwaysExemptWaitTools[name]; ok {
		return true
	}
	_, ok := e.toolCallTimeoutExempt[name]
	return ok
}

// isMCPToolCall reports whether name resolves to an MCP-sourced tool (any
// non-core source — the same convention toolResultMeta uses for
// meta.IsMCP; the MCP gateway is the only RegisterWithSource caller, so a
// non-core source IS an MCP tool). MCP calls are exempt from the
// toolCallTimeout ceiling: the fl1nt engine bounds those with its own
// budgets — the elicitation human-wait budget (mcp.mrtr.input_timeout,
// default 15m, ADR-151) and the overall task budget (mcp.tasks.timeout,
// default 30m, ADR-152) sit above the ceiling's default 300s, and the
// per-leg call_timeout (default 60s) already sits below it and bounds
// ordinary legs — so applying the ceiling would fail a healthy
// human-paced elicitation wait at minute five and make the ADR budgets
// unreachable at the default configuration. Pause and
// stop stay live for these calls: only the ceiling arm is skipped, the
// ctx.Done and pause-poll arms are not.
func (e *Executor) isMCPToolCall(name string) bool {
	source := e.tools.GetToolSource(name)
	return source != "" && source != "core"
}

// copyToolNameSet returns a shallow copy of src (nil when src is empty) so a
// per-executor set never aliases the package-level default.
func copyToolNameSet(src map[string]struct{}) map[string]struct{} {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]struct{}, len(src))
	for k := range src {
		dst[k] = struct{}{}
	}
	return dst
}

// SetUserMessageSource installs a live user-message source polled at every
// step boundary in Run, immediately after the pause check and before the LLM
// call. A non-empty return lands as a {role:user} message in the very next LLM
// request (nudge-only step + ContextManager AddStep). The source drains its
// backing queue on return — at most one message is delivered per boundary.
// Pass nil to clear a previously installed source and restore the default
// no-injection behavior. Must be called before Run.
func (e *Executor) SetUserMessageSource(fn func(context.Context) string) { e.userMessageSource = fn }

// log returns the executor's logger or a discard logger if none was set.
func (e *Executor) log() *slog.Logger {
	if e.logger != nil {
		return e.logger
	}
	return slog.New(slog.DiscardHandler)
}

// SetPlanContext sets plan-step metadata for structured logging.
// Call this before Run() when the executor is handling a plan step.
func (e *Executor) SetPlanContext(stepID string, index, total int) {
	e.planStepID = stepID
	e.planStepIndex = index
	e.planStepTotal = total
}

// SetHITLHandler sets the human-in-the-loop handler for tool call interception and step limit decisions.
func (e *Executor) SetHITLHandler(h HITLHandler) {
	if h == nil {
		h = &NoopHITLHandler{}
	}
	e.hitl = h
}

// SetToolCache sets the shared tool result cache for this executor.
// All tool results will be stored in this cache before truncation.
func (e *Executor) SetToolCache(cache *ToolResultCache) {
	e.toolCache = cache
}

// SetPerToolTruncation sets per-tool truncation defaults for Stage 1 (line/byte-based).
// The provided map is deep-copied so the caller may freely mutate it after the call.
func (e *Executor) SetPerToolTruncation(cfg map[string]ToolTruncationConfig) {
	if cfg == nil {
		e.perToolTruncation = nil
		return
	}
	cloned := make(map[string]ToolTruncationConfig, len(cfg))
	for k, v := range cfg {
		cloned[k] = v
	}
	e.perToolTruncation = cloned
}

// AddNonCacheableTools adds tool names to the set of tools whose results are
// not cached. This extends the fl1nt-provided defaults (see defaultNonCacheableTools)
// with consumer-specific meta-tools. Tools already in the set are no-ops.
// Must be called before Run.
func (e *Executor) AddNonCacheableTools(names ...string) {
	if e.nonCacheableTools == nil {
		e.nonCacheableTools = copyNonCacheableTools(defaultNonCacheableTools)
	}
	for _, n := range names {
		e.nonCacheableTools[n] = struct{}{}
	}
}

// copyNonCacheableTools returns a shallow copy of the given map so that each
// Executor owns an independent set that can be extended via AddNonCacheableTools
// without mutating the package-level default.
func copyNonCacheableTools(src map[string]struct{}) map[string]struct{} {
	dst := make(map[string]struct{}, len(src))
	for k := range src {
		dst[k] = struct{}{}
	}
	return dst
}

// computeBudgetCap derives the Stage 2 token cap from the configured budget and
// the context manager's available tokens. It returns (capTokens, false) when the
// budget is disabled (HardCapTokens <= 0), and (capTokens, true) otherwise. The
// cap is min(HardCapTokens, AvailableTokens * MaxFillFraction) with a 256-token
// floor. Shared by applyToolResultBudget (truncation) and willBudgetTruncate
// (prediction) so the two decisions can never drift apart.
func (e *Executor) computeBudgetCap(cw ContextManager) (capTokens int, applies bool) {
	if e.toolResultBudget.HardCapTokens <= 0 {
		return 0, false
	}
	available := cw.AvailableTokens()
	adaptiveCap := int(float64(available) * e.toolResultBudget.MaxFillFraction)
	capTokens = e.toolResultBudget.HardCapTokens
	if adaptiveCap < capTokens {
		capTokens = adaptiveCap
	}
	// Minimum floor to avoid useless truncation.
	if capTokens < 256 {
		capTokens = 256
	}
	return capTokens, true
}

// willBudgetTruncate reports whether applyToolResultBudget would truncate the
// given observation. It mirrors applyToolResultBudget's decision (same cap via
// computeBudgetCap, same len/4 token estimate, same charLimit check) without
// performing the truncation or appending a notice. Used by processToolResult to
// decide cache-on-truncate for non-cacheable tools before Stage 2 runs.
func (e *Executor) willBudgetTruncate(observation string, cw ContextManager) bool {
	capTokens, applies := e.computeBudgetCap(cw)
	if !applies {
		return false
	}
	// Estimate observation tokens (rough: len/4) — must match applyToolResultBudget.
	observationTokens := len(observation) / 4
	if observationTokens <= capTokens {
		return false
	}
	charLimit := capTokens * 4
	return charLimit < len(observation)
}

// applyToolResultBudget truncates a tool result if it exceeds the budget.
// The budget is min(HardCapTokens, AvailableTokens * MaxFillFraction) with a 256-token floor.
// When truncated, a notice is appended to inform the model. If cacheHash is non-empty,
// the notice includes the hash and an instruction to use tool_result_read.
func (e *Executor) applyToolResultBudget(observation string, cw ContextManager, toolName, cacheHash string) string {
	capTokens, applies := e.computeBudgetCap(cw)
	if !applies {
		return observation
	}

	// Estimate observation tokens (rough: len/4)
	observationTokens := len(observation) / 4

	if observationTokens <= capTokens {
		return observation
	}

	// Truncate to cap (in chars, approx capTokens*4)
	charLimit := capTokens * 4
	if charLimit >= len(observation) {
		return observation
	}

	// UTF-8 safe: walk back to the last valid codepoint boundary so the
	// truncated observation never ends with a split multi-byte rune.
	truncated := observation[:charLimit]
	for truncated != "" && !utf8.ValidString(truncated) {
		truncated = truncated[:len(truncated)-1]
	}

	// Generate context-aware hint based on tool name
	hint := getTruncationHint(toolName)

	// Include hash and tool_result_read instruction when available
	hashHint := ""
	if cacheHash != "" {
		hashHint = fmt.Sprintf(
			" This output was truncated by token budget. Hash: %s. "+
				"Use tool_result_read(hash=\"%s\", start_line=N, num_lines=M) to read the full cached result in fragments.",
			cacheHash, cacheHash,
		)
	}

	return truncated + fmt.Sprintf(
		"\n\n[OUTPUT TRUNCATED: showing ~%d of ~%d tokens (%.0f%%).%s %s]",
		capTokens, observationTokens, float64(capTokens)/float64(observationTokens)*100, hashHint, hint,
	)
}

// getTruncationHint returns a context-aware hint based on the tool name.
func getTruncationHint(toolName string) string {
	switch toolName {
	case tools.ToolReadFile:
		return "Re-read the file with start_line/end_line to see specific sections, or use ripgrep to search for specific content."
	case tools.ToolRipgrep, tools.ToolGrep:
		return "Narrow your search pattern or add path filters to reduce results."
	case tools.ToolGlob:
		return "Use a more specific glob pattern to reduce results."
	case tools.ToolWebFetch:
		return "The page content was truncated. Ask the user to open the URL directly, or try fetching a more specific page."
	default:
		return "Break into smaller operations or use targeted queries."
	}
}

// applyPerToolTruncation applies Stage 1 line/byte-based truncation from per-tool config.
// Returns the (possibly truncated) content and a boolean indicating whether truncation occurred.
func (e *Executor) applyPerToolTruncation(content, toolName string) (string, bool) {
	if e.perToolTruncation == nil {
		return content, false
	}
	cfg, ok := e.perToolTruncation[toolName]
	if !ok {
		return content, false
	}
	truncated := false

	// Line-based truncation
	if cfg.MaxLines > 0 {
		lines := strings.Split(content, "\n")
		if len(lines) > cfg.MaxLines {
			content = strings.Join(lines[:cfg.MaxLines], "\n")
			truncated = true
		}
	}

	// Byte-based truncation (UTF-8 safe: walk back to last valid codepoint boundary).
	if cfg.MaxBytes > 0 && len(content) > cfg.MaxBytes {
		truncatedContent := content[:cfg.MaxBytes]
		for truncatedContent != "" && !utf8.ValidString(truncatedContent) {
			truncatedContent = truncatedContent[:len(truncatedContent)-1]
		}
		content = truncatedContent
		truncated = true
	}

	return content, truncated
}

// FormatFragmentationNudge returns a message instructing the LLM how to read
// truncated output in fragments via tool_result_read.
// When maxSliceHint is 0, the truncation was triggered by a byte limit
// (MaxLines was 0); the message is adjusted accordingly.
// It is exported so alternate loop implementations (host-owned loops that
// reuse this SDK's agent primitives) can render the identical
// recovery contract for tool_result_read.
func FormatFragmentationNudge(hash, toolName string, maxSliceHint int) string {
	if maxSliceHint == 0 {
		return fmt.Sprintf(
			"\n\n[This output was truncated to the configured byte limit for '%s'. "+
				"The full result is cached with hash: %s. "+
				"Use tool_result_read(hash=\"%s\", start_line=1, num_lines=N) to read fragments. "+
				"num_lines must not exceed 2000.]",
			toolName, hash, hash,
		)
	}
	return fmt.Sprintf(
		"\n\n[This output was truncated to %d lines for '%s'. "+
			"The full result is cached with hash: %s. "+
			"Use tool_result_read(hash=\"%s\", start_line=1, num_lines=N) to read fragments. "+
			"num_lines must not exceed %d.]",
		maxSliceHint, toolName, hash, hash, maxSliceHint,
	)
}

// fileBackedNudgePrefix is the prefix of nudge messages appended for file-backed
// cache entries (read_file) — see formatFileBackedNudge. processToolResult
// tracks the nudge it appends in a local variable (no string re-discovery), so
// this constant is retained as the canonical prefix for tests and host-side
// diagnostics that recognize the nudge in an observation.
const fileBackedNudgePrefix = "\n\n[File content cached with hash:"

// formatFileBackedNudge returns a message informing the LLM that the file
// content is cached with the given hash and that additional fragments can be
// read via tool_result_read. Unlike FormatFragmentationNudge, this is appended
// even when Stage 1 truncation did not fire — it serves the token-economy use
// case (LLM reads fragments on demand) rather than truncation recovery.
func formatFileBackedNudge(hash string) string {
	return fmt.Sprintf(
		"\n\n[File content cached with hash: %s. "+
			"Use tool_result_read(hash=\"%s\", start_line=N, num_lines=M) to read additional fragments.]",
		hash, hash,
	)
}

// resolveToolResultReadDisplay resolves a tool_result_read call against the
// tool result cache for DISPLAY purposes: the emitted tool_call event should
// carry the ORIGINAL tool's base name (callers append " (cached)" or
// " (batched)") and the original call's args — with the requested fragment
// window overlaid by mergeFragmentWindow — so the chat UI can render the real
// file path / URL / command in the card title instead of the bare tool name.
//
// resolved is false for every other tool and for hashes that do not resolve
// (unknown, evicted); in that case name/input are returned unchanged and the
// caller emits the call as-is.
func (e *Executor) resolveToolResultReadDisplay(name string, input json.RawMessage) (baseName, displayInput string, resolved bool) {
	if name != tools.ToolResultRead || e.toolCache == nil {
		return name, string(input), false
	}
	var trParams struct {
		Hash string `json:"hash"`
	}
	if json.Unmarshal(input, &trParams) != nil || trParams.Hash == "" {
		return name, string(input), false
	}
	entry, ok := e.toolCache.Get(trParams.Hash)
	if !ok {
		return name, string(input), false
	}
	displayInput = string(input)
	if entry.Input != "" {
		displayInput = mergeFragmentWindow(entry.Input, displayInput)
	}
	return entry.ToolName, displayInput, true
}

// mergeFragmentWindow overlays the tool_result_read fragment window params
// (hash / start_line / num_lines / line) from frag onto the original tool's
// args so a cached card describes the fragment it actually returns: the card
// title, the file link's target line, and the body's line badge all reflect
// the requested window rather than the original call's. The original args'
// end_line is dropped only when frag supplies a real window (start_line,
// num_lines, or line), because end_line describes the ORIGINAL window, not
// this fragment; a hash-only call keeps the original end_line so the cached
// card still points at the original target line. When frag requests a single
// line (the `line` escape hatch), the stale start_line and num_lines are
// dropped too. Returns orig unchanged when either side is not a JSON object
// (the caller then displays the fragment args as-is).
func mergeFragmentWindow(orig, frag string) string {
	var base, f map[string]any
	if err := json.Unmarshal([]byte(orig), &base); err != nil || base == nil {
		return orig
	}
	if err := json.Unmarshal([]byte(frag), &f); err != nil || f == nil {
		return orig
	}
	if _, singleLine := f["line"]; singleLine {
		// `line` takes precedence over both start_line and num_lines (see
		// toolResultReadInput / tool_result_read schema): a single-line read
		// makes a stale original start_line AND num_lines misleading.
		delete(base, "start_line")
		delete(base, "num_lines")
	}
	hasWindow := false
	for _, k := range []string{"start_line", "num_lines", "line"} {
		if _, ok := f[k]; ok {
			hasWindow = true
			break
		}
	}
	for _, k := range []string{"hash", "start_line", "num_lines", "line"} {
		if v, ok := f[k]; ok {
			base[k] = v
		}
	}
	if hasWindow {
		delete(base, "end_line")
	}
	merged, err := json.Marshal(base)
	if err != nil {
		return orig
	}
	return string(merged)
}

// buildCacheMeta extracts file metadata from tool input for file-based tools.
// Returns ToolCacheMeta with FilePath/FileMtime/FileSize set for file tools,
// and IsMCP set for MCP-sourced tools. For read_file, FileBacked is set to
// true so the cache entry references the file on disk instead of storing
// content in memory — unless the tool opts into content-backed caching via
// tools.ContentBackedReader (e.g. a read wrapper that returns a transformed
// view of the file), in which case FileBacked stays false but the file
// coherence metadata is still attached.
func (e *Executor) buildCacheMeta(ctx context.Context, toolName string, input json.RawMessage) ToolCacheMeta {
	var meta ToolCacheMeta

	// Retain the original input (Store caps its size) so a later
	// tool_result_read of this entry can be displayed with the original call's
	// arguments — the chat UI then shows the real path / URL / command instead
	// of the bare tool name. Set before the MCP early-return: MCP entries
	// benefit from it just the same.
	meta.Input = string(input)

	// Detect MCP tools via source.
	if source := e.tools.GetToolSource(toolName); source != "" && source != "core" {
		meta.IsMCP = true
		return meta // MCP tools don't get file coherence metadata
	}

	// Extract file path for file-based tools.
	switch toolName {
	case tools.ToolReadFile, tools.ToolWriteFile, tools.ToolEditFile:
		var params struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(input, &params); err == nil && params.Path != "" {
			absPath := params.Path
			if !filepath.IsAbs(absPath) {
				if wsPath := tools.WorkspacePathFrom(ctx); wsPath != "" {
					absPath = filepath.Join(wsPath, absPath)
				}
			}
			// Validate path is within workspace boundary before stat.
			if wsPath := tools.WorkspacePathFrom(ctx); wsPath != "" {
				if !isPathWithinWorkspace(ctx, absPath, wsPath) {
					return meta
				}
			}
			if info, err := os.Stat(absPath); err == nil {
				meta.FilePath = absPath
				meta.FileMtime = info.ModTime().UnixNano()
				meta.FileSize = info.Size()
				// read_file uses the file on disk as its cache backing store.
				// write_file and edit_file produce new content that must be
				// cached in memory (they are mutation tools, not reads).
				// A read wrapper that returns a transformed view of the file
				// (tools.CacheModeContentBacked, via ContentBackedReader)
				// overrides this: the result is cached in memory, but the file
				// coherence metadata above is kept so the executor can still
				// detect source-file changes.
				if toolName == tools.ToolReadFile &&
					e.tools.CacheStrategy(ctx, toolName, input) != tools.CacheModeContentBacked {
					meta.FileBacked = true
				}
			}
		}
	}

	return meta
}

// isPathWithinWorkspace checks whether the given absolute path lies within the workspace root.
// It delegates to [tools.IsWithinRoot], which resolves symlinks and folds letter
// case only when the session flag is set (i.e. the filesystem was detected
// case-insensitive). On error it fails safe by returning false.
func isPathWithinWorkspace(ctx context.Context, path, workspaceRoot string) bool {
	return tools.IsWithinRoot(ctx, workspaceRoot, path)
}

// pauseManifestedAsCancel reports whether the run's context died from a
// cancellation while the cooperative pause signal is tripped. A host that
// pauses mid-tool dismisses the in-flight blocking tool (a delegate wave, a
// plan wave) by cancelling that tool's derived context, and the cancellation
// reaches every subagent inheriting it. Reporting it as a bare cancellation
// would fail those subagents with "context canceled" instead of checkpointing
// them as the cooperative pause the host asked for, so the cancellation sites
// translate it into ErrPaused (see the step-boundary check in Run and the
// executeToolCall arms). Deliberately narrow: only context.Canceled — never
// context.DeadlineExceeded, so a genuine budget/timeout death stays loud even
// when a pause is simultaneously pending. An untripped checker (or none
// installed — the default) keeps cancellation fully authoritative: a genuine
// Stop reports cancellation, exactly as before.
func (e *Executor) pauseManifestedAsCancel(ctx context.Context) bool {
	if !errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	return e.pauseChecker != nil && e.pauseChecker(ctx)
}

// checkpointAsPause builds the cooperative-pause checkpoint every pause exit
// of Run returns — the regular step-boundary pause, and the cancellation
// sites where the pause manifested through an abandoned ancestor context
// (see pauseManifestedAsCancel). It first flushes a verification left pending
// by an abandoned response group: a group cut short by a circuit-breaker
// continue or a detector's early return never reaches the last-call hook, so
// state.pendingVerifyEdit can still be set at any pause exit (Run's boundary,
// its LLM-call error arm and its tool-call error arm alike). Without the
// flush a resumed run would never verify that edit. On a live context the
// runner is bounded by the checkpoint budget; on an already-dead context (the
// manifestation arms) a honoring runner reports immediately that the command
// could not run, the budget timer still caps a cancellation-ignoring one, and
// the edit stays marked unverified either way.
func (e *Executor) checkpointAsPause(ctx context.Context, state *runState) (*ExecutorResult, error) {
	e.flushPendingVerifyOnEditAtCheckpoint(ctx, state)
	return &ExecutorResult{Steps: state.allSteps, Finished: false}, ErrPaused
}

// Run executes the ReAct loop for the given task tools and context manager.
// The caller is responsible for setting the task context (via tools.WithTaskContext)
// before calling Run.
func (e *Executor) Run(ctx context.Context, taskTools []tools.ToolDescriptor, cw ContextManager) (*ExecutorResult, error) {
	// Scope the namespaced tool-not-found diagnostic (tools.ToolNotFoundResult)
	// to this run's effective catalog. taskTools is the grant the caller handed
	// this Run — for a delegation it is the delegation's TaskTools — so a
	// namespaced miss such as "functions.bash_exec" may only recommend a
	// candidate this run can actually call. Without the scope, a tool that is
	// registered globally but excluded from the grant (e.g. bash_exec under a
	// read-only delegation) would be recommended, pointing error recovery
	// outside the task-scoped grant. The scope is diagnostic-only: exact-name
	// dispatch, validation, policy, and confirmation are unchanged. finish is
	// appended to mirror buildToolDefinitions (it is intercepted inline before
	// dispatch, so its presence in the scope is inert).
	scope := make([]string, 0, len(taskTools)+1)
	for _, t := range taskTools {
		scope = append(scope, t.Name)
	}
	scope = append(scope, "finish")
	ctx = tools.WithCatalogScope(ctx, scope)

	// Build tool definitions from taskTools
	toolDefs := e.buildToolDefinitions(taskTools)

	// Reserve the fixed per-request tool-schema overhead out of the context
	// budget. Tool schemas are attached to every request but are not counted
	// by the conversation tracker, so without this reserve the fill estimate
	// systematically under-counts against local/self-hosted engines that
	// overflow on the true wire size. ContextManagers that don't implement the
	// capability skip the reserve (graceful degradation).
	if oa, ok := cw.(ToolOverheadAware); ok {
		oa.SetToolOverhead(llm.EstimateToolDefinitions(toolDefs))
	}

	// Track if we have meaningful tools (beyond just finish)
	hasTools := len(taskTools) > 0

	state := &runState{effectiveMaxSteps: e.maxSteps}

	// Determine whether update_checklist is available to this executor. The
	// checklist gate only activates when the agent can actually call it.
	state.checklistAvailable = false
	for _, t := range taskTools {
		if t.Name == "update_checklist" {
			state.checklistAvailable = true
			break
		}
	}

	// Seed prior steps when resuming, so the step counter continues from
	// where it left off and the TrajectoryStore sync includes the full
	// trajectory (seeded plus new steps). startStep is the first step number
	// the resumed loop should execute; it defaults to 1 (fresh start).
	startStep := 1
	if len(e.resumeSteps) > 0 {
		state.allSteps = e.resumeSteps
		startStep = len(e.resumeSteps) + 1
		// The step budget counts NEW steps: the seeded trajectory is prior
		// work, not a charge against this run. Charging it (the old behavior:
		// effectiveMaxSteps == e.maxSteps) made a resume whose trajectory had
		// reached the budget a structural no-op — startStep sat beyond
		// effectiveMaxSteps+1, the loop body never ran (no LLM call, no
		// step-limit HITL), and the run "finished" partial with zero work.
		// Extending the budget by the seeded length guarantees the loop is
		// entered (startStep <= effectiveMaxSteps+1 always holds) and grants
		// the resumed run a full e.maxSteps of new iterations; the boundary
		// HITL then fires exactly e.maxSteps new steps in, with the displayed
		// pair (stepNum from len+1, effectiveMaxSteps = maxSteps+len) staying
		// coherent.
		state.effectiveMaxSteps += len(e.resumeSteps)
		// Seed the ResponseGroup counter past the resumed trajectory. The
		// counter is per-Executor, and a resume may run on a fresh Executor
		// (e.g. the Conductor builds one per Run): without seeding, the new
		// Executor's first multi-call response would reuse a group id already
		// present in the seeded steps. Adjacent steps with equal ids are
		// merged into ONE assistant message by the grouped renderers, which
		// would silently drop the resumed turn's thought/reasoning and
		// misattribute its tool calls to the previous turn.
		for i := range e.resumeSteps {
			if g := e.resumeSteps[i].ResponseGroup; g > e.responseGroupCounter {
				e.responseGroupCounter = g
			}
		}
	}

	// Close any still-open live assistant stream when this Run exits —
	// a successful explicit finish, an error, a pause or the step limit
	// must not leave the Events consumer's accumulator holding this
	// Run's text for the NEXT Run to append to (see
	// finalizeAssistantStream).
	defer e.finalizeAssistantStream(state)

	for state.stepNum = startStep; state.unlimitedSteps || state.stepNum <= state.effectiveMaxSteps+1; state.stepNum++ {
		// Turn-boundary invalidation of the executor short-circuit cache:
		// entries live for ONE response. Replays are served only to identical
		// repeats among the siblings of the current response; anything carried
		// over from an earlier response — or from a previous Run on this
		// instance, resumed or not — is dropped here. The whitelisted tools
		// observe state that changes without any tool execution in between
		// (a completing async subagent, a parallel store_fact, background
		// indexing), so a cross-response replay could serve a stale
		// "[unchanged]" observation; see shortCircuitCacheableTools. This
		// also makes "a resumed run starts with an empty cache" structural:
		// the first iteration of every Run clears it.
		e.shortCircuitCache = nil

		// Sync trajectory to the store so tools (e.g. reflect) can access it.
		if ts := TrajectoryStoreFromContext(ctx); ts != nil {
			ts.Sync(state.allSteps)
		}

		// Handle step-limit boundary
		if action := e.handleStepLimitBoundary(ctx, state, cw); action == actionReturn {
			return state.finishResult, nil //nolint:nilerr // intentional: callback error means stop, not fatal
		} else if action == actionBreak {
			break
		}

		// Emit step start
		e.emitter.StepStart(state.stepNum)
		state.stepStartTime = time.Now()

		// Check context cancellation. A cancellation whose pause signal is
		// tripped is the pause manifesting through an abandoned ancestor
		// context (a host dismissed a blocking tool on pause — e.g. a delegate
		// wave), so it checkpoints as the cooperative pause instead of failing
		// with a bare "context canceled". An untripped checker keeps
		// cancellation authoritative.
		if err := ctx.Err(); err != nil {
			if e.pauseManifestedAsCancel(ctx) {
				return e.checkpointAsPause(ctx, state)
			}
			return nil, err
		}

		// Cooperative pause check (step boundary). Trips after the context
		// check so a cancelled run with an UNTRIPPED pause signal reports
		// cancellation, not pause (a tripped signal with a dead context is
		// handled above as the pause's abandonment manifestation).
		// state.allSteps holds every completed step — including the most
		// recent tool result — so the returned trajectory is a resumable
		// checkpoint. With no checker installed this is a no-op and the loop
		// behaves exactly as before.
		if e.pauseChecker != nil && e.pauseChecker(ctx) {
			// checkpointAsPause flushes a verification left pending by an
			// abandoned response group (see its doc) — the spec's blanket
			// "flushed before the checkpoint is returned" contract.
			return e.checkpointAsPause(ctx, state)
		}

		// Live user message (step boundary). Polled after the pause check so a
		// pausing run never swallows a message that would otherwise be
		// delivered in a future LLM call: the queue keeps holding it for the
		// resumed run (see the drain-on-return contract of userMessageSource).
		// A non-empty message is appended to the trajectory as a nudge-only
		// step and pushed to the ContextManager, rendering as a {role:user}
		// message in the very next BuildPrompt — the same landing spot as a
		// resume-with-nudge interjection, so it appears next to the pending
		// tool result the model is about to see. With no source installed this
		// is a no-op and the loop behaves exactly as before.
		if e.userMessageSource != nil {
			if msg := e.userMessageSource(ctx); strutil.HasVisibleContent(msg) {
				nudgeStep := Step{UserNudge: msg}
				state.allSteps = append(state.allSteps, nudgeStep)
				cw.AddStep(nudgeStep)
				e.emitter.ExecutorDiagnostic(state.stepNum, "live_user_message", map[string]any{
					"length": len(msg),
				})
			}
		}

		// Call LLM with reactive compaction on context-exceeded
		resp, action, err := e.callLLMWithReactiveCompaction(ctx, state, cw, toolDefs)
		if err != nil {
			// A mid-call cancellation with the pause signal tripped is the
			// pause manifesting through an abandoned ancestor context (see the
			// step-boundary check above): checkpoint cooperatively instead of
			// failing with a bare "context canceled".
			if e.pauseManifestedAsCancel(ctx) {
				return e.checkpointAsPause(ctx, state)
			}
			return nil, err
		}
		if action == actionContinue {
			continue
		}

		// Parse response
		thought := resp.Message.Content

		// Emit thought event
		if thought != "" || resp.Reasoning != "" {
			e.emitter.Thought(state.stepNum, thought, resp.Reasoning)
		}

		// No tool calls path
		if len(resp.Message.ToolCalls) == 0 {
			if result, act := e.handleImplicitFinish(ctx, resp, thought, state, cw, hasTools); result != nil {
				return result, nil
			} else if act == actionContinue {
				continue
			}
		}

		// Truncation detection: max_tokens with tool calls
		if resp.StopReason == "max_tokens" && len(resp.Message.ToolCalls) > 0 {
			if result, act := e.handleTruncationStopReason(ctx, resp, thought, state, cw); result != nil {
				return result, nil
			} else if act == actionContinue {
				continue
			}
		}

		// Reset truncation counter on any non-truncated response
		e.consecutiveTruncationCount = 0

		// Process tool calls
		if result, act, toolErr := e.processToolCalls(ctx, resp, thought, state, cw); toolErr != nil {
			// A cooperative pause observed while a tool call was in flight
			// carries a resumable, unfinished checkpoint in result; preserve
			// it exactly as the step-boundary pause does. Every other error
			// keeps the historical nil-result shape — except a cancellation
			// that carries a tripped pause signal: that is the pause's
			// abandonment manifestation (see pauseManifestedAsCancel), so it
			// checkpoints too instead of failing the run with a bare
			// "context canceled".
			if errors.Is(toolErr, ErrPaused) {
				return result, toolErr
			}
			if e.pauseManifestedAsCancel(ctx) {
				// See checkpointAsPause: the checkpoint must not drop a
				// verification still pending from the abandoned response
				// group.
				return e.checkpointAsPause(ctx, state)
			}
			return nil, toolErr
		} else if result != nil {
			return result, nil
		} else if act == actionContinue {
			continue
		}

		e.emitter.StepComplete(state.stepNum, time.Since(state.stepStartTime))

		// If circuit breaker triggered, continue to next LLM call
		if state.circuitBreakerTriggered {
			state.circuitBreakerTriggered = false
			continue
		}

		e.handleWrapUpNudge(state, cw)

		// Checklist staleness nudge: prompt incremental checklist updates mid-step
		// so progress stays visible and items are not batched near the end.
		e.handleChecklistStalenessNudge(state, cw)

		if compactAction, compactErr := e.handleCompactionAfterStep(ctx, cw, state); compactErr != nil {
			return nil, compactErr
		} else if compactAction == actionContinue {
			continue
		}
	}

	// Max steps reached without finish
	return &ExecutorResult{
		Output:   "",
		Steps:    state.allSteps,
		Finished: false,
	}, nil
}

// buildToolDefinitions converts ToolDescriptors to LLM ToolDefinitions.
func (e *Executor) buildToolDefinitions(taskTools []tools.ToolDescriptor) []llm.ToolDefinition {
	defs := make([]llm.ToolDefinition, 0, len(taskTools)+1)

	// seen deduplicates by tool name, keeping the first occurrence. Some
	// providers (DeepSeek) reject requests with HTTP 400 "Tool names must
	// be unique." — this guards against any upstream source of duplicates.
	seen := make(map[string]struct{}, len(taskTools)+1)

	// Track if finish tool is already present
	hasFinish := false

	// Add task tools
	for _, t := range taskTools {
		if _, ok := seen[t.Name]; ok {
			continue
		}
		seen[t.Name] = struct{}{}
		desc := t.Description
		if t.SourceCategory == tools.SourceCategoryMCP {
			desc = "[MCP] " + t.Description
		}
		defs = append(defs, llm.ToolDefinition{
			Name:        t.Name,
			Description: desc,
			InputSchema: t.InputSchema,
		})
		if t.Name == "finish" {
			hasFinish = true
		}
	}

	// Add the finish tool only if not already present
	if !hasFinish {
		finishTool := NewFinishTool()
		defs = append(defs, llm.ToolDefinition{
			Name:        finishTool.Name(),
			Description: finishTool.Description(),
			InputSchema: finishTool.InputSchema(),
		})
	}

	toolNames := make([]string, len(defs))
	for i, d := range defs {
		toolNames[i] = d.Name
	}
	e.log().Debug("executor: tool definitions built for LLM", "count", len(defs), "tools", toolNames)

	return defs
}

// repeatTracker holds the consecutive-identical-call state for one
// repeat-detection namespace. The executor runs two (repeat for standalone
// tool calls and batch sub-calls, batchRepeat for whole batch meta-calls);
// see the field comments on Executor for why the split is load-bearing.
type repeatTracker struct {
	lastKey     string // "name:" + compactJSON(input) for dedup
	count       int    // consecutive identical calls seen
	lastIsError bool   // whether the last identical call returned an error
}

// compactJSON normalizes JSON by removing insignificant whitespace.
// This ensures semantically identical JSON strings produce the same output
// regardless of formatting differences from different LLM responses.
func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw) // fallback to raw if malformed
	}
	return buf.String()
}

// formatPreCompactionNudge formats the context pressure warning message
// listing vulnerable tool outputs that will be pruned.
func formatPreCompactionNudge(fillPercent float64, vulnerable []VulnerableOutput) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- CONTEXT PRESSURE WARNING ---\nContext is %.0f%% full. The following tool outputs will be pruned within the next few steps:\n", fillPercent)
	for _, v := range vulnerable {
		if v.InputHint != "" {
			fmt.Fprintf(&sb, "- %s(%q)\n", v.ToolName, v.InputHint)
		} else {
			sb.WriteString("- ")
			sb.WriteString(v.ToolName)
			sb.WriteByte('\n')
		}
	}
	sb.WriteString("If you need information from these outputs later, call store_fact NOW to preserve key findings.\n")
	sb.WriteString("After pruning, only search_facts or re-reading the source will recover this information.")
	return sb.String()
}

// isParseError checks if a tool result content indicates a JSON parse failure.
func isParseError(content string) bool {
	return strings.Contains(content, "failed to parse input")
}

// isToolNotFound reports whether an invalid_call observation is the lookup
// failure (tools.ToolNotFoundResult renders `tool not found: NAME` as the
// leading prefix). The contract-rejection tracker excludes it: naming an
// absent tool is not an input-contract violation, and the namespaced-hint
// machinery already owns that rejection's remedy.
func isToolNotFound(content string) bool {
	return strings.HasPrefix(content, "tool not found: ")
}

// isValidationError checks if a tool result content indicates a
// schema-validation rejection. Every *tools.InputValidationError renders as
// `input for "TOOL" is invalid…`, in exactly two joint forms (`is invalid: `
// and `is invalid at `); the batch pre-flight's aggregated rejection embeds
// the same rendered errors, so one check covers both. The joint forms alone
// are NOT enough: the tracker counts tool-agnostic consecutive rejections and
// resets only on a successful result, so free untrusted text that happens to
// contain the joint (an MCP server echoing `payload is invalid: …`, a CLI
// printing `value is invalid: …` on stderr, web content quoted inside an
// error) would fabricate validation failures and eventually abort the run
// with a misleading "failed schema validation" summary. Requiring the
// `input for "TOOL"` discriminator alongside the joint keeps only genuine
// registry/pre-flight rejections in the tracker.
func isValidationError(content string) bool {
	return strings.Contains(content, `input for "`) &&
		(strings.Contains(content, "is invalid at ") || strings.Contains(content, "is invalid: "))
}

// synthesizedErrorKind returns the class an executor-SYNTHESISED tool-result
// emission carries (a breaker interception or a user denial — there is no
// ToolResult to read ErrorKind from): kind when the payload is an error, the
// unspecified zero class when it is not. A non-error payload has no error to
// classify, so a host never observes an error class on isError=false.
func synthesizedErrorKind(isError bool, kind tools.ToolErrorKind) tools.ToolErrorKind {
	if isError {
		return kind
	}
	return ""
}

// isContextExceededError checks if an error indicates the context window was exceeded.
// This can happen when our token estimation is inaccurate and the API rejects the request.
//
// Pattern-to-provider mapping (maintained as providers evolve their error messages):
//
//	"context length exceeded"       — Anthropic
//	"maximum context length"        — Anthropic (variant)
//	"context_length_exceeded"       — Anthropic API error code
//	"too many tokens"               — OpenAI
//	"request too large"             — OpenAI (variant)
//	"input is too long"             — OpenAI / generic
//	"prompt is too long"            — OpenAI / generic
//	"context size has been exceeded" — llama.cpp / LM Studio engine protocol
func isContextExceededError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, llm.ErrContextWindowExceeded) {
		return true
	}
	errStr := strings.ToLower(err.Error())
	patterns := []string{
		"context length exceeded",
		"maximum context length",
		"context_length_exceeded",
		"too many tokens",
		"request too large",
		"input is too long",
		"prompt is too long",
		"context size has been exceeded",
	}
	for _, p := range patterns {
		if strings.Contains(errStr, p) {
			return true
		}
	}
	return false
}

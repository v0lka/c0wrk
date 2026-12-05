package session

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// In-week schema-rejection observation texts, byte-faithful to the tool and batch
// renderers: *tools.InputValidationError.Error (nested unknown-parameter form,
// `input for "TOOL" is invalid at <path>: …`) and the executor's batch
// pre-flight aggregate (`batch rejected: …`, embedding per-sub-call renders) —
// the two model-fault families the invalid-tool-call classifier was missing.
const (
	obsAskUserOptionsDescriptionReject = `input for "ask_user" is invalid at options[0]: unknown parameter "description" (not accepted by this tool; check the tool's parameter list); valid parameters: label, value. Required parameters: label (string), value (string). Minimal example: {"label":"<string>","value":"<string>"}`
	obsBatchGlobMissingPatternReject   = "batch rejected: no sub-call was executed because 1 of 2 sub-call inputs failed schema validation. Fix the calls listed below and resend the ENTIRE batch.\n" +
		`- calls[1] ("glob"): input for "glob" is invalid: missing required parameter "pattern"; valid parameters: path, pattern. Required parameters: pattern (string). Minimal example: {"pattern":"<string>"}`
)

// TestAgentMetrics_ExecutorDiagnosticsToPayload feeds the emitter with the
// executor diagnostic stream of a representative task run (all loop-detector
// nudges and aborts from the c0wrk executor, plus step/token/session
// events) and verifies the aggregated agent_metrics payload produced for the
// finish emission. This is the contract the "metrics" layer relies on:
// executor events → session aggregator → agent_metrics payload on finish.
func TestAgentMetrics_ExecutorDiagnosticsToPayload(t *testing.T) {
	var emitted []Event
	emitter := NewEventEmitter("sess-1", func(evt Event) { emitted = append(emitted, evt) })

	emitter.SetModelProfile(ModelProfilesMetaInfo{
		Enabled:     true,
		Profile:     "bonsai.2-27b",
		ProfileKind: "predefined",
		Variants:    []string{"essential_tools", "system_prompt_lite"},
	})

	// Executor loop-detector diagnostics (as emitted by the c0wrk executor).
	emitter.ExecutorDiagnostic(1, "repeated_tool_call_nudge", nil)
	emitter.ExecutorDiagnostic(2, "same_tool_repeat_nudge", nil)
	emitter.ExecutorDiagnostic(3, "fruitless_nudge", nil)
	emitter.ExecutorDiagnostic(4, "parse_error_nudge", map[string]any{"tool": "finish"})
	emitter.ExecutorDiagnostic(5, "validation_error_nudge", map[string]any{"tool": "ask_user", "consecutive_validation_errors": 1})
	emitter.ExecutorDiagnostic(6, "same_tool_repeat_abort", nil)
	emitter.ExecutorDiagnostic(7, "fruitless_abort", nil)
	emitter.ExecutorDiagnostic(8, "parse_error_abort", nil)
	emitter.ExecutorDiagnostic(9, "validation_error_abort", map[string]any{"tool": "glob", "consecutive_validation_errors": 3})
	emitter.ExecutorDiagnostic(10, "truncation_abort", nil)
	// Informational diagnostics must not affect quality counters.
	emitter.ExecutorDiagnostic(11, "executor_finish_nudge", nil)
	emitter.ExecutorDiagnostic(12, "pre_compaction_nudge", nil)

	// Steps: two conductor steps plus one subagent step emitted through a
	// plan-scoped copy — the copy must share the session-level counters.
	emitter.StepStart(1)
	emitter.StepStart(2)
	emitter.WithPlanStepID("step-1").StepStart(1)

	// Output token accounting (as cached by EmitSessionTokens).
	emitter.EmitSessionTokens(500, 1200, "test-model", "test-family")

	want := AgentMetricsData{
		Finish:       "full",
		ParseErrors:  2,
		Nudges:       AgentMetricsCounters{Repeat: 1, SameTool: 1, Fruitless: 1, Parse: 1, Validation: 1},
		Aborts:       AgentMetricsCounters{SameTool: 1, Fruitless: 1, Parse: 1, Validation: 1, Truncation: 1},
		Steps:        3,
		OutputTokens: 1200,
		ModelProfiles: ModelProfilesMetaInfo{
			Enabled:     true,
			Profile:     "bonsai.2-27b",
			ProfileKind: "predefined",
			Variants:    []string{"essential_tools", "system_prompt_lite"},
		},
	}
	got := emitter.EmitAgentMetrics("full")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("agent_metrics payload mismatch:\n got: %+v\nwant: %+v", got, want)
	}

	// The agent_metrics event itself was emitted with the same payload.
	var metricsEvents []Event
	for _, evt := range emitted {
		if evt.Type == "agent_metrics" {
			metricsEvents = append(metricsEvents, evt)
		}
	}
	if len(metricsEvents) != 1 {
		t.Fatalf("expected exactly 1 agent_metrics event, got %d", len(metricsEvents))
	}
	if data, ok := metricsEvents[0].Data.(AgentMetricsData); !ok || !reflect.DeepEqual(data, want) {
		t.Fatalf("emitted agent_metrics event payload mismatch: %+v", metricsEvents[0].Data)
	}

	// Counters reset after emission: the next task run starts from zero
	// (the session-level model-profile profile — including its identity — and
	// token totals persist).
	next := emitter.EmitAgentMetrics("failed")
	wantNext := AgentMetricsData{
		Finish:       "failed",
		OutputTokens: 1200,
		ModelProfiles: ModelProfilesMetaInfo{
			Enabled:     true,
			Profile:     "bonsai.2-27b",
			ProfileKind: "predefined",
			Variants:    []string{"essential_tools", "system_prompt_lite"},
		},
	}
	if !reflect.DeepEqual(next, wantNext) {
		t.Fatalf("expected counters reset after emission:\n got: %+v\nwant: %+v", next, wantNext)
	}
}

// TestAgentMetrics_CollectedWithoutModelProfile verifies the acceptance
// criterion that metrics are collected even when the model-profile profile is
// disabled: the aggregator is part of the common session layer, not gated by
// the profile.
func TestAgentMetrics_CollectedWithoutModelProfile(t *testing.T) {
	emitter := NewEventEmitter("sess-2", func(Event) {})

	// No SetModelProfile call — the profile was never enabled.
	emitter.ExecutorDiagnostic(1, "parse_error_nudge", nil)
	emitter.StepStart(1)

	got := emitter.EmitAgentMetrics("cancelled")
	if got.ParseErrors != 1 || got.Nudges.Parse != 1 || got.Steps != 1 {
		t.Fatalf("metrics must be collected with the model-profile profile off: %+v", got)
	}
	if got.ModelProfiles.Enabled {
		t.Fatalf("model_profiles.enabled must be false when the profile is off: %+v", got.ModelProfiles)
	}
	if len(got.ModelProfiles.Variants) != 0 {
		t.Fatalf("model_profiles.variants must be empty when the profile is off: %+v", got.ModelProfiles)
	}
	if got.ModelProfiles.Profile != "" || got.ModelProfiles.ProfileKind != "" {
		t.Fatalf("model_profiles.profile/profile_kind must be empty when no profile was recorded: %+v", got.ModelProfiles)
	}
}

// TestModelProfileFromConfig verifies the config → metrics-meta mapping:
// every variant sub-toggle counts only when BOTH the master toggle and the
// sub-toggle are on (mirroring ApplyModelProfiles semantics), and the active
// profile's identity (id + kind) is carried regardless of the master
// toggle — which profile is active is independent of variant activation.
func TestModelProfileFromConfig(t *testing.T) {
	enabled := config.ModelProfilesConfig{
		EssentialTools: config.ModelProfilesEssentialToolsConfig{Enabled: true},
		SystemPrompt:   config.SystemPromptConfig{Lite: true, FewShot: true},
		Sampling:       config.ModelProfilesSamplingConfig{Enabled: true},
	}
	entry := config.ModelProfile{ID: "bonsai.2-27b", Kind: config.ModelProfileKindPredefined}

	// Master toggle off → whole profile reported as disabled, no variants,
	// but the active profile identity is still reported.
	off := enabled
	off.Enabled = false
	if info := modelProfileFromConfig(off, entry); info.Enabled || len(info.Variants) != 0 {
		t.Fatalf("master toggle off must disable the whole profile: %+v", info)
	} else if info.Profile != "bonsai.2-27b" || info.ProfileKind != "predefined" {
		t.Fatalf("profile identity must be reported even when disabled: %+v", info)
	}

	// A zero profile entry (no profile ever resolved) → no identity fields.
	if info := modelProfileFromConfig(off, config.ModelProfile{}); info.Profile != "" || info.ProfileKind != "" {
		t.Fatalf("zero profile entry must yield empty identity fields: %+v", info)
	}

	// Master toggle on → only enabled sub-toggles are listed, in canonical order.
	on := enabled
	on.Enabled = true
	on.LoopHardening = config.LoopHardeningConfig{Enabled: true}
	on.Context = config.ModelProfilesContextConfig{Enabled: true}
	want := []string{
		"essential_tools",
		"system_prompt_lite",
		"system_prompt_few_shot",
		"sampling",
		"loop_hardening",
		"context",
	}
	info := modelProfileFromConfig(on, entry)
	if !info.Enabled || !reflect.DeepEqual(info.Variants, want) {
		t.Fatalf("variant mapping mismatch:\n got: %+v\nwant: %v", info.Variants, want)
	}

	// ReasoningScaffold is reported only when its parent Lite variant is on.
	scaffoldOnly := config.ModelProfilesConfig{
		Enabled:      true,
		SystemPrompt: config.SystemPromptConfig{ReasoningScaffold: true},
	}
	info = modelProfileFromConfig(scaffoldOnly, entry)
	if !reflect.DeepEqual(info.Variants, []string{}) {
		t.Fatalf("reasoning scaffold without lite must not be reported: %+v", info.Variants)
	}
}

// TestManager_SetModelProfile_AnnotatesAgentMetrics verifies the acceptance
// criterion at the manager level: a session created while a profile is
// active emits agent_metrics annotated with the active profile's id and
// kind (predefined|custom), and the annotation reaches the manager's event
// sink — the wire consumers (frontend handler, event persister) see the
// same payload.
func TestManager_SetModelProfile_AnnotatesAgentMetrics(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// A custom profile active with the master toggle on, resolved the way
	// the backend resolves model_profiles.active_profile (see backend.activeModelProfile).
	entry, err := config.NewModelProfile("my-tuned", "My Tuned", config.ModelProfileKindCustom, config.ModelProfileConfig{})
	if err != nil {
		t.Fatalf("NewModelProfile: %v", err)
	}
	resolved := config.ModelProfilesConfig{
		Enabled:        true,
		EssentialTools: config.ModelProfilesEssentialToolsConfig{Enabled: true},
	}
	manager.SetModelProfile(resolved, entry)

	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	drainEvents(eventChan) // session_created

	sess, ok := manager.GetSession(info.ID)
	if !ok {
		t.Fatalf("session %s not found", info.ID)
	}
	got := sess.emitter.EmitAgentMetrics("full")

	wantMeta := ModelProfilesMetaInfo{
		Enabled:     true,
		Profile:     "my-tuned",
		ProfileKind: "custom",
		Variants:    []string{"essential_tools"},
	}
	if !reflect.DeepEqual(got.ModelProfiles, wantMeta) {
		t.Fatalf("agent_metrics modelProfiles meta mismatch:\n got: %+v\nwant: %+v", got.ModelProfiles, wantMeta)
	}

	// The emitted event (the wire payload) carries the same profile fields.
	evt := <-eventChan
	if data, ok := evt.Data.(AgentMetricsData); !ok || !reflect.DeepEqual(data.ModelProfiles, wantMeta) {
		t.Fatalf("emitted agent_metrics event must carry the profile fields: %+v", evt.Data)
	}
}

// TestAgentMetrics_ProfileFieldsWireCompat pins the wire contract: the new
// profile fields are omitempty, so payloads from sessions without a recorded
// profile serialize exactly like the pre-profile shape — consumers that do
// not know the fields keep working.
func TestAgentMetrics_ProfileFieldsWireCompat(t *testing.T) {
	raw, err := json.Marshal(AgentMetricsData{Finish: "full", ModelProfiles: modelProfilesInfoSnapshot(ModelProfilesMetaInfo{})})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), `"profile":`) || strings.Contains(string(raw), `"profile_kind":`) {
		t.Fatalf("unset profile identity fields must be omitted from the wire payload: %s", raw)
	}

	withProfile, err := json.Marshal(AgentMetricsData{
		Finish:        "full",
		ModelProfiles: ModelProfilesMetaInfo{Enabled: true, Profile: "my-tuned", ProfileKind: "custom", Variants: []string{}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"profile":"my-tuned"`, `"profile_kind":"custom"`} {
		if !strings.Contains(string(withProfile), want) {
			t.Errorf("payload %s must contain %s", withProfile, want)
		}
	}
}

// TestEventPersister_AgentMetricsPersistedAsStatus verifies the persistence
// contract: agent_metrics is persisted with role "status" and its payload
// round-trips through the metadata JSON, so per-run quality metrics survive
// session reloads.
func TestEventPersister_AgentMetricsPersistedAsStatus(t *testing.T) {
	store := &captureStore{}
	p := NewEventPersister(store)

	p.Persist(Event{
		SessionID: "s1",
		Type:      "agent_metrics",
		Data: AgentMetricsData{
			Finish:           "full",
			ParseErrors:      1,
			InvalidToolCalls: 2,
			Nudges:           AgentMetricsCounters{Parse: 1},
			Aborts:           AgentMetricsCounters{Truncation: 1},
			Steps:            3,
			OutputTokens:     42,
			ModelProfiles:    ModelProfilesMetaInfo{Enabled: false, Profile: "my-tuned", ProfileKind: "custom", Variants: []string{}},
		},
	})

	rows := store.snapshot()
	if len(rows) != 1 {
		t.Fatalf("expected 1 persisted row, got %d: %+v", len(rows), rows)
	}
	if rows[0].Role != "status" {
		t.Fatalf("expected role %q, got %q", "status", rows[0].Role)
	}
	for _, want := range []string{`"finish":"full"`, `"parse_errors":1`, `"invalid_tool_calls":2`, `"truncation":1`, `"steps":3`, `"output_tokens":42`, `"profile":"my-tuned"`, `"profile_kind":"custom"`} {
		if !strings.Contains(string(rows[0].Metadata), want) {
			t.Errorf("metadata %s must contain %s", string(rows[0].Metadata), want)
		}
	}
}

// TestIsInvalidToolCall verifies the classifier predicate in isolation: each
// recognized invalid-tool-call prefix matches, while runtime errors, security/
// policy refusals and ordinary output do not.
func TestIsInvalidToolCall(t *testing.T) {
	valid := []string{
		"failed to parse input: invalid json",
		"validation error: path is required",
		"tool not found: ghost_tool",
		"batch parse error: unexpected end of JSON",
		"batch: no calls provided (empty calls array)",
		"error: batch cannot be nested inside another batch call",
		// The two real in-week schema-rejection texts from *tools.InputValidationError
		// and batch pre-flight validation.
		obsAskUserOptionsDescriptionReject,
		obsBatchGlobMissingPatternReject,
	}
	for _, c := range valid {
		if !isInvalidToolCall(c) {
			t.Errorf("expected %q to classify as an invalid tool call", c)
		}
	}

	notInvalid := []string{
		"",
		"some ordinary tool output",
		"error executing command: exit status 1",
		"file not found: /tmp/missing",
		"shell command failed: permission denied",
		"policy denied: tool not allowed",
		"user confirmation required",
		"error: something went wrong at runtime", // generic "error:" prefix must not match
		// Validation-flavored text WITHOUT the `input for "` discriminator must
		// not count (mirrors the c0wrk executor's own isValidationError discriminator rule):
		`{"error": "payload is invalid: missing id"}`,                                      // MCP server echoing a validation-flavored error
		"error: value is invalid: expected one of a, b, c",                                 // CLI stderr with the joint but no discriminator
		`request failed: upstream page said "this field is invalid at line 42" (HTTP 400)`, // web content quoting the joint
		// The discriminator WITHOUT the joint must not count either — the c0wrk executor's
		// tracker test pins exactly this negative (a user-rejection render
		// sharing the `input for "` prefix but no "is invalid" joint):
		`input for "x" was rejected by the user`,
	}
	for _, c := range notInvalid {
		if isInvalidToolCall(c) {
			t.Errorf("expected %q NOT to classify as an invalid tool call", c)
		}
	}
}

// TestMetricsState_ObserveToolResult verifies that the tool-result observer
// increments InvalidToolCalls only for error results matching the recognized
// invalid-tool-call forms — never for runtime/security refusals, and never for
// non-error results regardless of content.
func TestMetricsState_ObserveToolResult(t *testing.T) {
	emitter := NewEventEmitter("sess-3", func(Event) {})

	// One of each recognized invalid-tool-call prefix.
	emitter.ToolResult(1, 0, 0, "failed to parse input: bad json", true)
	emitter.ToolResult(1, 1, 0, "validation error: path is required", true)
	emitter.ToolResult(1, 2, 0, "tool not found: ghost", true)
	emitter.ToolResult(1, 3, 0, "batch parse error: bad input", true)
	emitter.ToolResult(1, 4, 0, "batch: no calls provided (empty calls array)", true)
	emitter.ToolResult(1, 5, 0, "error: batch cannot be nested inside another batch call", true)
	// The two real in-week schema-rejection texts must count too.
	emitter.ToolResult(1, 6, 0, obsAskUserOptionsDescriptionReject, true)
	emitter.ToolResult(1, 7, 0, obsBatchGlobMissingPatternReject, true)

	// Runtime / security / policy refusals and non-error results must not count.
	emitter.ToolResult(1, 8, 0, "error executing command: exit status 1", true)
	emitter.ToolResult(1, 9, 0, "file not found: /tmp/missing", true)
	emitter.ToolResult(1, 10, 0, "policy denied: tool not allowed", true)
	emitter.ToolResult(1, 11, 0, "failed to parse input: bad json", false)
	emitter.ToolResult(1, 12, 0, `{"error": "payload is invalid: missing id"}`, true) // no input-for discriminator
	emitter.ToolResult(1, 13, 0, obsBatchGlobMissingPatternReject, false)

	got := emitter.EmitAgentMetrics("full")
	if got.InvalidToolCalls != 8 {
		t.Fatalf("expected 8 invalid tool calls, got %d: %+v", got.InvalidToolCalls, got)
	}

	// Counter resets after snapshot: a second emission reports zero.
	next := emitter.EmitAgentMetrics("failed")
	if next.InvalidToolCalls != 0 {
		t.Fatalf("expected invalid tool calls to reset after snapshot, got %d", next.InvalidToolCalls)
	}
}

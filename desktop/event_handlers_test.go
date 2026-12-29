package desktop

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/hitlwire"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// silentLogger returns a logger that discards all output. Used by tests
// asserting behavior only (channel sends, pending-map cleanup) whose
// warning side-contracts are pinned by dedicated captureLogger tests.
func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

// captureLogger returns a logger writing to the returned buffer so tests can
// inspect warning lines.
func captureLogger() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// --- handleToolConfirmResponse ---

func TestHandleToolConfirmResponse_HappyPath(t *testing.T) {
	a := &App{}
	ch := make(chan sdktools.ConfirmationResponse, 1)
	a.pendingConfirmations.Store("rid-1", &pendingConfirmData{ch: ch, toolName: "bash_exec"})

	a.handleToolConfirmResponse(map[string]any{
		"confirm_id": "rid-1",
		"decision":   "allow_once",
	}, silentLogger())

	select {
	case got := <-ch:
		if got != sdktools.ConfirmAllowOnce {
			t.Errorf("got %v, want ConfirmAllowOnce", got)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("no value sent on channel")
	}

	if _, ok := a.pendingConfirmations.Load("rid-1"); ok {
		t.Error("pending entry should be deleted after dispatch")
	}
}

func TestHandleToolConfirmResponse_MissingConfirmID(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleToolConfirmResponse(map[string]any{"decision": "allow_once"}, log)
	if !strings.Contains(buf.String(), "missing confirm_id") {
		t.Errorf("expected warning about missing confirm_id, got %q", buf.String())
	}
}

func TestHandleToolConfirmResponse_NoPendingEntry(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleToolConfirmResponse(map[string]any{
		"confirm_id": "rid-missing",
		"decision":   "deny",
	}, log)
	if !strings.Contains(buf.String(), "no pending confirmation") {
		t.Errorf("expected 'no pending confirmation' warning, got %q", buf.String())
	}
}

func TestHandleToolConfirmResponse_WrongChannelType(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	// Store something that's NOT *pendingConfirmData
	a.pendingConfirmations.Store("rid-x", "garbage")

	a.handleToolConfirmResponse(map[string]any{
		"confirm_id": "rid-x",
		"decision":   "deny",
	}, log)

	if !strings.Contains(buf.String(), "wrong type") {
		t.Errorf("expected 'wrong type' warning, got %q", buf.String())
	}
	// Wrong-type entry must be cleaned up to avoid leaking
	if _, ok := a.pendingConfirmations.Load("rid-x"); ok {
		t.Error("wrong-type entry should be deleted")
	}
}

func TestHandleToolConfirmResponse_ChannelFull(t *testing.T) {
	a := &App{}
	// Unbuffered channel with no receiver simulates "channel full"
	ch := make(chan sdktools.ConfirmationResponse)
	a.pendingConfirmations.Store("rid-full", &pendingConfirmData{ch: ch, toolName: "edit_file"})

	log, buf := captureLogger()
	a.handleToolConfirmResponse(map[string]any{
		"confirm_id": "rid-full",
		"decision":   "deny",
	}, log)

	if !strings.Contains(buf.String(), "channel full") {
		t.Errorf("expected 'channel full' warning, got %q", buf.String())
	}
	if _, ok := a.pendingConfirmations.Load("rid-full"); ok {
		t.Error("pending entry should still be deleted on drop")
	}
}

// --- handleAskUserResponse ---

func TestHandleAskUserResponse_HappyPath(t *testing.T) {
	a := &App{}
	ch := make(chan coretools.AskUserResponse, 1)
	a.pendingAskUser.Store("au-1", &pendingAskUserEntry{ch: ch, sessionID: "s1"})

	a.handleAskUserResponse(map[string]any{
		"request_id": "au-1",
		"answers": []any{
			map[string]any{
				"id":          "q1",
				"selected":    []any{"opt-a", "opt-b"},
				"custom_text": "extra",
			},
		},
	}, silentLogger())

	select {
	case got := <-ch:
		if len(got.Answers) != 1 {
			t.Fatalf("got %d answers, want 1", len(got.Answers))
		}
		a := got.Answers[0]
		if a.ID != "q1" || len(a.Selected) != 2 || a.Selected[0] != "opt-a" || a.CustomText != "extra" {
			t.Errorf("answer mismatch: %+v", a)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("no value sent on channel")
	}
}

func TestHandleAskUserResponse_NoAnswersField(t *testing.T) {
	a := &App{}
	ch := make(chan coretools.AskUserResponse, 1)
	a.pendingAskUser.Store("au-2", &pendingAskUserEntry{ch: ch, sessionID: "s2"})

	a.handleAskUserResponse(map[string]any{"request_id": "au-2"}, silentLogger())

	select {
	case got := <-ch:
		if len(got.Answers) != 0 {
			t.Errorf("expected empty answers, got %d", len(got.Answers))
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("no value sent on channel")
	}
}

func TestHandleAskUserResponse_MissingRequestID(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleAskUserResponse(map[string]any{"answers": []any{}}, log)
	if !strings.Contains(buf.String(), "missing request_id") {
		t.Errorf("expected 'missing request_id' warning, got %q", buf.String())
	}
}

func TestHandleAskUserResponse_MalformedAnswers(t *testing.T) {
	a := &App{}
	ch := make(chan coretools.AskUserResponse, 1)
	a.pendingAskUser.Store("au-3", &pendingAskUserEntry{ch: ch, sessionID: "s3"})

	// Each branch malformed in a different way; all should be silently skipped.
	a.handleAskUserResponse(map[string]any{
		"request_id": "au-3",
		"answers": []any{
			"not a map",
			map[string]any{"id": 42},                // wrong type for id
			map[string]any{"selected": "not slice"}, // wrong type for selected
			map[string]any{"id": "ok", "selected": []any{"keep", 99}, "custom_text": 7},
		},
	}, silentLogger())

	select {
	case got := <-ch:
		// "not a map" is silently skipped (continue). The remaining three
		// map entries each produce a partial answer.
		if len(got.Answers) != 3 {
			t.Fatalf("got %d answers, want 3 (1 non-map skipped, 3 maps accepted with defaults)", len(got.Answers))
		}
		// Last answer should have id=ok and selected containing only the string entry
		last := got.Answers[2]
		if last.ID != "ok" || len(last.Selected) != 1 || last.Selected[0] != "keep" || last.CustomText != "" {
			t.Errorf("last answer mismatch: %+v", last)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("no value sent on channel")
	}
}

// --- handleStepLimitResponse ---

func TestHandleStepLimitResponse_HappyPath(t *testing.T) {
	// The handler casts the decision string to agent.StepLimitResponse without
	// rewriting it. These cases pin that contract: every valid decision value
	// passes through unchanged.
	tests := []struct {
		name     string
		response string
	}{
		{name: "allow once", response: "allow_once"},
		{name: "allow more", response: "allow_more"},
		{name: "allow always", response: "allow_always"},
		{name: "deny", response: "deny"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &App{}
			ch := make(chan agent.StepLimitResponse, 1)
			a.pendingStepLimit.Store("sl-1", &pendingStepLimitEntry{ch: ch, sessionID: "s1"})

			a.handleStepLimitResponse(map[string]any{
				"request_id": "sl-1",
				"response":   tt.response,
			}, silentLogger())

			select {
			case got := <-ch:
				if got != agent.StepLimitResponse(tt.response) {
					t.Errorf("got %v, want %v", got, tt.response)
				}
			case <-time.After(100 * time.Millisecond):
				t.Fatal("no value sent on channel")
			}
		})
	}
}

func TestHandleStepLimitResponse_MissingResponseField(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleStepLimitResponse(map[string]any{"request_id": "sl-x"}, log)
	if !strings.Contains(buf.String(), "missing response field") {
		t.Errorf("expected 'missing response field' warning, got %q", buf.String())
	}
}

func TestHandleStepLimitResponse_WrongResponseType(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleStepLimitResponse(map[string]any{
		"request_id": "sl-x",
		"response":   42,
	}, log)
	if !strings.Contains(buf.String(), "unsupported type") {
		t.Errorf("expected 'unsupported type' warning, got %q", buf.String())
	}
}

func TestHandleStepLimitResponse_NoAppContext(t *testing.T) {
	// Verify handler does not panic when a.app is nil (zero-value *App{}).
	// This covers the edge case where a step_limit response arrives before
	// the application is fully initialized.
	a := &App{} // a.app == nil
	ch := make(chan agent.StepLimitResponse, 1)
	a.pendingStepLimit.Store("sl-noapp", &pendingStepLimitEntry{ch: ch, sessionID: "s-na"})

	a.handleStepLimitResponse(map[string]any{
		"request_id": "sl-noapp",
		"response":   "deny",
	}, silentLogger())

	select {
	case got := <-ch:
		if got != agent.StepLimitResponse("deny") {
			t.Errorf("got %q, want deny", got)
		}
	default:
		t.Fatal("expected response on channel")
	}
}

// --- handleToolJudgeRequest (without app) ---

func TestHandleToolJudgeRequest_NoPendingConfirmation(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	uiCalls := 0
	uiEmit := func(session.Event) { uiCalls++ }

	a.handleToolJudgeRequest(map[string]any{"confirm_id": "absent"}, uiEmit, log)

	if !strings.Contains(buf.String(), "no pending confirmation for judge request") {
		t.Errorf("expected warning, got %q", buf.String())
	}
	if uiCalls != 0 {
		t.Errorf("uiEmit should not be called when no pending confirmation, got %d", uiCalls)
	}
}

func TestHandleToolJudgeRequest_NoApplication(t *testing.T) {
	// The judge goroutine guards against a nil application and emits an error.
	a := &App{}
	a.pendingConfirmations.Store("cid-1", &pendingConfirmData{
		ch:        make(chan sdktools.ConfirmationResponse, 1),
		toolName:  "bash_exec",
		input:     json.RawMessage(`{"command":"ls"}`),
		sessionID: "sess-1",
	})

	var mu sync.Mutex
	var emitted []session.Event
	emittedCh := make(chan struct{}, 1)
	uiEmit := func(e session.Event) {
		mu.Lock()
		emitted = append(emitted, e)
		mu.Unlock()
		select {
		case emittedCh <- struct{}{}:
		default:
		}
	}

	a.handleToolJudgeRequest(map[string]any{"confirm_id": "cid-1"}, uiEmit, silentLogger())

	// The handler spawns a goroutine: wait for its emission (watchdog bounds
	// the hang, no polling).
	select {
	case <-emittedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected 1 emitted event (error response), got none")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 1 {
		t.Fatalf("expected 1 emitted event (error response), got %d", len(emitted))
	}
	got := emitted[0]
	if got.Type != "tool_judge_response" {
		t.Errorf("event type = %q, want tool_judge_response", got.Type)
	}
	payload, ok := got.Data.(session.JudgeResponsePayload)
	if !ok {
		t.Fatalf("payload type = %T, want JudgeResponsePayload", got.Data)
	}
	if payload.Error == "" {
		t.Error("expected non-empty error in payload when app is nil")
	}

	// W4: Verify that the pending confirmation entry is cleaned up when a.app is nil.
	if _, ok := a.pendingConfirmations.Load("cid-1"); ok {
		t.Error("pending confirmation should be deleted when app is nil")
	}

	// The in-flight marker is released when the evaluation settles, so a
	// (hypothetical) repeat frame afterwards would spawn a fresh evaluation
	// instead of being dropped forever.
	a.judgeWG.Wait()
	if !a.judgeService.Begin("cid-1") {
		t.Error("in-flight marker should be released once the evaluation settles")
	}
}

// TestHandleToolJudgeRequest_InFlightDropIsQuiet pins the handler-level drop:
// a repeat frame for a confirmation whose evaluation is still running is
// Debug-logged and spawns nothing — the pending entry stays untouched (an
// evaluation with a nil app would have deleted it) and no response is emitted.
func TestHandleToolJudgeRequest_InFlightDropIsQuiet(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	uiCalls := 0
	uiEmit := func(session.Event) { uiCalls++ }

	a.pendingConfirmations.Store("cid-drop", &pendingConfirmData{
		ch:        make(chan sdktools.ConfirmationResponse, 1),
		toolName:  "bash_exec",
		input:     json.RawMessage(`{"command":"ls"}`),
		sessionID: "sess-1",
	})
	// Simulate the evaluation a first frame is still running.
	if !a.judgeService.Begin("cid-drop") {
		t.Fatal("failed to claim a fresh confirm_id")
	}

	a.handleToolJudgeRequest(map[string]any{"confirm_id": "cid-drop"}, uiEmit, log)

	if !strings.Contains(buf.String(), "already in flight") {
		t.Errorf("expected the in-flight drop debug record, got %q", buf.String())
	}
	if strings.Contains(buf.String(), "level=WARN") || strings.Contains(buf.String(), "level=ERROR") {
		t.Errorf("the drop is expected behavior — must stay Debug, got %q", buf.String())
	}
	// No evaluation ran: the handler returned before the spawn, so the
	// pending entry is intact and nothing was emitted.
	if _, ok := a.pendingConfirmations.Load("cid-drop"); !ok {
		t.Error("pending confirmation was deleted by a dropped repeat frame")
	}
	if uiCalls != 0 {
		t.Errorf("uiEmit should not be called for a dropped repeat frame, got %d", uiCalls)
	}
}

func TestHandleToolJudgeRequest_MissingConfirmID(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	uiEmit := func(session.Event) {}

	a.handleToolJudgeRequest(map[string]any{}, uiEmit, log)

	if !strings.Contains(buf.String(), "missing confirm_id") {
		t.Errorf("expected 'missing confirm_id' warning, got %q", buf.String())
	}
}

// --- handleMCPInputResponse ---

func TestHandleMCPInputResponse_HappyPath(t *testing.T) {
	a := &App{}
	ch := make(chan mcp.ElicitationAnswer, 1)
	a.pendingMCPInput.Store("mi-1", &pendingMCPInputEntry{
		ch:        ch,
		sessionID: "s1",
		payload:   session.MCPInputPayload{RequestID: "mi-1", Server: "srv"},
	})
	t.Cleanup(func() { a.pendingMCPInput.Delete("mi-1") })

	a.handleMCPInputResponse(map[string]any{
		"request_id": "mi-1",
		"action":     "accept",
		"content":    `{"city":"Oslo"}`,
	}, silentLogger())

	select {
	case resp := <-ch:
		if resp.Action != mcp.ElicitationActionAccept || string(resp.Content) != `{"city":"Oslo"}` {
			t.Errorf("delivered answer = %+v, want the parsed accept", resp)
		}
	default:
		t.Fatal("no answer delivered on the pending channel")
	}
	if _, still := a.pendingMCPInput.Load("mi-1"); still {
		t.Error("pending entry must be deleted before delivery")
	}
}

func TestHandleMCPInputResponse_MalformedAnswerKeepsEntry(t *testing.T) {
	a := &App{}
	ch := make(chan mcp.ElicitationAnswer, 1)
	a.pendingMCPInput.Store("mi-2", &pendingMCPInputEntry{
		ch:        ch,
		sessionID: "s2",
		payload:   session.MCPInputPayload{RequestID: "mi-2"},
	})
	t.Cleanup(func() { a.pendingMCPInput.Delete("mi-2") })

	// Each malformed shape is rejected at the parse boundary, BEFORE the
	// delete-before-deliver handshake: the card stays alive for a valid
	// retry and nothing reaches the waiting consumer — and the rejection
	// is observable as a warning (the wire layer's documented
	// side-contract), asserted per shape.
	malformed := []struct {
		payload  map[string]any
		wantWarn string
	}{
		{map[string]any{"request_id": "mi-2", "action": "maybe"}, "unknown mcp_input action"},
		{map[string]any{"request_id": "mi-2", "action": "accept", "content": "not json"}, "mcp_input accept response content is not valid JSON"},
		{map[string]any{"request_id": "mi-2", "action": "accept", "content": `{"pad":"` + strings.Repeat("x", hitlwire.MaxAnswerContentBytes) + `"}`}, "mcp_input accept response content exceeds the size cap"},
	}
	for _, tt := range malformed {
		log, buf := captureLogger()
		a.handleMCPInputResponse(tt.payload, log)
		if _, still := a.pendingMCPInput.Load("mi-2"); !still {
			t.Errorf("a malformed response must NOT consume the pending entry: %v", tt.payload)
		}
		select {
		case resp := <-ch:
			t.Errorf("nothing must be delivered for a malformed response, got %+v", resp)
		default:
		}
		if !strings.Contains(buf.String(), tt.wantWarn) {
			t.Errorf("malformed response %v: expected warning %q, got %q", tt.payload, tt.wantWarn, buf.String())
		}
	}
}

func TestHandleMCPInputResponse_MissingRequestID(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleMCPInputResponse(map[string]any{"action": "accept", "content": "{}"}, log)
	if !strings.Contains(buf.String(), "missing request_id") {
		t.Errorf("expected 'missing request_id' warning, got %q", buf.String())
	}
}

func TestHandleMCPInputResponse_UnknownRequestID(t *testing.T) {
	a := &App{}
	log, buf := captureLogger()
	a.handleMCPInputResponse(map[string]any{"request_id": "ghost", "action": "decline"}, log)
	if !strings.Contains(buf.String(), "no pending mcp_input for request_id") {
		t.Errorf("expected 'no pending mcp_input' warning, got %q", buf.String())
	}
}

// TestDrainPendingMCPInputResolvesCancel pins the shutdown-drain contract
// (ADR-151 decision 2): every pending elicitation card receives CANCEL — an
// app quit is not a user answer, but the MRTR loop needs the terminal
// answer — and is removed from the pending map (the goal-suggestion drain's
// test shape).
func TestDrainPendingMCPInputResolvesCancel(t *testing.T) {
	a := &App{}
	ch := make(chan mcp.ElicitationAnswer, 1)
	a.pendingMCPInput.Store("mi-drain", &pendingMCPInputEntry{
		ch:        ch,
		sessionID: "sess-drain",
		payload:   session.MCPInputPayload{RequestID: "mi-drain"},
	})
	t.Cleanup(func() { a.pendingMCPInput.Delete("mi-drain") })

	a.drainPendingMCPInput()

	select {
	case resp := <-ch:
		if resp.Action != mcp.ElicitationActionCancel {
			t.Errorf("drain delivered action %q, want cancel", resp.Action)
		}
	default:
		t.Fatal("drain did not deliver a response to the pending entry")
	}
	if _, still := a.pendingMCPInput.Load("mi-drain"); still {
		t.Error("drain left the pending entry in the map")
	}
}

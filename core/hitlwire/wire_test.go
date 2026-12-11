package hitlwire

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// silentLogger returns a logger that discards all output. Used by
// success-path tests that assert behavior and expect no warnings —
// its only current call site is TestExtractPayload_Success.
func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

// captureLogger returns a logger writing to the returned buffer so tests can
// inspect warning lines.
func captureLogger() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// --- extractPayload ---

func TestExtractPayload_EmptyData(t *testing.T) {
	log, buf := captureLogger()
	_, ok := extractPayload("ev", nil, log)
	if ok {
		t.Fatal("expected ok=false for empty data")
	}
	if !strings.Contains(buf.String(), "missing payload") {
		t.Errorf("expected 'missing payload' warning, got %q", buf.String())
	}
}

func TestExtractPayload_WrongType(t *testing.T) {
	log, buf := captureLogger()
	_, ok := extractPayload("ev", []any{"not a map"}, log)
	if ok {
		t.Fatal("expected ok=false for wrong type")
	}
	if !strings.Contains(buf.String(), "unexpected payload type") {
		t.Errorf("expected 'unexpected payload type' warning, got %q", buf.String())
	}
}

func TestExtractPayload_Success(t *testing.T) {
	want := map[string]any{"k": "v"}
	got, ok := extractPayload("ev", []any{want}, silentLogger())
	if !ok {
		t.Fatal("expected ok=true")
	}
	if got["k"] != "v" {
		t.Errorf("got %v, want %v", got, want)
	}
}

// --- parseConfirmDecision ---

func TestParseConfirmDecision_NonIntegralFloatRejected(t *testing.T) {
	log, buf := captureLogger()
	for _, decision := range []float64{0.5, -0.9, 1.9} {
		payload := map[string]any{"decision": decision}
		got, ok := parseConfirmDecision(payload, log)
		if ok {
			t.Errorf("decision %v: expected ok=false, got %v", decision, got)
		}
	}
	if !strings.Contains(buf.String(), "non-integral confirmation decision") {
		t.Errorf("expected 'non-integral confirmation decision' warning, got %q", buf.String())
	}
}

func TestParseConfirmDecision(t *testing.T) {
	tests := []struct {
		name     string
		payload  map[string]any
		want     sdktools.ConfirmationResponse
		wantOK   bool
		wantWarn string
	}{
		{name: "missing field", payload: map[string]any{}, wantOK: false, wantWarn: "tool confirmation response missing decision field"},
		{name: "string allow_once", payload: map[string]any{"decision": "allow_once"}, want: sdktools.ConfirmAllowOnce, wantOK: true},
		{name: "string deny", payload: map[string]any{"decision": "deny"}, want: sdktools.ConfirmDeny, wantOK: true},
		{name: "string stop", payload: map[string]any{"decision": "stop"}, want: sdktools.ConfirmDenyAndStop, wantOK: true},
		{name: "string deny_and_stop", payload: map[string]any{"decision": "deny_and_stop"}, want: sdktools.ConfirmDenyAndStop, wantOK: true},
		{name: "unknown string", payload: map[string]any{"decision": "approve_forever"}, wantOK: false, wantWarn: "unknown string confirmation decision"},
		{name: "float64 (JSON number)", payload: map[string]any{"decision": float64(int(sdktools.ConfirmAllowOnce))}, want: sdktools.ConfirmAllowOnce, wantOK: true},
		{name: "int", payload: map[string]any{"decision": int(sdktools.ConfirmDeny)}, want: sdktools.ConfirmDeny, wantOK: true},
		{name: "int out of range", payload: map[string]any{"decision": 99}, wantOK: false, wantWarn: "numeric confirmation decision out of range"},
		{name: "unsupported type bool", payload: map[string]any{"decision": true}, wantOK: false, wantWarn: "tool confirmation decision has unsupported type"},
		{name: "unsupported type nil", payload: map[string]any{"decision": nil}, wantOK: false, wantWarn: "tool confirmation decision has unsupported type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Every case runs a captured logger: a rejection must log its
			// warning (the documented side-contract — "with a warning
			// logged"), and a recognized decision must stay silent.
			log, buf := captureLogger()
			got, ok := parseConfirmDecision(tt.payload, log)
			if ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
			if tt.wantWarn == "" {
				if buf.Len() > 0 {
					t.Errorf("expected no warnings for a recognized decision, got %q", buf.String())
				}
			} else if !strings.Contains(buf.String(), tt.wantWarn) {
				t.Errorf("expected warning %q, got %q", tt.wantWarn, buf.String())
			}
		})
	}
}

// --- confirmDecisionString ---

func TestConfirmDecisionString(t *testing.T) {
	tests := []struct {
		name string
		resp sdktools.ConfirmationResponse
		want string
	}{
		{name: "allow_once", resp: sdktools.ConfirmAllowOnce, want: "allow_once"},
		{name: "deny", resp: sdktools.ConfirmDeny, want: "deny"},
		{name: "deny_and_stop", resp: sdktools.ConfirmDenyAndStop, want: "deny_and_stop"},
		{name: "out of range", resp: sdktools.ConfirmationResponse(99), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := confirmDecisionString(tt.resp); got != tt.want {
				t.Errorf("confirmDecisionString(%v) = %q, want %q", tt.resp, got, tt.want)
			}
		})
	}
}

// --- parseAskUserAnswers (direct unit tests) ---

func TestParseAskUserAnswers_NoField(t *testing.T) {
	resp := parseAskUserAnswers(map[string]any{})
	if len(resp.Answers) != 0 {
		t.Errorf("got %d answers, want 0", len(resp.Answers))
	}
}

func TestParseAskUserAnswers_AnswersWrongType(t *testing.T) {
	resp := parseAskUserAnswers(map[string]any{"answers": "not a slice"})
	if len(resp.Answers) != 0 {
		t.Errorf("got %d answers, want 0", len(resp.Answers))
	}
}

// --- parseMCPInputAnswers (mcp_input response parsing) ---

func TestParseMCPInputAnswers(t *testing.T) {
	tests := []struct {
		name       string
		payload    map[string]any
		wantOK     bool
		wantAction mcp.ElicitationAction
		wantBody   string
		wantWarn   string
	}{
		{
			name:    "accept with content",
			payload: map[string]any{"action": "accept", "content": `{"city":"Copenhagen"}`},
			wantOK:  true, wantAction: mcp.ElicitationActionAccept, wantBody: `{"city":"Copenhagen"}`,
		},
		{
			name:    "decline without content",
			payload: map[string]any{"action": "decline"},
			wantOK:  true, wantAction: mcp.ElicitationActionDecline,
		},
		{
			name:    "cancel without content",
			payload: map[string]any{"action": "cancel"},
			wantOK:  true, wantAction: mcp.ElicitationActionCancel,
		},
		{
			name:     "unknown action is rejected (card stays alive)",
			payload:  map[string]any{"action": "maybe"},
			wantOK:   false,
			wantWarn: "unknown mcp_input action",
		},
		{
			name:     "missing action is rejected",
			payload:  map[string]any{"content": "{}"},
			wantOK:   false,
			wantWarn: "mcp_input response missing action field",
		},
		{
			name:     "non-string action is rejected",
			payload:  map[string]any{"action": 42},
			wantOK:   false,
			wantWarn: "mcp_input response action is not string",
		},
		{
			name:    "accept without content is rejected (fl1nt fails closed on it)",
			payload: map[string]any{"action": "accept"},
			wantOK:  false, wantAction: mcp.ElicitationActionAccept,
			wantWarn: "mcp_input accept response missing content field",
		},
		{
			name:    "accept with empty content is rejected",
			payload: map[string]any{"action": "accept", "content": ""},
			wantOK:  false, wantAction: mcp.ElicitationActionAccept,
			wantWarn: "mcp_input accept response has empty content",
		},
		{
			name:    "accept with non-string content is rejected",
			payload: map[string]any{"action": "accept", "content": 7},
			wantOK:  false, wantAction: mcp.ElicitationActionAccept,
			wantWarn: "mcp_input response content is not string",
		},
		{
			name:    "accept with non-JSON content is rejected (card stays alive)",
			payload: map[string]any{"action": "accept", "content": `not json`},
			wantOK:  false, wantAction: mcp.ElicitationActionAccept,
			wantWarn: "mcp_input accept response content is not valid JSON",
		},
		{
			// Valid JSON, but past MaxAnswerContentBytes — the cap alone
			// must reject it (the size check runs before json.Valid).
			name:    "accept with over-cap content is rejected (card stays alive)",
			payload: map[string]any{"action": "accept", "content": `{"pad":"` + strings.Repeat("x", MaxAnswerContentBytes) + `"}`},
			wantOK:  false, wantAction: mcp.ElicitationActionAccept,
			wantWarn: "mcp_input accept response content exceeds the size cap",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Every case runs a captured logger: a rejection must log its
			// warning (the documented side-contract — "ok=false on
			// missing/unknown/malformed values, with a warning logged"), and
			// a valid answer must stay silent.
			log, buf := captureLogger()
			answer, ok := parseMCPInputAnswers(tt.payload, log)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if answer.Action != tt.wantAction {
				t.Errorf("action = %q, want %q", answer.Action, tt.wantAction)
			}
			if string(answer.Content) != tt.wantBody {
				t.Errorf("content = %q, want %q", string(answer.Content), tt.wantBody)
			}
			if tt.wantWarn == "" {
				if buf.Len() > 0 {
					t.Errorf("expected no warnings for a valid answer, got %q", buf.String())
				}
			} else if !strings.Contains(buf.String(), tt.wantWarn) {
				t.Errorf("expected warning %q, got %q", tt.wantWarn, buf.String())
			}
		})
	}
}

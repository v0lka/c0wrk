package e2s

import (
	"context"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// imageResult builds a canned ToolResult carrying one image block with a
// distinctive base64 payload (detectable if it ever leaks as text).
func imageResult(content string, isError bool) sdktools.ToolResult {
	return sdktools.ToolResult{
		Content:   content,
		IsError:   isError,
		Images:    []llm.ContentBlock{{Type: "image", ImageB64: "QUJD", MediaType: "image/png"}},
		ErrorKind: sdktools.ToolErrorExecution,
	}
}

// TestRun_ImageResultStrippedToTextWithNote pins the E2S image-channel
// limitation: a tool result carrying image blocks reaches the model as its
// textual content plus the explicit limitation note — the base64 payload
// never enters the dialog, and the trajectory step records the same
// text-only observation. See specs/domains/e2s.md.
func TestRun_ImageResultStrippedToTextWithNote(t *testing.T) {
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "img_tool", `{}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &typedRegistry{canned: map[string]sdktools.ToolResult{
		"img_tool": imageResult("rendered chart caption", false),
	}}
	loop := New(caller, reg, nil, testConfig())

	res, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != RunStatusFinished {
		t.Fatalf("status = %s, want finished", res.Status)
	}

	// The next turn's observation is text + note only — no base64 payload.
	user := caller.request(1).Messages[1].Content
	if !strings.Contains(user, "rendered chart caption") {
		t.Errorf("observation lost the textual content: %q", user)
	}
	if !strings.Contains(user, imageDroppedNote) {
		t.Errorf("observation missing the image limitation note: %q", user)
	}
	if strings.Contains(user, "QUJD") {
		t.Errorf("image payload leaked into the observation: %q", user)
	}

	// The trajectory step carries the same text-only observation.
	if len(res.Steps) == 0 {
		t.Fatal("no trajectory steps recorded")
	}
	if obs := res.Steps[0].Observation; !strings.Contains(obs, imageDroppedNote) || !strings.Contains(obs, "rendered chart caption") {
		t.Errorf("trajectory observation = %q, want content + note", obs)
	}
}

// TestRun_ImageOnlyResultObservationIsNoteOnly pins the empty-content edge:
// an image-bearing result with no textual content produces exactly the note.
func TestRun_ImageOnlyResultObservationIsNoteOnly(t *testing.T) {
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "img_tool", `{}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &typedRegistry{canned: map[string]sdktools.ToolResult{
		"img_tool": imageResult("", false),
	}}
	loop := New(caller, reg, nil, testConfig())

	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The observation body inside the <observation> tags is exactly the note
	// (the user message additionally carries the turn header and Σ state).
	wantObs := "<observation>\n" + imageDroppedNote + "\n</observation>"
	if got := caller.request(1).Messages[1].Content; !strings.Contains(got, wantObs) {
		t.Errorf("observation body = %q, want exactly %q", got, wantObs)
	}
}

// TestRun_TextOnlyResultCarriesNoImageNote pins the legacy invariant: a
// result without image blocks passes through byte-for-byte — no note, no
// other observation reshaping.
func TestRun_TextOnlyResultCarriesNoImageNote(t *testing.T) {
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "alpha", `{}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	loop := New(caller, &mockRegistry{}, nil, testConfig())

	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	user := caller.request(1).Messages[1].Content
	if !strings.Contains(user, "ok result for alpha") {
		t.Errorf("observation lost the textual content: %q", user)
	}
	if strings.Contains(user, imageDroppedNote) {
		t.Errorf("note must not appear for a text-only result: %q", user)
	}
}

// TestRun_ImageErrorResultCarriesNote pins the error branch: an IsError
// result carrying image blocks renders the same text + note treatment (the
// error flag is preserved).
func TestRun_ImageErrorResultCarriesNote(t *testing.T) {
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "img_tool", `{}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &typedRegistry{canned: map[string]sdktools.ToolResult{
		"img_tool": imageResult("tool failed", true),
	}}
	loop := New(caller, reg, nil, testConfig())

	res, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	user := caller.request(1).Messages[1].Content
	if !strings.Contains(user, "tool failed") || !strings.Contains(user, imageDroppedNote) {
		t.Errorf("error observation = %q, want content + note", user)
	}
	if len(res.Steps) == 0 || !res.Steps[0].IsError {
		t.Error("image-bearing error result must stay marked IsError")
	}
}

// TestRun_ImageNoteSurvivesObservationCap pins the byte-cap invariant: the
// observation (note included) is bounded by the observation cap even when
// the textual content alone overflows it — and the prepended note survives
// truncation, so the model always learns an image existed.
func TestRun_ImageNoteSurvivesObservationCap(t *testing.T) {
	long := strings.Repeat("body ", 4_000) // ~20k chars
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "img_tool", `{}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &typedRegistry{canned: map[string]sdktools.ToolResult{
		"img_tool": imageResult(long, false),
	}}
	cfg := testConfig()
	cfg.MaxObservationChars = 500
	loop := New(caller, reg, nil, cfg)

	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	user := caller.request(1).Messages[1].Content
	if !strings.Contains(user, imageDroppedNote) {
		t.Errorf("note must survive cap truncation: %q", user)
	}
	if strings.Contains(user, long) {
		t.Error("full content leaked past the observation cap")
	}
}

// TestRun_BatchImageSubResultGetsNote pins the batch path: an image-bearing
// sub-call's join segment carries the limitation note next to its content,
// while plain sub-results stay untouched.
func TestRun_BatchImageSubResultGetsNote(t *testing.T) {
	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "batch", batchArgs(
			`{"tool":"img_tool","input":{}}`,
			`{"tool":"glob","input":{"pattern":"*.go"}}`,
		)),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &typedRegistry{canned: map[string]sdktools.ToolResult{
		"img_tool": imageResult("screenshot caption", false),
	}}
	loop := New(caller, reg, nil, testConfig())

	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	user := caller.request(1).Messages[1].Content
	for _, want := range []string{
		"[batch result 1/2 — img_tool]",
		"screenshot caption",
		imageDroppedNote,
		"[batch result 2/2 — glob]",
		"ok result for glob",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("joined batch observation missing %q: %q", want, user)
		}
	}
}

package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

func testResultImages() []llm.ContentBlock {
	return []llm.ContentBlock{
		{Type: "image", MediaType: "image/png", ImageB64: "iVBOR"},
		{Type: "image", MediaType: "image/jpeg", ImageB64: "jpegdata"},
	}
}

// TestExecutor_Run_ToolImagesCarriedIntoStep verifies the executor threads a
// tool result's Images through into the assembled Step (the carriage into the
// context window).
func TestExecutor_Run_ToolImagesCarriedIntoStep(t *testing.T) {
	toolInput := json.RawMessage(`{"path": "/tmp/shot.png"}`)
	images := testResultImages()
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("Let me look", "screenshot", toolInput),
			llmResponseFinish("Got it", "done"),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["screenshot"] = tools.ToolResult{Content: "the screenshot", Images: images}

	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{
		{Name: "screenshot", Description: "take a screenshot", Source: "core"},
	}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true")
	}
	if len(result.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2", len(result.Steps))
	}
	if len(result.Steps[0].Images) != len(images) {
		t.Fatalf("Steps[0].Images len = %d, want %d", len(result.Steps[0].Images), len(images))
	}
	for i, blk := range result.Steps[0].Images {
		if blk != images[i] {
			t.Errorf("Steps[0].Images[%d] = %+v, want %+v", i, blk, images[i])
		}
	}
	// The finish step carries no tool result, hence no images.
	if len(result.Steps[1].Images) != 0 {
		t.Errorf("Steps[1].Images len = %d, want 0", len(result.Steps[1].Images))
	}
}

// TestProcessBatchTool_SubCallImagesCarriedIntoStep verifies the batch path
// threads each sub-call's Images into its own step.
func TestProcessBatchTool_SubCallImagesCarriedIntoStep(t *testing.T) {
	images := testResultImages()
	mockTools := newMockToolExecutor()
	mockTools.results["screenshot"] = tools.ToolResult{Content: "the screenshot", Images: images}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.emitter = &NoopEvents{}

	batchInput, _ := json.Marshal(map[string]any{"calls": []any{
		map[string]any{"tool": "screenshot", "input": map[string]any{"path": "/tmp/a.png"}},
		map[string]any{"tool": "echo", "input": map[string]any{}},
	}})
	mockTools.results["echo"] = tools.ToolResult{Content: "echo result"}

	action := llm.ToolCall{ID: "batch_1", Name: "batch", Input: batchInput}
	resp := &llm.ChatResponse{
		Message:    llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{action}},
		Usage:      llm.TokenUsage{InputTokens: 100, OutputTokens: 50},
		StopReason: "tool_use",
	}
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	result, act, err := exec.processSingleToolCall(context.Background(), action, 0, resp.Message.ToolCalls, resp, "thinking", state, cw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != nil || act != actionNone {
		t.Fatalf("expected (nil, actionNone), got (%v, %v)", result, act)
	}
	if len(state.allSteps) != 2 {
		t.Fatalf("len(allSteps) = %d, want 2", len(state.allSteps))
	}
	// Sub-call 1 (screenshot): images threaded into its own step.
	if len(state.allSteps[0].Images) != len(images) {
		t.Fatalf("batch sub-call step Images len = %d, want %d", len(state.allSteps[0].Images), len(images))
	}
	for i, blk := range state.allSteps[0].Images {
		if blk != images[i] {
			t.Errorf("batch sub-call step Images[%d] = %+v, want %+v", i, blk, images[i])
		}
	}
	// Sub-call 2 (echo): text-only result keeps Images empty.
	if len(state.allSteps[1].Images) != 0 {
		t.Errorf("text-only batch sub-call step Images len = %d, want 0", len(state.allSteps[1].Images))
	}
}

// recordingImagesEmitter captures ToolResultWithImages deliveries so tests
// can assert exactly what a re-emission carried through the richest seam.
type recordingImagesEmitter struct {
	NoopEvents
	mu      sync.Mutex
	records []recordedImageResult
}

type recordedImageResult struct {
	stepNum int
	callIdx int
	preview string
	isError bool
	kind    tools.ToolErrorKind
	images  []llm.ContentBlock
}

func (e *recordingImagesEmitter) ToolResultWithImages(stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind, images []llm.ContentBlock) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = append(e.records, recordedImageResult{
		stepNum: stepNum, callIdx: callIdx, preview: preview,
		isError: isError, kind: kind, images: images,
	})
}

func (e *recordingImagesEmitter) last() recordedImageResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.records) == 0 {
		return recordedImageResult{}
	}
	return e.records[len(e.records)-1]
}

// The same-tool breaker's abort re-emits the tool's OWN result as a fresh
// tool_result event. That re-emission must route through the richest seam
// carrying the result's own images (ToolResultImagesEvents contract) — the
// abort synthesises no new payload, so dropping the images would make the
// second event contradict the first.
func TestCheckSameToolRepetition_ReemissionCarriesImages(t *testing.T) {
	images := testResultImages()
	result := tools.ToolResult{Content: "shot captured", Images: images}
	cfg := CircuitBreakerConfig{
		RepeatNudgeThreshold:         3,
		RepeatAbortThreshold:         4,
		TruncationAbortThreshold:     3,
		ParseErrorAbortThreshold:     3,
		FruitlessNudgeThreshold:      50,
		FruitlessAbortThreshold:      60,
		FruitlessMaxResultLen:        32,
		SameToolRepeatNudgeThreshold: 50,
		SameToolRepeatAbortThreshold: 2,
		SameToolResultSizeDelta:      64,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, cfg)
	rec := &recordingImagesEmitter{}
	exec.emitter = rec

	for i := 0; i < 2; i++ {
		act, execResult, err := exec.checkSameToolRepetition(
			context.Background(),
			llm.ToolCall{Name: "screenshot", Input: json.RawMessage(`{"path":"/tmp/a.png"}`)},
			0, result.Content,
			result,
			&runState{effectiveMaxSteps: 10},
			newMockContextManager(),
		)
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if i == 0 && act != actionNone {
			t.Fatalf("iteration 0: actionBreak = %v, want actionNone", act)
		}
		if i == 1 && execResult == nil {
			t.Fatalf("iteration 1: expected the abort result, got nil (actionBreak=%v)", act)
		}
	}
	last := rec.last()
	if len(last.images) != len(images) {
		t.Fatalf("re-emitted images len = %d, want %d", len(last.images), len(images))
	}
	for i, blk := range last.images {
		if blk != images[i] {
			t.Errorf("re-emitted images[%d] = %+v, want %+v", i, blk, images[i])
		}
	}
	if last.preview != result.Content {
		t.Errorf("re-emitted preview = %q, want the tool's own %q", last.preview, result.Content)
	}
}

// Same contract on the fruitless breaker's abort re-emission: when the
// breaker fires on an image-carrying result (caption + payload judged
// minimal together — FruitlessMaxResultLen is measured over the FULL
// payload), the re-emission must carry the result's own images.
func TestCheckFruitlessResult_ReemissionCarriesImages(t *testing.T) {
	images := testResultImages()
	result := tools.ToolResult{Content: "screenshot of the page", Images: images}
	cfg := CircuitBreakerConfig{
		RepeatNudgeThreshold:         3,
		RepeatAbortThreshold:         4,
		TruncationAbortThreshold:     3,
		ParseErrorAbortThreshold:     3,
		FruitlessNudgeThreshold:      50,
		FruitlessAbortThreshold:      1,
		FruitlessMaxResultLen:        64, // covers caption (22) + payload (13)
		SameToolRepeatNudgeThreshold: 50,
		SameToolRepeatAbortThreshold: 60,
		SameToolResultSizeDelta:      64,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, cfg)
	rec := &recordingImagesEmitter{}
	exec.emitter = rec

	act, execResult, err := exec.checkFruitlessResult(
		context.Background(),
		llm.ToolCall{Name: "screenshot", Input: json.RawMessage(`{"path":"/tmp/a.png"}`)},
		0, result.Content,
		result,
		&runState{effectiveMaxSteps: 10},
		newMockContextManager(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if execResult == nil {
		t.Fatalf("expected the abort result, got nil (actionBreak=%v)", act)
	}
	last := rec.last()
	if len(last.images) != len(images) {
		t.Fatalf("re-emitted images len = %d, want %d", len(last.images), len(images))
	}
	for i, blk := range last.images {
		if blk != images[i] {
			t.Errorf("re-emitted images[%d] = %+v, want %+v", i, blk, images[i])
		}
	}
}

// TestCheckFruitlessResult_ImageOnlyResultNotFruitless pins the regression
// the payload-aware measurement fixes: an image-only MCP result carries its
// payload in the image channel with an empty Content — measuring
// len(Content) alone judged every such result "empty", so a legitimate
// screenshot-style tool burst tripped the fruitless breaker. The detector
// must measure the full payload and never count a real image result.
func TestCheckFruitlessResult_ImageOnlyResultNotFruitless(t *testing.T) {
	// A realistic payload: a small screenshot's base64 dwarfs any
	// FruitlessMaxResultLen.
	result := tools.ToolResult{
		Images: []llm.ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: strings.Repeat("iVBORw0KGgo", 400)},
		},
	}
	cfg := CircuitBreakerConfig{
		RepeatNudgeThreshold:         3,
		RepeatAbortThreshold:         4,
		TruncationAbortThreshold:     3,
		ParseErrorAbortThreshold:     3,
		FruitlessNudgeThreshold:      2,
		FruitlessAbortThreshold:      3,
		FruitlessMaxResultLen:        32,
		SameToolRepeatNudgeThreshold: 50,
		SameToolRepeatAbortThreshold: 60,
		SameToolResultSizeDelta:      64,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, cfg)
	rec := &recordingImagesEmitter{}
	exec.emitter = rec

	for i := 0; i < 3; i++ {
		act, execResult, err := exec.checkFruitlessResult(
			context.Background(),
			llm.ToolCall{Name: "screenshot", Input: json.RawMessage(`{"path":"/tmp/a.png"}`)},
			0, result.Content,
			result,
			&runState{effectiveMaxSteps: 10},
			newMockContextManager(),
		)
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if act != actionNone || execResult != nil {
			t.Fatalf("iteration %d: breaker fired on an image-only result (act=%v, execResult=%v)", i, act, execResult)
		}
	}
	if exec.consecutiveFruitlessCount != 0 {
		t.Errorf("consecutiveFruitlessCount = %d, want 0 (image results are not fruitless)", exec.consecutiveFruitlessCount)
	}
	if len(rec.records) != 0 {
		t.Errorf("re-emitted %d tool results, want none", len(rec.records))
	}
}

// TestCheckSameToolRepetition_ImagePayloadsMeasured pins the same-tool half
// of the payload contract: two screenshots with matching short captions but
// differing payload sizes are DIFFERENT results — a text-only size
// measurement would read them as "similar results" and abort a legitimate
// screenshot loop at the second call.
func TestCheckSameToolRepetition_ImagePayloadsMeasured(t *testing.T) {
	newResult := func(payload string) tools.ToolResult {
		return tools.ToolResult{
			Content: "shot captured",
			Images:  []llm.ContentBlock{{Type: "image", MediaType: "image/png", ImageB64: payload}},
		}
	}
	// Payload sizes differ well beyond the size delta.
	results := []tools.ToolResult{newResult(strings.Repeat("A", 4096)), newResult(strings.Repeat("B", 5200))}
	cfg := CircuitBreakerConfig{
		RepeatNudgeThreshold:         3,
		RepeatAbortThreshold:         4,
		TruncationAbortThreshold:     3,
		ParseErrorAbortThreshold:     3,
		FruitlessNudgeThreshold:      50,
		FruitlessAbortThreshold:      60,
		FruitlessMaxResultLen:        32,
		SameToolRepeatNudgeThreshold: 50,
		SameToolRepeatAbortThreshold: 2,
		SameToolResultSizeDelta:      64,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, cfg)
	rec := &recordingImagesEmitter{}
	exec.emitter = rec

	for i, result := range results {
		act, execResult, err := exec.checkSameToolRepetition(
			context.Background(),
			llm.ToolCall{Name: "screenshot", Input: json.RawMessage(fmt.Sprintf(`{"path":"/tmp/%d.png"}`, i))},
			0, result.Content,
			result,
			&runState{effectiveMaxSteps: 10},
			newMockContextManager(),
		)
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if act != actionNone || execResult != nil {
			t.Fatalf("iteration %d: breaker fired on varied image payloads (act=%v, execResult=%v)", i, act, execResult)
		}
	}
}

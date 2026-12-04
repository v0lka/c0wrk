package executor

import (
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// The Events CONTRACT (the interfaces below's aliases — Events,
// ToolCallIDEvents, ToolResultKindEvents, ToolResultImagesEvents) moved to
// fl1nt/agent; this file keeps the emission funnel — executor dispatch
// behavior — next to the loop that calls it.

// emitToolCallWithID emits a tool-call event, preferring the ID-bearing
// capability seam when the emitter implements it. The executor threads the
// returned ID into only that call's tool context.
func emitToolCallWithID(emitter Events, stepNum, callIdx int, toolName, argsPreview, source string) string {
	if withID, ok := emitter.(ToolCallIDEvents); ok {
		return withID.ToolCallWithID(stepNum, callIdx, toolName, argsPreview, source)
	}
	emitter.ToolCall(stepNum, callIdx, toolName, argsPreview, source)
	return ""
}

// emitToolResultFull is the single funnel behind every tool-result emission:
// it routes to the richest seam the emitter implements, exactly one call per
// result (Images > Kind > base).
func emitToolResultFull(emitter Events, stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind, images []llm.ContentBlock) {
	if withImages, ok := emitter.(ToolResultImagesEvents); ok {
		withImages.ToolResultWithImages(stepNum, callIdx, resultLen, preview, isError, kind, images)
		return
	}
	if withKind, ok := emitter.(ToolResultKindEvents); ok {
		withKind.ToolResultWithKind(stepNum, callIdx, resultLen, preview, isError, kind)
		return
	}
	emitter.ToolResult(stepNum, callIdx, resultLen, preview, isError)
}

// emitToolResultWithKind emits a tool-result event through the funnel,
// without image blocks.
func emitToolResultWithKind(emitter Events, stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind) {
	emitToolResultFull(emitter, stepNum, callIdx, resultLen, preview, isError, kind, nil)
}

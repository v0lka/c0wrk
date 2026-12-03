package e2s

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// This file pins ADR-137's E2S half (specs/domains/e2s.md, "Typed error
// class"): the loop carries the action's typed error class to the host
// through the optional ToolResultKindEmitter seam AND stamps Step.ErrorKind,
// so the E2S trajectory and a live emitter always agree — exactly as the
// sp4rk executor does for the Conductor.

// kindEmitter implements the optional kind seam and records every emission's
// class; it must receive ONLY the kind-bearing call (never the base call).
type kindEmitter struct {
	recordingEmitter
	mu        sync.Mutex
	kinds     []sdktools.ToolErrorKind
	kindCalls int
}

func (e *kindEmitter) ToolResultWithKind(_, _, resultLen int, preview string, isError bool, kind sdktools.ToolErrorKind) {
	e.mu.Lock()
	e.kindCalls++
	e.kinds = append(e.kinds, kind)
	e.mu.Unlock()
	e.ToolResult(0, 0, resultLen, preview, isError)
}

func (e *kindEmitter) recorded() (kinds []sdktools.ToolErrorKind, kindCalls int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]sdktools.ToolErrorKind, len(e.kinds))
	copy(out, e.kinds)
	return out, e.kindCalls
}

// typedRegistry overrides mockRegistry.Execute with canned typed results per
// tool name, so the loop's handling of each engine class can be pinned.
type typedRegistry struct {
	mockRegistry
	canned map[string]sdktools.ToolResult
}

func (r *typedRegistry) Execute(_ context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	r.mu.Lock()
	r.dispatches = append(r.dispatches, dispatchRecord{name: name, args: input})
	res, ok := r.canned[name]
	r.mu.Unlock()
	if ok {
		return res, nil
	}
	return sdktools.ToolResult{Content: "ok result for " + name}, nil
}

func newTypedRegistry(canned map[string]sdktools.ToolResult) *typedRegistry {
	return &typedRegistry{mockRegistry: mockRegistry{descriptors: []sdktools.ToolDescriptor{
		{Name: "invalid_tool", Description: "rejects its args", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}`)},
		{Name: "failing_tool", Description: "runs and fails", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}`)},
		{Name: "ok_tool", Description: "succeeds", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}`)},
		// batch rides the catalog: the dispatch gate rejects a top-level
		// batch action unless the (filtered) catalog carries it, so these
		// kind tests need it listed; the open schema keeps envelope
		// validation fail-open.
		{Name: sdktools.ToolBatch, Description: "run independent calls", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}}, canned: canned}
}

func invalidCallRegistry() *typedRegistry {
	return newTypedRegistry(map[string]sdktools.ToolResult{
		"invalid_tool": sdktools.InvalidCallResult("validation error: path is required"),
		"failing_tool": sdktools.ErrorResult("open /missing: no such file or directory"),
	})
}

func runKindLoop(t *testing.T, reg Registry, emitter Emitter, responses ...*llm.ChatResponse) *Result {
	t.Helper()
	responses = append(responses, stepResponse(`{}`, "finish", `{"answer":"done"}`))
	loop := New(&scriptedCaller{responses: responses}, reg, emitter, testConfig())
	res, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != RunStatusFinished {
		t.Fatalf("status = %s, want finished", res.Status)
	}
	return res
}

func stepByTool(res *Result, tool string) (int, bool) {
	for i, s := range res.Steps {
		if s.Action.Name == tool {
			return i, true
		}
	}
	return -1, false
}

func TestRun_ErrorKind_SchemaRejectionIsInvalidCall(t *testing.T) {
	emitter := &kindEmitter{}
	res := runKindLoop(t, newSchemaRegistry(), emitter,
		stepResponse(`{}`, "read_file", `{"path":"diff.txt","offset":1,"limit":100}`),
		stepResponse(`{}`, "read_file", `{"path":"diff.txt","start_line":1,"end_line":100}`),
	)

	// The loop's OWN pre-dispatch schema rejection (it never reached the
	// registry) is an invalid_call on the trajectory step...
	idx, ok := stepByTool(res, "read_file")
	if !ok {
		t.Fatal("no read_file step recorded")
	}
	if !res.Steps[idx].IsError || res.Steps[idx].ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("schema-rejected step = (isError=%v, kind=%q), want (true, %q)", res.Steps[idx].IsError, res.Steps[idx].ErrorKind, sdktools.ToolErrorInvalidCall)
	}
	// ...and on the live emission, through the kind seam only.
	kinds, kindCalls := emitter.recorded()
	if kindCalls != 2 {
		t.Fatalf("kind-bearing emissions = %d, want 2 (one per action turn)", kindCalls)
	}
	if kinds[0] != sdktools.ToolErrorInvalidCall {
		t.Errorf("emitted kind for the rejected action = %q, want %q", kinds[0], sdktools.ToolErrorInvalidCall)
	}
	if kinds[1] != "" {
		t.Errorf("emitted kind for the successful action = %q, want none", kinds[1])
	}
}

func TestRun_ErrorKind_ToolClassPropagates(t *testing.T) {
	emitter := &kindEmitter{}
	res := runKindLoop(t, invalidCallRegistry(), emitter,
		stepResponse(`{}`, "invalid_tool", `{"path":""}`),
		stepResponse(`{}`, "failing_tool", `{"path":"x"}`),
		stepResponse(`{}`, "ok_tool", `{"path":"y"}`),
	)

	// A tool's own InvalidCallResult reaches the step and the emitter as
	// invalid_call.
	idx, _ := stepByTool(res, "invalid_tool")
	if !res.Steps[idx].IsError || res.Steps[idx].ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("invalid_tool step kind = %q (isError=%v), want %q", res.Steps[idx].ErrorKind, res.Steps[idx].IsError, sdktools.ToolErrorInvalidCall)
	}
	// A tool that ran and failed keeps the unspecified zero class on the
	// trajectory (the host emitter renders it as execution on the wire).
	idx, _ = stepByTool(res, "failing_tool")
	if !res.Steps[idx].IsError || res.Steps[idx].ErrorKind != "" {
		t.Errorf("failing_tool step kind = %q (isError=%v), want the zero kind", res.Steps[idx].ErrorKind, res.Steps[idx].IsError)
	}
	// A success carries no class.
	idx, _ = stepByTool(res, "ok_tool")
	if res.Steps[idx].IsError || res.Steps[idx].ErrorKind != "" {
		t.Errorf("ok_tool step = (isError=%v, kind=%q), want a class-less success", res.Steps[idx].IsError, res.Steps[idx].ErrorKind)
	}

	kinds, _ := emitter.recorded()
	want := []sdktools.ToolErrorKind{sdktools.ToolErrorInvalidCall, "", ""} // finish never dispatches
	if len(kinds) != len(want) {
		t.Fatalf("emitted kinds = %q, want %q", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("emitted kind[%d] = %q, want %q", i, kinds[i], want[i])
		}
	}
}

func TestRun_ErrorKind_RegistryGoErrorIsExecution(t *testing.T) {
	emitter := &kindEmitter{}
	res := runKindLoop(t, &mockRegistry{}, emitter,
		stepResponse(`{}`, "boom", `{}`),
	)
	idx, _ := stepByTool(res, "boom")
	if !res.Steps[idx].IsError || res.Steps[idx].ErrorKind != sdktools.ToolErrorExecution {
		t.Errorf("registry-error step kind = %q (isError=%v), want %q", res.Steps[idx].ErrorKind, res.Steps[idx].IsError, sdktools.ToolErrorExecution)
	}
	kinds, _ := emitter.recorded()
	if kinds[0] != sdktools.ToolErrorExecution {
		t.Errorf("emitted kind for a registry error = %q, want %q", kinds[0], sdktools.ToolErrorExecution)
	}
}

func TestRun_ErrorKind_NoRegistryIsExecution(t *testing.T) {
	emitter := &kindEmitter{}
	loop := New(&scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "read_file", `{"path":"x"}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}, nil, emitter, testConfig())
	res, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Steps[0].ErrorKind != sdktools.ToolErrorExecution {
		t.Errorf("no-registry step kind = %q, want %q", res.Steps[0].ErrorKind, sdktools.ToolErrorExecution)
	}
	kinds, _ := emitter.recorded()
	if kinds[0] != sdktools.ToolErrorExecution {
		t.Errorf("emitted kind without a registry = %q, want %q", kinds[0], sdktools.ToolErrorExecution)
	}
}

func TestRun_ErrorKind_BatchJoinsSubResultKinds(t *testing.T) {
	t.Run("every failing sub-result invalid → invalid_call", func(t *testing.T) {
		emitter := &kindEmitter{}
		res := runKindLoop(t, invalidCallRegistry(), emitter,
			stepResponse(`{}`, "batch", batchArgs(
				`{"tool":"invalid_tool","input":{"path":""}}`,
				`{"tool":"invalid_tool","input":{"path":""}}`,
			)),
		)
		idx, _ := stepByTool(res, "batch")
		if res.Steps[idx].ErrorKind != sdktools.ToolErrorInvalidCall {
			t.Errorf("all-invalid batch kind = %q, want %q", res.Steps[idx].ErrorKind, sdktools.ToolErrorInvalidCall)
		}
		kinds, _ := emitter.recorded()
		if kinds[0] != sdktools.ToolErrorInvalidCall {
			t.Errorf("emitted all-invalid batch kind = %q, want %q", kinds[0], sdktools.ToolErrorInvalidCall)
		}
	})
	t.Run("a failing sub-result that ran wins → execution", func(t *testing.T) {
		emitter := &kindEmitter{}
		res := runKindLoop(t, invalidCallRegistry(), emitter,
			stepResponse(`{}`, "batch", batchArgs(
				`{"tool":"invalid_tool","input":{"path":""}}`,
				`{"tool":"failing_tool","input":{"path":"x"}}`,
				`{"tool":"ok_tool","input":{"path":"y"}}`,
			)),
		)
		idx, _ := stepByTool(res, "batch")
		if res.Steps[idx].ErrorKind != sdktools.ToolErrorExecution {
			t.Errorf("mixed batch kind = %q, want %q", res.Steps[idx].ErrorKind, sdktools.ToolErrorExecution)
		}
		kinds, _ := emitter.recorded()
		if kinds[0] != sdktools.ToolErrorExecution {
			t.Errorf("emitted mixed batch kind = %q, want %q", kinds[0], sdktools.ToolErrorExecution)
		}
	})
	t.Run("loop guard rejections are invalid_call", func(t *testing.T) {
		emitter := &kindEmitter{}
		res := runKindLoop(t, &mockRegistry{}, emitter,
			stepResponse(`{}`, "batch", batchArgs(`{"tool":"batch","input":{"calls":[]}}`)),
		)
		idx, _ := stepByTool(res, "batch")
		if res.Steps[idx].ErrorKind != sdktools.ToolErrorInvalidCall {
			t.Errorf("nested-batch guard kind = %q, want %q", res.Steps[idx].ErrorKind, sdktools.ToolErrorInvalidCall)
		}
		kinds, _ := emitter.recorded()
		if kinds[0] != sdktools.ToolErrorInvalidCall {
			t.Errorf("emitted nested-batch guard kind = %q, want %q", kinds[0], sdktools.ToolErrorInvalidCall)
		}
	})
	t.Run("a successful batch carries no class", func(t *testing.T) {
		emitter := &kindEmitter{}
		res := runKindLoop(t, invalidCallRegistry(), emitter,
			stepResponse(`{}`, "batch", batchArgs(`{"tool":"ok_tool","input":{"path":"y"}}`)),
		)
		idx, _ := stepByTool(res, "batch")
		if res.Steps[idx].IsError || res.Steps[idx].ErrorKind != "" {
			t.Errorf("successful batch step = (isError=%v, kind=%q), want a class-less success", res.Steps[idx].IsError, res.Steps[idx].ErrorKind)
		}
	})
}

func TestJoinBatchErrorKind(t *testing.T) {
	const (
		inv = sdktools.ToolErrorInvalidCall
		exe = sdktools.ToolErrorExecution
	)
	cases := []struct {
		name      string
		aggregate sdktools.ToolErrorKind
		sub       sdktools.ToolErrorKind
		subErr    bool
		want      sdktools.ToolErrorKind
	}{
		{"success sub-result leaves the aggregate", inv, exe, false, inv},
		{"zero kind on an error sub-result reads as execution", "", "", true, exe},
		{"first invalid sub-result", "", inv, true, inv},
		{"invalid + invalid stays invalid", inv, inv, true, inv},
		{"invalid + execution is execution", inv, exe, true, exe},
		{"execution + invalid is execution", exe, inv, true, exe},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinBatchErrorKind(tc.aggregate, tc.sub, tc.subErr); got != tc.want {
				t.Errorf("joinBatchErrorKind(%q, %q, %v) = %q, want %q", tc.aggregate, tc.sub, tc.subErr, got, tc.want)
			}
		})
	}
}

// TestRun_ErrorKind_KindlessEmitterFallsBackToBaseCall pins the degrade
// path: an emitter without the optional seam keeps receiving the base
// ToolResult call with the same payload (no class, no panic).
func TestRun_ErrorKind_KindlessEmitterFallsBackToBaseCall(t *testing.T) {
	emitter := &recordingEmitter{}
	res := runKindLoop(t, invalidCallRegistry(), emitter,
		stepResponse(`{}`, "invalid_tool", `{"path":""}`),
	)
	idx, _ := stepByTool(res, "invalid_tool")
	if res.Steps[idx].ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("step kind = %q, want %q (the trajectory is stamped regardless of the emitter)", res.Steps[idx].ErrorKind, sdktools.ToolErrorInvalidCall)
	}
	emitter.mu.Lock()
	previews := len(emitter.toolPreviews)
	baseEvents := 0
	for _, ev := range emitter.events {
		if ev == "ToolResult" {
			baseEvents++
		}
	}
	emitter.mu.Unlock()
	if previews != 1 || baseEvents != 1 {
		t.Errorf("base ToolResult calls = %d (previews %d), want 1 (the one dispatched action; finish never dispatches)", baseEvents, previews)
	}
}

// TestRun_ErrorKind_StepJSONCarriesErrorKind pins the persisted wire shape of
// the trajectory: a kind-bearing step serializes error_kind, a class-less
// success omits it.
func TestRun_ErrorKind_StepJSONCarriesErrorKind(t *testing.T) {
	res := runKindLoop(t, invalidCallRegistry(), &kindEmitter{},
		stepResponse(`{}`, "invalid_tool", `{"path":""}`),
		stepResponse(`{}`, "ok_tool", `{"path":"y"}`),
	)
	idx, _ := stepByTool(res, "invalid_tool")
	raw, err := json.Marshal(res.Steps[idx])
	if err != nil {
		t.Fatalf("marshal step: %v", err)
	}
	if !json.Valid(raw) || !strings.Contains(string(raw), `"error_kind":"invalid_call"`) {
		t.Errorf("invalid_call step JSON = %s, want error_kind:\"invalid_call\"", raw)
	}
	idx, _ = stepByTool(res, "ok_tool")
	raw, _ = json.Marshal(res.Steps[idx])
	if strings.Contains(string(raw), "error_kind") {
		t.Errorf("success step JSON = %s, want no error_kind", raw)
	}
}

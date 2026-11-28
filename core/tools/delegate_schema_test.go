package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	sdktools "github.com/v0lka/sp4rk/tools"

	"github.com/v0lka/sp4rk/llm"
)

// TestDelegateSchema_NoTypelessProperties is a regression test for the HTTP 400
// "schema must have a 'type' key" rejection from OpenAI (Responses API, strict
// mode) and OpenCode Zen. The delegate tool's `tasks[].tools` field is
// polymorphic (a string preset OR an array of tool names); it must be expressed
// with a valid JSON Schema combinator (anyOf) rather than left typeless.
//
// This test runs the real schema through the production sanitizer
// (SanitizeSchemaForOpenAI) and asserts that NO schema node anywhere in the
// tree is left without a `type` or a composition keyword (anyOf/oneOf/allOf) or
// `$ref`/`enum` — which is precisely what OpenAI strict validation demands.
func TestDelegateSchema_NoTypelessProperties(t *testing.T) {
	raw := NewDelegateTool().InputSchema()
	if len(raw) == 0 {
		t.Fatal("delegate tool schema is empty")
	}

	// The schema must be well-formed JSON to begin with.
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("delegate schema is not valid JSON: %v", err)
	}

	// Sanity: the `tools` field must carry anyOf before sanitization.
	items, _ := parsed["properties"].(map[string]any)["tasks"].(map[string]any)["items"].(map[string]any)
	props, _ := items["properties"].(map[string]any)
	toolsProp, ok := props["tools"].(map[string]any)
	if !ok {
		t.Fatal("tasks[].tools property missing from schema")
	}
	if _, ok := toolsProp["anyOf"].([]any); !ok {
		t.Fatalf("tasks[].tools must use anyOf (string-enum | string-array); got: %v", toolsProp)
	}

	// Run the production sanitizer — this is exactly what the OpenAI providers
	// apply before sending the schema to the API.
	sanitized := llm.SanitizeSchemaForOpenAI(raw)
	var s map[string]any
	if err := json.Unmarshal(sanitized, &s); err != nil {
		t.Fatalf("sanitized schema is not valid JSON: %v", err)
	}

	// Walk every schema node and assert none is typeless.
	var offenders []string
	var walk func(node map[string]any, path string)
	walk = func(node map[string]any, path string) {
		hasType := false
		for _, k := range []string{"type", "anyOf", "oneOf", "allOf", "$ref", "enum"} {
			if _, ok := node[k]; ok {
				hasType = true
				break
			}
		}
		if !hasType {
			offenders = append(offenders, path)
		}
		// Recurse into schema-bearing keys.
		if p, ok := node["properties"].(map[string]any); ok {
			for name, val := range p {
				if m, ok := val.(map[string]any); ok {
					walk(m, path+".properties."+name)
				}
			}
		}
		if it, ok := node["items"]; ok {
			switch v := it.(type) {
			case map[string]any:
				walk(v, path+".items")
			case []any:
				for i, item := range v {
					if m, ok := item.(map[string]any); ok {
						walk(m, path+".items["+strconv.Itoa(i)+"]")
					}
				}
			}
		}
		if ap, ok := node["additionalProperties"].(map[string]any); ok {
			walk(ap, path+".additionalProperties")
		}
		for _, key := range []string{"anyOf", "oneOf", "allOf"} {
			if arr, ok := node[key].([]any); ok {
				for i, item := range arr {
					if m, ok := item.(map[string]any); ok {
						walk(m, path+"."+key+"["+strconv.Itoa(i)+"]")
					}
				}
			}
		}
	}
	walk(s, "root")

	if len(offenders) > 0 {
		t.Fatalf("typeless schema nodes after sanitization (OpenAI strict mode rejects these with HTTP 400): %v", offenders)
	}
}

// TestDelegateToolsSchema_EnumListsGroups verifies the tasks[].tools array
// enum covers every group token the resolver accepts. The enum is generated
// from sdktools.AllToolGroups (see delegateGroupEnumJSON) — the same table
// parseToolGroupToken validates against — so this test derives its expected
// set from the SDK independently and compares set-wise: every declared group
// must appear in both spellings (underscore value and kebab-case twin), with
// no duplicates and no foreign tokens. A new SDK group without a schema enum
// entry would make schema-enforcing providers reject requests the resolver
// accepts.
func TestDelegateToolsSchema_EnumListsGroups(t *testing.T) {
	raw := NewDelegateTool().InputSchema()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("delegate schema is not valid JSON: %v", err)
	}
	items, _ := parsed["properties"].(map[string]any)["tasks"].(map[string]any)["items"].(map[string]any)
	props, _ := items["properties"].(map[string]any)
	toolsProp, _ := props["tools"].(map[string]any)
	anyOf, _ := toolsProp["anyOf"].([]any)
	if len(anyOf) != 2 {
		t.Fatalf("tasks[].tools anyOf must have 2 branches (string enum + array), got %d", len(anyOf))
	}
	strBranch, _ := anyOf[0].(map[string]any)
	arrBranch, _ := anyOf[1].(map[string]any)

	strEnum, _ := strBranch["enum"].([]any)
	if len(strEnum) != 2 || strEnum[0] != "all" || strEnum[1] != "read-only" {
		t.Errorf("string enum must be [all read-only], got %v", strEnum)
	}

	arrItems, _ := arrBranch["items"].(map[string]any)
	enum, _ := arrItems["enum"].([]any)

	// Expected set, derived independently from the SDK group table.
	want := map[string]bool{}
	for _, g := range sdktools.AllToolGroups() {
		want[string(g)] = true
		if kebab := strings.ReplaceAll(string(g), "_", "-"); kebab != string(g) {
			want[kebab] = true
		}
	}
	got := map[string]bool{}
	for _, v := range enum {
		tok, _ := v.(string)
		if got[tok] {
			t.Errorf("duplicate enum token %q", tok)
		}
		got[tok] = true
	}
	if len(enum) != len(want) {
		t.Errorf("array enum must list all %d accepted tokens, got %d: %v", len(want), len(enum), enum)
	}
	for tok := range want {
		if !got[tok] {
			t.Errorf("array enum is missing accepted token %q — schema-enforcing providers would reject it", tok)
		}
	}
	for tok := range got {
		if !want[tok] {
			t.Errorf("array enum lists unknown token %q that the resolver would reject", tok)
		}
	}
}

// TestDelegateToolsSchema_ModelProperty verifies the tasks[].model property:
// a plain string type (no polymorphism → no typeless-schema risk), present in
// the schema so schema-enforcing providers accept it, and NOT required
// (omitting `model` is the documented profile-pin/session-model behavior).
func TestDelegateToolsSchema_ModelProperty(t *testing.T) {
	raw := NewDelegateTool().InputSchema()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("delegate schema is not valid JSON: %v", err)
	}
	items, _ := parsed["properties"].(map[string]any)["tasks"].(map[string]any)["items"].(map[string]any)
	props, _ := items["properties"].(map[string]any)
	modelProp, ok := props["model"].(map[string]any)
	if !ok {
		t.Fatal("tasks[].model property missing from schema")
	}
	if got, _ := modelProp["type"].(string); got != "string" {
		t.Errorf("tasks[].model type = %v, want \"string\"", modelProp["type"])
	}
	if desc, _ := modelProp["description"].(string); !strings.Contains(desc, "provider/model") {
		t.Errorf("tasks[].model description must carry the composite-id guidance, got: %v", desc)
	}
	required, _ := items["required"].([]any)
	for _, r := range required {
		if name, _ := r.(string); name == "model" {
			t.Error("tasks[].model must not be required — omitting it selects the profile pin / session model")
		}
	}
}

// TestValidateDelegationTools verifies the `tools` field's runtime validation:
// nil/presets pass, group arrays (kebab and underscore) pass, and everything
// else fails closed with a message listing the valid values (acceptance
// criterion 4 for the delegate entry point). An empty array is REJECTED: it
// would otherwise resolve to a system-only toolset — a degenerate grant that
// strips every working tool from the subagent; ["system"] expresses that
// intent explicitly.
func TestValidateDelegationTools(t *testing.T) {
	valid := []any{
		nil,
		"",
		"all",
		"read-only",
		[]any{"local-read", "execute"},
		[]any{"local_read"}, // underscore spelling accepted
		[]string{"remote-read", "local-mcp"},
		[]any{"system"}, // explicit system-only grant is allowed
	}
	for _, v := range valid {
		if err := validateDelegationTools(v); err != nil {
			t.Errorf("validateDelegationTools(%#v) = %v, want nil", v, err)
		}
	}

	invalid := []struct {
		v       any
		wantMsg string
	}{
		{v: "edit_file", wantMsg: `invalid value "edit_file"`},
		{v: []any{"local-read", "edit_file"}, wantMsg: `unknown tool group "edit_file"`},
		{v: []any{"all", "local-read"}, wantMsg: `"all" must be passed as a plain string`},
		{v: []any{"read-only"}, wantMsg: `"read-only" must be passed as a plain string`},
		{v: []any{42}, wantMsg: "group names must be strings"},
		{v: 42, wantMsg: "unexpected type"},
		{v: []any{}, wantMsg: "empty array"},
		{v: []string{}, wantMsg: "empty array"},
	}
	for _, tt := range invalid {
		err := validateDelegationTools(tt.v)
		if err == nil {
			t.Errorf("validateDelegationTools(%#v) = nil, want error", tt.v)
			continue
		}
		if !strings.Contains(err.Error(), tt.wantMsg) {
			t.Errorf("validateDelegationTools(%#v) = %q, want message containing %q", tt.v, err.Error(), tt.wantMsg)
		}
	}
}

// TestValidateDelegationTasks_RejectsUnknownToolsField wires the tools
// validation into the batch validator: a delegate call carrying an unknown
// group must fail the WHOLE call before any subagent launches.
func TestValidateDelegationTasks_RejectsUnknownToolsField(t *testing.T) {
	registry := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "del_1", Summary: "s", Task: "t", Tools: []any{"local-read", "edit_file"}},
	}
	err := validateDelegationTasks(tasks, registry, nil, nil)
	if err == nil {
		t.Fatal("expected validation error for unknown tool group, got nil")
	}
	if !strings.Contains(err.Error(), "del_1") {
		t.Errorf("error should reference the offending task id, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "local-mcp") {
		t.Errorf("error should list valid groups, got %q", err.Error())
	}
}

// TestValidateDelegationTasks_RejectsOversizedBatch verifies the delegate batch
// cap: a call carrying more than maxDelegationBatchSize tasks is rejected in
// full (before any subagent launches) rather than queueing an unbounded number
// of subagent goroutines. The schema's tasks.maxItems must mirror the same
// constant so the model sees the constraint up front.
func TestValidateDelegationTasks_RejectsOversizedBatch(t *testing.T) {
	registry := NewDelegationRegistry()

	makeBatch := func(n int) []DelegationTask {
		batch := make([]DelegationTask, n)
		for i := range batch {
			batch[i] = DelegationTask{ID: fmt.Sprintf("del_%d", i), Summary: "s", Task: "t"}
		}
		return batch
	}

	// Exactly at the cap is accepted.
	if err := validateDelegationTasks(makeBatch(maxDelegationBatchSize), registry, nil, nil); err != nil {
		t.Fatalf("a batch of exactly %d tasks must be accepted, got: %v", maxDelegationBatchSize, err)
	}

	// One over the cap is rejected with an actionable message.
	err := validateDelegationTasks(makeBatch(maxDelegationBatchSize+1), registry, nil, nil)
	if err == nil {
		t.Fatal("expected rejection for an oversized batch, got nil")
	}
	if !strings.Contains(err.Error(), "too many tasks") {
		t.Errorf("error should explain the batch cap, got %q", err.Error())
	}

	// The schema must advertise the same cap.
	raw := NewDelegateTool().InputSchema()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("delegate schema is not valid JSON: %v", err)
	}
	tasksProp, _ := parsed["properties"].(map[string]any)["tasks"].(map[string]any)
	if got := tasksProp["maxItems"]; got != float64(maxDelegationBatchSize) {
		t.Errorf("schema tasks.maxItems = %v, want %d (must mirror the runtime cap)", got, maxDelegationBatchSize)
	}
	if got := tasksProp["minItems"]; got != float64(1) {
		t.Errorf("schema tasks.minItems = %v, want 1", got)
	}
}

// TestDelegateSchema_AsyncGuidanceIsWaitFirst pins the three places the
// delegate tool teaches async-delegation handling (the `tasks[].depends_on`
// description, the `tasks[].tools` description's always-included system group,
// and the depends_on→async validation error) to the wait-first wording the
// async result line and the sp4rk finish guard already use (ADR-136): the
// settle waits are named first, read_step_output is the fallback for a toolset
// the Model Profiles strip left without them, and plain `wait` is listed among
// the system tools every subagent holds. The schema is in the model's context
// on every request, so a drift back to "read_step_output only" would steer
// small models to poll at the exact moment they learn async work exists.
func TestDelegateSchema_AsyncGuidanceIsWaitFirst(t *testing.T) {
	raw := NewDelegateTool().InputSchema()
	schema := string(raw)
	for _, want := range []string{
		"wait for them with wait_for_one / wait_for_all (or read their results via read_step_output when your toolset lacks the waits)",
		"the plain wait tool",
	} {
		if !strings.Contains(schema, want) {
			t.Errorf("delegate schema lacks wait-first async guidance %q", want)
		}
	}
	if strings.Contains(schema, "read their results via read_step_output instead") {
		t.Errorf("delegate schema still carries the read_step_output-only async wording")
	}

	// The validation error a model actually receives for the same mistake.
	// `dep` was launched in an EARLIER delegate call of the same run, so only
	// the dependent task is in this batch.
	tasks := []DelegationTask{
		{ID: "child", Summary: "s", Task: "t", DependsOn: []string{"dep"}},
	}
	registry := NewDelegationRegistry()
	if err := registry.Register("dep", "s", nil, "async"); err != nil {
		t.Fatalf("register async dep: %v", err)
	}
	err := validateDelegationTasks(tasks, registry, nil, nil)
	if err == nil {
		t.Fatal("expected a validation error for depending on an async task")
	}
	if !strings.Contains(err.Error(), "wait_for_one / wait_for_all") || !strings.Contains(err.Error(), "read_step_output") {
		t.Errorf("depends_on→async error must name the waits first and read_step_output as the fallback, got %q", err.Error())
	}
}

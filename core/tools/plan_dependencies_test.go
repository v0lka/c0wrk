package tools

import (
	"reflect"
	"strings"
	"testing"
)

// depTask builds a fully-populated PlanTaskInput so field-preservation tests
// can tell a copied field from a zeroed one. A nil deps stays nil.
func depTask(id string, deps ...string) PlanTaskInput {
	return PlanTaskInput{
		ID:          id,
		Summary:     "summary of " + id,
		Description: "description of " + id,
		DependsOn:   deps,
		Agent:       "agent-" + id,
	}
}

// depsOf returns the task's trimmed depends_on ids, missing field or not.
func depsOf(tasks []PlanTaskInput, id string) []string {
	for _, t := range tasks {
		if strings.TrimSpace(t.ID) == id {
			return t.DependsOn
		}
	}
	return nil
}

// depClosure computes the trimmed transitive dependency closure of every task
// (id → set of reachable dep ids); the closure-preservation test compares the
// original graph's closure against the reduced graph's.
func depClosure(t *testing.T, tasks []PlanTaskInput) map[string]map[string]struct{} {
	t.Helper()
	direct := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		id := strings.TrimSpace(task.ID)
		if _, dup := direct[id]; dup {
			t.Fatalf("duplicate task id %q in test input", id)
		}
		seen := make(map[string]struct{}, len(task.DependsOn))
		edges := make([]string, 0, len(task.DependsOn))
		for _, dep := range task.DependsOn {
			d := strings.TrimSpace(dep)
			if _, seen := seen[d]; seen {
				continue
			}
			seen[d] = struct{}{}
			edges = append(edges, d)
		}
		direct[id] = edges
	}
	closure := make(map[string]map[string]struct{}, len(tasks))
	var walk func(from string, into map[string]struct{})
	walk = func(from string, into map[string]struct{}) {
		for _, dep := range direct[from] {
			if _, ok := into[dep]; ok {
				continue
			}
			into[dep] = struct{}{}
			walk(dep, into)
		}
	}
	for id := range direct {
		into := make(map[string]struct{})
		walk(id, into)
		closure[id] = into
	}
	return closure
}

// TestCanonicalizePlanDependencies_TransitiveReduction: the 1→3 shortcut of a
// 1→2→3 chain is dropped, while every edge of a diamond survives (each is the
// only path to its target).
func TestCanonicalizePlanDependencies_TransitiveReduction(t *testing.T) {
	chain := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2", "step_1"),
		depTask("step_3", "step_2", "step_1"), // shortcut 1→3 is redundant
	}
	got := canonicalizePlanDependencies(chain)
	if want := []string{"step_2"}; !reflect.DeepEqual(depsOf(got, "step_3"), want) {
		t.Errorf("chain shortcut must drop, step_3 deps = %v, want %v", depsOf(got, "step_3"), want)
	}
	if deps := depsOf(got, "step_2"); !reflect.DeepEqual(deps, []string{"step_1"}) {
		t.Errorf("step_2 deps must survive untouched, got %v", deps)
	}

	diamond := []PlanTaskInput{
		depTask("a", "b", "c"),
		depTask("b", "d"),
		depTask("c", "d"),
		{ID: "d", Summary: "summary of d", Description: "description of d", DependsOn: []string{}},
	}
	got = canonicalizePlanDependencies(diamond)
	for id, want := range map[string][]string{
		"a": {"b", "c"},
		"b": {"d"},
		"c": {"d"},
		"d": {},
	} {
		if deps := depsOf(got, id); !reflect.DeepEqual(deps, want) {
			t.Errorf("diamond edge dropped: task %q deps = %v, want %v", id, deps, want)
		}
	}
}

// TestCanonicalizePlanDependencies_TrimAndDedup: whitespace variants and
// repeated entries collapse to one trimmed id, first occurrence order.
func TestCanonicalizePlanDependencies_TrimAndDedup(t *testing.T) {
	tasks := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2"),
		depTask("step_3", " step_2 ", "step_2", "step_1", " step_1 ", "step_1"),
	}
	got := canonicalizePlanDependencies(tasks)
	want := []string{"step_2", "step_1"}
	if deps := depsOf(got, "step_3"); !reflect.DeepEqual(deps, want) {
		t.Errorf("deps = %v, want %v", deps, want)
	}
}

// TestCanonicalizePlanDependencies_Idempotent: reducing an already-reduced
// plan returns an equal plan.
func TestCanonicalizePlanDependencies_Idempotent(t *testing.T) {
	tasks := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2", "step_1"),
		depTask("step_3", " step_2 ", "step_2", "step_1"),
		depTask("step_4", "step_1", "step_3"),
		depTask("step_5", "step_4", " step_2 "),
	}
	once := canonicalizePlanDependencies(tasks)
	twice := canonicalizePlanDependencies(once)
	if !reflect.DeepEqual(once, twice) {
		t.Errorf("reduce is not idempotent:\nonce:  %+v\ntwice: %+v", once, twice)
	}
}

// TestCanonicalizePlanDependencies_ClosurePreserved: the transitive dependency
// closure of the reduced graph equals the original's — reduction removes only
// redundant edges.
func TestCanonicalizePlanDependencies_ClosurePreserved(t *testing.T) {
	tasks := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2", "step_1"),
		depTask("step_3", " step_2 ", "step_1"), // chain + shortcut
		depTask("step_4", "step_2", "step_3"),   // shortcut through 3
		depTask("a", "step_1", "step_2"),
		depTask("b", "step_4", "step_1"),
		depTask("c", "b", "step_2"),
	}
	before := depClosure(t, tasks)
	after := depClosure(t, canonicalizePlanDependencies(tasks))
	if !reflect.DeepEqual(before, after) {
		t.Errorf("reachability closure changed:\nbefore: %v\nafter:  %v", before, after)
	}
	// Guard the guard: the input must actually exercise reachability.
	if len(after["c"]) != 5 {
		t.Fatalf("test input lost its depth: closure of c = %v", after["c"])
	}
}

// TestCanonicalizePlanDependencies_PreservesFieldsAndEmptyLists: non-dep
// fields are copied verbatim, explicit [] stays non-nil, nil stays nil, and
// survivors keep declaration order.
func TestCanonicalizePlanDependencies_PreservesFieldsAndEmptyLists(t *testing.T) {
	tasks := []PlanTaskInput{
		{ID: "step_1", Summary: "s1", Description: "d1", DependsOn: []string{}, Agent: "reviewer"},
		depTask("step_2", "step_1"),
		{ID: "step_3", Summary: "s3", Description: "d3"}, // nil depends_on stays nil
		depTask("step_4", "step_3", "step_1", "step_2"),  // survivors keep order
	}
	got := canonicalizePlanDependencies(tasks)

	first := got[0]
	if first.DependsOn == nil {
		t.Errorf("explicit [] must stay non-nil, got nil")
	}
	if len(first.DependsOn) != 0 {
		t.Errorf("explicit [] must stay empty, got %v", first.DependsOn)
	}
	if first.ID != "step_1" || first.Summary != "s1" || first.Description != "d1" || first.Agent != "reviewer" {
		t.Errorf("non-dep fields must be copied verbatim, got %+v", first)
	}
	if got[2].DependsOn != nil {
		t.Errorf("nil depends_on must stay nil, got %v", got[2].DependsOn)
	}
	// reach(step_3) = {step_1} makes step_1 redundant; step_3 and step_2
	// survive in declaration order.
	if want := []string{"step_3", "step_2"}; !reflect.DeepEqual(got[3].DependsOn, want) {
		t.Errorf("survivor order not preserved: deps = %v, want %v", got[3].DependsOn, want)
	}
}

// TestCanonicalizePlanDependencies_NoInputMutation: the input slice and its
// depends_on backing arrays are untouched.
func TestCanonicalizePlanDependencies_NoInputMutation(t *testing.T) {
	tasks := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2", " step_1 ", "step_1"),
	}
	snapshot := make([][]string, len(tasks))
	for i, task := range tasks {
		if len(task.DependsOn) == 0 {
			continue // nil or empty lists carry no values to mutate
		}
		snapshot[i] = make([]string, len(task.DependsOn))
		copy(snapshot[i], task.DependsOn)
	}
	canonicalizePlanDependencies(tasks)
	for i := range tasks {
		if !reflect.DeepEqual(snapshot[i], tasks[i].DependsOn) {
			t.Errorf("task %d depends_on mutated: got %v, want %v", i, tasks[i].DependsOn, snapshot[i])
		}
	}
}

// TestCanonicalizePlanDependencies_NoGraphEdgeEntries: entries that name no
// declared task are kept trimmed and deduplicated, never reduced.
func TestCanonicalizePlanDependencies_NoGraphEdgeEntries(t *testing.T) {
	tasks := []PlanTaskInput{
		depTask("step_1"),
		depTask("step_2", "step_1"),
		depTask("step_3", " step_2 ", "step_2", " ghost ", "ghost"),
	}
	got := canonicalizePlanDependencies(tasks)
	want := []string{"step_2", "ghost"}
	if deps := depsOf(got, "step_3"); !reflect.DeepEqual(deps, want) {
		t.Errorf("deps = %v, want %v", deps, want)
	}
}

// TestCanonicalizePlanDependencies_EmptyInput: an empty or nil plan is
// returned unchanged.
func TestCanonicalizePlanDependencies_EmptyInput(t *testing.T) {
	if got := canonicalizePlanDependencies(nil); got != nil {
		t.Errorf("nil input must stay nil, got %v", got)
	}
	empty := []PlanTaskInput{}
	if got := canonicalizePlanDependencies(empty); got == nil || len(got) != 0 {
		t.Errorf("empty input must stay empty and non-nil, got %#v", got)
	}
}

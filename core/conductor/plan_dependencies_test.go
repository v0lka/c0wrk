package conductor

import (
	"reflect"
	"testing"
)

func chainSteps() []PlanStep {
	return []PlanStep{
		{ID: "step_1", Summary: "A", Description: "a"},
		{ID: "step_2", Summary: "B", Description: "b", DependsOn: []string{"step_1"}},
		{ID: "step_3", Summary: "C", Description: "c", DependsOn: []string{"step_2"}},
	}
}

// TestExpandStepDependencies_ChainClosure: a declared chain renders every
// implied edge explicitly, and a forward reference (dep declared later) resolves.
func TestExpandStepDependencies_ChainClosure(t *testing.T) {
	got := ExpandStepDependencies(chainSteps())
	if want := []string{"step_1", "step_2"}; !reflect.DeepEqual(got[2].DependsOn, want) {
		t.Errorf("step_3 DependsOn = %v, want %v", got[2].DependsOn, want)
	}
	if want := []string{"step_1"}; !reflect.DeepEqual(got[1].DependsOn, want) {
		t.Errorf("step_2 DependsOn = %v, want %v", got[1].DependsOn, want)
	}
	if got[0].DependsOn != nil {
		t.Errorf("step_1 DependsOn = %#v, want nil preserved", got[0].DependsOn)
	}

	forward := []PlanStep{
		{ID: "s1", DependsOn: []string{"s2"}},
		{ID: "s2"},
	}
	got = ExpandStepDependencies(forward)
	if want := []string{"s2"}; !reflect.DeepEqual(got[0].DependsOn, want) {
		t.Errorf("forward reference: s1 DependsOn = %v, want %v", got[0].DependsOn, want)
	}
}

// TestExpandStepDependencies_Diamond: the diamond's join step lists the full
// closure in declaration order regardless of declared entry order, and a
// declared shortcut edge is absorbed rather than duplicated.
func TestExpandStepDependencies_Diamond(t *testing.T) {
	steps := []PlanStep{
		{ID: "a", Description: "a"},
		{ID: "b", DependsOn: []string{"a"}},
		{ID: "c", DependsOn: []string{"a"}},
		{ID: "d", DependsOn: []string{"c", "b"}},
	}
	got := ExpandStepDependencies(steps)
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(got[3].DependsOn, want) {
		t.Errorf("d DependsOn = %v, want %v", got[3].DependsOn, want)
	}

	shortcut := []PlanStep{
		{ID: "a"},
		{ID: "b", DependsOn: []string{"a"}},
		{ID: "c", DependsOn: []string{"a", "b"}},
	}
	got = ExpandStepDependencies(shortcut)
	if want := []string{"a", "b"}; !reflect.DeepEqual(got[2].DependsOn, want) {
		t.Errorf("c DependsOn = %v, want %v", got[2].DependsOn, want)
	}
}

// TestExpandStepDependencies_ShapeAndNoMutation: nil and explicit [] keep
// their shape, ghost and self entries survive as non-edges, other fields are
// copied verbatim, and the input steps are never mutated.
func TestExpandStepDependencies_ShapeAndNoMutation(t *testing.T) {
	steps := chainSteps()
	steps[0].DependsOn = []string{} // explicit [] independence
	steps[1].EstimatedTools = []string{"read_file"}
	before := append([]string(nil), steps[2].DependsOn...)

	got := ExpandStepDependencies(steps)
	if got[0].DependsOn == nil || len(got[0].DependsOn) != 0 {
		t.Errorf("explicit [] DependsOn = %#v, want non-nil empty preserved", got[0].DependsOn)
	}
	if got[1].Summary != "B" || !reflect.DeepEqual(got[1].EstimatedTools, []string{"read_file"}) {
		t.Errorf("step_2 fields not copied verbatim: %+v", got[1])
	}
	if !reflect.DeepEqual(steps[2].DependsOn, before) || len(steps[2].DependsOn) != 1 {
		t.Errorf("input mutated: steps[2].DependsOn = %v, want %v", steps[2].DependsOn, before)
	}

	ghosts := []PlanStep{
		{ID: "a"},
		{ID: "b", DependsOn: []string{"a", "ghost", "b"}},
	}
	got = ExpandStepDependencies(ghosts)
	if want := []string{"a", "ghost", "b"}; !reflect.DeepEqual(got[1].DependsOn, want) {
		t.Errorf("b DependsOn = %v, want ghosts/self preserved after closure: %v", got[1].DependsOn, want)
	}
}

// TestExpandStepDependencies_Idempotent: expanding an expanded plan is a fixpoint.
func TestExpandStepDependencies_Idempotent(t *testing.T) {
	steps := chainSteps()
	steps[0].DependsOn = []string{}
	once := ExpandStepDependencies(steps)
	twice := ExpandStepDependencies(once)
	if !reflect.DeepEqual(once, twice) {
		t.Errorf("not idempotent:\n once: %+v\ntwice: %+v", once, twice)
	}
}

// TestExpandStepDependencies_CycleTerminates: off the validated-DAG
// precondition the in-progress guard must terminate and stay deterministic.
func TestExpandStepDependencies_CycleTerminates(t *testing.T) {
	steps := []PlanStep{
		{ID: "a", DependsOn: []string{"b"}},
		{ID: "b", DependsOn: []string{"a"}},
	}
	got := ExpandStepDependencies(steps)
	if want := []string{"b"}; !reflect.DeepEqual(got[0].DependsOn, want) {
		t.Errorf("a DependsOn = %v, want %v", got[0].DependsOn, want)
	}
	if want := []string{"a"}; !reflect.DeepEqual(got[1].DependsOn, want) {
		t.Errorf("b DependsOn = %v, want %v", got[1].DependsOn, want)
	}
}

// TestExpandStepDependencies_EmptyInput guards the empty-input contract.
func TestExpandStepDependencies_EmptyInput(t *testing.T) {
	if got := ExpandStepDependencies(nil); got != nil {
		t.Errorf("ExpandStepDependencies(nil) = %#v, want nil", got)
	}
	empty := []PlanStep{}
	if got := ExpandStepDependencies(empty); len(got) != 0 {
		t.Errorf("ExpandStepDependencies(empty) = %#v, want empty", got)
	}
}

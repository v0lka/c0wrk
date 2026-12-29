package conductor

import "strings"

// ExpandStepDependencies returns a copy of steps in which each step's
// DependsOn is replaced by the full transitive closure of its dependency
// edges, so model-facing plan renders state every constraint explicitly
// instead of requiring the model to infer implied edges
// (specs/decisions/159-plan-graph-transitive-reduction.md). The published
// plan itself stays transitively reduced; the expansion applies only at
// model-facing prompt renders — the reflector's ## Plan section is the
// only live call site today — so removing it cannot change execution
// semantics. Closure members are ordered by plan declaration order, followed by
// non-edge entries (naming no declared step, or the step itself) in
// first-occurrence order; nil and explicit-empty DependsOn keep their
// shape, other fields are copied verbatim, and the input is never mutated.
// The input must be a DAG (declare_plan validates this); the in-progress
// guard below bounds the walk on cyclic input regardless. Idempotent.
func ExpandStepDependencies(steps []PlanStep) []PlanStep {
	if len(steps) == 0 {
		return steps
	}
	ids := make([]string, len(steps))
	index := make(map[string]int, len(steps))
	for i, step := range steps {
		ids[i] = strings.TrimSpace(step.ID)
		index[ids[i]] = i
	}
	// direct[i] holds step i's resolvable graph edges — trimmed, deduplicated,
	// not a self-edge — the same adjacency canonicalizePlanDependencies builds.
	direct := make([][]int, len(steps))
	for i, step := range steps {
		seen := make(map[string]struct{}, len(step.DependsOn))
		for _, dep := range step.DependsOn {
			id := strings.TrimSpace(dep)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if j, ok := index[id]; ok && j != i {
				direct[i] = append(direct[i], j)
			}
		}
	}
	// closure[i] memoizes the indexes reachable from i; state 1 marks an
	// in-progress walk so a cycle returns a partial set instead of recursing
	// forever (defensive — the published plan is a validated DAG).
	closure := make([]map[int]struct{}, len(steps))
	state := make([]uint8, len(steps))
	var walk func(int) map[int]struct{}
	walk = func(cur int) map[int]struct{} {
		switch state[cur] {
		case 2:
			return closure[cur]
		case 1:
			return nil
		}
		state[cur] = 1
		set := make(map[int]struct{}, len(direct[cur]))
		for _, next := range direct[cur] {
			set[next] = struct{}{}
			for k := range walk(next) {
				set[k] = struct{}{}
			}
		}
		state[cur] = 2
		closure[cur] = set
		return set
	}

	out := make([]PlanStep, len(steps))
	copy(out, steps)
	for i, step := range steps {
		if len(step.DependsOn) == 0 {
			// Keep the copied header as-is: undeclared stays nil, an
			// explicit [] independence declaration stays non-nil.
			continue
		}
		reach := walk(i)
		expanded := make([]string, 0, len(reach)+len(step.DependsOn))
		for j := range steps {
			if _, ok := reach[j]; ok && j != i {
				expanded = append(expanded, ids[j])
			}
		}
		// Non-edge entries survive after the closure members.
		seen := make(map[string]struct{}, len(step.DependsOn))
		for _, dep := range step.DependsOn {
			id := strings.TrimSpace(dep)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if j, ok := index[id]; ok && j != i {
				continue // graph edge, already present via the closure
			}
			expanded = append(expanded, id)
		}
		out[i].DependsOn = expanded
	}
	return out
}

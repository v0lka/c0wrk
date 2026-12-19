package tools

import "strings"

// canonicalizePlanDependencies returns a canonical copy of declared plan
// tasks: each depends_on entry is trimmed, duplicates collapse to the first
// occurrence, and redundant edges are transitively reduced — an edge i→j is
// dropped when j is already reachable from another direct dependency of i
// (the 1→3 shortcut of a 1→2→3 chain), preserving exact task reachability.
// Other fields are copied verbatim and the input is never mutated; nil and
// explicit-empty depends_on keep their shape and survivors keep declaration
// order. Entries naming no declared task are kept trimmed and deduplicated
// but never reduced — they are not graph edges. The input must be a
// validated DAG (validatePlanTasks); the result is idempotent.
// See specs/contracts/conductor-tools.md (declare_plan).
func canonicalizePlanDependencies(tasks []PlanTaskInput) []PlanTaskInput {
	if len(tasks) == 0 {
		return tasks
	}
	index := make(map[string]int, len(tasks))
	for i, task := range tasks {
		index[strings.TrimSpace(task.ID)] = i
	}
	// direct[i] holds task i's canonical graph edges — trimmed, deduplicated,
	// resolvable to a declared task and not a self-edge.
	direct := make([][]int, len(tasks))
	for i, task := range tasks {
		seen := make(map[string]struct{}, len(task.DependsOn))
		for _, dep := range task.DependsOn {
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

	reduced := make([]PlanTaskInput, len(tasks))
	copy(reduced, tasks)
	for i, task := range tasks {
		if len(task.DependsOn) == 0 {
			// Keep the copied header as-is: undeclared stays nil, an
			// explicit [] independence declaration stays non-nil.
			continue
		}
		// Canonical entries in first-occurrence order, paired with their
		// graph target (-1 when the entry names no declared task).
		seen := make(map[string]struct{}, len(task.DependsOn))
		ids := make([]string, 0, len(task.DependsOn))
		edges := make([]int, 0, len(task.DependsOn))
		for _, dep := range task.DependsOn {
			id := strings.TrimSpace(dep)
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			edge := -1
			if j, ok := index[id]; ok && j != i {
				edge = j
			}
			ids = append(ids, id)
			edges = append(edges, edge)
		}
		redundant := make([]bool, len(ids))
		for k, from := range edges {
			if from < 0 {
				continue
			}
			reach := planDepReachable(from, direct)
			for j, to := range edges {
				if j != k && to >= 0 {
					if _, hit := reach[to]; hit {
						redundant[j] = true
					}
				}
			}
		}
		kept := make([]string, 0, len(ids))
		for j, id := range ids {
			if !redundant[j] {
				kept = append(kept, id)
			}
		}
		reduced[i].DependsOn = kept
	}
	return reduced
}

// planDepReachable returns the task indexes reachable from start over direct
// dependency edges; the visited set bounds the walk even off the validated-DAG
// precondition.
func planDepReachable(start int, direct [][]int) map[int]struct{} {
	reach := make(map[int]struct{})
	var visit func(int)
	visit = func(cur int) {
		for _, next := range direct[cur] {
			if _, seen := reach[next]; seen {
				continue
			}
			reach[next] = struct{}{}
			visit(next)
		}
	}
	visit(start)
	return reach
}

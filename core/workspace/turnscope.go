package workspace

// The git side of the goal loop's per-turn change scope: the
// core.GoalGitScopeProbe implementation, built on the hardened git pipeline
// (GitStatus with -uall for the entry set, GitCmdInRepo-spawned
// `git hash-object` for the content hashes of already-dirty files — the
// re-modification detector). The orchestrator cannot import this package
// (core/workspace imports core), so the backend's session-orchestrator
// factory injects the probe via Orchestrator.SetGoalGitScopeProbe.

import (
	"bytes"
	"context"
	"io"
	"sort"
	"strings"

	"github.com/v0lka/c0wrk/core"
)

// NewGoalGitScopeProbe returns the core.GoalGitScopeProbe implementation the
// backend injects onto the orchestrator; stateless, safe to share.
func NewGoalGitScopeProbe() core.GoalGitScopeProbe {
	return &gitScopeProbe{}
}

type gitScopeProbe struct{}

// Snapshot observes root's repository state. ok=false when git cannot
// observe the workspace — empty root, no repository, or a failing git — so
// the caller's change scope degrades to the mutation trace. Hash failures
// degrade to hashless entries: the status axes still carry the diff, only
// same-status re-modifications of the affected files go undetected.
func (p *gitScopeProbe) Snapshot(ctx context.Context, root string) (core.GoalGitSnapshot, bool) {
	if root == "" || !IsGitRepo(ctx, root) {
		return core.GoalGitSnapshot{}, false
	}
	entries, err := GitStatus(ctx, root)
	if err != nil || entries == nil {
		return core.GoalGitSnapshot{}, false
	}
	files := make(map[string]core.GoalGitFileState, len(entries))
	paths := make([]string, 0, len(entries))
	for path, entry := range entries {
		files[path] = core.GoalGitFileState{
			IndexStatus:    entry.IndexStatus,
			WorkTreeStatus: entry.WorkTreeStatus,
		}
		paths = append(paths, path)
	}
	for path, hash := range p.hashObjects(ctx, root, paths) {
		state := files[path]
		state.Hash = hash
		files[path] = state
	}
	return core.GoalGitSnapshot{Files: files}, true
}

// Changed diffs two snapshots into the paths git observed as touched between
// them: newly dirty paths (created, modified, deleted-to-dirty), status
// transitions on either porcelain axis (including a deletion flipping the
// status), dirty-state disappearances (reverted, committed, staged clean),
// and same-status re-modifications caught by the content hash. A path dirty
// in both snapshots with the hash unknown on exactly one side reports as
// touched — an over-reported scope is the safe direction. A hash unknown on
// both sides keeps the path unreported (the status axes are the observable,
// the hash the refinement).
func (p *gitScopeProbe) Changed(before, after core.GoalGitSnapshot) []string {
	changed := make([]string, 0, len(after.Files))
	for path, a := range after.Files {
		b, existed := before.Files[path]
		if !existed || b.IndexStatus != a.IndexStatus || b.WorkTreeStatus != a.WorkTreeStatus || b.Hash != a.Hash {
			changed = append(changed, path)
		}
	}
	for path := range before.Files {
		if _, still := after.Files[path]; !still {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// hashObjects hashes the files' current contents with one batched
// `git hash-object` spawn — one hash line per path, argument order. A batch
// whose output does not line up with the argument count (a path git could
// not read produces an error but no line, shifting every following hash)
// falls back to per-file spawns so one unreadable file cannot corrupt the
// whole map; a file that still fails hashes to nothing (hash unknown).
func (p *gitScopeProbe) hashObjects(ctx context.Context, root string, paths []string) map[string]string {
	if len(paths) == 0 {
		return map[string]string{}
	}
	if cmd, err := GitCmdInRepo(ctx, root, append([]string{"hash-object", "--"}, paths...)...); err == nil {
		cmd.Dir = root
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		_ = cmd.Run()
		if hashes := scanHashLines(stdout.String()); len(hashes) == len(paths) {
			out := make(map[string]string, len(paths))
			for i, path := range paths {
				out[path] = hashes[i]
			}
			return out
		}
	}
	return p.hashObjectsIndividually(ctx, root, paths)
}

// hashObjectsIndividually is the batch fallback: one spawn per file.
func (p *gitScopeProbe) hashObjectsIndividually(ctx context.Context, root string, paths []string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, path := range paths {
		cmd, err := GitCmdInRepo(ctx, root, "hash-object", "--", path)
		if err != nil {
			continue
		}
		cmd.Dir = root
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = io.Discard
		if err := cmd.Run(); err != nil {
			continue // unreadable or deleted: hash stays unknown
		}
		if hash := strings.TrimSpace(stdout.String()); hash != "" {
			out[path] = hash
		}
	}
	return out
}

// scanHashLines splits hash-object stdout into non-empty trimmed lines.
func scanHashLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

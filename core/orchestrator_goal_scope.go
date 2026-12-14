package core

// Per-turn change scope: "what did this turn touch" for the goal loop's
// verification gate. Two halves — git snapshots before/after the turn
// (primary, injected via GoalGitScopeProbe because core cannot import
// core/workspace without an import cycle) and the mutation-tool trace
// recorded by the counting wrapper (fallback; also the only source in a
// non-git workspace). scope = git ∪ trace; a turn that used the shell while
// git could not observe the workspace carries Incomplete — the forced
// verification-escalation flag.

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/v0lka/c0wrk/core/goal"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// GoalGitFileState is one file's observed git state in a GoalGitSnapshot.
type GoalGitFileState struct {
	IndexStatus    string // porcelain index axis: "M", "A", "?", "D", …; "" when absent
	WorkTreeStatus string // porcelain work-tree axis
	// Hash is the file's content hash at snapshot time (the probe's
	// `git hash-object`), carried so a file whose porcelain status is
	// unchanged can still be caught as re-modified; "" when the probe could
	// not hash it.
	Hash string
}

// GoalGitSnapshot is one observation of a workspace's git state, taken by a
// GoalGitScopeProbe: every file GitStatus(-uall) reports (absolute path,
// rooted at the work-tree root) with its content hash.
type GoalGitSnapshot struct {
	Files map[string]GoalGitFileState
}

// GoalGitScopeProbe is the git side of the per-turn change scope. The
// concrete implementation lives in core/workspace (the hardened git
// pipeline: GitStatus, GitCmdInRepo-spawned `git hash-object`) and is
// injected onto the Orchestrator by the backend via SetGoalGitScopeProbe —
// core cannot import core/workspace (that package imports core).
type GoalGitScopeProbe interface {
	// Snapshot observes root. ok=false when git cannot observe the
	// workspace (no repository, failing git, empty root) — the scope then
	// degrades to the mutation trace.
	Snapshot(ctx context.Context, root string) (GoalGitSnapshot, bool)
	// Changed returns the absolute paths git observed as touched between
	// two snapshots. Pure: no spawning.
	Changed(before, after GoalGitSnapshot) []string
}

// SetGoalGitScopeProbe injects the git-side change-scope probe; nil (the
// default) keeps the goal loop's git side off — the scope is the mutation
// trace alone, incomplete whenever a turn used the shell. Mirrors
// SetGoalProposer: the backend's session-orchestrator factory wires the
// concrete workspace probe.
func (o *Orchestrator) SetGoalGitScopeProbe(probe GoalGitScopeProbe) {
	o.goalGitScopeProbe = probe
}

// tracedMutation is one recorded mutation-tool call of a goal turn: the tool
// name and the touched path as resolved at Execute time.
type tracedMutation struct {
	Tool string
	Path string
}

// goalTurnScope is one turn's filesystem change scope: git-detected changes
// ∪ traced mutation calls, plus the completeness verdict.
type goalTurnScope struct {
	// Root is the workspace root the scope was computed for; "" when the
	// context carried none (trace paths may then stay relative).
	Root string
	// GitPaths: paths git observed as touched by the turn (absolute).
	GitPaths []string
	// Mutations: the turn's mutation-tool calls in call order.
	Mutations []tracedMutation
	// Paths: the deduplicated union of GitPaths and mutation paths —
	// git-observed first (sorted), traced in call order after.
	Paths []string
	// GitUsable: git observed BOTH the pre-turn and post-turn state.
	GitUsable bool
	// BashUsed: the turn dispatched a shell tool (bash_exec/posh_exec).
	BashUsed bool
	// Incomplete — the forced-verification-escalation flag: the turn used
	// the shell while git could not observe the workspace, so shell-driven
	// mutations are untraceable and the scope cannot be trusted as complete.
	Incomplete bool
}

// unionPaths deduplicates git-detected and traced paths into Paths.
func (s *goalTurnScope) unionPaths() []string {
	seen := make(map[string]struct{}, len(s.GitPaths)+len(s.Mutations))
	paths := make([]string, 0, len(s.GitPaths)+len(s.Mutations))
	add := func(path string) {
		if _, dup := seen[path]; dup {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for _, p := range s.GitPaths {
		add(p)
	}
	for _, m := range s.Mutations {
		add(m.Path)
	}
	return paths
}

// goalTurnScopeKey carries the finished turn's change scope into the
// verification pass.
type goalTurnScopeKey struct{}

// withGoalTurnScope attaches the turn's change scope to the context the
// verification gate runs under; the verifier (injected or default) reads it
// via goalTurnScopeFrom.
func withGoalTurnScope(ctx context.Context, scope *goalTurnScope) context.Context {
	return context.WithValue(ctx, goalTurnScopeKey{}, scope)
}

// goalTurnScopeFrom extracts the finished turn's change scope; nil when the
// context carries none (verification entered outside the goal loop).
func goalTurnScopeFrom(ctx context.Context) *goalTurnScope {
	scope, _ := ctx.Value(goalTurnScopeKey{}).(*goalTurnScope)
	return scope
}

// goalGitBaseline is the pre-turn git observation the post-turn comparison
// diffs against. usable=false means git could not observe the pre-turn state
// (no probe, no workspace, not a repository, failing git) — the post-turn
// snapshot alone cannot yield a diff, so the git side stays off.
type goalGitBaseline struct {
	snap   GoalGitSnapshot
	usable bool
}

// mergeGoalTurnScopes unions the two scope halves of ONE iteration split by
// an interruption: the carried pre-pause segment and the freshly computed
// post-resume one. Paths deduplicate (the halves' already-unified lists
// first — the carry half carries ONLY its unified Paths, scopeToCarry having
// dropped the raw sources — then the merged raw git and mutation sources);
// the flags OR — shell use in either segment stays visible, and git
// observation in either segment keeps the merged scope git-backed; Incomplete
// is conservative — the merged-flags recompute OR the segments' own flags, so
// an incomplete segment keeps the whole merged scope incomplete: the
// shell-driven mutations that made it incomplete are invisible to the fresh
// half too (its baseline is taken after them, and its trace starts empty).
// Either half may be nil (a carry-less resume, a scope-less fresh
// computation): the other wins verbatim.
func mergeGoalTurnScopes(carried, fresh *goalTurnScope) *goalTurnScope {
	if carried == nil {
		return fresh
	}
	if fresh == nil {
		return carried
	}
	merged := &goalTurnScope{
		Root:      fresh.Root,
		GitPaths:  append(append([]string{}, carried.GitPaths...), fresh.GitPaths...),
		Mutations: append(append([]tracedMutation{}, carried.Mutations...), fresh.Mutations...),
		GitUsable: carried.GitUsable || fresh.GitUsable,
		BashUsed:  carried.BashUsed || fresh.BashUsed,
	}
	merged.Incomplete = (merged.BashUsed && !merged.GitUsable) || carried.Incomplete || fresh.Incomplete
	merged.Paths = merged.unionPathLists(carried.Paths, fresh.Paths)
	return merged
}

// unionPathLists deduplicates path lists in order (first occurrence wins)
// over the supplied lists plus the scope's own raw sources (GitPaths and the
// mutation trace). unionPaths is the two-source special case; this is the
// merge form.
func (s *goalTurnScope) unionPathLists(lists ...[]string) []string {
	capacity := len(s.GitPaths) + len(s.Mutations)
	for _, l := range lists {
		capacity += len(l)
	}
	seen := make(map[string]struct{}, capacity)
	paths := make([]string, 0, capacity)
	add := func(path string) {
		if _, dup := seen[path]; dup {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for _, l := range lists {
		for _, p := range l {
			add(p)
		}
	}
	for _, p := range s.GitPaths {
		add(p)
	}
	for _, m := range s.Mutations {
		add(m.Path)
	}
	return paths
}

// scopeToCarry reduces a computed scope to the persisted carry record
// (goal.GoalTurnScopeCarry): the deduplicated paths and the flags. Root and
// the raw mutation list are presentation-only details of one invocation and
// are dropped — the merged scope's Paths already carries their content.
func scopeToCarry(s *goalTurnScope) *goal.GoalTurnScopeCarry {
	if s == nil {
		return nil
	}
	return &goal.GoalTurnScopeCarry{
		Paths:      s.Paths,
		Incomplete: s.Incomplete,
		BashUsed:   s.BashUsed,
		GitUsable:  s.GitUsable,
	}
}

// carryToScope reconstructs a persisted carry record into a scope half for
// merging (scopeToCarry's inverse; the reconstruction is lossy by design —
// only the carried fields come back).
func carryToScope(c *goal.GoalTurnScopeCarry) *goalTurnScope {
	if c == nil {
		return nil
	}
	return &goalTurnScope{
		Paths:      c.Paths,
		Incomplete: c.Incomplete,
		BashUsed:   c.BashUsed,
		GitUsable:  c.GitUsable,
	}
}

// takeGoalGitBaseline observes the workspace's git state before a turn runs.
// The hashes must be taken BEFORE the turn: the pre-turn content of an
// already-dirty file is unrecoverable afterwards, and it is exactly that
// content the post-turn hash compares against to catch a re-modification.
func (o *Orchestrator) takeGoalGitBaseline(ctx context.Context) goalGitBaseline {
	root := sdktools.WorkspacePathFrom(ctx)
	if o.goalGitScopeProbe == nil || root == "" {
		return goalGitBaseline{}
	}
	snap, ok := o.goalGitScopeProbe.Snapshot(ctx, root)
	return goalGitBaseline{snap: snap, usable: ok}
}

// computeGoalTurnScope assembles the finished turn's change scope: the
// post-turn snapshot diffed against the baseline (git side), the counting
// wrapper's mutation trace (fallback), the union, and the completeness
// verdict — shell use with an unusable git side leaves shell-driven
// mutations untraceable, hence Incomplete.
func (o *Orchestrator) computeGoalTurnScope(ctx context.Context, baseline goalGitBaseline, counter *turnUsageCounter) *goalTurnScope {
	root := sdktools.WorkspacePathFrom(ctx)
	scope := &goalTurnScope{
		Root:      root,
		BashUsed:  counter.shellUsed.Load(),
		Mutations: counter.mutationTrace(),
	}
	if o.goalGitScopeProbe != nil && root != "" {
		after, ok := o.goalGitScopeProbe.Snapshot(ctx, root)
		if baseline.usable && ok {
			scope.GitUsable = true
			scope.GitPaths = o.goalGitScopeProbe.Changed(baseline.snap, after)
		}
	}
	scope.Incomplete = scope.BashUsed && !scope.GitUsable
	scope.Paths = scope.unionPaths()
	return scope
}

// carryInterruptedGoalTurnScope persists an interrupted iteration's partial
// change scope onto the goal state (goal.GoalTurnScopeCarry) so the resumed
// loop's first iteration — the one that CONTINUES this iteration — merges it
// into its verification gate's scope (mergeGoalTurnScopes): the fresh
// baseline and counter of the resumed invocation observe only post-resume
// work, and the interrupted segment's mutations would otherwise vanish from
// the adjudicated scope. The interrupted iteration's OWN carry (when the
// resumed continuation is itself interrupted again) folds into the new
// record — the carry always holds the WHOLE unfinished iteration's scope.
// No-op when verification is off: the gate is the scope's only consumer, and
// the baseline of a verification-off invocation was never taken.
func (o *Orchestrator) carryInterruptedGoalTurnScope(ctx context.Context, gs *goal.GoalState, baseline goalGitBaseline, counter *turnUsageCounter, carried *goalTurnScope) {
	if o.config.GoalLoop.Verification == "off" {
		return
	}
	scope := o.computeGoalTurnScope(ctx, baseline, counter)
	gs.TurnScopeCarry = scopeToCarry(mergeGoalTurnScopes(carried, scope))
}

// goalVerificationModeForTurn resolves the verification mode for one "met"
// claim: the goal's stored mode, escalated to re_derivation when the
// finished turn's change scope is Incomplete — the verifier may not anchor a
// plain verify-clause re-run on a scope it knows is partial, so it re-derives
// the goal from a fresh read-only run instead. forced reports whether the
// incomplete scope drove the escalation (an already-re_derivation goal is
// not "forced").
func goalVerificationModeForTurn(ctx context.Context, gs *goal.GoalState) (mode string, forced bool) {
	mode = gs.VerificationMode
	scope := goalTurnScopeFrom(ctx)
	if scope != nil && scope.Incomplete && mode != goal.VerificationModeReDerivation {
		return goal.VerificationModeReDerivation, true
	}
	return mode, false
}

// goalVerificationPassModeForTurn resolves ONE adjudication's pass mode from
// the chain position and the finished turn's change scope: full — the FIRST
// adjudication of the chain (an empty rejection journal: there is nothing to
// delta against) or an ESCALATED pass (an incomplete scope — the verifier
// must not anchor a delta on a scope it knows is partial — or an absent one,
// a verification entered outside the goal loop's gate); delta — a repeat
// adjudication over a complete scope: the verifier checks the unresolved
// findings, the change scope, and the cheap runnable clause instead of
// repeating the full first-pass verification. The pass mode shapes only the
// verifier's directive; the verdict semantics (confirm → met, reject → the
// loop continues, blocked → halt, paused → suspend) are pass-independent.
func goalVerificationPassModeForTurn(ctx context.Context, gs *goal.GoalState) string {
	if len(gs.Rejections) == 0 {
		return goal.VerificationPassFull
	}
	scope := goalTurnScopeFrom(ctx)
	if scope == nil || scope.Incomplete {
		return goal.VerificationPassFull
	}
	return goal.VerificationPassDelta
}

// goalScopeMutationTools are the mutation tools whose input JSON carries the
// touched path — the write-family quartet the goal loop traces. Other
// mutations (delete_directory, MCP write tools) stay untraced: every
// git-observable workspace catches them through the snapshot diff, and in a
// non-git one the scope under-reports them — an accepted limitation of the
// fallback half.
var goalScopeMutationTools = map[string]struct{}{
	sdktools.ToolWriteFile: {},
	sdktools.ToolEditFile:  {},
	"delete_file":          {},
	"create_directory":     {},
}

// traceCall records one Execute call's scope contribution on the turn's
// counter: shell tools set the bash flag (the incompleteness signal);
// mutation tools append {tool, path} with the path resolved against the
// workspace the call itself runs under. Failed calls are traced too — an
// over-reported scope is the safe direction for the verification gate
// consuming it.
func (c *turnUsageCounter) traceCall(ctx context.Context, name string, input json.RawMessage) {
	if sdktools.IsShellExecTool(name) {
		c.shellUsed.Store(true)
		return
	}
	if _, mutating := goalScopeMutationTools[name]; !mutating {
		return
	}
	var params struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &params); err != nil || params.Path == "" {
		return
	}
	c.mu.Lock()
	c.mutations = append(c.mutations, tracedMutation{Tool: name, Path: resolveGoalScopePath(ctx, params.Path)})
	c.mu.Unlock()
}

// mutationTrace copies the recorded mutations in call order.
func (c *turnUsageCounter) mutationTrace() []tracedMutation {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.mutations) == 0 {
		return nil
	}
	out := make([]tracedMutation, len(c.mutations))
	copy(out, c.mutations)
	return out
}

// resolveGoalScopePath canonicalizes a traced path the way the builtin file
// tools resolve theirs: relative paths join the workspace from the call's
// context; without one they stay relative (Cleaned).
func resolveGoalScopePath(ctx context.Context, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if ws := sdktools.WorkspacePathFrom(ctx); ws != "" {
		return filepath.Join(ws, path)
	}
	return filepath.Clean(path)
}

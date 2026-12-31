package core

import (
	"context"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/prompts"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/prompt"
	"github.com/v0lka/fl1nt/skills"
	"github.com/v0lka/fl1nt/tools"
)

func TestFormatVectorSearchHints_Empty(t *testing.T) {
	if got := formatVectorSearchHints(context.Background(), ""); got != "" {
		t.Errorf("expected empty for missing hints, got %q", got)
	}

	ctx := WithVectorSearchHints(context.Background(), &VectorSearchHints{})
	if got := formatVectorSearchHints(ctx, ""); got != "" {
		t.Errorf("expected empty for hints with no files, got %q", got)
	}
}

func TestFormatVectorSearchHints_WithFiles(t *testing.T) {
	ctx := WithVectorSearchHints(context.Background(), &VectorSearchHints{
		Files: []VectorSearchHint{
			{FilePath: "main.go", Summary: "entry point"},
			{FilePath: "lib/util.go"},
		},
	})

	got := formatVectorSearchHints(ctx, "")
	if !strings.Contains(got, "Relevant Project Files") {
		t.Error("missing section header")
	}
	if !strings.Contains(got, "main.go: entry point") {
		t.Error("missing first file entry")
	}
	if !strings.Contains(got, "lib/util.go") {
		t.Error("missing second file entry")
	}
	if strings.Contains(got, "footer:") {
		t.Error("should not include footer when none provided")
	}
}

func TestFormatVectorSearchHints_Footer(t *testing.T) {
	ctx := WithVectorSearchHints(context.Background(), &VectorSearchHints{
		Files: []VectorSearchHint{{FilePath: "main.go"}},
	})

	got := formatVectorSearchHints(ctx, "\nUse semantic_search for more.")
	if !strings.Contains(got, "semantic_search") {
		t.Error("expected footer text in output")
	}
}

func TestFormatActiveSkills_Empty(t *testing.T) {
	if got := formatActiveSkills(context.Background(), "preamble"); got != "" {
		t.Errorf("expected empty, got %q", got)
	}

	ctx := WithActiveSkills(context.Background(), &ActiveSkills{})
	if got := formatActiveSkills(ctx, "preamble"); got != "" {
		t.Errorf("expected empty for ActiveSkills with no skills, got %q", got)
	}
}

func TestFormatActiveSkills_WithSkills(t *testing.T) {
	ctx := WithActiveSkills(context.Background(), &ActiveSkills{
		Skills: []*skills.Skill{
			{
				Metadata: skills.SkillMetadata{Name: "go-testing", Description: "Idiomatic Go tests."},
				Body:     "Step 1: write a table.\nStep 2: subtests.",
				DirPath:  "/skills/go-testing",
			},
		},
	})

	got := formatActiveSkills(ctx, "Test preamble.")
	if !strings.Contains(got, "Active Skills") {
		t.Error("missing Active Skills heading")
	}
	if !strings.Contains(got, "Test preamble.") {
		t.Error("missing preamble")
	}
	if !strings.Contains(got, "go-testing") {
		t.Error("missing skill name")
	}
	if !strings.Contains(got, "Idiomatic Go tests.") {
		t.Error("missing skill description")
	}
	if !strings.Contains(got, "Step 1") {
		t.Error("missing skill body content")
	}
	// The directory line tells the model where the skill's bundled materials
	// (references/, scripts/…) live, so read_skill_resource paths resolve.
	if !strings.Contains(got, "Directory: /skills/go-testing") {
		t.Error("missing skill Directory line")
	}
}

// TestFormatActiveSkills_EmptyDirPathRendersNoLine verifies that a skill with
// no directory renders NO "Directory:" line and leaves no blank-line
// artifact: stripping the rendered line from the with-directory output must
// reproduce the without-directory output byte-for-byte.
func TestFormatActiveSkills_EmptyDirPathRendersNoLine(t *testing.T) {
	newCtx := func(dir string) context.Context {
		s := &skills.Skill{
			Metadata: skills.SkillMetadata{Name: "go-testing", Description: "Idiomatic Go tests."},
			Body:     "Step 1: write a table.",
		}
		s.DirPath = dir
		return WithActiveSkills(context.Background(), &ActiveSkills{Skills: []*skills.Skill{s}})
	}

	gotWith := formatActiveSkills(newCtx("/skills/go-testing"), "preamble.")
	gotWithout := formatActiveSkills(newCtx(""), "preamble.")

	if !strings.Contains(gotWith, "Directory: /skills/go-testing") {
		t.Error("missing Directory line for a skill with DirPath")
	}
	if strings.Contains(gotWithout, "Directory:") {
		t.Error("empty DirPath must render no Directory line")
	}
	if strings.Replace(gotWith, "Directory: /skills/go-testing\n", "", 1) != gotWithout {
		t.Errorf("empty DirPath rendering differs from the Directory line being stripped:\nwith:    %q\nwithout: %q", gotWith, gotWithout)
	}
}

func TestFormatAgentsMD_Untrusted(t *testing.T) {
	if got := formatAgentsMD(context.Background()); got != "" {
		t.Errorf("expected empty for missing AgentsMD, got %q", got)
	}

	if got := formatAgentsMD(WithAgentsMD(context.Background(), &AgentsMD{})); got != "" {
		t.Errorf("expected empty for blank AgentsMD content, got %q", got)
	}

	ctx := WithAgentsMD(context.Background(), &AgentsMD{Content: "Use Go 1.26."})
	got := formatAgentsMD(ctx)
	if !strings.Contains(got, "advisory") {
		t.Error("expected advisory framing in AGENTS.md prompt section")
	}
	if !strings.Contains(got, `<untrusted-content source="AGENTS.md">`) {
		t.Error("expected untrusted-content tag wrapping AGENTS.md content")
	}
	if !strings.Contains(got, "Use Go 1.26.") {
		t.Error("expected verbatim AGENTS.md content")
	}
	// Regression guard: must NOT use the old "MUST strictly follow" wording.
	if strings.Contains(got, "MUST strictly follow") {
		t.Error("AGENTS.md prompt section reverted to authoritative wording")
	}
}

// --- Research context section tests ---

// TestFormatResearchContext_NotResearch verifies the section is empty outside
// RESEARCH mode even when a snapshot is present.
func TestFormatResearchContext_NotResearch(t *testing.T) {
	ctx := WithResearchContext(context.Background(), &ResearchContext{
		RootPath:  "/ws/research",
		ActiveID:  "R-001",
		PhaseHint: "experimenting",
	})
	if got := formatResearchContext(ctx); got != "" {
		t.Errorf("expected empty outside RESEARCH mode, got %q", got)
	}
}

// TestFormatResearchContext_ResearchButNoSnapshot verifies the section is empty
// in RESEARCH mode when no snapshot was built (e.g. unreadable root).
func TestFormatResearchContext_ResearchButNoSnapshot(t *testing.T) {
	ctx := coretools.WithResearch(context.Background())
	if got := formatResearchContext(ctx); got != "" {
		t.Errorf("expected empty with no snapshot, got %q", got)
	}
}

// TestFormatResearchContext_RendersSnapshot verifies the section renders the
// root path, active R-NNN, and phase hint in RESEARCH mode.
func TestFormatResearchContext_RendersSnapshot(t *testing.T) {
	ctx := coretools.WithResearch(context.Background())
	ctx = WithResearchContext(ctx, &ResearchContext{
		RootPath:        "/ws/research",
		ProjectCount:    2,
		ActiveID:        "R-002",
		ActiveTitle:     "Empty Scaffold",
		PhaseHint:       "setup: brief defined, no hypotheses formulated yet (research-hypothesis)",
		TotalHypotheses: 0,
		ActiveFront:     0,
	})
	got := formatResearchContext(ctx)
	for _, want := range []string{
		"RESEARCH mode",
		"/ws/research",
		"R-002",
		"Empty Scaffold",
		"setup: brief defined",
		"Projects tracked",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected research context to contain %q, got %q", want, got)
		}
	}
}

// TestFormatResearchContext_RendersNoneYet verifies the section reports "none
// yet" when there is no active project.
func TestFormatResearchContext_RendersNoneYet(t *testing.T) {
	ctx := coretools.WithResearch(context.Background())
	ctx = WithResearchContext(ctx, &ResearchContext{
		RootPath:  "/ws/research",
		ActiveID:  "",
		PhaseHint: "ready to initialize",
	})
	got := formatResearchContext(ctx)
	if !strings.Contains(got, "none yet") {
		t.Errorf("expected 'none yet' for no active project, got %q", got)
	}
}

// TestFormatResearchRouterHints verifies the router keyword-hint block is
// emitted in RESEARCH mode and absent otherwise.
func TestFormatResearchRouterHints(t *testing.T) {
	// Absent outside RESEARCH mode.
	if got := formatResearchRouterHints(context.Background()); got != "" {
		t.Errorf("expected empty outside RESEARCH mode, got %q", got)
	}

	ctx := coretools.WithResearch(context.Background())
	got := formatResearchRouterHints(ctx)
	if got == "" {
		t.Fatal("expected non-empty router hints in RESEARCH mode")
	}
	// The block maps natural-language phrases to research-* skills.
	for _, want := range []string{
		"research-init",
		"research-hypothesis",
		"research-experiment",
		"research-synthesis",
		"start an experiment",
		"add/update a hypothesis",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected router hints to contain %q, got %q", want, got)
		}
	}
}

// TestFormatRouterContextSections_IncludesResearch verifies the combined router
// context surfaces the research block and keyword hints when in RESEARCH mode.
func TestFormatRouterContextSections_IncludesResearch(t *testing.T) {
	ctx := coretools.WithResearch(context.Background())
	ctx = WithResearchContext(ctx, &ResearchContext{
		RootPath:  "/ws/research",
		ActiveID:  "R-001",
		PhaseHint: "experimenting",
	})
	got := formatRouterContextSections(ctx)
	if !strings.Contains(got, "Research Context") {
		t.Error("router context should include the research context block")
	}
	if !strings.Contains(got, "Research Skill Matching") {
		t.Error("router context should include the research skill-matching hints")
	}
}

// TestBuildSystemPrompt_ResearchContextInjected verifies the assembled system
// prompt includes the research-awareness block when IsResearch is set and a
// snapshot is present.
func TestBuildSystemPrompt_ResearchContextInjected(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/ws")
	ctx = coretools.WithResearch(ctx)
	ctx = WithResearchContext(ctx, &ResearchContext{
		RootPath:  "/ws/research",
		ActiveID:  "R-001",
		PhaseHint: "experimenting: 2 active hypotheses on the front (open/in-progress)",
	})

	got := buildSystemPrompt(ctx, "start an experiment", llmModelMetaForTests())
	if !strings.Contains(got, "Research Context") {
		t.Error("system prompt should contain the Research Context section")
	}
	if !strings.Contains(got, "/ws/research") {
		t.Error("system prompt should contain the research root path")
	}
	if !strings.Contains(got, "R-001") {
		t.Error("system prompt should contain the active R-NNN")
	}
	if !strings.Contains(got, "experimenting") {
		t.Error("system prompt should contain the phase hint")
	}
}

// TestBuildSystemPrompt_ResearchContextAbsentWhenNotResearch verifies the
// research block is NOT present in a normal (non-research) prompt.
func TestBuildSystemPrompt_ResearchContextAbsentWhenNotResearch(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/ws")
	got := buildSystemPrompt(ctx, "build the feature", llmModelMetaForTests())
	if strings.Contains(got, "Research Context") {
		t.Error("system prompt must NOT contain a Research Context section outside RESEARCH mode")
	}
}

func TestRenderGoalModeStatic_ContainsGoalFields(t *testing.T) {
	gs := &goal.GoalState{
		Condition:    "All tests in the auth package pass.",
		VerifyClause: "go test ./auth/... exits 0",
		Budget: goal.GoalBudget{
			MaxTurns: 8,
		},
		TurnCount: 3,
	}

	got := renderGoalModeStatic(gs)
	if got == "" {
		t.Fatal("expected non-empty goal section for active goal")
	}
	// Condition is rendered verbatim.
	if !strings.Contains(got, "All tests in the auth package pass.") {
		t.Error("missing goal condition in rendered section")
	}
	// Verify clause is rendered verbatim.
	if !strings.Contains(got, "go test ./auth/... exits 0") {
		t.Error("missing verify clause in rendered section")
	}
	// Finish protocol from goal_mode.md: the turn ends via `finish`, and an
	// independent verifier re-checks the report.
	if !strings.Contains(got, "Ended by `finish`") {
		t.Error("missing finish-protocol heading")
	}
	if !strings.Contains(got, "re-checks every finish report") {
		t.Error("missing the independent-verifier directive")
	}
	// A runnable, command-type verify clause must be cited with its real
	// exit code / output.
	if !strings.Contains(got, "exit code") {
		t.Error("finish protocol should require citing a command's real exit code")
	}
	// The live iteration count rides the volatile progress line, not the
	// cacheable static section.
	if strings.Contains(got, "iteration 3/8") {
		t.Error("static section must not carry the volatile iteration line — it would bust the prompt cache")
	}
	progress := renderGoalModeProgress(gs)
	if !strings.Contains(progress, "iteration 3/8") {
		t.Errorf("progress line missing the iteration segment, got %q", progress)
	}
	if !strings.Contains(progress, "rejected 0") {
		t.Errorf("progress line missing the rejection count, got %q", progress)
	}
}

func TestRenderGoalModeStatic_UnlimitedBudget(t *testing.T) {
	gs := &goal.GoalState{
		Condition: "Ship it.",
		// Zero budget => unlimited, zero verify clause => placeholder text.
	}
	got := renderGoalModeStatic(gs)
	// Empty verify clause falls back to an explicit placeholder, not a bare blank.
	if !strings.Contains(got, "verify the condition") {
		t.Error("expected verify-clause fallback text for blank clause")
	}
	// An unlimited budget renders the iteration count with NO cap fraction.
	progress := renderGoalModeProgress(gs)
	if !strings.Contains(progress, "iteration 0; rejected 0") {
		t.Errorf("expected unlimited iteration rendering, got %q", progress)
	}
	if strings.Contains(progress, "/") {
		t.Errorf("unlimited budget must not render a cap fraction, got %q", progress)
	}
}

func TestBuildSystemPrompt_GoalSection_PresentWhenActive(t *testing.T) {
	gs := &goal.GoalState{
		Condition:    "Refactor returns no allocations.",
		VerifyClause: "go test -bench=. -benchmem shows 0 allocs/op",
	}
	ctx := WithGoalState(context.Background(), gs)

	sysprompt := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	if !strings.Contains(sysprompt, "Goal Mode") {
		t.Error("buildSystemPrompt omitted Goal Mode section when goal is active")
	}
	if !strings.Contains(sysprompt, "Refactor returns no allocations.") {
		t.Error("buildSystemPrompt omitted the condition text")
	}
	if !strings.Contains(sysprompt, "Ended by `finish`") {
		t.Error("buildSystemPrompt omitted the finish protocol")
	}
}

func TestBuildSystemPrompt_GoalSection_AbsentWhenInactive(t *testing.T) {
	ctx := context.Background()

	sysprompt := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	if strings.Contains(sysprompt, "Goal Mode") {
		t.Error("buildSystemPrompt included Goal Mode section when no goal is active")
	}
	if strings.Contains(sysprompt, "Ended by `finish`") {
		t.Error("buildSystemPrompt included the finish protocol when no goal is active")
	}
}

// TestBuildSystemPrompt_GoalTurnUsesSingleStepCompletion verifies the goal
// executor runs as an ordinary conductor: a goal turn (no PlanModeKey — the
// resumed-turn shape) uses the generic single-step `finish` completion
// directive, and the goal-mode section rides alongside it. `finish` ends the
// turn and hands control to the goal loop's verification branch.
func TestBuildSystemPrompt_GoalTurnUsesSingleStepCompletion(t *testing.T) {
	gs := &goal.GoalState{Condition: "Ship it.", VerifyClause: "go test ./... exits 0"}
	ctx := WithGoalState(context.Background(), gs)

	sysprompt := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	if !strings.Contains(sysprompt, "operating in single-step mode") {
		t.Error("expected the generic single-step completion directive on a goal run (the executor is an ordinary conductor)")
	}
	if !strings.Contains(sysprompt, "Goal Mode") {
		t.Error("expected the goal-mode section alongside the completion directive")
	}
}

// TestBuildSystemPrompt_GoalTurnKeepsPlanContextOnFreshTurn verifies a FRESH
// goal turn (prepareRequestContext always sets PlanModeKey) keeps the
// plan-context completion block: the goal executor is an ordinary conductor
// that may plan, and `finish` remains its terminal — the goal loop, not the
// prompt, owns the turn boundary.
func TestBuildSystemPrompt_GoalTurnKeepsPlanContextOnFreshTurn(t *testing.T) {
	gs := &goal.GoalState{Condition: "Ship it.", VerifyClause: "go test ./... exits 0"}
	ctx := WithGoalState(context.WithValue(context.Background(), PlanModeKey, true), gs)

	sysprompt := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	if !strings.Contains(sysprompt, "Plan Context") {
		t.Error("the plan-context block must render on a fresh goal run (the executor is an ordinary conductor)")
	}
	if !strings.Contains(sysprompt, "Goal Mode") {
		t.Error("expected the goal-mode section on a fresh goal run")
	}
}

// TestBuildSystemPrompt_SubagentFromGoalTurnKeepsNormalCompletion is a
// regression test for the goal-mode leak into delegated subagents.
// The goal loop stamps GoalKey onto every turn's ctx (orchestrator_goal.go)
// and a profile-less subagent's prompt is built via the normal
// buildSystemPrompt path from the subagentCtx-narrowed context
// (conductor.go buildSubAgentTask). subagentCtx must clear the goal state so
// the subagent does NOT receive the goal-mode static/volatile sections, and
// DOES keep the normal completion semantics that mention `finish`.
func TestBuildSystemPrompt_SubagentFromGoalTurnKeepsNormalCompletion(t *testing.T) {
	gs := &goal.GoalState{Condition: "Ship it.", VerifyClause: "go test ./... exits 0"}
	// Mirror a goal turn's ctx exactly as the loop builds it
	// (orchestrator_goal.go: WithGoalState on a ctx that carries PlanModeKey
	// via prepareRequestContext — the fresh-turn case).
	goalCtx := WithGoalState(context.WithValue(context.Background(), PlanModeKey, true), gs)

	// The Conductor's own turn prompt carries the goal protocol...
	conductorPrompt := buildSystemPrompt(goalCtx, "do the thing", llmModelMetaForTests())
	if !strings.Contains(conductorPrompt, "Goal Mode") {
		t.Fatal("expected the goal-mode section on the goal-loop Conductor turn")
	}

	// ...but a delegated subagent (profile-less: the normal buildSystemPrompt
	// path on the narrowed ctx) must not inherit it.
	subCtx := subagentCtx(goalCtx)
	sysprompt := buildSystemPrompt(subCtx, "do the thing", llmModelMetaForTests())
	if strings.Contains(sysprompt, "Goal Mode") {
		t.Error("subagent prompt inherited the goal-mode static section")
	}
	// A fresh goal turn carries PlanModeKey, so the subagent falls back to the
	// plan-context block — which frames completion via `finish`.
	if !strings.Contains(sysprompt, "Plan Context") {
		t.Error("subagent prompt should use the plan-context block on a plan-mode run")
	}
	if !strings.Contains(sysprompt, "finish") {
		t.Error("subagent prompt must mention finish (its actual termination channel)")
	}
}

// Mirrored counterpart: on a RESUMED goal turn (no PlanModeKey) the narrowed
// subagent ctx must fall through to the single-step `finish` directive, not
// the goal-mode protocol.
func TestBuildSystemPrompt_SubagentFromResumedGoalTurnUsesFinish(t *testing.T) {
	gs := &goal.GoalState{Condition: "Ship it.", VerifyClause: "go test ./... exits 0"}
	goalCtx := WithGoalState(context.Background(), gs)

	subCtx := subagentCtx(goalCtx)
	sysprompt := buildSystemPrompt(subCtx, "do the thing", llmModelMetaForTests())
	if strings.Contains(sysprompt, "Goal Mode") {
		t.Error("subagent prompt inherited the goal-mode section")
	}
	if !strings.Contains(sysprompt, "operating in single-step mode") {
		t.Error("subagent prompt should use the single-step completion directive")
	}
	if !strings.Contains(sysprompt, "`finish`") {
		t.Error("subagent prompt must instruct the agent to call finish")
	}
}

func TestBuildSystemPrompt_ReviewSection_PresentWhenActive(t *testing.T) {
	ctx := WithReviewMode(context.Background())

	sysprompt := buildSystemPrompt(ctx, "address these comments", llmModelMetaForTests())
	if !strings.Contains(sysprompt, "Code Review Feedback") {
		t.Error("buildSystemPrompt omitted Code Review section when ReviewModeKey is set")
	}
	if !strings.Contains(sysprompt, "actionable change requests") {
		t.Error("buildSystemPrompt omitted the actionable-feedback directive")
	}
}

func TestBuildSystemPrompt_ReviewSection_AbsentWhenInactive(t *testing.T) {
	ctx := context.Background()

	sysprompt := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	if strings.Contains(sysprompt, "Code Review Feedback") {
		t.Error("buildSystemPrompt included Code Review section when no review is active")
	}
}

// llmModelMetaForTests returns a minimal ModelMetadata sufficient for
// buildSystemPrompt to assemble a prompt without panicking on family lookup.
func llmModelMetaForTests() llm.ModelMetadata {
	return llm.ModelMetadata{Family: "default"}
}

// TestRenderGoalModeStatic_ExcludesBudgetLine verifies the static (cacheable)
// goal section contains the condition and evidence mandate but NOT the
// per-turn budget numbers — which would bust the cacheable prefix across goal
// turns. The static budget note placeholder is emitted instead.
func TestRenderGoalModeStatic_ExcludesBudgetLine(t *testing.T) {
	gs := &goal.GoalState{
		Condition:    "All tests pass.",
		VerifyClause: "go test ./...",
		Budget:       goal.GoalBudget{MaxTurns: 8},
		TurnCount:    3,
	}
	got := renderGoalModeStatic(gs)
	if !strings.Contains(got, "All tests pass.") {
		t.Error("static section missing the condition")
	}
	if !strings.Contains(got, "Ended by `finish`") {
		t.Error("static section missing the finish protocol")
	}
	// The volatile per-turn budget line must NOT appear in the static section.
	if strings.Contains(got, "turn 3/8") {
		t.Error("static section leaked the volatile turn budget — would bust prompt cache")
	}
	if strings.Contains(got, goalStaticBudgetNote) {
		// the static budget note SHOULD be present (it is session-invariant).
	} else {
		t.Error("static section missing the static budget note placeholder")
	}
}

// TestRenderGoalModeProgress_OnlyProgressLine verifies the volatile goal
// section contains ONLY the per-turn progress line (iteration count, cap,
// rejections) — the data that legitimately changes every turn.
func TestRenderGoalModeProgress_OnlyProgressLine(t *testing.T) {
	gs := &goal.GoalState{
		Condition: "Ship it.",
		Budget:    goal.GoalBudget{MaxTurns: 5},
		TurnCount: 2,
	}
	got := renderGoalModeProgress(gs)
	if !strings.Contains(got, "iteration 2/5") {
		t.Errorf("progress line missing the iteration budget, got %q", got)
	}
	// The condition (which belongs in the static section) must NOT appear.
	if strings.Contains(got, "Ship it.") {
		t.Error("volatile section leaked the condition — belongs in the static prefix")
	}
}

// TestRenderGoalModeProgress_RemediationMarker pins the remediation mark:
// the iteration that runs under the remediation directive (gs.Remediation
// set — the loop keeps it set for the whole iteration so prompt assembly
// sees it) carries the "remediation" segment after the rejection count; a
// non-remediation iteration never does.
func TestRenderGoalModeProgress_RemediationMarker(t *testing.T) {
	base := goal.GoalState{
		Condition: "Ship it.",
		Budget:    goal.GoalBudget{MaxTurns: 5},
		TurnCount: 2,
		Rejections: []goal.GoalRejection{
			{Attempt: 1, Reason: "first"},
		},
	}

	plain := renderGoalModeProgress(&base)
	if !strings.Contains(plain, "iteration 2/5; rejected 1") {
		t.Errorf("progress line missing the base segments, got %q", plain)
	}
	if strings.Contains(plain, "remediation") {
		t.Errorf("non-remediation iteration must not carry the marker, got %q", plain)
	}

	remediating := base
	remediating.Remediation = &goal.GoalRemediation{Attempt: 1, Message: "REMEDIATION iteration…"}
	got := renderGoalModeProgress(&remediating)
	if !strings.Contains(got, "iteration 2/5; rejected 1; remediation") {
		t.Errorf("remediation iteration missing the marker segment, got %q", got)
	}
	// The marker carries only the flag — the directive itself is the
	// iteration's task message, never the progress line.
	if strings.Contains(got, "REMEDIATION iteration") {
		t.Errorf("progress line leaked the directive text, got %q", got)
	}
}

// TestRenderGoalModeStatic_NilOrEmpty pins the nil/empty contract of the
// cacheable goal-mode section.
func TestRenderGoalModeStatic_NilOrEmpty(t *testing.T) {
	if got := renderGoalModeStatic(nil); got != "" {
		t.Errorf("expected empty for nil GoalState, got %q", got)
	}
	if got := renderGoalModeStatic(&goal.GoalState{}); got != "" {
		t.Errorf("expected empty for blank-condition GoalState, got %q", got)
	}
}

// TestBuildSystemPrompt_GoalSection_BudgetLineAfterCacheBreak is the key
// regression test for the prompt-caching fix: the per-turn budget line MUST
// live after the CacheBreak boundary so the stable prefix stays session-
// invariant and benefits from provider-side prompt caching across goal turns.
func TestBuildSystemPrompt_GoalSection_BudgetLineAfterCacheBreak(t *testing.T) {
	gs := &goal.GoalState{
		Condition:    "Refactor returns no allocations.",
		VerifyClause: "go test -bench=. -benchmem shows 0 allocs/op",
		Budget:       goal.GoalBudget{MaxTurns: 4},
		TurnCount:    1,
	}
	ctx := WithGoalState(context.Background(), gs)

	full := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	parts := prompt.SplitCacheBreak(full)
	if len(parts) < 2 {
		t.Fatalf("expected at least 2 prompt parts (stable + dynamic), got %d — CacheBreak not present", len(parts))
	}
	stable, dynamic := parts[0], strings.Join(parts[1:], "")

	// The stable (cacheable) prefix MUST contain the goal condition and
	// evidence mandate so the agent has its success criteria cached.
	if !strings.Contains(stable, "Refactor returns no allocations.") {
		t.Error("stable prefix missing the goal condition")
	}
	if !strings.Contains(stable, "Ended by `finish`") {
		t.Error("stable prefix missing the finish protocol")
	}
	// The stable prefix MUST NOT contain the volatile per-turn progress line —
	// that changes every turn and would invalidate the cache.
	if strings.Contains(stable, "iteration 1/4") {
		t.Error("stable prefix contains the volatile progress line — would bust prompt cache across goal turns")
	}

	// The dynamic (post-CacheBreak) tail MUST contain the volatile progress
	// line (iteration + budget + rejections).
	if !strings.Contains(dynamic, "iteration 1/4") {
		t.Error("dynamic tail missing the goal progress line")
	}
	if !strings.Contains(dynamic, "rejected 0") {
		t.Error("dynamic tail missing the rejections count")
	}
}

// TestBuildSpecializedSystemPrompt_IncludesProjectContext is the key regression
// test for the derivation-context fix: a specialized run (goal derivation)
// MUST see the same project context a normal run does — AGENTS.md, workspace,
// environment, work directories — alongside its specialized core directive,
// not just the bare directive. Before the fix, systemPromptOverride returned
// only the bare GoalDerivation prompt, dropping all project context.
func TestBuildSpecializedSystemPrompt_IncludesProjectContext(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = tools.WithTempDir(ctx, "/test/workspace/.tmp")
	ctx = tools.WithEnvInfo(ctx, &tools.EnvInfo{
		OS:   "darwin",
		Arch: "arm64",
	})
	ctx = WithAgentsMD(ctx, &AgentsMD{Content: "# Project Rules\nUse Go 1.26 and make test."})
	ctx = WithWorkDirectories(ctx, []WorkDirectory{
		{Path: "/aux/sdk", Description: "local SDK checkout"},
	})

	got := buildSpecializedSystemPrompt(ctx, "derive a goal", llmModelMetaForTests(), prompts.GoalDerivation)

	// The specialized core directive is present.
	if !strings.Contains(got, "Goal Derivation Agent") {
		t.Error("specialized prompt missing the GoalDerivation core directive")
	}
	// Shared project context is present — the whole point of the fix.
	if !strings.Contains(got, "/test/workspace") {
		t.Error("specialized prompt missing the workspace path (shared prefix dropped)")
	}
	if !strings.Contains(got, "Use Go 1.26 and make test.") {
		t.Error("specialized prompt missing AGENTS.md content (shared prefix dropped)")
	}
	if !strings.Contains(got, "OS: darwin") {
		t.Error("specialized prompt missing the environment block (shared prefix dropped)")
	}
	if !strings.Contains(got, "Additional Work Directories") {
		t.Error("specialized prompt missing work directories section (shared prefix dropped)")
	}
	if !strings.Contains(got, "/aux/sdk") {
		t.Error("specialized prompt missing the work-directory entry")
	}
}

// TestBuildSpecializedSystemPrompt_OmitsModeBlock verifies that a specialized
// run does NOT inherit the orchestrator's plan/completion mode block — the
// specialized directive defines its own completion semantics. prepareRequestContext
// sets PlanModeKey for every message (including the goal path), so the
// specialized prompt must ignore it rather than emit a "Plan Context" block.
func TestBuildSpecializedSystemPrompt_OmitsModeBlock(t *testing.T) {
	ctx := context.WithValue(tools.WithWorkspacePath(context.Background(), "/ws"), PlanModeKey, true)

	got := buildSpecializedSystemPrompt(ctx, "derive", llmModelMetaForTests(), prompts.GoalDerivation)

	if strings.Contains(got, "single-step mode") {
		t.Error("specialized prompt leaked the orchestrator Completion mode block")
	}
	if strings.Contains(got, "Plan Context") {
		t.Error("specialized prompt leaked the orchestrator Plan Context mode block (PlanModeKey was ignored)")
	}
}

// TestBuildSpecializedSystemPrompt_OmitsGoalSections verifies that even when a
// goal state is present in the context, a specialized run does not render the
// goal-mode sections — derivation runs before a goal exists, and the
// specialized directive owns the task framing.
func TestBuildSpecializedSystemPrompt_OmitsGoalSections(t *testing.T) {
	gs := &goal.GoalState{
		Condition:    "Should not appear in a specialized run.",
		VerifyClause: "go test ./...",
	}
	ctx := WithGoalState(tools.WithWorkspacePath(context.Background(), "/ws"), gs)

	got := buildSpecializedSystemPrompt(ctx, "derive", llmModelMetaForTests(), prompts.GoalDerivation)

	if strings.Contains(got, "Goal Mode") {
		t.Error("specialized prompt rendered the goal-mode section")
	}
	if strings.Contains(got, "Should not appear in a specialized run.") {
		t.Error("specialized prompt rendered the goal condition")
	}
}

// TestBuildSpecializedSystemPrompt_PreservesCacheBreak verifies the
// CacheBreak boundary survives the refactor: the shared project context
// (AGENTS.md) and the specialized core directive land in the stable prefix so
// they benefit from prompt caching. Vector search hints are emitted after the
// CacheBreak boundary, so injecting one forces a dynamic tail and exercises
// the stable/dynamic split.
func TestBuildSpecializedSystemPrompt_PreservesCacheBreak(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/ws")
	ctx = WithAgentsMD(ctx, &AgentsMD{Content: "cached conventions"})
	ctx = WithVectorSearchHints(ctx, &VectorSearchHints{
		Files: []VectorSearchHint{{FilePath: "main.go", Summary: "entry point"}},
	})

	full := buildSpecializedSystemPrompt(ctx, "derive", llmModelMetaForTests(), prompts.GoalDerivation)
	parts := prompt.SplitCacheBreak(full)
	if len(parts) < 2 {
		t.Fatalf("expected a CacheBreak boundary (vector hints should create a dynamic tail), got %d part(s)", len(parts))
	}
	if !strings.Contains(parts[0], "cached conventions") {
		t.Error("AGENTS.md content not in the stable (cacheable) prefix")
	}
	if !strings.Contains(parts[0], "Goal Derivation Agent") {
		t.Error("specialized core directive not in the stable (cacheable) prefix")
	}
}

// TestBuildSpecializedAndNormalShareProjectContext cross-checks that a
// specialized run and a normal run built from the same context both carry the
// shared project context (AGENTS.md, workspace), proving the refactor did not
// regress the normal path and that the two run types share the prefix.
func TestBuildSpecializedAndNormalShareProjectContext(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/shared/ws")
	ctx = WithAgentsMD(ctx, &AgentsMD{Content: "shared AGENTS.md content"})

	normal := buildSystemPrompt(ctx, "do work", llmModelMetaForTests())
	specialized := buildSpecializedSystemPrompt(ctx, "derive", llmModelMetaForTests(), prompts.GoalDerivation)

	for _, p := range []struct{ name, prompt string }{
		{"normal", normal},
		{"specialized", specialized},
	} {
		if !strings.Contains(p.prompt, "/shared/ws") {
			t.Errorf("%s prompt missing the shared workspace path", p.name)
		}
		if !strings.Contains(p.prompt, "shared AGENTS.md content") {
			t.Errorf("%s prompt missing the shared AGENTS.md content", p.name)
		}
	}
}

// TestBuildSystemPrompt_AvailableAgents verifies the Conductor system prompt
// gains a "## Available Subagents" section when the discovered subagent catalog
// is attached via WithAvailableAgents. Each non-hidden agent's name and
// description must appear.
func TestBuildSystemPrompt_AvailableAgents(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = WithAvailableAgents(ctx, []agents.AgentDescriptor{
		{Name: "code-reviewer", Description: "Reviews Go code for style and correctness."},
		{Name: "test-writer", Description: "Generates table-driven tests."},
	})

	result := buildSystemPrompt(ctx, "refactor this", llmModelMetaForTests())

	if !strings.Contains(result, "## Available Subagents") {
		t.Error("prompt should contain Available Subagents section when agents are available")
	}
	if !strings.Contains(result, "code-reviewer") {
		t.Error("prompt should list the code-reviewer agent name")
	}
	if !strings.Contains(result, "Reviews Go code for style and correctness.") {
		t.Error("prompt should carry the code-reviewer description")
	}
	if !strings.Contains(result, "test-writer") {
		t.Error("prompt should list the test-writer agent name")
	}
}

// TestBuildSystemPrompt_AvailableAgents_HiddenExcluded verifies that hidden
// agents are NOT advertised in the public "Available Subagents" roster.
func TestBuildSystemPrompt_AvailableAgents_HiddenExcluded(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = WithAvailableAgents(ctx, []agents.AgentDescriptor{
		{Name: "public-agent", Description: "visible"},
		{Name: "secret-agent", Description: "should not show", Hidden: true},
	})

	result := buildSystemPrompt(ctx, "do work", llmModelMetaForTests())

	if !strings.Contains(result, "## Available Subagents") {
		t.Fatal("expected Available Subagents section")
	}
	if strings.Contains(result, "secret-agent") {
		t.Error("hidden agent must NOT appear in the public Available Subagents roster")
	}
	if !strings.Contains(result, "public-agent") {
		t.Error("non-hidden agent should appear in the roster")
	}
}

// TestBuildSystemPrompt_NoAvailableAgents verifies that when no agents are in
// the context, the prompt does NOT contain the Available Subagents section
// (no regression for projects without subagents).
func TestBuildSystemPrompt_NoAvailableAgents(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")

	result := buildSystemPrompt(ctx, "do work", llmModelMetaForTests())

	if strings.Contains(result, "Available Subagents") {
		t.Error("prompt should NOT contain Available Subagents section when no agents are available")
	}
}

// TestBuildSystemPrompt_RequestedAgents verifies that explicit #mentions
// (UserAgents) produce a "## Requested Subagents" directive section, and that
// the directive resolves each named agent's description from the catalog.
func TestBuildSystemPrompt_RequestedAgents(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = WithAvailableAgents(ctx, []agents.AgentDescriptor{
		{Name: "code-reviewer", Description: "Reviews Go code for style and correctness."},
	})
	ctx = WithUserAgents(ctx, []string{"code-reviewer"})

	result := buildSystemPrompt(ctx, "review my code #code-reviewer", llmModelMetaForTests())

	if !strings.Contains(result, "## Requested Subagents") {
		t.Fatal("prompt should contain Requested Subagents section when agents are #mentioned")
	}
	if !strings.Contains(result, "code-reviewer") {
		t.Error("prompt should name the requested agent")
	}
	if !strings.Contains(result, "Reviews Go code for style and correctness.") {
		t.Error("prompt should resolve the requested agent's description from the catalog")
	}
	if !strings.Contains(result, "delegate(agent:") {
		t.Error("requested section should direct the agent to use delegate(agent: \"name\")")
	}
}

// TestBuildSystemPrompt_RequestedAgents_UnknownKeptWithoutDescription verifies
// that a requested agent not present in the catalog is still listed (the user
// explicitly asked for it) but without a description, surfacing the mismatch.
func TestBuildSystemPrompt_RequestedAgents_UnknownKeptWithoutDescription(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = WithUserAgents(ctx, []string{"does-not-exist"})

	result := buildSystemPrompt(ctx, "delegate #does-not-exist", llmModelMetaForTests())

	if !strings.Contains(result, "## Requested Subagents") {
		t.Fatal("requested section should render even for unknown agents")
	}
	if !strings.Contains(result, "does-not-exist") {
		t.Error("unknown requested agent name must still be listed")
	}
}

// TestBuildSystemPrompt_NoRequestedAgents verifies that without #mentions there
// is no Requested Subagents section (no regression).
func TestBuildSystemPrompt_NoRequestedAgents(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	// Available catalog present but no explicit mentions.
	ctx = WithAvailableAgents(ctx, []agents.AgentDescriptor{
		{Name: "code-reviewer", Description: "Reviews Go code."},
	})

	result := buildSystemPrompt(ctx, "do work", llmModelMetaForTests())

	if strings.Contains(result, "Requested Subagents") {
		t.Error("prompt should NOT contain Requested Subagents section when no agents are #mentioned")
	}
}

// TestBuildSpecializedSystemPrompt_OmitsAgentSections verifies that the
// specialized prompt (goal derivation) does NOT contain the Available or
// Requested Subagents sections, even when the context carries agents. The
// sections are Conductor-only — specialized runs define their own delegation
// semantics.
func TestBuildSpecializedSystemPrompt_OmitsAgentSections(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/test/workspace")
	ctx = WithAvailableAgents(ctx, []agents.AgentDescriptor{
		{Name: "code-reviewer", Description: "Reviews Go code."},
	})
	ctx = WithUserAgents(ctx, []string{"code-reviewer"})

	specialized := buildSpecializedSystemPrompt(ctx, "derive a goal", llmModelMetaForTests(), prompts.GoalDerivation)

	if strings.Contains(specialized, "Available Subagents") {
		t.Error("specialized prompt must NOT contain the Available Subagents section")
	}
	if strings.Contains(specialized, "Requested Subagents") {
		t.Error("specialized prompt must NOT contain the Requested Subagents section")
	}
}

// TestWithAvailableAgents_RoundTrip and TestWithUserAgents_RoundTrip verify the
// context helpers round-trip and default to nil/empty on a bare context.
func TestWithAvailableAgents_RoundTrip(t *testing.T) {
	if got := AvailableAgentsFromContext(context.Background()); got != nil {
		t.Errorf("empty ctx: got %v, want nil", got)
	}

	want := []agents.AgentDescriptor{
		{Name: "a", Description: "alpha"},
		{Name: "b", Description: "beta", Hidden: true},
	}
	ctx := WithAvailableAgents(context.Background(), want)
	got := AvailableAgentsFromContext(ctx)
	if len(got) != len(want) {
		t.Fatalf("got %d descriptors, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("got[%d] = %+v, want %+v", i, got[i], w)
		}
	}
}

func TestWithUserAgents_RoundTrip(t *testing.T) {
	if got := UserAgentsFromContext(context.Background()); got != nil {
		t.Errorf("empty ctx: got %v, want nil", got)
	}

	want := []string{"code-reviewer", "test-writer"}
	ctx := WithUserAgents(context.Background(), want)
	got := UserAgentsFromContext(ctx)
	if len(got) != len(want) {
		t.Fatalf("got %d agents, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("got[%d] = %q, want %q", i, got[i], w)
		}
	}
}

// ---------------------------------------------------------------------------
// Model Profiles lite system-prompt profile
// ---------------------------------------------------------------------------

// TestModelProfilesLiteFromCtx_DefaultOff verifies the lite profile is OFF by
// default — a plain context (no ModelProfilesLiteKey) must read as inactive. This is
// the foundation of the no-regression guarantee: without an explicit
// WithModelProfilesLite, behavior is identical to the pre-profile baseline.
func TestModelProfilesLiteFromCtx_DefaultOff(t *testing.T) {
	if modelProfilesLiteFromCtx(context.Background()) {
		t.Error("modelProfilesLiteFromCtx returned true for a plain context; lite must be OFF by default")
	}
	ctx := WithModelProfilesLite(context.Background())
	if !modelProfilesLiteFromCtx(ctx) {
		t.Error("modelProfilesLiteFromCtx returned false after WithModelProfilesLite")
	}
}

// TestBuildSystemPrompt_ModelProfilesLite_SwapsDirectiveAndAppendsFewShot verifies
// that when the lite profile is ON, the assembled prompt uses the compact
// OrchestratorSystemLite core directive (not the verbose OrchestratorSystem)
// and appends the few-shot ReAct examples block.
func TestBuildSystemPrompt_ModelProfilesLite_SwapsDirectiveAndAppendsFewShot(t *testing.T) {
	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	got := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())

	// Lite directive content present (Core Directives is always in the lite
	// directive; the scaffold is now a separate, conditionally-appended block).
	if !strings.Contains(got, "Core Directives") {
		t.Error("lite prompt missing OrchestratorSystemLite content (Core Directives)")
	}
	// Reasoning scaffold present (WithModelProfilesLite enables the full bundle).
	if !strings.Contains(got, "Thought Scaffold") {
		t.Error("lite prompt missing the OrchestratorLiteScaffold block")
	}
	// Few-shot block present.
	if !strings.Contains(got, "Worked Examples — Correct ReAct Cycles") {
		t.Error("lite prompt missing the OrchestratorLiteFewShot block")
	}
	// Verbose orchestrator docs that the lite directive DROPS must be absent.
	if strings.Contains(got, "Progress Tracking — Three Levels") {
		t.Error("lite prompt leaked verbose OrchestratorSystem content (Progress Tracking section)")
	}
}

// TestBuildSystemPrompt_ModelProfilesLite_SingleEditVerifyCycle verifies the
// single-source invariant for the Edit → Verify Cycle guidance: with the full
// lite bundle active (Lite + ReasoningScaffold + FewShot), the assembled
// prompt must contain the 'Edit → Verify Cycle' heading exactly once — it
// lives only in OrchestratorSystemLite; the scaffold and few-shot blocks must
// not duplicate it.
func TestBuildSystemPrompt_ModelProfilesLite_SingleEditVerifyCycle(t *testing.T) {
	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	got := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())

	if n := strings.Count(got, "Edit → Verify Cycle"); n != 1 {
		t.Errorf("assembled lite prompt contains 'Edit → Verify Cycle' %d times; want exactly 1", n)
	}
}

// TestEditVerifyCycleExactlyOnceInFullAndLiteDirectives extends the
// single-source invariant to both core directives: the verbose
// OrchestratorSystem and the compact OrchestratorSystemLite must each carry
// the 'Edit → Verify Cycle' guidance exactly once, and the assembled
// master-OFF (full) prompt must contain it exactly once as well — the
// [verify_on_edit] read-and-fix-before-done contract applies on both prompt
// paths with identical wording.
func TestEditVerifyCycleExactlyOnceInFullAndLiteDirectives(t *testing.T) {
	if n := strings.Count(prompts.OrchestratorSystem, "Edit → Verify Cycle"); n != 1 {
		t.Errorf("OrchestratorSystem contains 'Edit → Verify Cycle' %d times; want exactly 1", n)
	}
	if n := strings.Count(prompts.OrchestratorSystemLite, "Edit → Verify Cycle"); n != 1 {
		t.Errorf("OrchestratorSystemLite contains 'Edit → Verify Cycle' %d times; want exactly 1", n)
	}

	// End-to-end: the assembled full (master-OFF) prompt must carry the
	// section exactly once too.
	got := buildSystemPrompt(tools.WithWorkspacePath(context.Background(), "/ws"), "do the thing", llmModelMetaForTests())
	if n := strings.Count(got, "Edit → Verify Cycle"); n != 1 {
		t.Errorf("assembled full prompt contains 'Edit → Verify Cycle' %d times; want exactly 1", n)
	}
}

// TestBuildSystemPrompt_ModelProfiles_SubTogglesIndependent proves the FewShot and
// ReasoningScaffold sub-toggles are independently honored (the SF-2 wiring
// fix): with Lite on but each sub-toggle off, the corresponding block must be
// ABSENT from the assembled prompt while the lite directive itself is present.
// This guards against a regression where the toggles become no-ops again.
func TestBuildSystemPrompt_ModelProfiles_SubTogglesIndependent(t *testing.T) {
	// Lite on, both sub-toggles off → lite directive only, no scaffold/few-shot.
	ctx := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{
			Lite: true, FewShot: false, ReasoningScaffold: false,
		}),
		"/ws",
	)
	got := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())

	// Lite directive present.
	if !strings.Contains(got, "Core Directives") {
		t.Error("lite directive (Core Directives) missing")
	}
	// Scaffold and few-shot MUST be absent when their toggles are off.
	if strings.Contains(got, "Thought Scaffold") {
		t.Error("ReasoningScaffold block present despite toggle off")
	}
	if strings.Contains(got, "Worked Examples — Correct ReAct Cycles") {
		t.Error("FewShot block present despite toggle off")
	}

	// Lite on, only scaffold on → scaffold present, few-shot absent.
	ctxScaffold := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{
			Lite: true, FewShot: false, ReasoningScaffold: true,
		}),
		"/ws",
	)
	gotScaffold := buildSystemPrompt(ctxScaffold, "do the thing", llmModelMetaForTests())
	if !strings.Contains(gotScaffold, "Thought Scaffold") {
		t.Error("ReasoningScaffold on: scaffold block missing")
	}
	if strings.Contains(gotScaffold, "Worked Examples — Correct ReAct Cycles") {
		t.Error("FewShot off: few-shot block leaked")
	}

	// Lite on, only few-shot on → few-shot present, scaffold absent.
	ctxFew := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{
			Lite: true, FewShot: true, ReasoningScaffold: false,
		}),
		"/ws",
	)
	gotFew := buildSystemPrompt(ctxFew, "do the thing", llmModelMetaForTests())
	if !strings.Contains(gotFew, "Worked Examples — Correct ReAct Cycles") {
		t.Error("FewShot on: few-shot block missing")
	}
	if strings.Contains(gotFew, "Thought Scaffold") {
		t.Error("ReasoningScaffold off: scaffold block leaked")
	}
}

// TestBuildSystemPrompt_ModelProfiles_SubTogglesRequireLite proves FewShot and
// ReasoningScaffold are NOT applied when Lite is off, even if their toggles
// are on — both are tailored to the compact lite directive.
func TestBuildSystemPrompt_ModelProfiles_SubTogglesRequireLite(t *testing.T) {
	ctx := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{
			Lite: false, FewShot: true, ReasoningScaffold: true,
		}),
		"/ws",
	)
	got := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())
	// Verbose directive used (lite not swapped).
	if !strings.Contains(got, "Progress Tracking — Three Levels") {
		t.Error("Lite off: verbose directive should be used")
	}
	// Neither sub-toggle block applied.
	if strings.Contains(got, "Thought Scaffold") {
		t.Error("Lite off: scaffold must not be applied")
	}
	if strings.Contains(got, "Worked Examples — Correct ReAct Cycles") {
		t.Error("Lite off: few-shot must not be applied")
	}
}

// TestBuildSystemPrompt_ModelProfilesLite_PreservesInjectionDefenseAndVerification
// is the STRICT-CONSTRAINT test: even with the lite profile ON, the full
// injection_defense.md content (verbatim) and the VerificationMandate MUST
// still appear in the assembled prompt. The lite directive never carries or
// replaces injection-defense content.
func TestBuildSystemPrompt_ModelProfilesLite_PreservesInjectionDefenseAndVerification(t *testing.T) {
	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	ctx = context.WithValue(ctx, InjectionDefenseKey, true) // defense enabled
	got := buildSystemPrompt(ctx, "do the thing", llmModelMetaForTests())

	// Verification mandate (Epistemic Discipline) must be present.
	if !strings.Contains(got, "Epistemic Discipline") {
		t.Error("lite prompt missing VerificationMandate (Epistemic Discipline)")
	}
	// Full injection-defense content must be present verbatim. Use distinctive
	// substrings unique to injection_defense.md.
	for _, marker := range []string{
		"Untrusted Content Policy",
		"Data Exfiltration Prevention",
		"indirect prompt injection",
	} {
		if !strings.Contains(got, marker) {
			t.Errorf("lite prompt missing injection-defense marker %q — strict constraint violated", marker)
		}
	}
}

// TestBuildSystemPrompt_ModelProfilesLite_OffNoRegression verifies the OFF path
// produces the pre-profile baseline. Two independent guarantees:
//  1. An extra .Core("") (the empty few-shot in the OFF path) is a no-op —
//     joinSections skips empty sections, confirmed here by asserting the
//     baseline built via buildSystemPrompt equals one built via
//     buildSystemPromptWith with the identical non-lite spec. Equality proves
//     the OFF path adds zero bytes versus the convenience wrapper.
//  2. The OFF baseline contains the verbose OrchestratorSystem and NOT the
//     lite directive — i.e. the lite swap does not leak when the flag is absent.
func TestBuildSystemPrompt_ModelProfilesLite_OffNoRegression(t *testing.T) {
	ctx := tools.WithWorkspacePath(context.Background(), "/ws")
	meta := llmModelMetaForTests()

	// Convenience wrapper (default, no lite flag) vs the spec path it delegates
	// to. These must be byte-identical.
	viaWrapper := buildSystemPrompt(ctx, "msg", meta)
	viaSpec := buildSystemPromptWith(ctx, "msg", meta, systemPromptSpec{
		coreDirective: prompts.SubstituteShellTool(prompts.OrchestratorSystem),
	})
	if viaWrapper != viaSpec {
		t.Fatal("buildSystemPrompt and its spec-path delegate diverge — OFF baseline is not self-consistent")
	}

	// OFF must contain the verbose OrchestratorSystem and NOT the lite directive.
	if !strings.Contains(viaWrapper, "Progress Tracking — Three Levels") {
		t.Error("OFF prompt missing verbose OrchestratorSystem content — lite directive leaked into baseline")
	}
	if strings.Contains(viaWrapper, "Thought Scaffold") {
		t.Error("OFF prompt contains lite directive content (Thought Scaffold) — baseline altered")
	}
	if strings.Contains(viaWrapper, "Worked Examples — Correct ReAct Cycles") {
		t.Error("OFF prompt contains lite few-shot block — baseline altered")
	}
}

// TestOrchestratorSystemLite_TokenFootprint verifies the lite directive is
// less than half the token footprint of the verbose OrchestratorSystem.
// Byte length is a stable proxy for token count. This guards against the lite
// directive silently growing back toward the verbose baseline.
func TestOrchestratorSystemLite_TokenFootprint(t *testing.T) {
	verbose := len(prompts.OrchestratorSystem)
	lite := len(prompts.OrchestratorSystemLite)
	if lite >= verbose/2 {
		t.Errorf("lite directive too large: %d bytes >= 50%% of verbose (%d bytes)", lite, verbose)
	}
	if lite == 0 || verbose == 0 {
		t.Errorf("non-zero content expected: verbose=%d lite=%d", verbose, lite)
	}
}

// TestBuildSpecializedSystemPrompt_ModelProfilesLite_NotSwapped verifies that a
// specialized run built via buildSpecializedSystemPrompt — the path used by
// subagent profiles and other non-opted-in specialized runs — is NEVER swapped
// to a Lite directive, even when ModelProfilesLiteKey is set. Such a run's own core
// directive owns its completion semantics and must be preserved verbatim.
func TestBuildSpecializedSystemPrompt_ModelProfilesLite_NotSwapped(t *testing.T) {
	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	got := buildSpecializedSystemPrompt(ctx, "derive a goal", llmModelMetaForTests(), prompts.GoalDerivation)

	// The specialized directive content must be present.
	if !strings.Contains(got, "verification_mode") {
		t.Error("specialized prompt missing GoalDerivation content")
	}
	// The lite orchestrator directive must NOT replace the specialized one.
	if strings.Contains(got, "Thought Scaffold") {
		t.Error("specialized prompt was swapped to lite orchestrator directive — must be preserved")
	}
}

// TestBuildSpecializedSystemPromptWithLite_ScopeIsolation verifies the scope
// guarantee: subagent-profile specialized runs (which use
// buildSpecializedSystemPrompt, NOT the *WithLite entry point) are byte-identical
// whether or not Lite is active. Their profile body stays authoritative and no
// scaffold/few-shot block is appended — the goal-only opt-in never reaches them.
func TestBuildSpecializedSystemPromptWithLite_ScopeIsolation(t *testing.T) {
	const body = "# Code Reviewer\n\nPROFILE-BODY-MARKER-Z9: review the diff."
	meta := llmModelMetaForTests()

	withoutLite := buildSpecializedSystemPrompt(
		tools.WithWorkspacePath(context.Background(), "/ws"), "review", meta, body)
	withLite := buildSpecializedSystemPrompt(
		tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws"), "review", meta, body)

	if withLite != withoutLite {
		t.Error("subagent-profile specialized run changed under Lite — scope isolation violated")
	}
	if !strings.Contains(withLite, "PROFILE-BODY-MARKER-Z9") {
		t.Error("profile body dropped under Lite")
	}
	if strings.Contains(withLite, "Thought Scaffold") {
		t.Error("scaffold block leaked into a subagent-profile run under Lite")
	}
	if strings.Contains(withLite, "Worked Examples — Correct ReAct Cycles") {
		t.Error("few-shot block leaked into a subagent-profile run under Lite")
	}
}

// TestBuildSpecializedSystemPromptWithLite_SwapsDirectiveAndAppendsSubToggles
// verifies that an opted-in specialized run (goal derivation/verification block)
// swaps its verbose directive for the Lite one and appends BOTH the reasoning
// scaffold and the few-shot block when the sub-toggles are on.
func TestBuildSpecializedSystemPromptWithLite_SwapsDirectiveAndAppendsSubToggles(t *testing.T) {
	const verboseDirective = "VERBOSE-SPECIALIZED-DIRECTIVE-MARKER-A1"
	const liteDirective = "LITE-SPECIALIZED-DIRECTIVE-MARKER-B2"

	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	got := buildSpecializedSystemPromptWithLite(ctx, "derive", llmModelMetaForTests(), verboseDirective, liteDirective)

	if !strings.Contains(got, liteDirective) {
		t.Error("lite specialized directive not substituted under Lite")
	}
	if strings.Contains(got, verboseDirective) {
		t.Error("verbose specialized directive leaked under Lite")
	}
	if !strings.Contains(got, "Thought Scaffold") {
		t.Error("ReasoningScaffold block missing under full Lite profile")
	}
	if !strings.Contains(got, "Worked Examples — Correct ReAct Cycles") {
		t.Error("FewShot block missing under full Lite profile")
	}
	// The shared project-context prefix is still injected.
	if !strings.Contains(got, "/ws") {
		t.Error("shared project context dropped from the opted-in specialized run")
	}
}

// TestBuildSpecializedSystemPromptWithLite_SubTogglesIndependent proves the
// scaffold/few-shot sub-toggles are honored independently for an opted-in
// specialized run, and that neither can be present while the other is off.
func TestBuildSpecializedSystemPromptWithLite_SubTogglesIndependent(t *testing.T) {
	const verboseDirective = "VERBOSE-SPECIALIZED-DIRECTIVE-MARKER-A1"
	const liteDirective = "LITE-SPECIALIZED-DIRECTIVE-MARKER-B2"
	meta := llmModelMetaForTests()

	cases := []struct {
		name     string
		profile  modelProfilesPromptProfile
		wantScaf bool
		wantFew  bool
	}{
		{"both off", modelProfilesPromptProfile{Lite: true}, false, false},
		{"scaffold only", modelProfilesPromptProfile{Lite: true, ReasoningScaffold: true}, true, false},
		{"few-shot only", modelProfilesPromptProfile{Lite: true, FewShot: true}, false, true},
		{"both on", modelProfilesPromptProfile{Lite: true, ReasoningScaffold: true, FewShot: true}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tools.WithWorkspacePath(withModelProfilesPromptProfile(context.Background(), tc.profile), "/ws")
			got := buildSpecializedSystemPromptWithLite(ctx, "derive", meta, verboseDirective, liteDirective)

			// The lite directive is always swapped in while Lite is on.
			if !strings.Contains(got, liteDirective) {
				t.Error("lite specialized directive not substituted")
			}
			if gotScaf := strings.Contains(got, "Thought Scaffold"); gotScaf != tc.wantScaf {
				t.Errorf("scaffold presence = %v, want %v", gotScaf, tc.wantScaf)
			}
			if gotFew := strings.Contains(got, "Worked Examples — Correct ReAct Cycles"); gotFew != tc.wantFew {
				t.Errorf("few-shot presence = %v, want %v", gotFew, tc.wantFew)
			}
		})
	}
}

// TestBuildSpecializedSystemPromptWithLite_RequiresLite proves the Lite
// directive is NOT swapped in when Lite is off, even if the scaffold/few-shot
// sub-toggles are on — those are tailored to the Lite directive.
func TestBuildSpecializedSystemPromptWithLite_RequiresLite(t *testing.T) {
	const verboseDirective = "VERBOSE-SPECIALIZED-DIRECTIVE-MARKER-A1"
	const liteDirective = "LITE-SPECIALIZED-DIRECTIVE-MARKER-B2"

	ctx := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{Lite: false, FewShot: true, ReasoningScaffold: true}),
		"/ws",
	)
	got := buildSpecializedSystemPromptWithLite(ctx, "derive", llmModelMetaForTests(), verboseDirective, liteDirective)

	if !strings.Contains(got, verboseDirective) {
		t.Error("verbose directive dropped while Lite is off")
	}
	if strings.Contains(got, liteDirective) {
		t.Error("lite directive swapped in while Lite is off")
	}
	if strings.Contains(got, "Thought Scaffold") || strings.Contains(got, "Worked Examples — Correct ReAct Cycles") {
		t.Error("scaffold/few-shot appended while Lite is off")
	}
}

// TestBuildSpecializedSystemPromptWithLite_OffByteIdentical is the no-regression
// guard for the goal path: with Lite off (or absent), the opted-in builder
// produces byte-identical output to the plain specialized builder for the same
// directive. This proves the Lite machinery adds zero bytes when inactive.
func TestBuildSpecializedSystemPromptWithLite_OffByteIdentical(t *testing.T) {
	const verboseDirective = "VERBOSE-SPECIALIZED-DIRECTIVE-MARKER-A1"
	const liteDirective = "LITE-SPECIALIZED-DIRECTIVE-MARKER-B2"
	meta := llmModelMetaForTests()

	// Lite absent entirely.
	plainCtx := tools.WithWorkspacePath(context.Background(), "/ws")
	viaOptIn := buildSpecializedSystemPromptWithLite(plainCtx, "derive", meta, verboseDirective, liteDirective)
	viaPlain := buildSpecializedSystemPrompt(plainCtx, "derive", meta, verboseDirective)
	if viaOptIn != viaPlain {
		t.Error("opted-in builder diverges from plain builder when Lite is absent")
	}

	// Profile present but Lite off.
	liteOffCtx := tools.WithWorkspacePath(
		withModelProfilesPromptProfile(context.Background(), modelProfilesPromptProfile{Lite: false, FewShot: true, ReasoningScaffold: true}),
		"/ws",
	)
	viaOptInLiteOff := buildSpecializedSystemPromptWithLite(liteOffCtx, "derive", meta, verboseDirective, liteDirective)
	viaPlainLiteOff := buildSpecializedSystemPrompt(liteOffCtx, "derive", meta, verboseDirective)
	if viaOptInLiteOff != viaPlainLiteOff {
		t.Error("opted-in builder diverges from plain builder when Lite is off")
	}
}

// TestBuildSpecializedSystemPromptWithLite_RealGoalDirectives exercises the
// actual wiring the goal agents use: with Lite on, the derivation and
// verification specialized runs receive the Lite directive (not the verbose
// one) plus the scaffold/few-shot blocks. It mirrors the exact construction at
// the deriveGoal / defaultGoalVerifier call sites.
func TestBuildSpecializedSystemPromptWithLite_RealGoalDirectives(t *testing.T) {
	ctx := tools.WithWorkspacePath(WithModelProfilesLite(context.Background()), "/ws")
	meta := llmModelMetaForTests()

	// Derivation: verbose GoalDerivation swapped for GoalDerivationLite.
	deriv := buildSpecializedSystemPromptWithLite(ctx, "derive", meta,
		prompts.GoalDerivation, prompts.GoalDerivationLite)
	if !strings.Contains(deriv, "## Steps") {
		t.Error("derivation did not receive the lite directive (missing its '## Steps' section)")
	}
	if strings.Contains(deriv, "## Your Mission") {
		t.Error("verbose GoalDerivation leaked into the derivation prompt under Lite")
	}
	if !strings.Contains(deriv, "Thought Scaffold") || !strings.Contains(deriv, "Worked Examples — Correct ReAct Cycles") {
		t.Error("derivation prompt missing scaffold/few-shot under full Lite profile")
	}

	// Verification: verbose directive swapped for the lite one, placeholders resolved.
	const cond, verify, evidence, rejects = "COND-XYZ", "go test ./...", "EVIDENCE-QQQ", "JOURNAL-RRR"
	in := prompts.GoalVerificationInputs{
		Condition:        cond,
		VerifyClause:     verify,
		ReportedEvidence: evidence,
		PriorRejections:  rejects,
	}
	directive := prompts.GoalVerificationSubstitute(prompts.GoalVerification, in)
	liteDirective := prompts.GoalVerificationLiteDirectiveByMode("executable", goal.VerificationPassFull, in)
	ver := buildSpecializedSystemPromptWithLite(ctx, "verify", meta, directive, liteDirective)

	if !strings.Contains(ver, liteDirective) {
		t.Error("verifier did not receive the lite directive under Lite")
	}
	if !strings.Contains(ver, cond) || !strings.Contains(ver, verify) || !strings.Contains(ver, evidence) || !strings.Contains(ver, rejects) {
		t.Error("verifier lite directive placeholders were not resolved")
	}
	if strings.Contains(ver, "{goal_condition}") || strings.Contains(ver, "{shell_tool}") || strings.Contains(ver, "{prior_rejections}") {
		t.Error("verifier prompt carries an unresolved placeholder")
	}
}

// TestBuildSystemPrompt_RequestedMCPServers: a user MCP-server mention adds a
// SOFT "Requested MCP Servers" preference section (no MUST-delegate force —
// unlike Requested Subagents); no mention → no section.
func TestBuildSystemPrompt_RequestedMCPServers(t *testing.T) {
	ctx := WithUserMCPServers(context.Background(), []string{"github"})
	result := buildSystemPrompt(ctx, "deploy the service", llmModelMetaForTests())
	if !strings.Contains(result, "## Requested MCP Servers") {
		t.Fatal("prompt should contain Requested MCP Servers section when a server is mentioned")
	}
	if !strings.Contains(result, "- github") {
		t.Fatal("section should list the mentioned server")
	}
	if !strings.Contains(result, "preference, not an obligation") {
		t.Fatal("section wording must stay soft (preference, not obligation)")
	}

	plain := buildSystemPrompt(context.Background(), "deploy the service", llmModelMetaForTests())
	if strings.Contains(plain, "Requested MCP Servers") {
		t.Fatal("no mention must produce no Requested MCP Servers section")
	}
}

// TestBuildVerifierSystemPrompt_OmitsWorkerDirectives pins the judge-role
// composition: for the OpenAI-family overlays (worker execution directives
// only — "NEVER end your turn without concrete progress", "exhaustive
// research before any code modification") the verifier's system prompt carries
// none of them while keeping its own directive and the shared Epistemic
// Discipline — in a pass whose whole shape is delegate → declare → finish the
// worker directives read as an instruction never to finish. The plain
// specialized prompt (goal derivation) still carries the overlay, so the
// worker's contract is untouched.
func TestBuildVerifierSystemPrompt_OmitsWorkerDirectives(t *testing.T) {
	for _, family := range []string{"openai_flagship", "openai_codex"} {
		meta := llm.ModelMetadata{Family: family}
		verifier := buildVerifierSystemPrompt(context.Background(), "verify", meta, "THE VERIFIER DIRECTIVE", "")
		for _, want := range []string{"THE VERIFIER DIRECTIVE", "Epistemic Discipline"} {
			if !strings.Contains(verifier, want) {
				t.Errorf("verifier prompt (%s) lost %q:\n%s", family, want, verifier)
			}
		}
		for _, unwanted := range []string{"end your turn", "exhaustive research", "thorough research", "research checklist", "frontend design guidance"} {
			if strings.Contains(strings.ToLower(verifier), unwanted) {
				t.Errorf("verifier prompt (%s) carries the worker directive %q", family, unwanted)
			}
		}
		worker := buildSpecializedSystemPromptWithLite(context.Background(), "derive", meta, "THE DERIVATION DIRECTIVE", "")
		if !strings.Contains(strings.ToLower(worker), "end your turn") {
			t.Errorf("the plain specialized prompt (%s) no longer carries the family overlay this test is built around", family)
		}
	}
}

// TestBuildVerifierSystemPrompt_KeepsJudgeNeutralOverlays pins the other
// half: a judge-neutral family's overlay (reasoning/format discipline plus
// "when finished, call the finish tool") still reaches the verifier verbatim,
// so a small-model judge keeps its tool-call format guidance.
func TestBuildVerifierSystemPrompt_KeepsJudgeNeutralOverlays(t *testing.T) {
	for _, family := range []string{"qwen", "kimi", "glm", "mistral", "anthropic"} {
		verifier := buildVerifierSystemPrompt(context.Background(), "verify", llm.ModelMetadata{Family: family}, "THE VERIFIER DIRECTIVE", "")
		overlay := prompts.FamilyPrompt("orchestrator", family)
		if overlay == "" {
			t.Fatalf("FamilyPrompt(%q) is empty — the fixture family has no overlay to pin", family)
		}
		if !strings.Contains(verifier, overlay) {
			t.Errorf("verifier prompt (%s) lost its judge-neutral family overlay", family)
		}
		if !strings.Contains(verifier, "THE VERIFIER DIRECTIVE") {
			t.Errorf("verifier prompt (%s) lost its core directive", family)
		}
	}
}

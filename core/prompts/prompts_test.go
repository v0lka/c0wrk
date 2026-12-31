package prompts

import (
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/goal"
)

func TestEmbeddedPrompts_NonEmpty(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{"OrchestratorSystem", OrchestratorSystem},
		{"OrchestratorSystemLite", OrchestratorSystemLite},
		{"OrchestratorLiteScaffold", OrchestratorLiteScaffold},
		{"OrchestratorLiteFewShot", OrchestratorLiteFewShot},
		{"OrchestratorPlanContext", OrchestratorPlanContext},
		{"GoalMode", GoalMode},
		{"GoalDerivation", GoalDerivation},
		{"GoalDerivationLite", GoalDerivationLite},
		{"GoalVerification", GoalVerification},
		{"GoalVerificationLite", GoalVerificationLite},
		{"GoalVerificationDelta", GoalVerificationDelta},
		{"GoalVerificationDeltaLite", GoalVerificationDeltaLite},
		{"GoalReDerivation", GoalReDerivation},
		{"GoalReDerivationLite", GoalReDerivationLite},
		{"GoalReDerivationDelta", GoalReDerivationDelta},
		{"GoalReDerivationDeltaLite", GoalReDerivationDeltaLite},
		{"GoalSuggest", GoalSuggest},
		{"PromptSuggestContinuation", PromptSuggestContinuation},
		{"PromptSuggestNewSession", PromptSuggestNewSession},
		{"AnswerPresent", AnswerPresent},
		{"ReflectorSystem", ReflectorSystem},
		{"RouterSystem", RouterSystem},
		{"VerificationMandate", VerificationMandate},
		{"InjectionDefense", InjectionDefense},
		{"E2SSystem", E2SSystem},
		{"E2SSystemLite", E2SSystemLite},
		{"CodeReviewMode", CodeReviewMode},
		{"CompactionSummarize", CompactionSummarize},
		// Prompt optimizer prompts
		{"PromptOptimizeExtract", PromptOptimizeExtract},
		{"PromptOptimizeRewrite", PromptOptimizeRewrite},
		{"CommitMessage", CommitMessage},
		// Family-specific orchestrator prompts
		{"OrchestratorDefault", OrchestratorDefault},
		{"OrchestratorAnthropic", OrchestratorAnthropic},
		{"OrchestratorOpenAIFlagship", OrchestratorOpenAIFlagship},
		{"OrchestratorOpenAIStandard", OrchestratorOpenAIStandard},
		{"OrchestratorGoogle", OrchestratorGoogle},
		{"OrchestratorQwen", OrchestratorQwen},
		{"OrchestratorGLM", OrchestratorGLM},
		{"OrchestratorDeepSeek", OrchestratorDeepSeek},
		{"OrchestratorMistral", OrchestratorMistral},
		{"OrchestratorKimi", OrchestratorKimi},
		{"OrchestratorOpenAICodex", OrchestratorOpenAICodex},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.value == "" {
				t.Errorf("%s is empty, expected embedded content", tt.name)
			}
			trimmed := strings.TrimSpace(tt.value)
			if trimmed == "" {
				t.Errorf("%s is blank (whitespace only)", tt.name)
			}
		})
	}
}

func TestEmbeddedPrompts_ContainExpectedKeywords(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		keywords []string
	}{
		{"OrchestratorSystem", OrchestratorSystem, []string{"task"}},
		{"OrchestratorSystemLite", OrchestratorSystemLite, []string{"react", "finish"}},
		{"OrchestratorLiteScaffold", OrchestratorLiteScaffold, []string{"scaffold", "step"}},
		{"OrchestratorLiteFewShot", OrchestratorLiteFewShot, []string{"action", "finish"}},
		{"ReflectorSystem", ReflectorSystem, []string{"reflect"}},
		{"RouterSystem", RouterSystem, []string{"classif"}},
		{"PromptOptimizeExtract", PromptOptimizeExtract, []string{"translate", "keyword", "json"}},
		{"PromptOptimizeRewrite", PromptOptimizeRewrite, []string{"optim", "prompt"}},
		{"GoalDerivation", GoalDerivation, []string{"verification_mode", "executable", "re_derivation", "verification_mode_bias"}},
		{"GoalDerivationLite", GoalDerivationLite, []string{"verification_mode", "executable", "re_derivation", "verification_mode_bias"}},
		{"GoalSuggest", GoalSuggest, []string{"verification_shape", "executable", "re_derivation"}},
		{"AnswerPresent", AnswerPresent, []string{"category", "language", "html", "prose", "fragment", "data", "secondary", "diagram", "primary"}},
		// GoalMode pins the remediation contract (the section exists and
		// names the remediation iteration's task-message swap) and the
		// no-self-verification mandate holding in EVERY verification mode,
		// plus the early-finish encouragement for remediation iterations.
		{"GoalMode", GoalMode, []string{"remediation", "own verifier", "every verification mode", "as soon as the findings are addressed", "exit code", "surgical"}},
		{"E2SSystem", E2SSystem, []string{"e2s_step", "state_patch", "finish", "scratchpad"}},
		{"E2SSystemLite", E2SSystemLite, []string{"e2s_step", "state_patch", "finish", "scratchpad"}},
		{"GoalVerification", GoalVerification, []string{"verify clause", "work product", "finish"}},
		{"GoalVerificationLite", GoalVerificationLite, []string{"verify clause", "finish"}},
		{"GoalVerificationDelta", GoalVerificationDelta, []string{"delta", "unresolved", "finish"}},
		{"GoalVerificationDeltaLite", GoalVerificationDeltaLite, []string{"delta", "unresolved", "finish"}},
		{"GoalReDerivation", GoalReDerivation, []string{"re-derivation", "delegate", "finish"}},
		{"GoalReDerivationLite", GoalReDerivationLite, []string{"re-derivation", "delegate", "finish"}},
		{"GoalReDerivationDelta", GoalReDerivationDelta, []string{"delta", "delegate", "finish"}},
		{"GoalReDerivationDeltaLite", GoalReDerivationDeltaLite, []string{"delta", "delegate", "finish"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lower := strings.ToLower(tt.value)
			for _, kw := range tt.keywords {
				if !strings.Contains(lower, kw) {
					t.Errorf("%s does not contain expected keyword %q", tt.name, kw)
				}
			}
		})
	}
}

func TestEmbeddedPrompts_AreDistinct(t *testing.T) {
	prompts := map[string]string{
		// Core prompts
		"OrchestratorSystem": OrchestratorSystem,
		"ReflectorSystem":    ReflectorSystem,
		"RouterSystem":       RouterSystem,
		// Family-specific orchestrator prompts (all must be distinct)
		"OrchestratorDefault":        OrchestratorDefault,
		"OrchestratorAnthropic":      OrchestratorAnthropic,
		"OrchestratorOpenAIFlagship": OrchestratorOpenAIFlagship,
		"OrchestratorOpenAIStandard": OrchestratorOpenAIStandard,
		"OrchestratorGoogle":         OrchestratorGoogle,
		"OrchestratorDeepSeek":       OrchestratorDeepSeek,
		"OrchestratorMistral":        OrchestratorMistral,
		"OrchestratorKimi":           OrchestratorKimi,
		"OrchestratorQwen":           OrchestratorQwen,
		"OrchestratorGLM":            OrchestratorGLM,
		"OrchestratorOpenAICodex":    OrchestratorOpenAICodex,
	}

	seen := make(map[string]string) // content -> name
	for name, content := range prompts {
		if prev, exists := seen[content]; exists {
			t.Errorf("%s and %s have identical content", name, prev)
		}
		seen[content] = name
	}
}

func TestFamilyPrompt_Orchestrator(t *testing.T) {
	families := []string{"anthropic", "openai_flagship", "openai_standard", "google", "deepseek", "mistral", "kimi", "qwen", "glm", "openai_codex", "default"}
	for _, fam := range families {
		t.Run(fam, func(t *testing.T) {
			result := FamilyPrompt("orchestrator", fam)
			if result == "" {
				t.Errorf("FamilyPrompt(orchestrator, %s) returned empty", fam)
			}
		})
	}
}

func TestFamilyPrompt_UnknownFamily_FallsBackToDefault(t *testing.T) {
	result := FamilyPrompt("orchestrator", "unknown_family")
	if result != OrchestratorDefault {
		t.Error("expected fallback to OrchestratorDefault for unknown family")
	}
}

func TestFamilyPrompt_AuxiliaryAgent_ReturnsEmpty(t *testing.T) {
	if result := FamilyPrompt("router", "anthropic"); result != "" {
		t.Error("expected empty for auxiliary agent router")
	}
	if result := FamilyPrompt("reflector", "anthropic"); result != "" {
		t.Error("expected empty for auxiliary agent reflector")
	}
	if result := FamilyPrompt("unknown", "anthropic"); result != "" {
		t.Error("expected empty for unknown agent")
	}
}

// TestGoalVerificationDirectiveByMode covers the (mode × pass) → directive
// selection and the shared placeholder resolution for all four verbose
// directives.
func TestGoalVerificationDirectiveByMode(t *testing.T) {
	const (
		cond     = "CONDITION-X7"
		verify   = "VERIFY-Y7"
		evidence = "EVIDENCE-Z7"
		rejects  = "JOURNAL-J7"
		findings = "FINDINGS-K7"
		scope    = "SCOPE-M7"
	)
	in := GoalVerificationInputs{
		Condition:          cond,
		VerifyClause:       verify,
		ReportedEvidence:   evidence,
		PriorRejections:    rejects,
		UnresolvedFindings: findings,
		ChangeScope:        scope,
	}

	// (executable | empty) × full → the executable full directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationDirectiveByMode(mode, goal.VerificationPassFull, in)
		if !strings.Contains(out, "Re-run the verify clause") {
			t.Errorf("mode %q (full): expected the executable full directive signature, got: %s", mode, out)
		}
		if strings.Contains(out, "Delta Pass") {
			t.Errorf("mode %q (full): the executable full directive must not carry the delta signature", mode)
		}
		assertSubstituted(t, "executable full", out, in)
	}

	// (executable | empty) × delta → the executable delta directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationDirectiveByMode(mode, goal.VerificationPassDelta, in)
		if !strings.Contains(out, "Delta Pass") {
			t.Errorf("mode %q (delta): expected the delta directive signature, got: %s", mode, out)
		}
		if strings.Contains(out, "Re-run the verify clause") {
			t.Errorf("mode %q (delta): the delta directive must not carry the full-executable signature", mode)
		}
		if !strings.Contains(out, findings) || !strings.Contains(out, scope) {
			t.Errorf("mode %q (delta): delta sections (findings/scope) not substituted, got: %s", mode, out)
		}
		assertSubstituted(t, "executable delta", out, in)
	}

	// re_derivation × full → the full re-derivation directive.
	out := GoalVerificationDirectiveByMode("re_derivation", goal.VerificationPassFull, in)
	if !strings.Contains(out, "Re-derivation Mode") {
		t.Errorf("re_derivation (full): expected the re-derivation directive signature, got: %s", out)
	}
	if strings.Contains(out, "Delta Pass") {
		t.Errorf("re_derivation (full): the full re-derivation directive must not carry the delta signature")
	}
	assertSubstituted(t, "re_derivation full", out, in)

	// re_derivation × delta → the scoped re-check re-derivation directive.
	out = GoalVerificationDirectiveByMode("re_derivation", goal.VerificationPassDelta, in)
	if !strings.Contains(out, "Re-derivation Mode") || !strings.Contains(out, "Delta Pass") {
		t.Errorf("re_derivation (delta): expected the delta re-derivation signature, got: %s", out)
	}
	if !strings.Contains(out, "SCOPED, read-only re-check") {
		t.Errorf("re_derivation (delta): expected the scoped-re-check delegation signature, got: %s", out)
	}
	if !strings.Contains(out, findings) || !strings.Contains(out, scope) {
		t.Errorf("re_derivation (delta): delta sections (findings/scope) not substituted, got: %s", out)
	}
	assertSubstituted(t, "re_derivation delta", out, in)
}

// assertSubstituted fails when a rendered directive still carries any raw
// placeholder marker or is missing one of the substituted values.
func assertSubstituted(t *testing.T, name, out string, in GoalVerificationInputs) {
	t.Helper()
	for _, ph := range []string{
		"{goal_condition}", "{goal_verify_clause}", "{reported_evidence}", "{prior_rejections}",
		"{unresolved_findings}", "{change_scope}", "{shell_tool}",
	} {
		if strings.Contains(out, ph) {
			t.Errorf("%s: unresolved placeholder %s remains, got: %s", name, ph, out)
		}
	}
	for _, v := range []string{in.Condition, in.VerifyClause, in.ReportedEvidence, in.PriorRejections, in.UnresolvedFindings, in.ChangeScope} {
		if v == "" {
			continue
		}
		if !strings.Contains(out, v) {
			t.Errorf("%s: substituted value %q missing from the directive, got: %s", name, v, out)
		}
	}
}

// TestGoalVerificationLiteDirectiveByMode covers the Lite counterpart of the
// (mode × pass) → directive selection: the shared placeholder resolution, the
// mapping, and the key property that the Lite variant differs from the verbose
// one.
func TestGoalVerificationLiteDirectiveByMode(t *testing.T) {
	const (
		cond     = "CONDITION-X7"
		verify   = "VERIFY-Y7"
		evidence = "EVIDENCE-Z7"
		rejects  = "JOURNAL-J7"
		findings = "FINDINGS-K7"
		scope    = "SCOPE-M7"
	)
	in := GoalVerificationInputs{
		Condition:          cond,
		VerifyClause:       verify,
		ReportedEvidence:   evidence,
		PriorRejections:    rejects,
		UnresolvedFindings: findings,
		ChangeScope:        scope,
	}

	// (executable | empty) × full → the lite executable full directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationLiteDirectiveByMode(mode, goal.VerificationPassFull, in)
		if !strings.Contains(out, "Goal Verification Agent") {
			t.Errorf("mode %q (full): expected the lite executable directive signature, got: %s", mode, out)
		}
		if strings.Contains(out, "Delta Pass") {
			t.Errorf("mode %q (full): the lite executable full directive must not carry the delta signature", mode)
		}
		if out != GoalVerificationSubstitute(GoalVerificationLite, in) {
			t.Errorf("mode %q (full): lite directive not selected/resolved as expected", mode)
		}
		assertSubstituted(t, "lite executable full", out, in)
	}

	// (executable | empty) × delta → the lite executable delta directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationLiteDirectiveByMode(mode, goal.VerificationPassDelta, in)
		if !strings.Contains(out, "Delta Pass") {
			t.Errorf("mode %q (delta): expected the lite delta directive signature, got: %s", mode, out)
		}
		if out != GoalVerificationSubstitute(GoalVerificationDeltaLite, in) {
			t.Errorf("mode %q (delta): lite delta directive not selected/resolved as expected", mode)
		}
		assertSubstituted(t, "lite executable delta", out, in)
	}

	// re_derivation × full → the lite re-derivation full directive.
	out := GoalVerificationLiteDirectiveByMode("re_derivation", goal.VerificationPassFull, in)
	if !strings.Contains(out, "Re-derivation Mode") {
		t.Errorf("re_derivation (full): expected the lite re-derivation directive signature, got: %s", out)
	}
	if strings.Contains(out, "Delta Pass") {
		t.Errorf("re_derivation (full): the lite full re-derivation directive must not carry the delta signature")
	}
	if out != GoalVerificationSubstitute(GoalReDerivationLite, in) {
		t.Errorf("re_derivation (full): lite directive not selected/resolved as expected")
	}
	assertSubstituted(t, "lite re_derivation full", out, in)

	// re_derivation × delta → the lite scoped re-check re-derivation directive.
	out = GoalVerificationLiteDirectiveByMode("re_derivation", goal.VerificationPassDelta, in)
	if !strings.Contains(out, "Re-derivation Mode") || !strings.Contains(out, "Delta Pass") {
		t.Errorf("re_derivation (delta): expected the lite delta re-derivation signature, got: %s", out)
	}
	if out != GoalVerificationSubstitute(GoalReDerivationDeltaLite, in) {
		t.Errorf("re_derivation (delta): lite delta directive not selected/resolved as expected")
	}
	assertSubstituted(t, "lite re_derivation delta", out, in)

	// The Lite directive must differ from the verbose one (both passes).
	if GoalVerificationLiteDirectiveByMode("executable", goal.VerificationPassFull, in) ==
		GoalVerificationDirectiveByMode("executable", goal.VerificationPassFull, in) {
		t.Error("lite executable full directive is identical to the verbose one")
	}
	if GoalVerificationLiteDirectiveByMode("executable", goal.VerificationPassDelta, in) ==
		GoalVerificationDirectiveByMode("executable", goal.VerificationPassDelta, in) {
		t.Error("lite executable delta directive is identical to the verbose one")
	}
}

// TestGoalVerificationDirective_FullReportAndJournal is the substitution test
// for the verifier's seeding contract: the rendered directive contains the
// executor's FULL final report (the claimed verdict's reason — not a summary
// preamble) and the journal of past rejections (attempt, reason, evidence
// refs), in both the verbose and Lite variants, on a full pass.
func TestGoalVerificationDirective_FullReportAndJournal(t *testing.T) {
	const (
		cond       = "the flaky test is fixed"
		verify     = "go test ./core/... passes"
		fullReport = "FINAL REPORT: I fixed the flake by moving the fixture setup out of the shared path. `go test ./core/...` exits 0 across three consecutive runs."
	)
	journal := "- Attempt 1 rejected: the test still flakes under -count=3\n  - command go test -count=3 — 1 failure on run 2\n- Attempt 2 rejected: fixture still shared\n  - file core/testhelpers_test.go — setup runs twice"
	in := GoalVerificationInputs{
		Condition:        cond,
		VerifyClause:     verify,
		ReportedEvidence: fullReport,
		PriorRejections:  journal,
	}

	for _, tc := range []struct {
		name string
		out  string
	}{
		{"verbose executable", GoalVerificationDirectiveByMode("executable", goal.VerificationPassFull, in)},
		{"lite executable", GoalVerificationLiteDirectiveByMode("executable", goal.VerificationPassFull, in)},
		{"verbose re_derivation", GoalVerificationDirectiveByMode("re_derivation", goal.VerificationPassFull, in)},
		{"lite re_derivation", GoalVerificationLiteDirectiveByMode("re_derivation", goal.VerificationPassFull, in)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.out, fullReport) {
				t.Errorf("directive missing the FULL final report: %s", tc.out)
			}
			if !strings.Contains(tc.out, "Attempt 1 rejected: the test still flakes under -count=3") ||
				!strings.Contains(tc.out, "Attempt 2 rejected: fixture still shared") {
				t.Errorf("directive missing the prior-rejections journal: %s", tc.out)
			}
			if !strings.Contains(tc.out, "go test -count=3") {
				t.Errorf("directive missing the journal's evidence reference: %s", tc.out)
			}
			if strings.Contains(tc.out, "{prior_rejections}") || strings.Contains(tc.out, "{reported_evidence}") {
				t.Errorf("directive carries an unresolved placeholder: %s", tc.out)
			}
		})
	}
}

// TestGoalVerificationDirective_DeltaSections is the substitution test for the
// delta pass's seeding contract: the rendered directive carries the
// unresolved-findings checklist and the change scope (and resolves every
// placeholder), in all four delta variants.
func TestGoalVerificationDirective_DeltaSections(t *testing.T) {
	const (
		cond     = "the flaky test is fixed"
		verify   = "go test ./core/... passes"
		evidence = "FINAL REPORT: I fixed the flake by moving the fixture setup out of the shared path."
		rejects  = "- Attempt 1 rejected: the test still flakes under -count=3"
		findings = "- F1 — core/goal/types.go: the findings field is missing (expected: GoalRejection carries Findings)\n- F2 — go test -count=3: still 1 failure on run 2"
		scope    = "Touched paths (git-observed changes ∪ traced mutation calls):\n- /ws/core/goal/types.go\n- /ws/core/goal/types_test.go"
	)
	in := GoalVerificationInputs{
		Condition:          cond,
		VerifyClause:       verify,
		ReportedEvidence:   evidence,
		PriorRejections:    rejects,
		UnresolvedFindings: findings,
		ChangeScope:        scope,
	}

	for _, tc := range []struct {
		name string
		out  string
	}{
		{"verbose executable delta", GoalVerificationDirectiveByMode("executable", goal.VerificationPassDelta, in)},
		{"lite executable delta", GoalVerificationLiteDirectiveByMode("executable", goal.VerificationPassDelta, in)},
		{"verbose re_derivation delta", GoalVerificationDirectiveByMode("re_derivation", goal.VerificationPassDelta, in)},
		{"lite re_derivation delta", GoalVerificationLiteDirectiveByMode("re_derivation", goal.VerificationPassDelta, in)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.out, "Delta Pass") {
				t.Errorf("directive missing the delta-pass signature: %s", tc.out)
			}
			if !strings.Contains(tc.out, "F1 — core/goal/types.go") || !strings.Contains(tc.out, "F2 — go test -count=3") {
				t.Errorf("directive missing the unresolved-findings checklist: %s", tc.out)
			}
			if !strings.Contains(tc.out, "/ws/core/goal/types.go") || !strings.Contains(tc.out, "/ws/core/goal/types_test.go") {
				t.Errorf("directive missing the change-scope paths: %s", tc.out)
			}
			// The delta contract: confirm only with every finding closed; a
			// reject carries the updated findings.
			if !strings.Contains(tc.out, "must be closed") {
				t.Errorf("directive missing the every-finding-closed confirm rule: %s", tc.out)
			}
			assertSubstituted(t, tc.name, tc.out, in)
		})
	}
}

// TestGoalVerificationSubstitute_LeavesUnknownTextIntact verifies the
// substitution is a pure template fill — text outside the known placeholders
// is preserved verbatim.
func TestGoalVerificationSubstitute_LeavesUnknownTextIntact(t *testing.T) {
	in := "preamble {goal_condition} middle {goal_verify_clause} tail {reported_evidence} journal {prior_rejections} findings {unresolved_findings} scope {change_scope} done"
	sub := GoalVerificationInputs{
		Condition:          "C",
		VerifyClause:       "V",
		ReportedEvidence:   "E",
		PriorRejections:    "J",
		UnresolvedFindings: "F",
		ChangeScope:        "S",
	}
	out := GoalVerificationSubstitute(in, sub)
	if out != "preamble C middle V tail E journal J findings F scope S done" {
		t.Errorf("unexpected substitution result: %s", out)
	}
}

// TestGoalVerificationDirectives_EndThePass pins the end-of-pass contract in
// every (mode × pass × Lite) directive: the pass's only exit is
// declare_verification → finish, so each directive tells the verifier to call
// finish right after declaring and states that a reject is a complete verdict
// (never a prompt to try again). The re_derivation directives additionally
// pin the single-launch rule — a further delegate only for a run that failed
// to execute, and a disagreement between runs is itself a reject — because
// the production failure shape was a verifier launching "one more independent
// run" after an already-recorded reject.
func TestGoalVerificationDirectives_EndThePass(t *testing.T) {
	all := map[string]string{
		"GoalVerification":          GoalVerification,
		"GoalVerificationLite":      GoalVerificationLite,
		"GoalVerificationDelta":     GoalVerificationDelta,
		"GoalVerificationDeltaLite": GoalVerificationDeltaLite,
		"GoalReDerivation":          GoalReDerivation,
		"GoalReDerivationLite":      GoalReDerivationLite,
		"GoalReDerivationDelta":     GoalReDerivationDelta,
		"GoalReDerivationDeltaLite": GoalReDerivationDeltaLite,
	}
	for name, directive := range all {
		if !strings.Contains(directive, "call `finish` immediately") {
			t.Errorf("%s does not contain the end-of-pass contract %q", name, "call `finish` immediately")
		}
		// The verbose directives say "complete verdict", the Lite ones "reject
		// is final" — the same contract (a reject is never a prompt to try
		// again) at two lengths.
		if !strings.Contains(directive, "complete verdict") && !strings.Contains(directive, "reject is final") {
			t.Errorf("%s does not state that a reject is a complete/final verdict", name)
		}
	}
	reDerivation := map[string]string{
		"GoalReDerivation":          GoalReDerivation,
		"GoalReDerivationLite":      GoalReDerivationLite,
		"GoalReDerivationDelta":     GoalReDerivationDelta,
		"GoalReDerivationDeltaLite": GoalReDerivationDeltaLite,
	}
	for name, directive := range reDerivation {
		lower := strings.ToLower(directive)
		for _, want := range []string{"once", "disagreement", "refused"} {
			if !strings.Contains(lower, want) {
				t.Errorf("%s does not contain the single-launch rule %q (ONCE / disagreement is a reject / further delegations refused)", name, want)
			}
		}
	}
}

// TestJudgeFamilyPrompt_OmitsWorkerDirectives pins the judge variant of the
// family overlay: the worker-only families (the OpenAI-family overlays —
// "never end your turn without concrete progress", "exhaustive research")
// yield an empty overlay; every other family keeps its regular overlay (the
// format discipline and the "call finish" nudge a small-model judge needs);
// an unknown family falls back like FamilyPrompt. The content check runs over
// EVERY family so a worker directive added to a retained overlay fails here.
func TestJudgeFamilyPrompt_OmitsWorkerDirectives(t *testing.T) {
	families := []string{"", "anthropic", "openai_flagship", "openai_standard", "google", "deepseek", "mistral", "kimi", "qwen", "glm", "openai_codex"}
	workerDirectives := []string{"end your turn", "exhaustive research", "thorough research", "research checklist"}
	for _, family := range families {
		judge := JudgeFamilyPrompt(family)
		lower := strings.ToLower(judge)
		for _, directive := range workerDirectives {
			if strings.Contains(lower, directive) {
				t.Errorf("JudgeFamilyPrompt(%q) carries the worker directive %q:\n%s", family, directive, judge)
			}
		}
		workerOnly := family == "openai_flagship" || family == "openai_codex"
		if workerOnly && judge != "" {
			t.Errorf("JudgeFamilyPrompt(%q) = %q, want an empty overlay (worker directives only)", family, judge)
		}
		if !workerOnly && judge != FamilyPrompt("orchestrator", family) {
			t.Errorf("JudgeFamilyPrompt(%q) differs from the regular overlay, want it unchanged for a judge-neutral family", family)
		}
	}
	// The two worker-only overlays are exactly the ones the regular path
	// still carries (the orchestrator's contract is untouched).
	for _, family := range []string{"openai_flagship", "openai_codex"} {
		if regular := FamilyPrompt("orchestrator", family); !strings.Contains(strings.ToLower(regular), "end your turn") {
			t.Errorf("FamilyPrompt(%q) no longer carries the worker directive this test is built around: %q", family, regular)
		}
	}
}

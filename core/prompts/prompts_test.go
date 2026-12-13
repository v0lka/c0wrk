package prompts

import (
	"strings"
	"testing"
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
		{"GoalReDerivation", GoalReDerivation},
		{"GoalReDerivationLite", GoalReDerivationLite},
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
		{"E2SSystem", E2SSystem, []string{"e2s_step", "state_patch", "finish", "scratchpad"}},
		{"E2SSystemLite", E2SSystemLite, []string{"e2s_step", "state_patch", "finish", "scratchpad"}},
		{"GoalVerification", GoalVerification, []string{"verify clause", "work product"}},
		{"GoalVerificationLite", GoalVerificationLite, []string{"verify clause"}},
		{"GoalReDerivation", GoalReDerivation, []string{"re-derivation", "delegate"}},
		{"GoalReDerivationLite", GoalReDerivationLite, []string{"re-derivation", "delegate"}},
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

// TestGoalVerificationDirectiveByMode covers the mode -> directive selection
// and the shared placeholder resolution for BOTH directives.
func TestGoalVerificationDirectiveByMode(t *testing.T) {
	const (
		cond     = "CONDITION-X7"
		verify   = "VERIFY-Y7"
		evidence = "EVIDENCE-Z7"
		rejects  = "JOURNAL-J7"
	)

	// Executable mode (and the empty default) -> executable directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationDirectiveByMode(mode, cond, verify, evidence, rejects)
		if !strings.Contains(out, "Re-run the verify clause") {
			t.Errorf("mode %q: expected executable directive signature, got: %s", mode, out)
		}
		if strings.Contains(out, "Re-derivation Mode") {
			t.Errorf("mode %q: executable directive must not carry re-derivation signature", mode)
		}
		if !strings.Contains(out, cond) || !strings.Contains(out, verify) || !strings.Contains(out, evidence) || !strings.Contains(out, rejects) {
			t.Errorf("mode %q: placeholders not resolved, got: %s", mode, out)
		}
		if strings.Contains(out, "{goal_condition}") || strings.Contains(out, "{shell_tool}") || strings.Contains(out, "{prior_rejections}") {
			t.Errorf("mode %q: unresolved placeholder remains, got: %s", mode, out)
		}
	}

	// re_derivation mode -> re-derivation directive.
	out := GoalVerificationDirectiveByMode("re_derivation", cond, verify, evidence, rejects)
	if !strings.Contains(out, "Re-derivation Mode") {
		t.Errorf("re_derivation mode: expected re-derivation directive signature, got: %s", out)
	}
	if strings.Contains(out, "Re-run the verify clause") {
		t.Errorf("re_derivation mode: must not carry executable directive signature")
	}
	if !strings.Contains(out, cond) || !strings.Contains(out, verify) || !strings.Contains(out, evidence) || !strings.Contains(out, rejects) {
		t.Errorf("re_derivation mode: placeholders not resolved, got: %s", out)
	}
	if strings.Contains(out, "{reported_evidence}") || strings.Contains(out, "{shell_tool}") {
		t.Errorf("re_derivation mode: unresolved placeholder remains, got: %s", out)
	}
}

// TestGoalVerificationLiteDirectiveByMode covers the Lite counterpart of the
// mode -> directive selection: the shared placeholder resolution, the mode
// mapping, and the key property that the Lite variant differs from the verbose
// one.
func TestGoalVerificationLiteDirectiveByMode(t *testing.T) {
	const (
		cond     = "CONDITION-X7"
		verify   = "VERIFY-Y7"
		evidence = "EVIDENCE-Z7"
		rejects  = "JOURNAL-J7"
	)

	// Executable mode (and the empty default) -> lite executable directive.
	for _, mode := range []string{"executable", ""} {
		out := GoalVerificationLiteDirectiveByMode(mode, cond, verify, evidence, rejects)
		if !strings.Contains(out, "Goal Verification Agent") {
			t.Errorf("mode %q: expected lite executable directive signature, got: %s", mode, out)
		}
		if strings.Contains(out, "Re-derivation Mode") {
			t.Errorf("mode %q: lite executable directive must not carry re-derivation signature", mode)
		}
		if out != GoalVerificationSubstitute(GoalVerificationLite, cond, verify, evidence, rejects) {
			t.Errorf("mode %q: lite directive not selected/resolved as expected", mode)
		}
		if !strings.Contains(out, cond) || !strings.Contains(out, verify) || !strings.Contains(out, evidence) || !strings.Contains(out, rejects) {
			t.Errorf("mode %q: placeholders not resolved, got: %s", mode, out)
		}
		for _, ph := range []string{"{goal_condition}", "{goal_verify_clause}", "{reported_evidence}", "{prior_rejections}", "{shell_tool}"} {
			if strings.Contains(out, ph) {
				t.Errorf("mode %q: unresolved placeholder %s remains, got: %s", mode, ph, out)
			}
		}
	}

	// re_derivation mode -> lite re-derivation directive.
	out := GoalVerificationLiteDirectiveByMode("re_derivation", cond, verify, evidence, rejects)
	if !strings.Contains(out, "Re-derivation Mode") {
		t.Errorf("re_derivation mode: expected lite re-derivation directive signature, got: %s", out)
	}
	if out != GoalVerificationSubstitute(GoalReDerivationLite, cond, verify, evidence, rejects) {
		t.Errorf("re_derivation mode: lite directive not selected/resolved as expected")
	}
	for _, ph := range []string{"{goal_condition}", "{goal_verify_clause}", "{reported_evidence}", "{prior_rejections}", "{shell_tool}"} {
		if strings.Contains(out, ph) {
			t.Errorf("re_derivation mode: unresolved placeholder %s remains, got: %s", ph, out)
		}
	}

	// The Lite directive must differ from the verbose directive.
	if GoalVerificationLiteDirectiveByMode("executable", cond, verify, evidence, rejects) ==
		GoalVerificationDirectiveByMode("executable", cond, verify, evidence, rejects) {
		t.Error("lite executable directive is identical to the verbose one")
	}
}

// TestGoalVerificationDirective_FullReportAndJournal is the substitution test
// for the verifier's seeding contract: the rendered directive contains the
// executor's FULL final report (the claimed verdict's reason — not a summary
// preamble) and the journal of past rejections (attempt, reason, evidence
// refs), in both the verbose and Lite variants.
func TestGoalVerificationDirective_FullReportAndJournal(t *testing.T) {
	const (
		cond       = "the flaky test is fixed"
		verify     = "go test ./core/... passes"
		fullReport = "FINAL REPORT: I fixed the flake by moving the fixture setup out of the shared path. `go test ./core/...` exits 0 across three consecutive runs."
	)
	journal := "- Attempt 1 rejected: the test still flakes under -count=3\n  - command go test -count=3 — 1 failure on run 2\n- Attempt 2 rejected: fixture still shared\n  - file core/testhelpers_test.go — setup runs twice"

	for _, tc := range []struct {
		name string
		out  string
	}{
		{"verbose executable", GoalVerificationDirectiveByMode("executable", cond, verify, fullReport, journal)},
		{"lite executable", GoalVerificationLiteDirectiveByMode("executable", cond, verify, fullReport, journal)},
		{"verbose re_derivation", GoalVerificationDirectiveByMode("re_derivation", cond, verify, fullReport, journal)},
		{"lite re_derivation", GoalVerificationLiteDirectiveByMode("re_derivation", cond, verify, fullReport, journal)},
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

// TestGoalVerificationSubstitute_LeavesUnknownTextIntact verifies the
// substitution is a pure template fill — text outside the known placeholders
// is preserved verbatim.
func TestGoalVerificationSubstitute_LeavesUnknownTextIntact(t *testing.T) {
	in := "preamble {goal_condition} middle {goal_verify_clause} tail {reported_evidence} journal {prior_rejections} done"
	out := GoalVerificationSubstitute(in, "C", "V", "E", "J")
	if out != "preamble C middle V tail E journal J done" {
		t.Errorf("unexpected substitution result: %s", out)
	}
}

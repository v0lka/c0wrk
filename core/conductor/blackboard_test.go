package conductor

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	agent "github.com/v0lka/c0wrk/core/executor"
)

func TestBlackboard_OriginalRequest(t *testing.T) {
	bb := NewMapBlackboard()

	if got := bb.GetOriginalRequest(); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	bb.SetOriginalRequest("build a CLI tool")
	if got := bb.GetOriginalRequest(); got != "build a CLI tool" {
		t.Fatalf("expected 'build a CLI tool', got %q", got)
	}
}

func TestBlackboard_Plan_DefensiveCopy(t *testing.T) {
	bb := NewMapBlackboard()

	if got := bb.GetPlan(); got != nil {
		t.Fatalf("expected nil plan, got %v", got)
	}

	plan := &Plan{
		Steps: []PlanStep{
			{ID: "step_1", Description: "write code"},
			{ID: "step_2", Description: "run tests"},
			{ID: "step_3", Description: "deploy"},
		},
	}
	bb.SetPlan(plan)

	// Mutate original — should not affect blackboard.
	plan.Steps[0].Description = "MUTATED"
	got := bb.GetPlan()
	if got.Steps[0].Description != "write code" {
		t.Fatalf("plan defensive copy broken: got %q", got.Steps[0].Description)
	}
}

func TestBlackboard_StepResult_SummaryAutoGen(t *testing.T) {
	bb := NewMapBlackboard()

	output := "First paragraph here.\n\nSecond paragraph that should be excluded."
	bb.SetStepResult("s1", output, nil, nil)

	r, ok := bb.GetStepResult("s1")
	if !ok {
		t.Fatal("expected to find step result")
	}
	if r.Summary != "First paragraph here." {
		t.Fatalf("expected first paragraph summary, got %q", r.Summary)
	}
	if r.FullOutput != output {
		t.Fatalf("full output mismatch")
	}
}

func TestBlackboard_StepResult_SummaryTruncation500(t *testing.T) {
	bb := NewMapBlackboard()

	// Output longer than 500 chars with no paragraph break.
	longOutput := strings.Repeat("x", 600)
	bb.SetStepResult("s1", longOutput, nil, nil)

	r, _ := bb.GetStepResult("s1")
	if len(r.Summary) != 502 { // 500 runes: 499 'x' + "…" (3 bytes) = 502 bytes
		t.Fatalf("expected summary length 502, got %d", len(r.Summary))
	}
	if !strings.HasSuffix(r.Summary, "…") {
		t.Fatalf("expected summary to end with '…', got %q", r.Summary[len(r.Summary)-5:])
	}
}

func TestBlackboard_StepResult_ParagraphShorterThan500(t *testing.T) {
	bb := NewMapBlackboard()

	output := "Short paragraph.\n\n" + strings.Repeat("x", 600)
	bb.SetStepResult("s1", output, nil, nil)

	r, _ := bb.GetStepResult("s1")
	if r.Summary != "Short paragraph." {
		t.Fatalf("expected 'Short paragraph.', got %q", r.Summary)
	}
}

func TestBlackboard_StepResult_WithError(t *testing.T) {
	bb := NewMapBlackboard()

	testErr := errors.New("step failed")
	bb.SetStepResult("s1", "partial output", testErr, nil)

	r, ok := bb.GetStepResult("s1")
	if !ok {
		t.Fatal("expected to find step result")
	}
	if r.Error == nil || r.Error.Error() != "step failed" {
		t.Fatalf("error mismatch: %v", r.Error)
	}
}

func TestGenerateSummary_SkipsLeadingHeadings(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{
			name:   "atx heading then body",
			output: "## Implement auth middleware\n\nAdded JWT validation and wired it into the router.",
			want:   "Added JWT validation and wired it into the router.",
		},
		{
			name:   "setext heading then body",
			output: "Implementation\n==============\n\nRewrote the parser.",
			want:   "Rewrote the parser.",
		},
		{
			name:   "leading blank lines then atx heading then body",
			output: "\n\n### Result\n\nExtracted the retry logic into a helper.",
			want:   "Extracted the retry logic into a helper.",
		},
		{
			name:   "multiple headings before body",
			output: "# One\n\n## Two\n\nThe real summary.",
			want:   "The real summary.",
		},
		{
			name:   "no heading remains unchanged",
			output: "Plain first paragraph.\n\nSecond paragraph.",
			want:   "Plain first paragraph.",
		},
		{
			name:   "heading only falls back to original",
			output: "## Just a title",
			want:   "## Just a title",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GenerateSummary(tt.output, 500); got != tt.want {
				t.Fatalf("GenerateSummary() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBlackboard_GetStepSummary(t *testing.T) {
	bb := NewMapBlackboard()

	if got := bb.GetStepSummary("nonexistent"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	bb.SetStepResult("s1", "hello world", nil, nil)
	if got := bb.GetStepSummary("s1"); got != "hello world" {
		t.Fatalf("expected 'hello world', got %q", got)
	}
}

func TestBlackboard_Reflections_Ordering(t *testing.T) {
	bb := NewMapBlackboard()

	if got := bb.GetReflections(); got != nil {
		t.Fatalf("expected nil, got %v", got)
	}

	r1 := Reflection{Summary: "first reflection"}
	r2 := Reflection{Summary: "second reflection"}
	r3 := Reflection{Summary: "third reflection"}

	bb.AddReflection(r1)
	bb.AddReflection(r2)
	bb.AddReflection(r3)

	got := bb.GetReflections()
	if len(got) != 3 {
		t.Fatalf("expected 3, got %d", len(got))
	}
	if got[0].Summary != "first reflection" || got[1].Summary != "second reflection" || got[2].Summary != "third reflection" {
		t.Fatalf("ordering broken: %v", got)
	}

	// Defensive copy: mutate returned slice.
	got[0].Summary = "MUTATED"
	got2 := bb.GetReflections()
	if got2[0].Summary != "first reflection" {
		t.Fatalf("defensive copy broken: %q", got2[0].Summary)
	}
}

func TestBlackboard_FinalResult(t *testing.T) {
	bb := NewMapBlackboard()

	if got := bb.GetFinalResult(); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	bb.SetFinalResult("task completed successfully")
	if got := bb.GetFinalResult(); got != "task completed successfully" {
		t.Fatalf("expected final result, got %q", got)
	}
}

func TestBlackboard_GetAllStepResults_DefensiveCopy(t *testing.T) {
	bb := NewMapBlackboard()

	bb.SetStepResult("s1", "output one", nil, nil)
	bb.SetStepResult("s2", "output two", nil, nil)

	all := bb.GetAllStepResults()
	if len(all) != 2 {
		t.Fatalf("expected 2 results, got %d", len(all))
	}

	// Mutate returned map — should not affect blackboard.
	delete(all, "s1")
	all2 := bb.GetAllStepResults()
	if len(all2) != 2 {
		t.Fatalf("defensive copy broken: expected 2, got %d", len(all2))
	}
}

func TestBlackboard_Search_CaseInsensitive(t *testing.T) {
	bb := NewMapBlackboard()

	bb.SetStepResult("s1", "Compiled the project successfully", nil, nil)
	bb.AddReflection(Reflection{Summary: "The compilation step went well"})

	// Case-insensitive search for "compil" should match both.
	results := bb.Search("COMPIL")
	if len(results) != 2 {
		t.Fatalf("expected 2 matches, got %d: %v", len(results), results)
	}

	typeCount := map[string]int{}
	for _, e := range results {
		typeCount[e.Type]++
	}
	if typeCount["step_result"] != 1 || typeCount["reflection"] != 1 {
		t.Fatalf("unexpected type distribution: %v", typeCount)
	}
}

func TestBlackboard_Search_NoResults(t *testing.T) {
	bb := NewMapBlackboard()

	bb.SetStepResult("s1", "hello world", nil, nil)

	results := bb.Search("zzzznonexistentzzzz")
	if len(results) != 0 {
		t.Fatalf("expected 0 results, got %d", len(results))
	}
}

func TestBlackboard_ConcurrentReadWrite(t *testing.T) {
	bb := NewMapBlackboard()
	const goroutines = 50
	const iterations = 100

	var wg sync.WaitGroup
	wg.Add(goroutines * 2) // writers + readers

	// Writers
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				stepID := "step"
				bb.SetStepResult(stepID, "output", nil, nil)
				bb.SetOriginalRequest("request")
				bb.SetPlan(&Plan{Steps: []PlanStep{{ID: "s1"}}})
				bb.AddReflection(Reflection{Summary: "r"})
				bb.SetFinalResult("done")
			}
		}(g)
	}

	// Readers
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				_ = bb.GetOriginalRequest()
				_ = bb.GetPlan()
				_, _ = bb.GetStepResult("step")
				_ = bb.GetStepSummary("step")
				_ = bb.GetAllStepResults()
				_ = bb.GetReflections()
				_ = bb.GetFinalResult()
				_ = bb.Search("output")
			}
		}()
	}

	wg.Wait()
}

func TestBlackboard_StepResult_EmptyOutput(t *testing.T) {
	bb := NewMapBlackboard()
	bb.SetStepResult("s1", "", nil, nil)

	r, ok := bb.GetStepResult("s1")
	if !ok {
		t.Fatal("expected to find step result")
	}
	if r.Summary != "" {
		t.Fatalf("expected empty summary, got %q", r.Summary)
	}
}

func TestCopyPlanPreservesExplorationContext(t *testing.T) {
	original := &Plan{
		Steps: []PlanStep{
			{ID: "step_1", Description: "Do something"},
		},
		ExplorationContext: "- Found file X (via read_file)\n- Project uses Go modules (via list_directory)\n",
	}

	copied := copyPlan(original)

	if copied.ExplorationContext != original.ExplorationContext {
		t.Errorf("ExplorationContext not preserved: got %q, want %q", copied.ExplorationContext, original.ExplorationContext)
	}

	// Verify it's a true copy (modifying copy doesn't affect original)
	copied.ExplorationContext = "modified"
	if original.ExplorationContext == "modified" {
		t.Error("copyPlan did not create independent copy of ExplorationContext")
	}
}

func TestCopyPlanEmptyExplorationContext(t *testing.T) {
	original := &Plan{
		Steps: []PlanStep{
			{ID: "s1", Description: "test"},
		},
	}
	copied := copyPlan(original)
	if copied.ExplorationContext != "" {
		t.Errorf("expected empty ExplorationContext, got %q", copied.ExplorationContext)
	}
}

// ---------------------------------------------------------------------------
// StoreFact / SearchFacts
// ---------------------------------------------------------------------------

func TestBlackboard_StoreFact_Retrievable(t *testing.T) {
	bb := NewMapBlackboard()

	bb.StoreFact(Fact{Keywords: []string{"auth", "login"}, Content: "Users authenticate via OAuth2", Author: "step_1"})

	facts := bb.GetFacts()
	if len(facts) != 1 {
		t.Fatalf("expected 1 fact, got %d", len(facts))
	}
	if facts[0].Content != "Users authenticate via OAuth2" {
		t.Fatalf("unexpected content: %q", facts[0].Content)
	}
	if facts[0].Author != "step_1" {
		t.Fatalf("unexpected author: %q", facts[0].Author)
	}
}

func TestBlackboard_SearchFacts_ByKeywords(t *testing.T) {
	bb := NewMapBlackboard()

	bb.StoreFact(Fact{Keywords: []string{"auth", "login", "oauth"}, Content: "OAuth2 used for auth", Author: "s1"})
	bb.StoreFact(Fact{Keywords: []string{"database", "postgres"}, Content: "PostgreSQL is the main DB", Author: "s2"})
	bb.StoreFact(Fact{Keywords: []string{"auth", "roles", "permissions"}, Content: "RBAC for authorization", Author: "s3"})

	// Search for "auth" — should match fact 1 and 3.
	results := bb.SearchFacts([]string{"auth"})
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}

	// Search for "auth", "login" — fact 1 matches 2 keywords, fact 3 matches 1.
	results = bb.SearchFacts([]string{"auth", "login"})
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	// Fact with 2 matches should come first (sorted by relevance).
	if results[0].Content != "OAuth2 used for auth" {
		t.Fatalf("expected highest relevance first, got %q", results[0].Content)
	}
}

func TestBlackboard_SearchFacts_CaseInsensitive(t *testing.T) {
	bb := NewMapBlackboard()

	bb.StoreFact(Fact{Keywords: []string{"Auth", "LOGIN"}, Content: "case test", Author: "s1"})

	results := bb.SearchFacts([]string{"auth"})
	if len(results) != 1 {
		t.Fatalf("expected 1 result for case-insensitive search, got %d", len(results))
	}

	results = bb.SearchFacts([]string{"LOGIN"})
	if len(results) != 1 {
		t.Fatalf("expected 1 result for uppercase search, got %d", len(results))
	}
}

func TestBlackboard_SearchFacts_NoMatches(t *testing.T) {
	bb := NewMapBlackboard()

	bb.StoreFact(Fact{Keywords: []string{"auth"}, Content: "something", Author: "s1"})

	results := bb.SearchFacts([]string{"nonexistent"})
	if len(results) != 0 {
		t.Fatalf("expected 0 results, got %d", len(results))
	}
}

func TestBlackboard_SearchFacts_EmptyKeywords(t *testing.T) {
	bb := NewMapBlackboard()

	bb.StoreFact(Fact{Keywords: []string{"auth"}, Content: "something", Author: "s1"})

	results := bb.SearchFacts(nil)
	if results != nil {
		t.Fatalf("expected nil for nil keywords, got %v", results)
	}
}

func TestBlackboard_SearchFacts_EmptyStore(t *testing.T) {
	bb := NewMapBlackboard()

	results := bb.SearchFacts([]string{"auth"})
	if results != nil {
		t.Fatalf("expected nil for empty store, got %v", results)
	}
}

// ---------------------------------------------------------------------------
// Attachment memory
// ---------------------------------------------------------------------------

func TestBlackboard_AddAttachment_Retrievable(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "report.pdf", Format: "pdf", MarkdownContent: "# Report"})

	all := bb.GetAttachments()
	if len(all) != 1 {
		t.Fatalf("expected 1 attachment, got %d", len(all))
	}
	if all[0].MarkdownContent != "# Report" {
		t.Fatalf("unexpected markdown content: %q", all[0].MarkdownContent)
	}
	if all[0].OriginalName != "report.pdf" {
		t.Fatalf("unexpected original name: %q", all[0].OriginalName)
	}
}

func TestBlackboard_AddAttachment_GeneratesAttachedAt(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "x"})

	att, ok := bb.GetAttachment("att_1")
	if !ok {
		t.Fatal("expected attachment to be retrievable")
	}
	if att.AttachedAt.IsZero() {
		t.Fatal("expected AttachedAt to be auto-generated when zero")
	}
}

func TestBlackboard_AddAttachment_PreservesAttachedAt(t *testing.T) {
	bb := NewMapBlackboard()
	ts := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "x", AttachedAt: ts})

	att, ok := bb.GetAttachment("att_1")
	if !ok {
		t.Fatal("expected attachment to be retrievable")
	}
	if !att.AttachedAt.Equal(ts) {
		t.Fatalf("expected AttachedAt preserved, got %v want %v", att.AttachedAt, ts)
	}
}

func TestBlackboard_AddAttachment_ReplacesExistingID(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "v1.pdf", Format: "pdf", MarkdownContent: "v1"})
	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "v2.pdf", Format: "pdf", MarkdownContent: "v2"})

	all := bb.GetAttachments()
	if len(all) != 1 {
		t.Fatalf("expected replace-on-conflict to keep 1 attachment, got %d", len(all))
	}
	if all[0].OriginalName != "v2.pdf" {
		t.Fatalf("expected replaced content, got %q", all[0].OriginalName)
	}
}

func TestBlackboard_GetAttachment_NotFound(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "x"})

	_, ok := bb.GetAttachment("nonexistent")
	if ok {
		t.Fatal("expected ok=false for unknown attachment id")
	}
}

func TestBlackboard_GetAttachments_Empty(t *testing.T) {
	bb := NewMapBlackboard()

	all := bb.GetAttachments()
	if all != nil {
		t.Fatalf("expected nil for empty attachments, got %v", all)
	}
}

func TestBlackboard_RemoveAttachment(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "x"})
	bb.AddAttachment(Attachment{ID: "att_2", OriginalName: "doc2.md", Format: "md", MarkdownContent: "y"})

	removed := bb.RemoveAttachment("att_1")
	if !removed {
		t.Fatal("expected removed=true for existing id")
	}
	if len(bb.GetAttachments()) != 1 {
		t.Fatalf("expected 1 attachment after removal, got %d", len(bb.GetAttachments()))
	}

	removedAgain := bb.RemoveAttachment("att_1")
	if removedAgain {
		t.Fatal("expected removed=false for already-removed id")
	}
}

func TestBlackboard_RemoveAttachment_NotFound(t *testing.T) {
	bb := NewMapBlackboard()

	if bb.RemoveAttachment("nope") {
		t.Fatal("expected false when removing non-existent attachment")
	}
}

func TestBlackboard_GetAttachments_DefensiveCopy(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "original"})

	snapshot := bb.GetAttachments()
	snapshot[0].MarkdownContent = "mutated"

	// The blackboard's internal copy must be unaffected.
	att, ok := bb.GetAttachment("att_1")
	if !ok {
		t.Fatal("expected attachment retrievable")
	}
	if att.MarkdownContent != "original" {
		t.Fatalf("defensive copy broken: internal state mutated to %q", att.MarkdownContent)
	}
}

func TestBlackboard_GetAttachment_DefensiveCopy(t *testing.T) {
	bb := NewMapBlackboard()

	bb.AddAttachment(Attachment{ID: "att_1", OriginalName: "doc.md", Format: "md", MarkdownContent: "original"})

	att, ok := bb.GetAttachment("att_1")
	if !ok {
		t.Fatal("expected attachment retrievable")
	}
	att.MarkdownContent = "mutated"

	// A second read must return the original, unaffected value.
	att2, ok := bb.GetAttachment("att_1")
	if !ok {
		t.Fatal("expected attachment retrievable")
	}
	if att2.MarkdownContent != "original" {
		t.Fatalf("defensive copy broken: internal state mutated to %q", att2.MarkdownContent)
	}
}

// TestBlackboard_SetStepResultRaw_DefensiveCopy pins the blackboard.md
// invariant that StepResult writes defensively copy the Steps trajectory on
// BOTH write paths: a caller mutating the slice handed to SetStepResultRaw
// (persistence hydration is the intended caller) must not be able to mutate
// stored blackboard state through the retained backing array.
func TestBlackboard_SetStepResultRaw_DefensiveCopy(t *testing.T) {
	bb := NewMapBlackboard()

	steps := []agent.Step{{Thought: "original"}}
	bb.SetStepResultRaw("step_1", StepResult{
		StepID:  "step_1",
		Summary: "hydrated",
		Steps:   steps,
	})

	// Mutate the caller-side slice after the write.
	steps[0].Thought = "mutated"

	got, ok := bb.GetStepResult("step_1")
	if !ok {
		t.Fatal("expected step result retrievable")
	}
	if got.Steps[0].Thought != "original" {
		t.Fatalf("defensive copy broken: stored trajectory mutated to %q", got.Steps[0].Thought)
	}

	// The documented write path shares the same guarantee.
	bb.SetStepResult("step_2", "out", nil, steps)
	steps[0].Thought = "mutated-again"
	got2, ok := bb.GetStepResult("step_2")
	if !ok {
		t.Fatal("expected step result retrievable")
	}
	if got2.Steps[0].Thought != "mutated" {
		t.Fatalf("defensive copy broken: stored trajectory mutated to %q", got2.Steps[0].Thought)
	}
}

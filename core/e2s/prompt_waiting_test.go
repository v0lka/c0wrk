package e2s

import (
	"strings"
	"testing"

	sdktools "github.com/v0lka/sp4rk/tools"

	"github.com/v0lka/c0wrk/core/prompts"
)

// TestBuildSystemPrompt_WaitingDirectiveFollowsCatalog pins the E2S half of
// ADR-136's prompt rule: the waiting bullet renders only while `wait` is in
// the FILTERED catalog (the default preset admits it; `e2s.tools.deny` or a
// Model Profiles strip may not) — never naming a tool the adapter rejects.
// Both the verbose directive and the Lite swap carry the placeholder.
func TestBuildSystemPrompt_WaitingDirectiveFollowsCatalog(t *testing.T) {
	const bullet = "- To pause use `wait(seconds)` — never run `sleep` through the shell tool."
	cfg := Config{WorkspacePath: "/ws"}
	for name, directive := range map[string]string{"verbose": "", "lite": prompts.E2SSystemLite} {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.SystemPrompt = directive
			withWait := BuildSystemPrompt(c, []sdktools.ToolDescriptor{{Name: "read_file"}, {Name: "wait"}})
			if !strings.Contains(withWait, bullet) {
				t.Errorf("prompt with `wait` in the catalog lacks %q", bullet)
			}
			// The settle-wait GUIDANCE must not render (the placeholder
			// resolves with waitForDelegations=false); the Available Tools
			// header note may name the waits as unavailable, so the ban is
			// scoped to the guidance sentence, not the tool names.
			for _, absent := range []string{"{waiting_", "wait for async delegations"} {
				if strings.Contains(withWait, absent) {
					t.Errorf("prompt must not contain %q (the waiting directive never carries the settle-wait guidance; the placeholder must resolve)", absent)
				}
			}
			without := BuildSystemPrompt(c, []sdktools.ToolDescriptor{{Name: "read_file"}})
			for _, absent := range []string{"wait(seconds)", "{waiting_", "never run `sleep`"} {
				if strings.Contains(without, absent) {
					t.Errorf("prompt without `wait` must not contain %q", absent)
				}
			}
			if strings.Contains(without, "\n\n\n") {
				t.Errorf("removing the bullet must collapse the blank lines it leaves")
			}
		})
	}
}

// TestBuildSystemPrompt_BatchPointerFollowsCatalog pins the header note's
// split nature: the settle-waits sentence is unconditional (the waits are
// stripped after every config stage — no setting can re-include them), while
// the `batch` parallelization pointer renders only while `batch` itself is in
// the FILTERED catalog. The same narrowing that builds the list can remove
// batch (`e2s.tools.deny` is absolute; the Model Profiles essential-tools
// narrowing applies on this branch and batch carries no protected or
// guaranteed pin), and a prompt line naming a tool the catalog rejects is an
// invalid_call invitation — the same prompt-accuracy rule the waiting
// directive above implements for `wait`.
func TestBuildSystemPrompt_BatchPointerFollowsCatalog(t *testing.T) {
	cfg := Config{WorkspacePath: "/ws"}
	withBatch := BuildSystemPrompt(cfg, []sdktools.ToolDescriptor{
		{Name: "read_file"},
		{Name: sdktools.ToolBatch},
	})
	if !strings.Contains(withBatch, "wait_for_one") || !strings.Contains(withBatch, "wait_for_all") {
		t.Errorf("settle-waits sentence must render unconditionally, got:\n%s", withBatch)
	}
	if !strings.Contains(withBatch, "parallelize independent actions with `batch` instead") {
		t.Errorf("catalog with batch must carry the parallelization pointer, got:\n%s", withBatch)
	}
	withoutBatch := BuildSystemPrompt(cfg, []sdktools.ToolDescriptor{{Name: "read_file"}})
	if !strings.Contains(withoutBatch, "wait_for_one") || !strings.Contains(withoutBatch, "wait_for_all") {
		t.Errorf("settle-waits sentence must render even without batch in the catalog, got:\n%s", withoutBatch)
	}
	// The core directive itself names `batch` (its one-action-per-turn
	// exception), so the ban is scoped to the pointer sentence, not the word.
	if strings.Contains(withoutBatch, "parallelize independent actions with `batch`") {
		t.Errorf("catalog without batch must not point parallel work at batch, got:\n%s", withoutBatch)
	}
}

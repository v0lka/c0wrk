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
			for _, absent := range []string{"{waiting_", "wait_for_one"} {
				if strings.Contains(withWait, absent) {
					t.Errorf("prompt must not contain %q (E2S never holds the settle waits; the placeholder must resolve)", absent)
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

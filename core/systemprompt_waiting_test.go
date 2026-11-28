package core

import (
	"context"
	"strings"
	"testing"

	sdktools "github.com/v0lka/sp4rk/tools"
)

// TestBuildSystemPrompt_WaitingDirectiveFollowsAdvertisedTools pins the
// Conductor half of ADR-136's prompt rule: the "## Waiting" guidance names
// exactly the wait tools the run advertises (read from the advertised-set
// context key RunConductor/buildSubAgentTask set from the executor's tool
// list) and is removed when none is — a Model Profiles narrowing without a
// wait pin or `wait_tools: false` must never leave a prompt line telling the
// model to call an unknown tool. Verbose and Lite directives both.
func TestBuildSystemPrompt_WaitingDirectiveFollowsAdvertisedTools(t *testing.T) {
	base := sdktools.WithWorkspacePath(context.Background(), "/ws")
	assertNoWaiting := func(t *testing.T, out string) {
		t.Helper()
		for _, absent := range []string{"wait(seconds)", "wait_for_one", "## Waiting", "**Waiting:**", "{waiting_"} {
			if strings.Contains(out, absent) {
				t.Errorf("prompt must not carry waiting guidance %q when no wait tool is advertised", absent)
			}
		}
	}

	t.Run("no advertised set: guidance removed", func(t *testing.T) {
		assertNoWaiting(t, buildSystemPrompt(base, "do it", llmModelMetaForTests()))
	})
	t.Run("advertised set without wait tools: guidance removed", func(t *testing.T) {
		ctx := WithAdvertisedTools(base, []string{"read_file", "bash_exec", "finish"})
		assertNoWaiting(t, buildSystemPrompt(ctx, "do it", llmModelMetaForTests()))
	})
	t.Run("plain wait only: pause sentence, no settle waits", func(t *testing.T) {
		ctx := WithAdvertisedTools(base, []string{"read_file", ToolWait})
		out := buildSystemPrompt(ctx, "do it", llmModelMetaForTests())
		want := "## Waiting\n\nTo pause use `wait(seconds)` — never run `sleep` through the shell tool."
		if !strings.Contains(out, want) {
			t.Errorf("verbose prompt lacks %q", want)
		}
		if strings.Contains(out, "wait_for_one") {
			t.Errorf("prompt names wait_for_one though it is not advertised")
		}
	})
	t.Run("wait and settle waits: full sentence", func(t *testing.T) {
		ctx := WithAdvertisedTools(base, []string{"read_file", ToolWait, ToolWaitForOne, ToolWaitForAll})
		out := buildSystemPrompt(ctx, "do it", llmModelMetaForTests())
		want := "To pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool."
		if !strings.Contains(out, want) {
			t.Errorf("verbose prompt lacks %q", want)
		}
	})
	t.Run("Lite directive renders the labelled bullet", func(t *testing.T) {
		ctx := WithAdvertisedTools(WithModelProfilesLite(base), []string{"read_file", ToolWait, ToolWaitForAll})
		out := buildSystemPrompt(ctx, "do it", llmModelMetaForTests())
		want := "- **Waiting:** to pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool."
		if !strings.Contains(out, want) {
			t.Errorf("Lite prompt lacks %q", want)
		}
		if strings.Contains(out, "## Waiting") {
			t.Errorf("Lite prompt must use the bullet layout, not the section")
		}
		assertNoWaitingLiteOff := buildSystemPrompt(WithAdvertisedTools(WithModelProfilesLite(base), []string{"read_file"}), "do it", llmModelMetaForTests())
		if strings.Contains(assertNoWaitingLiteOff, "wait(seconds)") || strings.Contains(assertNoWaitingLiteOff, "**Waiting:**") {
			t.Errorf("Lite prompt must drop the bullet when no wait tool is advertised")
		}
	})
}

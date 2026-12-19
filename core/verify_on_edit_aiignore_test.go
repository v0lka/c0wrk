package core

// The unattended dispatch path and the .aiignore access boundary (ADR-162):
// ExecuteUnattended honours a judge Deny as a flat refusal — the floor is
// policy-independent and holds where no confirmation could lift it — while
// the ONE caller, the operator-authored verify-on-edit command, runs with the
// task's ignore checker replaced by a no-op: the command is user
// configuration, never model output, so the model-facing boundary does not
// gate it.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/ignore"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// newAIIgnoreShellWorkspace plants a workspace whose .aiignore excludes
// secrets/ with a readable secret inside, and returns the workspace and a
// context carrying the REAL checker (the task context's shape).
func newAIIgnoreShellWorkspace(t *testing.T) (string, context.Context) {
	t.Helper()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "secrets"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".aiignore"), []byte("secrets/\n"), 0o644); err != nil {
		t.Fatalf("write .aiignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "secrets", "token"), []byte("verify-secret\n"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	resolver, err := ignore.NewResolver(ws)
	if err != nil {
		t.Fatalf("ignore.NewResolver: %v", err)
	}
	ctx := sdktools.WithIgnoreChecker(sdktools.WithWorkspacePath(context.Background(), ws), resolver)
	return ws, ctx
}

// TestExecuteUnattended_HonoursJudgeDeny pins the floor on the unattended
// path: with the real checker in context, a concrete shell read of the
// excluded target is refused outright — no confirmation exists to lift it,
// and the result is the zero-class refusal, never an invalid_call.
func TestExecuteUnattended_HonoursJudgeDeny(t *testing.T) {
	ws, ctx := newAIIgnoreShellWorkspace(t)
	registry := newVerifyTestRegistry(t)
	registry.SetLogger(discardLogger())

	input, err := json.Marshal(map[string]string{
		"command":           "cat secrets/token",
		"working_directory": ws,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	res, err := registry.ExecuteUnattended(ctx, tools.ShellExecToolName(), input)
	if err != nil {
		t.Fatalf("ExecuteUnattended error = %v (a refusal is a ToolResult)", err)
	}
	if !res.IsError {
		t.Fatalf("the judge Deny must refuse the unattended call, got %+v", res)
	}
	if res.ErrorKind != "" {
		t.Errorf("ErrorKind = %q, want the zero class (ADR-137)", res.ErrorKind)
	}
	if !strings.Contains(res.Content, "ai_ignored_path") {
		t.Errorf("refusal %q must carry the ai_ignored_path code", res.Content)
	}
	if strings.Contains(res.Content, "verify-secret") {
		t.Errorf("refusal leaked the excluded content: %q", res.Content)
	}
}

// TestEditVerifyRunner_UngatedByAIIgnore pins the verify-on-edit exemption:
// the operator's command reads the excluded file even though the context
// carries the task's checker — the runner replaces it, because the command is
// user configuration and the access boundary guards against the model.
func TestEditVerifyRunner_UngatedByAIIgnore(t *testing.T) {
	ws, ctx := newAIIgnoreShellWorkspace(t)
	registry := newVerifyTestRegistry(t)
	registry.SetLogger(discardLogger())

	runner := buildEditVerifyRunner(registry, ws, "cat secrets/token", "30s", 0, discardLogger())
	if runner == nil {
		t.Fatal("buildEditVerifyRunner returned nil for a configured command")
	}
	res := runner(ctx)
	if res.Err != nil {
		t.Fatalf("runner error = %v", res.Err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("the verify command must run ungated by .aiignore, exit = %d, output = %q", res.ExitCode, res.Output)
	}
	if !strings.Contains(res.Output, "verify-secret") {
		t.Errorf("the operator-authored command must be able to read the excluded file, output = %q", res.Output)
	}
}

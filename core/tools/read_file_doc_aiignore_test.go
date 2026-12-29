package tools

// The .aiignore access boundary on the read_file wrapper (ADR-162): the
// wrapper embeds fl1nt's ReadFileTool, so it inherits the inner tool's Judge
// (the .aiignore verdict runs before any policy branch in the registry), and
// EVERY branch — plain text, document conversion, the image read — is gated
// by that one verdict before Execute reads a byte.

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/ignore"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// aiIgnoreSecret is the canary payload planted under secrets/: no refusal may
// ever leak it into a tool result.
const aiIgnoreSecret = "TOP-SECRET-TOKEN-VALUE"

// newAIIgnoreReadWorkspace plants a workspace whose .aiignore excludes the
// secrets/ directory and wires a REAL ignore resolver through the context —
// the shape the session manager attaches for a project. It returns the
// workspace root and the checker-bearing context.
func newAIIgnoreReadWorkspace(t *testing.T) (string, context.Context) {
	t.Helper()
	ws := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	write(".aiignore", "secrets/\n")
	write("secrets/token.txt", aiIgnoreSecret+"\n")
	// Fake payloads: the judge refuses before Execute, so the document and
	// image branches never get to parse them.
	write("secrets/plan.pdf", "%PDF-1.4 "+aiIgnoreSecret+"\n")
	write("secrets/photo.png", "PNG-"+aiIgnoreSecret+"\n")
	write("src/main.go", "package main\n\nvar Visible = \"public\"\n")

	resolver, err := ignore.NewResolver(ws)
	if err != nil {
		t.Fatalf("ignore.NewResolver: %v", err)
	}
	ctx := sdktools.WithIgnoreChecker(sdktools.WithWorkspacePath(context.Background(), ws), resolver)
	return ws, ctx
}

// TestReadFileDocTool_InheritsInnerJudge pins the delegation that makes the
// boundary uniform: the wrapper is a ToolJudger through the embedded
// ReadFileTool, and its Judge returns the inner tool's .aiignore Deny for the
// document and image branches exactly as for plain text — with the typed
// ai_ignored_path code — while a clean path passes.
func TestReadFileDocTool_InheritsInnerJudge(t *testing.T) {
	_, ctx := newAIIgnoreReadWorkspace(t)
	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)

	judger, ok := sdktools.Tool(tool).(sdktools.ToolJudger)
	if !ok {
		t.Fatalf("ReadFileDocTool must be a ToolJudger through the embedded ReadFileTool — without Judge the registry cannot gate the wrapper's branches")
	}

	input := func(rel string) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"path": rel})
		if err != nil {
			t.Fatalf("marshal input for %s: %v", rel, err)
		}
		return raw
	}

	// Every branch is refused by the same inherited verdict.
	for _, rel := range []string{
		"secrets/token.txt", // plain-text branch
		"secrets/plan.pdf",  // document-conversion branch
		"secrets/photo.png", // image branch
	} {
		outcome := judger.Judge(ctx, input(rel))
		if outcome.Allow || !outcome.Deny {
			t.Errorf("%s: Judge = %+v, want a Deny (Allow=false, Deny=true)", rel, outcome)
			continue
		}
		if outcome.ReasonCode != sdktools.ReasonCodeAIIgnoredPath {
			t.Errorf("%s: reason code = %q, want %q (reason: %q)", rel, outcome.ReasonCode, sdktools.ReasonCodeAIIgnoredPath, outcome.Reason)
		}
		if !strings.Contains(outcome.Reason, ".aiignore") {
			t.Errorf("%s: reason %q must name the .aiignore rule", rel, outcome.Reason)
		}
	}

	// A clean path passes the judge (the boundary denies only excluded paths).
	if outcome := judger.Judge(ctx, input("src/main.go")); !outcome.Allow || outcome.Deny {
		t.Errorf("clean path: Judge = %+v, want an allowed outcome without a Deny", outcome)
	}
}

// TestReadFileDocTool_RegistryRefusesAiignoredBranches pins the registry-level
// refusal for the document and image branches: the c0wrk registry runs the
// wrapper's inherited Judge before any policy branch, so an .aiignored read is
// a flat refusal under the MOST PERMISSIVE policy — no conversion, no vision
// gate, no file bytes — and the secret never reaches the result. A clean read
// through the same registry succeeds, proving the refusal is the boundary and
// not a broken registry.
func TestReadFileDocTool_RegistryRefusesAiignoredBranches(t *testing.T) {
	_, ctx := newAIIgnoreReadWorkspace(t)

	registry := NewToolRegistry()
	registry.SetLogger(slog.New(slog.DiscardHandler))
	// allow on every group: without the Deny short-circuit these calls would
	// EXECUTE — the refusal therefore pins the policy-independent floor.
	registry.SetGroupPolicies(map[sdktools.ToolGroup]sdktools.ToolPolicy{
		sdktools.GroupLocalRead:  sdktools.PolicyAlwaysAllow,
		sdktools.GroupLocalWrite: sdktools.PolicyAlwaysAllow,
		sdktools.GroupExecute:    sdktools.PolicyAlwaysAllow,
	})
	if err := RegisterBuiltinTools(registry, BuiltinToolsConfig{
		FileLimits:    builtins.DefaultFileLimits(),
		BashTimeouts:  builtins.DefaultBashTimeouts(),
		GlobLimits:    builtins.DefaultGlobLimits(),
		RipgrepLimits: builtins.DefaultRipgrepLimits(),
	}); err != nil {
		t.Fatalf("RegisterBuiltinTools: %v", err)
	}

	for _, rel := range []string{"secrets/plan.pdf", "secrets/photo.png"} {
		input, err := json.Marshal(map[string]string{"path": rel})
		if err != nil {
			t.Fatalf("marshal input for %s: %v", rel, err)
		}
		res, err := registry.Execute(ctx, "read_file", input)
		if err != nil {
			t.Fatalf("%s: Execute error = %v (a refusal is a ToolResult, not a Go error)", rel, err)
		}
		if !res.IsError {
			t.Errorf("%s: result is not an error — the .aiignore boundary must refuse the read", rel)
		}
		if res.ErrorKind != "" {
			t.Errorf("%s: ErrorKind = %q, want the zero class (ADR-137: the call was well-formed)", rel, res.ErrorKind)
		}
		if !strings.Contains(res.Content, "ai_ignored_path") || !strings.Contains(res.Content, ".aiignore") {
			t.Errorf("%s: refusal %q must name the ai_ignored_path code and the .aiignore rule", rel, res.Content)
		}
		if strings.Contains(res.Content, aiIgnoreSecret) {
			t.Errorf("%s: refusal leaked the excluded file's content: %q", rel, res.Content)
		}
	}

	// Positive control: a clean text read through the same registry executes.
	input, err := json.Marshal(map[string]string{"path": "src/main.go"})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	res, err := registry.Execute(ctx, "read_file", input)
	if err != nil {
		t.Fatalf("clean read: Execute error = %v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "package main") {
		t.Errorf("clean read must execute and return the file content, got %+v", res)
	}
}

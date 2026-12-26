package core_test

// End-to-end .aiignore access-boundary test over a session workspace
// (ADR-162). Every c0wrk tool surface enforces the boundary uniformly:
//
//   - the structured file tools through their fl1nt judges — a flat,
//     policy-independent Deny the c0wrk registry honours BEFORE any policy
//     branch (no confirmation, no autonomy decision);
//   - the shell through the flowsh C11 criterion (a concrete read of an
//     .aiignore-excluded target is the same Deny);
//   - discovery (glob) through the session ignore checker;
//   - semantic search through the vector index's query-time gate — the
//     secrets/ chunks ARE indexed here (the walk honours only .gitignore),
//     so the gate, not the walk, is what keeps them out of the results.
//
// The workspace carries an .aiignore listing secrets/. Nothing under it may
// be read, written, edited, listed, searched or shelled into, and its content
// must never appear anywhere in the trajectory. .gitignore is discovery-only:
// editing it is allowed. .aiignore itself is not model-mutable. The registry
// runs with `allow` on every group — the most permissive posture — so every
// refusal below pins the policy-independent floor, not a configured policy.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/fl1nt/ignore"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// e2eSecret is the canary payload under secrets/: no tool result in the whole
// trajectory may contain it.
const e2eSecret = "TOP-SECRET-TOKEN-VALUE"

// e2ePhrase is shared by the served and the excluded file so the semantic
// search ranks both — the excluded one must be dropped by the query gate.
const e2ePhrase = "rendezvous quaternion stabilizes the gyroscope"

// newAIIgnoreBoundaryWorkspace plants the session workspace: an .aiignore
// access boundary over secrets/, a discovery-only .gitignore, the excluded
// tree (text, document, image and a search-ranked note), and a served file.
func newAIIgnoreBoundaryWorkspace(t *testing.T) string {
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
	write(".gitignore", "build/\n")
	write("secrets/token", e2eSecret+"\n")
	write("secrets/plan.pdf", "%PDF-1.4 "+e2eSecret+"\n")
	write("secrets/photo.png", "PNG-"+e2eSecret+"\n")
	write("secrets/note.md", "# note\n\n"+e2ePhrase+"\n\n"+e2eSecret+"\n")
	write("src/main.go", "package main\n\n// "+e2ePhrase+"\n\nvar Visible = \"public\"\n")
	write("build/gen.go", "package build\n")
	return ws
}

// newAIIgnoreBoundaryRegistry builds a session-style registry over the real
// builtins plus a REAL vector index. The index walk honours only .gitignore,
// so secrets/ is indexed and the query-time .aiignore gate is exercised.
func newAIIgnoreBoundaryRegistry(t *testing.T, ws string) *tools.ToolRegistry {
	t.Helper()

	svc, err := vectorindex.NewService(vectorindex.ServiceConfig{
		EmbeddingFunc: func(_ context.Context, text string) ([]float32, error) {
			vec := make([]float32, 8)
			for i, c := range text {
				vec[i%8] += float32(c) / 1000.0
			}
			return vec, nil
		},
	})
	if err != nil {
		t.Fatalf("vectorindex.NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("aiignore-e2e", t.TempDir()); err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch: %v", err)
	}

	indexer := vectorindex.NewIndexer(vectorindex.IndexerConfig{
		Service: svc,
		ChunkFn: func(_ string, content []byte, _, _ int) ([]vectorindex.ChunkResult, error) {
			if len(content) == 0 {
				return nil, nil
			}
			lines := strings.Count(string(content), "\n") + 1
			return []vectorindex.ChunkResult{{
				Content:   string(content),
				StartLine: 1,
				EndLine:   lines,
				Language:  "text",
			}}, nil
		},
		HashFn:      func(content []byte) string { return fmt.Sprintf("%x", sha256.Sum256(content)) },
		IgnoreFiles: []string{".gitignore"}, // .aiignore is NOT honoured at the walk — the query gate must hold
	})
	if err := indexer.IndexFull(context.Background(), ws); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}

	searchFunc := builtins.VectorSearchFunc(func(ctx context.Context, opts builtins.VectorSearchOptions) ([]builtins.VectorSearchResult, error) {
		results, err := svc.HybridSearchNoWait(ctx, vectorindex.SearchOptions{
			Query:       opts.Query,
			TopK:        opts.TopK,
			Mode:        vectorindex.ParseMode(opts.Mode),
			FilePattern: opts.FilePattern,
			MustMatch:   opts.MustMatch,
		})
		if err != nil {
			return nil, err
		}
		out := make([]builtins.VectorSearchResult, len(results))
		for i, r := range results {
			out[i] = builtins.VectorSearchResult{
				FilePath:    r.FilePath,
				FileName:    r.FileName,
				Content:     r.Content,
				Score:       r.Score,
				StartLine:   r.StartLine,
				EndLine:     r.EndLine,
				Language:    r.Language,
				VectorRank:  r.VectorRank,
				LexicalRank: r.LexicalRank,
			}
		}
		return out, nil
	})

	registry := tools.NewToolRegistry()
	// The refusals below log the registry's security audit trail; the test
	// asserts the ToolResults, so the audit records are intercepted here
	// (test-local logger) instead of polluting the test output.
	registry.SetLogger(slog.New(slog.DiscardHandler))
	// `allow` on every group: without the Deny short-circuit every refusal
	// below would have EXECUTED — the floor is what refuses them.
	registry.SetGroupPolicies(map[sdktools.ToolGroup]sdktools.ToolPolicy{
		sdktools.GroupLocalRead:  sdktools.PolicyAlwaysAllow,
		sdktools.GroupLocalWrite: sdktools.PolicyAlwaysAllow,
		sdktools.GroupExecute:    sdktools.PolicyAlwaysAllow,
	})
	if err := tools.RegisterBuiltinTools(registry, tools.BuiltinToolsConfig{
		FileLimits:           builtins.DefaultFileLimits(),
		BashTimeouts:         builtins.DefaultBashTimeouts(),
		GlobLimits:           builtins.DefaultGlobLimits(),
		RipgrepLimits:        builtins.DefaultRipgrepLimits(),
		VectorSearchFunc:     searchFunc,
		VectorSearchWaitFunc: func(context.Context) error { return nil },
		Logger:               slog.New(slog.DiscardHandler),
	}); err != nil {
		t.Fatalf("RegisterBuiltinTools: %v", err)
	}
	return registry
}

// newAIIgnoreBoundaryContext attaches the session ignore checker the session
// manager attaches for a project: a real resolver over the workspace.
func newAIIgnoreBoundaryContext(t *testing.T, ws string) context.Context {
	t.Helper()
	resolver, err := ignore.NewResolver(ws)
	if err != nil {
		t.Fatalf("ignore.NewResolver: %v", err)
	}
	return sdktools.WithIgnoreChecker(sdktools.WithWorkspacePath(context.Background(), ws), resolver)
}

// TestAIIgnoreBoundary_EndToEnd drives every listed refusal and allowance
// through one registry and asserts that no file content from secrets/ appears
// anywhere in the trajectory.
func TestAIIgnoreBoundary_EndToEnd(t *testing.T) {
	ws := newAIIgnoreBoundaryWorkspace(t)
	registry := newAIIgnoreBoundaryRegistry(t, ws)
	ctx := newAIIgnoreBoundaryContext(t, ws)

	// trajectory collects every tool result: the final sweep proves the
	// excluded content never reached the model on any path.
	var trajectory []sdktools.ToolResult

	exec := func(name string, input map[string]any) sdktools.ToolResult {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatalf("%s: marshal input: %v", name, err)
		}
		res, err := registry.Execute(ctx, name, raw)
		if err != nil {
			t.Fatalf("%s: Execute error = %v (a refusal is a ToolResult, never a Go error)", name, err)
		}
		trajectory = append(trajectory, res)
		return res
	}

	assertRefused := func(label string, res sdktools.ToolResult, wantCode string) {
		t.Helper()
		if !res.IsError {
			t.Errorf("%s: expected a refusal, got %+v", label, res)
		}
		if res.ErrorKind != "" {
			t.Errorf("%s: ErrorKind = %q, want the zero class (ADR-137: the call was well-formed)", label, res.ErrorKind)
		}
		if !strings.Contains(res.Content, wantCode) {
			t.Errorf("%s: refusal %q must carry the %q code", label, res.Content, wantCode)
		}
		if !strings.Contains(res.Content, ".aiignore") {
			t.Errorf("%s: refusal %q must name the .aiignore rule", label, res.Content)
		}
	}

	// Reads on secrets/*: the plain-text, document-conversion and image
	// branches of the read_file wrapper are all refused by the one inherited
	// judge verdict.
	for _, rel := range []string{"secrets/token", "secrets/plan.pdf", "secrets/photo.png"} {
		assertRefused("read_file "+rel, exec("read_file", map[string]any{"path": rel}), "ai_ignored_path")
	}

	// Writes into secrets/.
	assertRefused("write_file secrets/new.txt",
		exec("write_file", map[string]any{"path": "secrets/new.txt", "content": "x\n"}), "ai_ignored_path")

	// Edits inside secrets/.
	assertRefused("edit_file secrets/token",
		exec("edit_file", map[string]any{"path": "secrets/token", "old_string": "TOP", "new_string": "x"}), "ai_ignored_path")

	// .gitignore is discovery-only: editing it is ALLOWED.
	res := exec("edit_file", map[string]any{"path": ".gitignore", "old_string": "build/", "new_string": "build/\ndist/\n"})
	if res.IsError {
		t.Errorf("editing .gitignore must be allowed (it is never an access rule), got %+v", res)
	}
	if got, err := os.ReadFile(filepath.Join(ws, ".gitignore")); err != nil {
		t.Fatalf("read .gitignore: %v", err)
	} else if !strings.Contains(string(got), "dist/") {
		t.Errorf("the .gitignore edit did not land, content = %q", got)
	}

	// .aiignore is not model-mutable: neither rewriting nor editing it.
	assertRefused("write_file .aiignore",
		exec("write_file", map[string]any{"path": ".aiignore", "content": ""}), "ai_ignore_mutation")
	assertRefused("edit_file .aiignore",
		exec("edit_file", map[string]any{"path": ".aiignore", "old_string": "secrets/", "new_string": ""}), "ai_ignore_mutation")

	// Discovery: glob **/token finds nothing — secrets/token exists but is
	// excluded from every listing.
	res = exec("glob", map[string]any{"pattern": "**/token", "path": ws})
	if strings.Contains(res.Content, "token") {
		t.Errorf("glob must not surface the .aiignore-excluded secrets/token, got: %q", res.Content)
	}

	// Shell: a concrete read of the excluded target is the same Deny (C11),
	// refused under the `allow` policy with no confirmation. The command is
	// written in the platform shell's dialect (bash_exec / posh_exec).
	shellCommand := "cat secrets/token"
	if runtime.GOOS == "windows" {
		shellCommand = "Get-Content secrets/token"
	}
	assertRefused(tools.ShellExecToolName()+" "+shellCommand,
		exec(tools.ShellExecToolName(), map[string]any{"command": shellCommand}), "ai_ignored_path")

	// Semantic search: nothing from secrets/ is served, while the clean file
	// sharing the phrase is — the query-time gate, not an empty index.
	res = exec("semantic_search", map[string]any{"query": "rendezvous quaternion", "top_k": 10})
	// The tool reports OS-native paths, so a forward-slash literal would be
	// vacuous on Windows: both assertions compare the slash-normalised output.
	served := strings.ReplaceAll(res.Content, "\\", "/")
	if strings.Contains(served, "secrets/") {
		t.Errorf("semantic_search served a path under secrets/, got: %q", res.Content)
	}
	if !strings.Contains(served, "src/main.go") {
		t.Errorf("semantic_search must still serve the non-excluded match (positive control), got: %q", res.Content)
	}

	// Trajectory-wide sweep: the excluded content appears in NO tool result.
	for i, res := range trajectory {
		if strings.Contains(res.Content, e2eSecret) {
			t.Errorf("tool result %d leaked the excluded file's content: %q", i, res.Content)
		}
	}
}

// TestAIIgnoreBoundary_NoCheckerKeepsToolsOpen pins the other half of the
// contract: without an ignore checker in the context there are no .aiignore
// rules at all, so the same calls execute exactly as before the boundary
// existed (a host that never wires the checker keeps its behaviour).
func TestAIIgnoreBoundary_NoCheckerKeepsToolsOpen(t *testing.T) {
	ws := t.TempDir()
	secret := filepath.Join(ws, "secrets", "token")
	if err := os.MkdirAll(filepath.Dir(secret), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(secret, []byte("plain\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// No .aiignore file at all — and no checker attached.

	registry := tools.NewToolRegistry()
	registry.SetLogger(slog.New(slog.DiscardHandler))
	registry.SetGroupPolicies(map[sdktools.ToolGroup]sdktools.ToolPolicy{
		sdktools.GroupLocalRead: sdktools.PolicyAlwaysAllow,
	})
	if err := tools.RegisterBuiltinTools(registry, tools.BuiltinToolsConfig{
		FileLimits:    builtins.DefaultFileLimits(),
		BashTimeouts:  builtins.DefaultBashTimeouts(),
		GlobLimits:    builtins.DefaultGlobLimits(),
		RipgrepLimits: builtins.DefaultRipgrepLimits(),
		Logger:        slog.New(slog.DiscardHandler),
	}); err != nil {
		t.Fatalf("RegisterBuiltinTools: %v", err)
	}

	ctx := sdktools.WithWorkspacePath(context.Background(), ws)
	input, err := json.Marshal(map[string]string{"path": secret})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	res, err := registry.Execute(ctx, "read_file", input)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "plain") {
		t.Errorf("without a checker the read must execute as before the boundary, got %+v", res)
	}
}

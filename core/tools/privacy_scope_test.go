package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

const privacyRefusalMarker = "privacy-protected folders"

// fakeHome builds <tmp>/home with a protected Documents folder, a protected
// Library tree and an unprotected projects/app tree, and returns home plus a
// guard over it.
func fakeHome(t *testing.T) (string, privacyScopeGuard) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	for _, d := range []string{"Documents/notes", "Library/Logs", "projects/app"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "projects", "app", "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	protected := []protectedDir{
		{path: filepath.Join(home, "Documents")},
		{path: filepath.Join(home, "Library"), tree: true},
	}
	return home, privacyScopeGuard{protected: func() []protectedDir { return protected }}
}

func TestPrivacyScopeGuard_Refusal(t *testing.T) {
	home, guard := fakeHome(t)
	// named lists the protected entries (home-relative) a refusal must cite.
	cases := []struct {
		name  string
		root  string
		named []string
	}{
		{"ancestor of protected folder", home, []string{"Documents", "Library"}},
		{"filesystem ancestor of home", filepath.Dir(home), []string{"Documents", "Library"}},
		{"protected folder itself", filepath.Join(home, "Documents"), nil},
		{"inside protected folder", filepath.Join(home, "Documents", "notes"), nil},
		{"protected tree itself", filepath.Join(home, "Library"), []string{"Library"}},
		{"child of protected tree", filepath.Join(home, "Library", "Logs"), nil},
		{"unrelated sibling", filepath.Join(home, "projects", "app"), nil},
		{"empty root", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := guard.refusal(tc.root)
			if refused, want := msg != "", len(tc.named) > 0; refused != want {
				t.Fatalf("refusal(%q) = %q, want refuse=%v", tc.root, msg, want)
			}
			for _, n := range tc.named {
				// The guard reports symlink-resolved paths (/var -> /private/var on
				// macOS), so match on the home-relative tail.
				if !strings.Contains(msg, string(filepath.Separator)+filepath.Join(filepath.Base(home), n)) {
					t.Errorf("refusal does not name %s: %q", n, msg)
				}
			}
		})
	}
}

func TestPrivacyScopeGuard_NoProtectedList(t *testing.T) {
	if msg := (privacyScopeGuard{}).refusal("/"); msg != "" {
		t.Fatalf("guard without a protected list refused: %q", msg)
	}
}

// execJSON runs tool with workspace as the context's workspace root.
func execJSON(t *testing.T, tool sdktools.Tool, workspace string, input map[string]any) sdktools.ToolResult {
	t.Helper()
	ctx := sdktools.WithWorkspacePath(context.Background(), workspace)
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res
}

func TestPrivacyGuardedGlobTool(t *testing.T) {
	home, guard := fakeHome(t)
	tool := &PrivacyGuardedGlobTool{GlobTool: builtins.NewGlobTool(), guard: guard}

	cases := []struct {
		name    string
		input   map[string]any
		refused bool
	}{
		{"recursive from home", map[string]any{"pattern": "**/*.go", "path": home}, true},
		{"recursive from workspace default", map[string]any{"pattern": "**/*.go"}, true},
		{"nested wildcard from home", map[string]any{"pattern": "*/notes"}, true},
		{"literal prefix narrows the walk", map[string]any{"pattern": "projects/**/*.go", "path": home}, false},
		{"single segment lists home only", map[string]any{"pattern": "*", "path": home}, false},
		{"relative narrowed path", map[string]any{"pattern": "**/*.go", "path": "projects"}, false},
		{"inside protected folder", map[string]any{"pattern": "**/*", "path": filepath.Join(home, "Documents")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := execJSON(t, tool, home, tc.input)
			refused := res.IsError && strings.Contains(res.Content, privacyRefusalMarker)
			if refused != tc.refused {
				t.Fatalf("refused=%v, want %v (IsError=%v, content=%q)", refused, tc.refused, res.IsError, res.Content)
			}
		})
	}

	res := execJSON(t, tool, home, map[string]any{"pattern": "projects/**/*.go", "path": home})
	if res.IsError || !strings.Contains(res.Content, "main.go") {
		t.Fatalf("allowed glob did not reach the inner tool: IsError=%v content=%q", res.IsError, res.Content)
	}
}

func TestPrivacyGuardedRipgrepTool(t *testing.T) {
	home, guard := fakeHome(t)
	tool := &PrivacyGuardedRipgrepTool{RipgrepTool: builtins.NewRipgrepTool(), guard: guard}

	cases := []struct {
		name    string
		input   map[string]any
		refused bool
	}{
		{"absolute home root", map[string]any{"pattern": "package", "path": home}, true},
		{"workspace default root", map[string]any{"pattern": "package"}, true},
		{"narrowed directory", map[string]any{"pattern": "package", "path": filepath.Join(home, "projects")}, false},
		{"single file under home", map[string]any{"pattern": "package", "path": filepath.Join(home, "projects", "app", "main.go")}, false},
		{"inside protected folder", map[string]any{"pattern": "package", "path": filepath.Join(home, "Documents")}, false},
		{"missing pattern stays with inner validation", map[string]any{"path": home}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := execJSON(t, tool, home, tc.input)
			refused := res.IsError && strings.Contains(res.Content, privacyRefusalMarker)
			if refused != tc.refused {
				t.Fatalf("refused=%v, want %v (IsError=%v, content=%q)", refused, tc.refused, res.IsError, res.Content)
			}
		})
	}
}

func TestRegisterBuiltinTools_SearchToolsArePrivacyGuarded(t *testing.T) {
	r := NewToolRegistry()
	if err := RegisterBuiltinTools(r, BuiltinToolsConfig{}); err != nil {
		t.Fatalf("RegisterBuiltinTools: %v", err)
	}
	for name, check := range map[string]func(sdktools.Tool) bool{
		"glob":    func(tool sdktools.Tool) bool { _, ok := tool.(*PrivacyGuardedGlobTool); return ok },
		"ripgrep": func(tool sdktools.Tool) bool { _, ok := tool.(*PrivacyGuardedRipgrepTool); return ok },
	} {
		tool, ok := r.Get(name)
		if !ok {
			t.Fatalf("%s not registered", name)
		}
		if !check(tool) {
			t.Errorf("%s registered as %T, want the privacy-guarded wrapper", name, tool)
		}
		if _, ok := tool.(sdktools.ToolJudger); !ok {
			t.Errorf("%s wrapper lost the inner Judge", name)
		}
		if sdktools.ToolGroupOf(tool) != sdktools.GroupLocalRead {
			t.Errorf("%s wrapper group = %q, want local_read", name, sdktools.ToolGroupOf(tool))
		}
	}
}

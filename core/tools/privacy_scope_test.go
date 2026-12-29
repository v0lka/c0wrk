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

func homeCtx(home string) context.Context {
	return sdktools.WithWorkspacePath(context.Background(), home)
}

func rawInput(t *testing.T, input map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func isPrivacyEscalation(o sdktools.JudgeOutcome) bool {
	return !o.Allow && !o.Deny && o.ReasonCode == ReasonCodeMacOSPrivacyScope && o.Severity == sdktools.JudgeSeveritySoft
}

func TestPrivacyScopeGuard_Reason(t *testing.T) {
	home, guard := fakeHome(t)
	// named lists the protected entries (home-relative) a reason must cite.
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
			msg := guard.reason(tc.root)
			if fired, want := msg != "", len(tc.named) > 0; fired != want {
				t.Fatalf("reason(%q) = %q, want fired=%v", tc.root, msg, want)
			}
			for _, n := range tc.named {
				// Paths are reported symlink-resolved (/var -> /private/var on
				// macOS), so match on the home-relative tail.
				if !strings.Contains(msg, string(filepath.Separator)+filepath.Join(filepath.Base(home), n)) {
					t.Errorf("reason does not name %s: %q", n, msg)
				}
			}
			if msg != "" && (!strings.Contains(msg, "when the task needs files there") || !strings.Contains(msg, "~/Library/CloudStorage/")) {
				t.Errorf("reason lacks the narrowing advice: %q", msg)
			}
		})
	}
}

// A lexical Clean would collapse <root>/link/.. to <root> while the walk
// resolves the link first and climbs from its target; the guard must follow
// the walk.
func TestPrivacyScopeGuard_SymlinkDotDotFollowsResolution(t *testing.T) {
	home, guard := fakeHome(t)
	link := filepath.Join(home, "projects", "app", "link")
	if err := os.Symlink(filepath.Join(home, "Documents", "notes"), link); err != nil {
		t.Fatal(err)
	}
	// app/link/.. resolves to Documents (inside a consent folder) — not to
	// projects/app, and not to home.
	if msg := guard.reason(link + string(filepath.Separator) + ".."); msg != "" {
		t.Fatalf("link/.. resolving into Documents must pass, got %q", msg)
	}
	up := filepath.Join(home, "projects", "app", "up")
	if err := os.Symlink(filepath.Join(home, "projects"), up); err != nil {
		t.Fatal(err)
	}
	// app/up/.. resolves to home, which holds protected folders.
	if msg := guard.reason(up + string(filepath.Separator) + ".."); msg == "" {
		t.Fatal("up/.. resolving to home must fire")
	}
}

func TestPrivacyScopeGuard_OffDarwinNeverFires(t *testing.T) {
	if msg := newPrivacyScopeGuard(false).reason("/"); msg != "" {
		t.Fatalf("non-darwin guard fired: %q", msg)
	}
}

func TestMergePrivacyJudge(t *testing.T) {
	const privacy = "a recursive search ..."
	soft := sdktools.JudgeOutcome{Reason: "path is outside the session roots: /x", Severity: sdktools.JudgeSeveritySoft, ReasonCode: sdktools.ReasonCodeOutsideSessionRoots}
	hard := sdktools.JudgeOutcome{Reason: "cannot determine target path", Severity: sdktools.JudgeSeverityHard, ReasonCode: sdktools.ReasonCodeUnassessablePath}
	deny := sdktools.JudgeOutcome{Deny: true, Reason: "excluded by .aiignore", Severity: sdktools.JudgeSeverityHard, ReasonCode: sdktools.ReasonCodeAIIgnoredPath}
	allow := sdktools.JudgeOutcome{Allow: true, Reason: "within session roots"}

	t.Run("no privacy reason keeps inner", func(t *testing.T) {
		if got := mergePrivacyJudge(soft, ""); got != soft {
			t.Fatalf("got %+v, want %+v", got, soft)
		}
	})
	t.Run("deny passes through unchanged", func(t *testing.T) {
		if got := mergePrivacyJudge(deny, privacy); got != deny {
			t.Fatalf("got %+v, want %+v", got, deny)
		}
	})
	t.Run("hard escalation keeps its code", func(t *testing.T) {
		got := mergePrivacyJudge(hard, privacy)
		if got.ReasonCode != hard.ReasonCode || got.Severity != sdktools.JudgeSeverityHard || got.Allow {
			t.Fatalf("hard verdict changed: %+v", got)
		}
		if !strings.Contains(got.Reason, hard.Reason) || !strings.Contains(got.Reason, privacy) {
			t.Fatalf("reason does not join both: %q", got.Reason)
		}
	})
	t.Run("soft escalation becomes privacy and keeps inner text", func(t *testing.T) {
		got := mergePrivacyJudge(soft, privacy)
		if !isPrivacyEscalation(got) {
			t.Fatalf("got %+v, want soft %s", got, ReasonCodeMacOSPrivacyScope)
		}
		if !strings.HasPrefix(got.Reason, privacy) || !strings.Contains(got.Reason, soft.Reason) {
			t.Fatalf("reason does not join both: %q", got.Reason)
		}
	})
	t.Run("allow escalates as privacy", func(t *testing.T) {
		got := mergePrivacyJudge(allow, privacy)
		if !isPrivacyEscalation(got) || got.Reason != privacy {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestPrivacyGuardedGlobTool_Judge(t *testing.T) {
	home, guard := fakeHome(t)
	tool := newPrivacyGuardedGlobTool(builtins.NewGlobTool(), true)
	tool.guard = guard

	cases := []struct {
		name     string
		input    map[string]any
		escalate bool
	}{
		{"recursive from home", map[string]any{"pattern": "**/*.go", "path": home}, true},
		{"recursive from workspace default", map[string]any{"pattern": "**/*.go"}, true},
		{"nested wildcard from home", map[string]any{"pattern": "*/notes"}, true},
		{"recursive from protected tree", map[string]any{"pattern": "**/*.log", "path": filepath.Join(home, "Library")}, true},
		{"literal prefix narrows the walk", map[string]any{"pattern": "projects/**/*.go", "path": home}, false},
		{"single segment lists home only", map[string]any{"pattern": "*", "path": home}, false},
		{"relative narrowed path", map[string]any{"pattern": "**/*.go", "path": "projects"}, false},
		{"inside protected folder", map[string]any{"pattern": "**/*", "path": filepath.Join(home, "Documents")}, false},
		{"below protected tree", map[string]any{"pattern": "**/*", "path": filepath.Join(home, "Library", "Logs")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tool.Judge(homeCtx(home), rawInput(t, tc.input))
			if isPrivacyEscalation(got) != tc.escalate {
				t.Fatalf("Judge = %+v, want privacy escalation=%v", got, tc.escalate)
			}
		})
	}
}

func TestPrivacyGuardedRipgrepTool_Judge(t *testing.T) {
	home, guard := fakeHome(t)
	tool := newPrivacyGuardedRipgrepTool(builtins.NewRipgrepTool(), true)
	tool.guard = guard

	cases := []struct {
		name     string
		input    map[string]any
		escalate bool
	}{
		{"absolute home root", map[string]any{"pattern": "package", "path": home}, true},
		{"workspace default root", map[string]any{"pattern": "package"}, true},
		{"protected tree root", map[string]any{"pattern": "package", "path": filepath.Join(home, "Library")}, true},
		{"narrowed directory", map[string]any{"pattern": "package", "path": filepath.Join(home, "projects")}, false},
		{"single file under home", map[string]any{"pattern": "package", "path": filepath.Join(home, "projects", "app", "main.go")}, false},
		{"inside protected folder", map[string]any{"pattern": "package", "path": filepath.Join(home, "Documents")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tool.Judge(homeCtx(home), rawInput(t, tc.input))
			if isPrivacyEscalation(got) != tc.escalate {
				t.Fatalf("Judge = %+v, want privacy escalation=%v", got, tc.escalate)
			}
		})
	}
}

// The wrapper only signals: Execute is the inner tool's, so a call the user
// (or the autonomy posture) approved runs instead of being vetoed below the
// policy funnel.
func TestPrivacyGuardedTools_ExecuteIsNotVetoed(t *testing.T) {
	home, guard := fakeHome(t)
	glob := newPrivacyGuardedGlobTool(builtins.NewGlobTool(), true)
	glob.guard = guard
	in := rawInput(t, map[string]any{"pattern": "**/*.go", "path": home})
	if !isPrivacyEscalation(glob.Judge(homeCtx(home), in)) {
		t.Fatal("precondition: the input must escalate")
	}
	res, err := glob.Execute(homeCtx(home), in)
	if err != nil || res.IsError || !strings.Contains(res.Content, "main.go") {
		t.Fatalf("approved glob did not run: err=%v IsError=%v content=%q", err, res.IsError, res.Content)
	}
}

// End to end through the c0wrk registry: under an `allow` local_read policy
// the privacy signal raises a confirmation carrying its reason, and the
// approved call executes.
func TestPrivacyGuardedGlob_RegistryConfirmsThenExecutes(t *testing.T) {
	home, guard := fakeHome(t)
	glob := newPrivacyGuardedGlobTool(builtins.NewGlobTool(), true)
	glob.guard = guard

	registry := NewToolRegistry()
	// The registry's symlink detection warns on every glob call (path-field
	// allowlist); both calls below emit it once.
	symlinkNarrowed := expectedToolDiagnostic{
		message: "symlink detection narrowed by path-field allowlist; non-path string fields not scanned",
		attrs:   map[string]string{"scanned_path_fields": "[path]", "tool": "glob", "unscanned_string_fields": "[pattern type]"},
	}
	captureToolDiagnostics(t, registry, symlinkNarrowed, symlinkNarrowed)
	registry.SetGroupPolicies(map[sdktools.ToolGroup]sdktools.ToolPolicy{
		sdktools.GroupLocalRead: sdktools.PolicyAlwaysAllow,
	})
	registry.Register(glob)
	var reasoning []string
	registry.SetConfirmFunc(func(_ context.Context, req sdktools.ConfirmationRequest) (sdktools.ConfirmationResponse, error) {
		reasoning = append(reasoning, req.JudgeReasoning)
		return sdktools.ConfirmAllowOnce, nil
	})

	res, err := registry.Execute(homeCtx(home), "glob", rawInput(t, map[string]any{"pattern": "**/*.go", "path": home}))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(reasoning) != 1 || !strings.Contains(reasoning[0], "macOS privacy-protected folders") {
		t.Fatalf("confirmations = %q, want one carrying the privacy reason", reasoning)
	}
	if res.IsError || !strings.Contains(res.Content, "main.go") {
		t.Fatalf("approved call did not execute: IsError=%v content=%q", res.IsError, res.Content)
	}

	reasoning = nil
	res, err = registry.Execute(homeCtx(home), "glob", rawInput(t, map[string]any{"pattern": "projects/**/*.go", "path": home}))
	if err != nil || res.IsError || len(reasoning) != 0 {
		t.Fatalf("narrowed call must run without a card: err=%v IsError=%v confirmations=%q", err, res.IsError, reasoning)
	}
}

func TestPrivacyGuardedDescriptions(t *testing.T) {
	rg, glob := builtins.NewRipgrepTool(), builtins.NewGlobTool()
	cases := []struct {
		name          string
		inner, darwin sdktools.Tool
		offDarwin     sdktools.Tool
	}{
		{"ripgrep", rg, newPrivacyGuardedRipgrepTool(rg, true), newPrivacyGuardedRipgrepTool(rg, false)},
		{"glob", glob, newPrivacyGuardedGlobTool(glob, true), newPrivacyGuardedGlobTool(glob, false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.offDarwin.Description() != tc.inner.Description() {
				t.Error("off darwin the description must be the inner text byte for byte")
			}
			desc := tc.darwin.Description()
			if len(desc) > maxDescriptionLength {
				t.Errorf("darwin description is %d chars, over the %d guard", len(desc), maxDescriptionLength)
			}
			for _, label := range append([]string{"macOS:"}, rubricLabels...) {
				if !strings.Contains("\n"+desc, "\n"+label) {
					t.Errorf("darwin description lacks a line starting with %q", label)
				}
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tc.inner.InputSchema(), &schema); err != nil {
				t.Fatal(err)
			}
			for prop := range schema.Properties {
				if !strings.Contains(desc, prop) {
					t.Errorf("darwin description does not mention input %q — drifted from the fl1nt schema?", prop)
				}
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
		if sdktools.ToolGroupOf(tool) != sdktools.GroupLocalRead {
			t.Errorf("%s wrapper group = %q, want local_read", name, sdktools.ToolGroupOf(tool))
		}
	}
}

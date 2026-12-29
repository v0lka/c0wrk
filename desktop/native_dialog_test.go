package desktop

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func TestNativeDialogRejectsOverlappingBindings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a := NewApp()
	setWailsCtxForTest(t.Context(), a)
	a.setConfigRef(&config.Config{Experimental: config.ExperimentalConfig{Enabled: true}}, "")
	var logs bytes.Buffer
	a.setLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	finish := sync.OnceFunc(func() {
		close(release)
		<-done
	})
	t.Cleanup(finish)
	var selected string
	var err error
	go func() {
		defer close(done)
		selected, err = showNativeDialog(a, func(context.Context, wailsRuntime.OpenDialogOptions) (string, error) {
			close(entered)
			<-release
			return home, nil
		}, wailsRuntime.OpenDialogOptions{}, "")
	}()
	<-entered

	dir, dirErr := a.PickDirectory()
	files, filesErr := a.PickAttachmentFiles()
	themes, themesErr := a.PickAndImportThemes()
	study, studyErr := a.PickStudyDocument()
	saved, saveErr := a.SaveMessageAsMarkdown("message")
	archive, archiveErr := a.PickSessionArchive()
	artifact, artifactErr := a.SaveAnswerArtifactExport("text", "private content")
	finish()

	if archive != "" || archiveErr != nil || artifact != "" || artifactErr != nil {
		t.Fatalf("overlapping archive and artifact dialogs: (%q, %v), (%q, %v)", archive, archiveErr, artifact, artifactErr)
	}
	const rejected = `"level":"DEBUG","msg":"native dialog request ignored while another dialog is open"`
	if strings.Count(logs.String(), rejected) != 7 || strings.Contains(logs.String(), "private content") {
		t.Fatalf("expected one debug record per rejected dialog without arguments, got %s", logs.String())
	}
	if study != "" || studyErr != nil {
		t.Fatalf("overlapping document picker: (%q, %v)", study, studyErr)
	}
	if dir != "" || dirErr != nil || saved != "" || saveErr != nil {
		t.Fatalf("overlapping path dialogs: (%q, %v), (%q, %v)", dir, dirErr, saved, saveErr)
	}
	if files == nil || len(files) != 0 || filesErr != nil || themes != nil || themesErr != nil {
		t.Fatalf("overlapping multi-select dialogs: (%#v, %v), (%#v, %v)", files, filesErr, themes, themesErr)
	}
	if err != nil || selected != home {
		t.Fatalf("first dialog returned (%q, %v), want (%q, nil)", selected, err, home)
	}
}

// Check platform-specific files too. Some bindings need a real session or
// artifact before reaching Wails, so a busy-path test alone can miss a bypass.
func TestNativeDialogWailsCallsUseGuard(t *testing.T) {
	isIdent := func(expr ast.Expr, name string) bool {
		id, ok := expr.(*ast.Ident)
		return ok && id.Name == name
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if imp.Path.Value != `"github.com/wailsapp/wails/v2/pkg/runtime"` {
				continue
			}
			alias := "runtime"
			if imp.Name != nil {
				alias = imp.Name.Name
				if alias == "." {
					t.Errorf("%s: dot import hides Wails dialog calls", path)
				}
			}
			ast.PreorderStack(file, nil, func(n ast.Node, stack []ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !isIdent(sel.X, alias) {
					return true
				}
				switch sel.Sel.Name {
				case "OpenDirectoryDialog", "OpenFileDialog", "OpenMultipleFilesDialog", "SaveFileDialog":
					call, ok := stack[len(stack)-1].(*ast.CallExpr)
					if !ok || !isIdent(call.Fun, "showNativeDialog") || len(call.Args) < 2 || call.Args[1] != sel {
						t.Errorf("%s: pass %s through showNativeDialog", fset.Position(sel.Pos()), sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
}

func TestNativeDialogReleasesAfterEveryOutcome(t *testing.T) {
	a := NewApp()
	setWailsCtxForTest(t.Context(), a)
	failure := errors.New("dialog failed")
	for _, outcome := range []struct {
		path string
		err  error
	}{
		{"selected", nil},
		{"", nil},
		{"", failure},
		{"retry", nil},
	} {
		show := func(ctx context.Context, options wailsRuntime.OpenDialogOptions) (string, error) {
			if ctx != t.Context() || options.Title != "Choose" {
				t.Fatal("dialog context or options changed")
			}
			return outcome.path, outcome.err
		}
		got, err := showNativeDialog(a, show, wailsRuntime.OpenDialogOptions{Title: "Choose"}, "busy")
		if got != outcome.path || !errors.Is(err, outcome.err) {
			t.Fatalf("got (%q, %v), want (%q, %v)", got, err, outcome.path, outcome.err)
		}
	}
}

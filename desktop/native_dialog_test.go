package desktop

import (
	"context"
	"errors"
	"sync"
	"testing"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func TestNativeDialogRejectsOverlappingBindings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a := NewApp()
	setWailsCtxForTest(t.Context(), a)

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
	finish()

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

//go:build unix

package session

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestIgnoreResolver_FifoIgnoreFileDoesNotHangQuery keeps the field shutdown
// freeze as a regression guard at the manager boundary: a root containing a
// FIFO named like an ignore file — the shape found under ~/.c0wrk (registered
// as a project work directory), where leftover test fixtures left FIFO files
// named .gitignore beneath projects/*/temp/.
//
// A read-open of the FIFO blocks until a writer appears, so before the ignore
// package's regular-file guard a query reaching that directory never
// returned. With lazy resolution there is no walk to hang, but every query
// under the directory still loads its ignore files, so the production
// resolver (ignore.NewResolver, wired through Manager.IgnoreResolver) must
// skip the FIFO and answer. A bounded watchdog turns a regression into a
// failure instead of a hung package.
func TestIgnoreResolver_FifoIgnoreFileDoesNotHangQuery(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t) // production builder: ignore.NewResolver

	root := testWorkspacePath(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(sub, ".aiignore"), 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := m.IgnoreResolver(root)
		if err != nil {
			t.Errorf("IgnoreResolver: %v", err)
			return
		}
		again, err := m.IgnoreResolver(root)
		if err != nil || again != r {
			t.Errorf("second IgnoreResolver must return the cached resolver (err=%v, same=%v)", err, again == r)
		}
		// The root's regular .gitignore applies; the FIFO is skipped, so the
		// .aiignore layer under sub/ contributes nothing and the .gitignore
		// layer still reaches sub/ through the root.
		if !r.Ignored(filepath.Join(root, "x.log"), false) {
			t.Error("resolver did not honour the regular root .gitignore")
		}
		if !r.Ignored(filepath.Join(sub, "x.log"), false) {
			t.Error("root .gitignore rules must reach sub/")
		}
		if r.IgnoredByAIIgnore(filepath.Join(sub, "x.log"), false) {
			t.Error("a FIFO .aiignore must be skipped, not applied")
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ignore query hung on a FIFO named .aiignore")
	}
}

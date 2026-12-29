package vectorindex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	chromem "github.com/philippgille/chromem-go"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
)

// fakeEmbeddingFunc returns a deterministic embedding for testing.
// It creates a simple hash-based vector of fixed dimension.
func fakeEmbeddingFunc() chromem.EmbeddingFunc {
	return func(_ context.Context, text string) ([]float32, error) {
		vec := make([]float32, 8)
		for i, c := range text {
			vec[i%8] += float32(c) / 1000.0
		}
		return vec, nil
	}
}

func TestNewService(t *testing.T) {
	t.Run("nil embedding func returns error", func(t *testing.T) {
		_, err := NewService(ServiceConfig{})
		if err == nil {
			t.Fatal("expected error for nil EmbeddingFunc")
		}
	})

	t.Run("valid config succeeds", func(t *testing.T) {
		svc, err := NewService(ServiceConfig{
			EmbeddingFunc: fakeEmbeddingFunc(),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if svc == nil {
			t.Fatal("expected non-nil service")
		}
	})
}

func TestSetProject(t *testing.T) {
	t.Run("in-memory mode", func(t *testing.T) {
		projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
		svc, err := NewService(ServiceConfig{
			EmbeddingFunc: fakeEmbeddingFunc(),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() }) // release the on-disk lexical store (.bolt) handles before TempDir cleanup (Windows)
		if err := svc.SetProject("test-project", projectDir); err != nil {
			t.Fatalf("SetProject failed: %v", err)
		}
		// ADR-064: SetProject prepares the storage layout but does NOT open the
		// DB; the branch-scoped open happens in SwitchBranch.
		if svc.current.db != nil {
			t.Fatal("expected the branch-scoped DB to stay unopened until SwitchBranch")
		}
		if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
			t.Fatalf("SwitchBranch failed: %v", err)
		}
		if svc.current.db == nil {
			t.Fatal("expected db to be initialized after SwitchBranch")
		}
	})

	t.Run("persistent mode creates directory", func(t *testing.T) {
		projectDir := filepath.Join(t.TempDir(), "my-project")
		svc, err := NewService(ServiceConfig{
			// PersistPath removed — caller provides full path
			EmbeddingFunc: fakeEmbeddingFunc(),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() }) // release the on-disk lexical store (.bolt) handles before TempDir cleanup (Windows)
		if err := svc.SetProject("my-project", projectDir); err != nil {
			t.Fatalf("SetProject failed: %v", err)
		}

		info, statErr := os.Stat(projectDir)
		if statErr != nil {
			t.Fatalf("project directory not created: %v", statErr)
		}
		if !info.IsDir() {
			t.Fatal("expected project path to be a directory")
		}
	})
}

func TestSwitchBranch(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })

	t.Run("fails without project", func(t *testing.T) {
		err := svc.SwitchBranch(context.Background(), "main")
		if err == nil {
			t.Fatal("expected error without project set")
		}
	})

	if err := svc.SetProject("test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}

	t.Run("switches to main", func(t *testing.T) {
		if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
			t.Fatalf("SwitchBranch failed: %v", err)
		}
		if svc.current.currentBranch != "main" {
			t.Fatalf("expected branch 'main', got %q", svc.current.currentBranch)
		}
		if svc.current.collection == nil {
			t.Fatal("expected collection to be set")
		}
	})

	t.Run("switches to feature branch", func(t *testing.T) {
		if err := svc.SwitchBranch(context.Background(), "feature/my-feature"); err != nil {
			t.Fatalf("SwitchBranch failed: %v", err)
		}
		if svc.current.currentBranch != "feature/my-feature" {
			t.Fatalf("expected branch 'feature/my-feature', got %q", svc.current.currentBranch)
		}
	})

	t.Run("no-op for same branch", func(t *testing.T) {
		prevCol := svc.current.collection
		if err := svc.SwitchBranch(context.Background(), "feature/my-feature"); err != nil {
			t.Fatalf("SwitchBranch failed: %v", err)
		}
		if svc.current.collection != prevCol {
			t.Fatal("expected same collection for same branch")
		}
	})
}

func TestCollectionName(t *testing.T) {
	tests := []struct {
		branch string
		want   string
	}{
		{"main", "branch_main"},
		{"feature/my-feature", "branch_feature_my-feature"},
		{"release/v1.0.0", "branch_release_v100"},
		{"", "branch_default"},
	}
	for _, tt := range tests {
		t.Run(tt.branch, func(t *testing.T) {
			got := collectionName(tt.branch)
			if got != tt.want {
				t.Errorf("collectionName(%q) = %q, want %q", tt.branch, got, tt.want)
			}
		})
	}
}

func TestReadiness(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() }) // release lexical store handles before TempDir cleanup (Windows)

	t.Run("initially not ready", func(t *testing.T) {
		if svc.IsReady() {
			t.Fatal("expected service to not be ready initially")
		}
	})

	t.Run("WaitReady blocks then unblocks", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)

		var waitErr error
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			waitErr = svc.WaitReady(ctx)
		}()

		// Set ready. readyCh is closed by the transition, so a waiter that
		// reads it before or after this point returns nil — no settle needed.
		svc.SetReady(true)
		wg.Wait()

		if waitErr != nil {
			t.Fatalf("WaitReady returned error: %v", waitErr)
		}
		if !svc.IsReady() {
			t.Fatal("expected service to be ready")
		}
	})

	t.Run("WaitReady returns immediately when ready", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if err := svc.WaitReady(ctx); err != nil {
			t.Fatalf("WaitReady returned error: %v", err)
		}
	})

	t.Run("WaitReady respects context cancellation", func(t *testing.T) {
		svc.SetReady(false)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := svc.WaitReady(ctx)
		if err == nil {
			t.Fatal("expected error from cancelled context")
		}
	})
}

func TestSearchWithDocuments(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("search-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	// Add test documents.
	docs := []chromem.Document{
		{
			ID:      "file1:0",
			Content: "func main() { fmt.Println(\"hello world\") }",
			Metadata: map[string]string{
				"file_path":    "/project/main.go",
				"file_name":    "main.go",
				"content_hash": "abc123",
				"start_line":   "1",
				"end_line":     "5",
				"language":     "go",
			},
		},
		{
			ID:      "file2:0",
			Content: "package utils\nfunc Add(a, b int) int { return a + b }",
			Metadata: map[string]string{
				"file_path":    "/project/utils.go",
				"file_name":    "utils.go",
				"content_hash": "def456",
				"start_line":   "1",
				"end_line":     "3",
				"language":     "go",
			},
		},
	}

	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), docs, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments failed: %v", err)
	}
	svc.ReleaseWriteLock()
	svc.SetReady(true)

	t.Run("basic search", func(t *testing.T) {
		results, searchErr := svc.Search(context.Background(), "hello", 2)
		if searchErr != nil {
			t.Fatalf("Search failed: %v", searchErr)
		}
		if len(results) == 0 {
			t.Fatal("expected at least one result")
		}
		// Verify result structure.
		for _, r := range results {
			if r.FilePath == "" {
				t.Error("expected non-empty FilePath")
			}
			if r.Language == "" {
				t.Error("expected non-empty Language")
			}
		}
	})

	t.Run("search with file filter", func(t *testing.T) {
		results, searchErr := svc.SearchWithFilter(context.Background(), "func", 2, "**/main.go")
		if searchErr != nil {
			t.Fatalf("SearchWithFilter failed: %v", searchErr)
		}
		for _, r := range results {
			if r.FileName != "main.go" {
				t.Errorf("expected only main.go results, got %s", r.FileName)
			}
		}
	})

	t.Run("browse with file filter", func(t *testing.T) {
		results, browseErr := svc.BrowseWithFilter(context.Background(), 10, "**/utils.go")
		if browseErr != nil {
			t.Fatalf("BrowseWithFilter failed: %v", browseErr)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d", len(results))
		}
		if results[0].FileName != "utils.go" {
			t.Errorf("expected utils.go, got %s", results[0].FileName)
		}
	})

	t.Run("browse with no filter returns all", func(t *testing.T) {
		results, browseErr := svc.BrowseWithFilter(context.Background(), 10, "")
		if browseErr != nil {
			t.Fatalf("BrowseWithFilter failed: %v", browseErr)
		}
		if len(results) != 2 {
			t.Fatalf("expected 2 results, got %d", len(results))
		}
	})

	t.Run("browse with non-matching filter returns empty", func(t *testing.T) {
		results, browseErr := svc.BrowseWithFilter(context.Background(), 10, "**/nonexistent.*")
		if browseErr != nil {
			t.Fatalf("BrowseWithFilter failed: %v", browseErr)
		}
		if len(results) != 0 {
			t.Fatalf("expected 0 results, got %d", len(results))
		}
	})
}

func TestDocumentID(t *testing.T) {
	id1 := DocumentID("/path/to/file.go", 0)
	id2 := DocumentID("/path/to/file.go", 1)
	id3 := DocumentID("/path/to/other.go", 0)

	if id1 == id2 {
		t.Error("different chunk indices should produce different IDs")
	}
	if id1 == id3 {
		t.Error("different file paths should produce different IDs")
	}
	// Same inputs should be deterministic.
	if id1 != DocumentID("/path/to/file.go", 0) {
		t.Error("DocumentID should be deterministic")
	}
}

func TestResultToSearchResult(t *testing.T) {
	r := chromem.Result{
		ID: "test:0",
		Metadata: map[string]string{
			"file_path":  "/project/main.go",
			"file_name":  "main.go",
			"start_line": "10",
			"end_line":   "20",
			"language":   "go",
		},
		Content:    "func main() {}",
		Similarity: 0.95,
	}

	sr := resultToSearchResult(r, "")
	if sr.FilePath != "/project/main.go" {
		t.Errorf("FilePath = %q, want %q", sr.FilePath, "/project/main.go")
	}
	if sr.StartLine != 10 {
		t.Errorf("StartLine = %d, want 10", sr.StartLine)
	}
	if sr.EndLine != 20 {
		t.Errorf("EndLine = %d, want 20", sr.EndLine)
	}
	if sr.Score != 0.95 {
		t.Errorf("Score = %f, want 0.95", sr.Score)
	}
}

func TestCurrentBranch_NonGitDir(t *testing.T) {
	dir := t.TempDir()
	branch, err := CurrentBranch(context.Background(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if branch != DefaultBranch {
		t.Errorf("expected %q, got %q", DefaultBranch, branch)
	}
}

func TestCurrentBranch_GitRepo(t *testing.T) {
	dir := t.TempDir()

	// Initialize a git repo using git CLI for simplicity.
	cmd := exec.CommandContext(context.Background(), "git", "init", "-b", "test-branch", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}

	// Create an initial commit so HEAD points to a branch.
	cmd = exec.CommandContext(context.Background(), "git", "-C", dir, "commit", "--allow-empty", "-m", "init")
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}

	branch, err := CurrentBranch(context.Background(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if branch != "test-branch" {
		t.Errorf("expected %q, got %q", "test-branch", branch)
	}
}

// TestValidateCollection_VisitCallbackObservesEntries pins the
// validation-walk liveness wiring: onVisit observes the entries the walk
// visits — accepted files, directories, the .gitignore and ignored files
// alike — which is the feed the incremental pass hands its stall watchdog,
// so a slow-storage validation that outlasts the stall threshold keeps
// proving it is alive instead of reading as a stalled pass.
func TestValidateCollection_VisitCallbackObservesEntries(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	if err := svc.SetProject("validate-visit", t.TempDir()); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	wsDir := t.TempDir()
	// Registered after both TempDirs so LIFO runs the close BEFORE their
	// RemoveAll: the open lexical index (.lockgate) fails Windows' TempDir
	// cleanup otherwise.
	t.Cleanup(func() { _ = svc.Close() })
	writeFileT(t, filepath.Join(wsDir, "file1.go"), "package main\n")
	writeFileT(t, filepath.Join(wsDir, "sub", "file2.go"), "package sub\n")
	writeFileT(t, filepath.Join(wsDir, ".gitignore"), "ignored.txt\n")
	writeFileT(t, filepath.Join(wsDir, "ignored.txt"), "ignored\n")

	seen := make(map[string]bool)
	if _, _, _, valErr := svc.ValidateCollection(context.Background(), wsDir, testIgnoreChecker(t, wsDir), false, func(p string) {
		seen[p] = true
	}); valErr != nil {
		t.Fatalf("ValidateCollection failed: %v", valErr)
	}
	for _, want := range []string{
		wsDir,
		filepath.Join(wsDir, "file1.go"),
		filepath.Join(wsDir, "sub"),
		filepath.Join(wsDir, "sub", "file2.go"),
		// Ignored entries are visited before being filtered — their stat is
		// part of the validation work a slow filesystem paces.
		filepath.Join(wsDir, ".gitignore"),
		filepath.Join(wsDir, "ignored.txt"),
	} {
		if !seen[want] {
			t.Errorf("visit callback missed %q; visited = %v", want, seen)
		}
	}
}

func TestValidateCollection(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("validate-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	// Create a workspace with files.
	wsDir := t.TempDir()
	file1 := filepath.Join(wsDir, "file1.go")
	file2 := filepath.Join(wsDir, "file2.go")
	if err := os.WriteFile(file1, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file2, []byte("package utils"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create files that should be ignored by the filtering logic. Now that
	// hardcoded default ignores are gone, these are excluded via .gitignore.
	if err := os.WriteFile(filepath.Join(wsDir, ".gitignore"), []byte("image.png\nbuild/\ngo.sum\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ignored extension-less file listed in .gitignore.
	ignoredByExt := filepath.Join(wsDir, "image.png")
	if err := os.WriteFile(ignoredByExt, []byte("fake png data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ignored directory ("build/" in .gitignore).
	buildDir := filepath.Join(wsDir, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "output.txt"), []byte("build output"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ignored file name ("go.sum" in .gitignore).
	if err := os.WriteFile(filepath.Join(wsDir, "go.sum"), []byte("checksum data"), 0o644); err != nil {
		t.Fatal(err)
	}

	hash1 := computeHash([]byte("package main"))
	hash2 := computeHash([]byte("package utils"))

	// Add documents that represent file1 (correct hash) and file2 (stale hash).
	docs := []chromem.Document{
		{
			ID:      DocumentID(file1, 0),
			Content: "package main",
			Metadata: map[string]string{
				"file_path":    file1,
				"file_name":    "file1.go",
				"content_hash": hash1, // matches current
				"start_line":   "1",
				"end_line":     "1",
				"language":     "go",
			},
		},
		{
			ID:      DocumentID(file2, 0),
			Content: "package utils",
			Metadata: map[string]string{
				"file_path":    file2,
				"file_name":    "file2.go",
				"content_hash": "stale_hash", // does NOT match current
				"start_line":   "1",
				"end_line":     "1",
				"language":     "go",
			},
		},
		{
			ID:      DocumentID("/deleted/file.go", 0),
			Content: "deleted content",
			Metadata: map[string]string{
				"file_path":    "/deleted/file.go",
				"file_name":    "file.go",
				"content_hash": "whatever",
				"start_line":   "1",
				"end_line":     "1",
				"language":     "go",
			},
		},
	}

	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), docs, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments failed: %v", err)
	}
	svc.ReleaseWriteLock()

	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), wsDir, testIgnoreChecker(t, wsDir), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection failed: %v", valErr)
	}

	// file2 should be stale (hash mismatch).
	if !containsPath(stale, file2) {
		t.Errorf("expected file2 in stale files, got %v", stale)
	}

	// file1 should not be stale.
	if containsPath(stale, file1) {
		t.Errorf("file1 should not be stale")
	}

	// /deleted/file.go should be in deleted.
	if !containsPath(deleted, "/deleted/file.go") {
		t.Errorf("expected /deleted/file.go in deleted files, got %v", deleted)
	}

	// Verify we have no false "new" for files already in collection.
	if containsPath(newFiles, file1) || containsPath(newFiles, file2) {
		t.Errorf("existing files should not be in newFiles, got %v", newFiles)
	}

	_ = hash2 // used for documentation clarity

	// Verify ignored files are not reported as new.
	for _, nf := range newFiles {
		base := filepath.Base(nf)
		if base == "image.png" || base == "output.txt" || base == "go.sum" {
			t.Errorf("ignored file should not be in newFiles: %s", nf)
		}
	}
}

func TestRebuildCollection(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("rebuild-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	// Add a document.
	doc := chromem.Document{
		ID:      "test:0",
		Content: "test content",
		Metadata: map[string]string{
			"file_path": "/test/file.go",
			"file_name": "file.go",
		},
	}
	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), []chromem.Document{doc}, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments failed: %v", err)
	}

	// Rebuild should create a fresh empty collection.
	if err := svc.RebuildCollection(context.Background()); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("RebuildCollection failed: %v", err)
	}
	svc.ReleaseWriteLock()

	if svc.current.collection == nil {
		t.Fatal("expected collection after rebuild")
	}
	if svc.current.collection.Count() != 0 {
		t.Errorf("expected empty collection after rebuild, got %d documents", svc.current.collection.Count())
	}
}

func TestServiceClose(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("close-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}

	if err := svc.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if svc.current.db != nil {
		t.Error("expected db to be nil after close")
	}
	if svc.current.collection != nil {
		t.Error("expected collection to be nil after close")
	}
}

func TestGitMonitor_NonGitDir(t *testing.T) {
	dir := t.TempDir()
	called := make(chan string, 1)
	monitor, err := NewGitMonitor(dir, func(branch string) {
		called <- branch
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Start should succeed but not watch anything.
	if err := monitor.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if monitor.CurrentBranchName() != DefaultBranch {
		t.Errorf("expected %q, got %q", DefaultBranch, monitor.CurrentBranchName())
	}

	if err := monitor.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

func TestGetCollectionFiles(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("files-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	// Empty collection.
	files, err := svc.GetCollectionFiles()
	if err != nil {
		t.Fatalf("GetCollectionFiles failed: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("expected empty map, got %d entries", len(files))
	}

	// Add documents from two files.
	docs := []chromem.Document{
		{
			ID:      "f1:0",
			Content: "chunk1 of file1",
			Metadata: map[string]string{
				"file_path":    "/src/file1.go",
				"content_hash": "hash1",
			},
		},
		{
			ID:      "f1:1",
			Content: "chunk2 of file1",
			Metadata: map[string]string{
				"file_path":    "/src/file1.go",
				"content_hash": "hash1",
			},
		},
		{
			ID:      "f2:0",
			Content: "chunk1 of file2",
			Metadata: map[string]string{
				"file_path":    "/src/file2.go",
				"content_hash": "hash2",
			},
		},
	}

	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), docs, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments failed: %v", err)
	}
	svc.ReleaseWriteLock()

	files, err = svc.GetCollectionFiles()
	if err != nil {
		t.Fatalf("GetCollectionFiles failed: %v", err)
	}

	if len(files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(files))
	}
	if files["/src/file1.go"] != "hash1" {
		t.Errorf("expected hash1 for file1.go, got %q", files["/src/file1.go"])
	}
	if files["/src/file2.go"] != "hash2" {
		t.Errorf("expected hash2 for file2.go, got %q", files["/src/file2.go"])
	}
}

func TestDeleteDocumentsByIDs(t *testing.T) {
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("delete-test", projectDir); err != nil {
		t.Fatalf("SetProject failed: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}

	docs := []chromem.Document{
		{
			ID:      "doc1",
			Content: "first document content for testing",
			Metadata: map[string]string{
				"file_path": "/test/a.go",
			},
		},
		{
			ID:      "doc2",
			Content: "second document content for testing",
			Metadata: map[string]string{
				"file_path": "/test/b.go",
			},
		},
	}

	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), docs, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments failed: %v", err)
	}

	if svc.current.collection.Count() != 2 {
		svc.ReleaseWriteLock()
		t.Fatalf("expected 2 documents, got %d", svc.current.collection.Count())
	}

	if err := svc.DeleteDocumentsByIDs(context.Background(), []string{"doc1"}); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("DeleteDocumentsByIDs failed: %v", err)
	}
	svc.ReleaseWriteLock()

	if svc.current.collection.Count() != 1 {
		t.Fatalf("expected 1 document after deletion, got %d", svc.current.collection.Count())
	}
}

func containsPath(paths []string, target string) bool {
	for _, p := range paths {
		if p == target {
			return true
		}
	}
	return false
}

// --- Hybrid search tests ---

// seedHybridService builds a persistent service with a lexical index,
// adds two documents (one matching query "main" via chromem, another
// matching the exact term "MatcherFactory" via bleve), and returns it.
func seedHybridService(t *testing.T) *Service {
	t.Helper()
	svc, err := NewService(ServiceConfig{
		// PersistPath removed
		EmbeddingFunc: fakeEmbeddingFunc(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("hybrid-proj", projectDir); err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch: %v", err)
	}

	mkDoc := func(id, path, name, content string) (chromem.Document, lexical.Doc) {
		return chromem.Document{
				ID:      id,
				Content: content,
				Metadata: map[string]string{
					"file_path":    path,
					"file_name":    name,
					"content_hash": id + "-hash",
					"start_line":   "1",
					"end_line":     "5",
					"language":     "go",
				},
			},
			lexical.Doc{
				ID:       id,
				FilePath: path,
				Language: "go",
				Content:  content,
			}
	}

	vec1, lex1 := mkDoc("f1:0", "/proj/main.go", "main.go", "func main() { fmt.Println(\"hello\") }")
	vec2, lex2 := mkDoc("f2:0", "/proj/matcher.go", "matcher.go", "type MatcherFactory struct { rules []Rule }")

	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(),
		[]chromem.Document{vec1, vec2},
		[]lexical.Doc{lex1, lex2},
	); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments: %v", err)
	}
	svc.ReleaseWriteLock()
	svc.SetReady(true)
	return svc
}

func TestHybridSearch_Modes(t *testing.T) {
	svc := seedHybridService(t)

	t.Run("hybrid fuses both sides", func(t *testing.T) {
		results, err := svc.HybridSearch(context.Background(), SearchOptions{
			Query: "MatcherFactory", TopK: 5, Mode: ModeHybrid,
		})
		if err != nil {
			t.Fatalf("HybridSearch: %v", err)
		}
		if len(results) == 0 {
			t.Fatal("expected non-empty results")
		}
		// Top result should be matcher.go (lexical exact match)
		if results[0].FileName != "matcher.go" {
			t.Errorf("expected matcher.go as top hybrid result, got %q", results[0].FileName)
		}
		if results[0].LexicalRank == 0 {
			t.Error("expected LexicalRank > 0 on hybrid hit")
		}
	})

	t.Run("vector-only mode only populates VectorRank", func(t *testing.T) {
		results, err := svc.HybridSearch(context.Background(), SearchOptions{
			Query: "main", TopK: 5, Mode: ModeVector,
		})
		if err != nil {
			t.Fatalf("vector search: %v", err)
		}
		if len(results) == 0 {
			t.Fatal("expected non-empty vector results")
		}
		for _, r := range results {
			if r.LexicalRank != 0 {
				t.Errorf("vector-only mode should not set LexicalRank, got %d", r.LexicalRank)
			}
		}
	})

	t.Run("lexical-only mode only populates LexicalRank", func(t *testing.T) {
		results, err := svc.HybridSearch(context.Background(), SearchOptions{
			Query: "MatcherFactory", TopK: 5, Mode: ModeLexical,
		})
		if err != nil {
			t.Fatalf("lexical search: %v", err)
		}
		if len(results) == 0 {
			t.Fatal("expected non-empty lexical results")
		}
		if results[0].FileName != "matcher.go" {
			t.Errorf("expected matcher.go, got %q", results[0].FileName)
		}
		for _, r := range results {
			if r.VectorRank != 0 {
				t.Errorf("lexical-only mode should not set VectorRank, got %d", r.VectorRank)
			}
		}
	})
}

func TestHybridSearch_FilePatternAppliedBeforeFusion(t *testing.T) {
	svc := seedHybridService(t)
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "MatcherFactory", TopK: 5, Mode: ModeHybrid, FilePattern: "**/main.go",
	})
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	for _, r := range results {
		if r.FileName != "main.go" {
			t.Errorf("FilePattern should filter out matcher.go, got %q", r.FileName)
		}
	}
}

func TestHybridSearch_MustMatchEnforced(t *testing.T) {
	svc := seedHybridService(t)
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "main MatcherFactory", TopK: 5, Mode: ModeHybrid,
		MustMatch: []string{"MatcherFactory"},
	})
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected at least one result")
	}
	for _, r := range results {
		if !strings.Contains(r.Content, "MatcherFactory") {
			t.Errorf("MustMatch not enforced on %q content %q", r.FileName, r.Content)
		}
	}
}

func TestHybridSearch_PlusSugarMergesIntoMustMatch(t *testing.T) {
	svc := seedHybridService(t)
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "function +MatcherFactory", TopK: 5, Mode: ModeHybrid,
	})
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	for _, r := range results {
		if !strings.Contains(r.Content, "MatcherFactory") {
			t.Errorf("+sugar must-match not enforced on %q", r.FileName)
		}
	}
}

func TestHybridSearch_AutoFallbackWhenLexicalEmpty(t *testing.T) {
	// In-memory service has no lexical index at all.
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	projectDir := t.TempDir() // register cleanup BEFORE svc.Close (t.Cleanup is LIFO)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("fallback-proj", projectDir); err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	if err := svc.SwitchBranch(context.Background(), "main"); err != nil {
		t.Fatalf("SwitchBranch: %v", err)
	}
	docs := []chromem.Document{{
		ID:      "x:0",
		Content: "hello world",
		Metadata: map[string]string{
			"file_path":    "/p/a.go",
			"file_name":    "a.go",
			"content_hash": "h",
			"start_line":   "1",
			"end_line":     "2",
			"language":     "go",
		},
	}}
	svc.AcquireWriteLock()
	if err := svc.AddDocuments(context.Background(), docs, nil); err != nil {
		svc.ReleaseWriteLock()
		t.Fatalf("AddDocuments: %v", err)
	}
	svc.ReleaseWriteLock()
	svc.SetReady(true)

	// Hybrid should auto-fall-back to vector (no error, results populated).
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "hello", TopK: 2, Mode: ModeHybrid,
	})
	if err != nil {
		t.Fatalf("hybrid with empty lexical should fall back, got err: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected vector fallback to return results")
	}

	// Explicit ModeLexical with an empty (but opened) lexical index returns
	// empty results, not an error — the index exists, it just has no documents.
	if results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "hello", TopK: 2, Mode: ModeLexical,
	}); err != nil {
		t.Fatalf("ModeLexical with empty lexical index should not error: %v", err)
	} else if len(results) != 0 {
		t.Errorf("expected empty results for ModeLexical with empty index, got %d", len(results))
	}
}

func TestMatchFilePathPattern(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		// Extension globs against absolute paths (the bug scenario).
		{"*.md absolute root", "*.md", "/Users/vkochetkov/Repositories/c0wrk/README.md", true},
		{"*.md absolute nested", "*.md", "/Users/vkochetkov/Repositories/c0wrk/specs/INDEX.md", true},
		{"*.go absolute nested", "*.go", "/Users/vkochetkov/Repositories/c0wrk/core/vectorindex/hybrid.go", true},
		{"*.go does not match .md", "*.go", "/Users/vkochetkov/Repositories/c0wrk/README.md", false},

		// Directory-prefix globs against absolute paths.
		{"src/** absolute", "src/**", "/Users/vkochetkov/Repositories/c0wrk/src/main.go", true},
		{"core/** absolute", "core/**", "/Users/vkochetkov/Repositories/c0wrk/core/vectorindex/hybrid.go", true},
		{"**/core/** absolute", "**/core/**", "/Users/vkochetkov/Repositories/c0wrk/core/vectorindex/hybrid.go", true},

		// **/ prefix patterns (already worked before the fix).
		{"**/*.md absolute", "**/*.md", "/Users/vkochetkov/Repositories/c0wrk/specs/INDEX.md", true},
		{"**/*.go absolute", "**/*.go", "/Users/vkochetkov/Repositories/c0wrk/core/vectorindex/hybrid.go", true},

		// Relative paths (still work).
		{"*.md relative root", "*.md", "README.md", true},
		{"*.md relative nested", "*.md", "specs/INDEX.md", true},
		{"src/** relative", "src/**", "src/main.go", true},

		// Exact filename.
		{"exact filename absolute", "README.md", "/Users/vkochetkov/Repositories/c0wrk/README.md", true},
		{"exact filename relative", "README.md", "README.md", true},

		// Non-matching.
		{"*.ts does not match .go", "*.ts", "/Users/vkochetkov/Repositories/c0wrk/src/main.go", false},
		{"test/** does not match src/", "test/**", "/Users/vkochetkov/Repositories/c0wrk/src/main.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := matchFilePathPattern(tt.pattern, tt.path)
			if got != tt.want {
				t.Errorf("matchFilePathPattern(%q, %q) = %v, want %v", tt.pattern, tt.path, got, tt.want)
			}
		})
	}
}

func TestHybridSearch_FilePatternSimpleGlob(t *testing.T) {
	// Verify that a simple extension glob like "*.go" (without **/ prefix)
	// matches files at any directory depth — the user-facing bug scenario.
	svc := seedHybridService(t)
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "MatcherFactory", TopK: 5, Mode: ModeHybrid, FilePattern: "*.go",
	})
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected results for *.go pattern, got none — simple glob should match absolute paths")
	}
	for _, r := range results {
		if !strings.HasSuffix(r.FileName, ".go") {
			t.Errorf("*.go pattern should only match .go files, got %q", r.FileName)
		}
	}
}

func TestHybridSearch_FilePatternDoesNotMatchWrongExtension(t *testing.T) {
	svc := seedHybridService(t)
	results, err := svc.HybridSearch(context.Background(), SearchOptions{
		Query: "MatcherFactory", TopK: 5, Mode: ModeHybrid, FilePattern: "*.md",
	})
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("*.md pattern should not match .go files, got %d results", len(results))
	}
}

// TestSearchNoWait_NeverBlocksOnReadiness pins the NoWait contract used by
// the single-wait search wiring (search_wait_timeout_ms): HybridSearchNoWait
// and BrowseWithFilterNoWait return ErrNotReady immediately when the index
// is not ready — never entering WaitReady — and delegate normally once it
// is. This is what closes the check-then-block race for callers that gate
// readiness themselves.
func TestSearchNoWait_NeverBlocksOnReadiness(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// A tight deadline proves the calls do not wait for it to expire.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := svc.HybridSearchNoWait(ctx, SearchOptions{Query: "x", Mode: ModeVector}); !errors.Is(err, ErrNotReady) {
		t.Fatalf("HybridSearchNoWait on not-ready index: got %v, want ErrNotReady", err)
	}
	if _, err := svc.BrowseWithFilterNoWait(ctx, 10, ""); !errors.Is(err, ErrNotReady) {
		t.Fatalf("BrowseWithFilterNoWait on not-ready index: got %v, want ErrNotReady", err)
	}
	if d := time.Since(start); d > 20*time.Millisecond {
		t.Errorf("NoWait forms took %v on a not-ready index; want immediate", d)
	}

	// Ready: both forms pass the readiness gate. This service has no
	// collection, so the ordinary no-collection error surfaces — proving the
	// gate was passed rather than the readiness check misfiring.
	svc.SetReady(true)
	if _, err := svc.HybridSearchNoWait(ctx, SearchOptions{Query: "x", Mode: ModeVector}); err == nil || errors.Is(err, ErrNotReady) {
		t.Fatalf("HybridSearchNoWait on ready index: got %v, want the ordinary no-collection error", err)
	}
	if _, err := svc.BrowseWithFilterNoWait(ctx, 10, ""); err == nil || errors.Is(err, ErrNotReady) {
		t.Fatalf("BrowseWithFilterNoWait on ready index: got %v, want the ordinary no-collection error", err)
	}
}

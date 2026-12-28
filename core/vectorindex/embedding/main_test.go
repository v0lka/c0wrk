package embedding

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// onnxEnvManagedForTests reports whether TestMain has taken ownership of the
// process-global ONNX Runtime environment for this test run. It is true only
// when EMBEDDING_TEST_LIBRARY_PATH is set, in which case the environment is
// initialized once before any test runs and destroyed once after all tests
// finish. When true, no individual test may destroy the environment — doing so
// would kill the shared singleton, which initONNXRuntime (sync.Once-guarded)
// can never reinitialize.
var onnxEnvManagedForTests bool

// normalizeAssetEnvPaths rewrites relative EMBEDDING_TEST_* asset paths in the
// process environment to module-root-absolute ones. go test executes this
// package's test binary with the working directory set to the package source
// directory, so a path typed relative to the module root (where make
// fetch-onnx places the assets, e.g. ".cache/libonnxruntime.dylib") would
// otherwise resolve against the package directory and fail to load. The
// variables are rewritten in place rather than resolved at one call site
// because the gated tests and benchmarks read them via os.Getenv directly.
func normalizeAssetEnvPaths() {
	root := moduleRootFromSource()
	for _, name := range []string{
		"EMBEDDING_TEST_LIBRARY_PATH",
		"EMBEDDING_TEST_MODEL_PATH",
		"EMBEDDING_TEST_TOKENIZER_PATH",
	} {
		value := os.Getenv(name)
		if value == "" {
			continue
		}
		if resolved := resolveAssetPath(value, root); resolved != value {
			_ = os.Setenv(name, resolved)
		}
	}
}

// resolveAssetPath returns the loadable interpretation of an asset path: a
// relative path that does not resolve from the current working directory is
// re-interpreted against moduleRoot. Resolution from the working directory
// wins over the module root (it is the only relative form that could ever load
// before this normalization existed), and a path that exists nowhere is
// returned unchanged so the failed load surfaces in the test that owns the
// path.
func resolveAssetPath(path, moduleRoot string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if fileExists(path) {
		return path
	}
	if moduleRoot != "" {
		if joined := filepath.Join(moduleRoot, path); fileExists(joined) {
			return joined
		}
	}
	return path
}

// moduleRootFromSource walks up from this file's compiled location to the
// nearest ancestor directory containing go.mod. Anchoring on the source
// location rather than the process working directory keeps the result
// independent of the directory the test binary was invoked from.
func moduleRootFromSource() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	dir := filepath.Dir(file)
	for {
		if fileExists(filepath.Join(dir, "go.mod")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// fileExists reports whether path names an existing file (symlinks are
// followed).
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestMain owns the ONNX Runtime environment lifecycle for the whole embedding
// test package.
//
// The ONNX Runtime environment is a process-global singleton: initONNXRuntime
// is guarded by sync.Once, so the first initialization is final and can never
// be repeated — even after destroyONNXRuntime has torn the environment down,
// subsequent init calls return the cached result without reinitializing. This
// makes any test that both initializes and destroys the environment mutually
// order-fragile with every other such test: whichever runs first kills the
// environment for the rest, so a later NewEmbedder or buildSessionOptions call
// fails against a dead environment.
//
// To make the suite order-independent, TestMain initializes the environment
// exactly once up front (when the shared library is available) and tears it
// down exactly once at the end. All ONNX-dependent tests then share a single
// live environment, and none of them destroys it — they release only their own
// session via closeSessionOnly. Tests that require a *missing* environment (the
// Embedder.Close error path) skip themselves via skipIfEnvManaged when
// onnxEnvManagedForTests is true, because that path is unreachable while the
// environment is alive.
func TestMain(m *testing.M) {
	normalizeAssetEnvPaths()
	libPath := os.Getenv("EMBEDDING_TEST_LIBRARY_PATH")
	if libPath != "" {
		onnxEnvManagedForTests = true
		// The result is cached by sync.Once; individual tests surface any
		// initialization failure through their own assertions.
		_ = initONNXRuntime(libPath)
	}

	code := m.Run()

	if onnxEnvManagedForTests {
		// Single teardown for the whole suite.
		_ = destroyONNXRuntime()
	}
	os.Exit(code)
}

// closeSessionOnly tears down an Embedder's session and session-options without
// destroying the process-global ONNX Runtime environment. It is the test-only
// counterpart of Embedder.Close for tests that share the environment managed by
// TestMain; production code must use Embedder.Close, which also destroys the
// global environment. Safe to call on a partially constructed Embedder.
func closeSessionOnly(e *Embedder) {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Mirror of Embedder.Close's teardown, minus the process-global
	// environment destroy: the session teardown runs as one job on the
	// embedder's ONNX thread (it touches the same CUDA context the sessions
	// were built on), and the runner is stopped right after so no CUDA test
	// leaves a locked OS thread behind. Safe on a partially constructed
	// Embedder: nil sessions, a nil bucket map, and a nil runner are all
	// handled, and a second call is a no-op.
	e.onORTThread(func() {
		if e.sess != nil {
			e.sess.destroy()
			e.sess = nil
		}
		if e.batchSess != nil {
			e.batchSess.destroy()
			e.batchSess = nil
		}
		for key, sess := range e.bucketSessions {
			sess.destroy()
			delete(e.bucketSessions, key)
		}
		if e.sessOpts != nil {
			_ = e.sessOpts.Destroy()
			e.sessOpts = nil
		}
	})
	if r := e.runner.Load(); r != nil {
		r.stop()
		e.runner.Store(nil)
	}
	e.closed = true
	e.tokenizer = nil
}

// skipIfEnvManaged skips tests that require a *missing* ONNX Runtime
// environment (the Embedder.Close error path). Such tests are unreachable while
// TestMain manages a live environment, because calling Close would destroy the
// shared singleton that initONNXRuntime cannot reinitialize.
func skipIfEnvManaged(t *testing.T) {
	t.Helper()
	if onnxEnvManagedForTests {
		t.Skip("ONNX environment is managed by TestMain; close-error path is unreachable while env is live")
	}
}

func TestResolveAssetPath(t *testing.T) {
	// Real directories: the module-root branch must exercise the same os.Stat
	// the production call uses, and t.TempDir is absolute on every platform.
	root := t.TempDir()
	relAsset := filepath.Join(".cache", "libonnxruntime.dylib")
	if err := os.MkdirAll(filepath.Join(root, ".cache"), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v, want nil", filepath.Join(root, ".cache"), err)
	}
	if err := os.WriteFile(filepath.Join(root, relAsset), nil, 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v, want nil", filepath.Join(root, relAsset), err)
	}

	tests := []struct {
		name       string
		path       string
		moduleRoot string
		want       string
	}{
		{
			name:       "empty path unchanged",
			path:       "",
			moduleRoot: root,
			want:       "",
		},
		{
			name:       "absolute path unchanged",
			path:       root,
			moduleRoot: "/unused-root",
			want:       root,
		},
		{
			name:       "path resolving from working directory unchanged",
			path:       ".",
			moduleRoot: root,
			want:       ".",
		},
		{
			name:       "relative path resolves against module root",
			path:       relAsset,
			moduleRoot: root,
			want:       filepath.Join(root, relAsset),
		},
		{
			name:       "path existing nowhere unchanged",
			path:       "no-such-asset-4b1c",
			moduleRoot: root,
			want:       "no-such-asset-4b1c",
		},
		{
			name:       "empty module root leaves relative path unchanged",
			path:       relAsset,
			moduleRoot: "",
			want:       relAsset,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveAssetPath(tt.path, tt.moduleRoot)
			if got != tt.want {
				t.Errorf("resolveAssetPath(%q, %q) = %q, want %q", tt.path, tt.moduleRoot, got, tt.want)
			}
		})
	}
}

func TestModuleRootFromSource(t *testing.T) {
	root := moduleRootFromSource()
	if root == "" {
		t.Fatal("moduleRootFromSource() = \"\", want the module root directory")
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("moduleRootFromSource() = %q, want a directory containing go.mod: %v", root, err)
	}
}

func TestNormalizeAssetEnvPaths(t *testing.T) {
	// "go.mod" does not exist in the package working directory but does exist
	// at the module root, so it must be rewritten to the module-root path.
	t.Setenv("EMBEDDING_TEST_LIBRARY_PATH", "go.mod")
	t.Setenv("EMBEDDING_TEST_MODEL_PATH", "")
	t.Setenv("EMBEDDING_TEST_TOKENIZER_PATH", "")

	normalizeAssetEnvPaths()

	root := moduleRootFromSource()
	if root == "" {
		t.Fatal("moduleRootFromSource() = \"\", want the module root directory")
	}
	want := filepath.Join(root, "go.mod")
	if got := os.Getenv("EMBEDDING_TEST_LIBRARY_PATH"); got != want {
		t.Errorf("EMBEDDING_TEST_LIBRARY_PATH after normalizeAssetEnvPaths() = %q, want %q", got, want)
	}
}

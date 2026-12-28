package embedding

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoreMLCacheKey(t *testing.T) {
	model := []byte{8, 1, 2}
	key := coreMLCacheKey(model, "v1")
	if key == "" || key != coreMLCacheKey(bytes.Clone(model), "v1") {
		t.Errorf("coreMLCacheKey(%v, v1) = %q, want stable nonempty key", model, key)
	}
	if key == coreMLCacheKey(model, "v2") || key == coreMLCacheKey([]byte{8, 1, 3}, "v1") || key == coreMLCacheKey([]byte{4, 1, 2}, "v1") {
		t.Error("coreMLCacheKey reused a key after changing runtime or specialized model bytes")
	}
}

func TestCoreMLCachePublishAndReuse(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	final := filepath.Join(root, "key")
	logger := slog.New(slog.DiscardHandler)
	_, err := withCoreMLCache(root, "key", logger, func(dir string) (*onnxSession, error) {
		if dir != final {
			t.Fatalf("withCoreMLCache(cold) = %q, want stable path %q", dir, final)
		}
		_, err := withCoreMLCache(root, "key", logger, func(other string) (*onnxSession, error) {
			if other != "" {
				t.Errorf("withCoreMLCache(during compilation) = %q, want no cache", other)
			}
			return &onnxSession{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "model"), []byte("complete"), 0o600); err != nil {
			t.Fatal(err)
		}
		return &onnxSession{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = withCoreMLCache(root, "key", logger, func(dir string) (*onnxSession, error) {
		b, err := os.ReadFile(filepath.Join(dir, "model"))
		if dir != final || err != nil || string(b) != "complete" {
			t.Errorf("withCoreMLCache(warm) = %q, %q, %v; want %q, complete, nil", dir, b, err, final)
		}
		return &onnxSession{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreMLCacheRetry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	calls := 0
	want := &onnxSession{}
	got, err := withCoreMLCache(root, "key", logger, func(dir string) (*onnxSession, error) {
		calls++
		if dir != "" {
			return nil, errors.New("test cache failure")
		}
		return want, nil
	})
	if err != nil || got != want || calls != 2 || strings.Count(log.String(), "level=WARN") != 1 || !strings.Contains(log.String(), "test cache failure") {
		t.Errorf("withCoreMLCache(failure) success=%t, err=%v, calls=%d, log=%q; want success after one warning and retry", got == want, err, calls, log.String())
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("ReadDir(after failure) = %v, %v; want empty cache, nil", entries, err)
	}
}

func TestCoreMLCacheRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "key")); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("session failure")
	_, err := withCoreMLCache(root, "key", slog.New(slog.DiscardHandler), func(dir string) (*onnxSession, error) {
		if dir != "" {
			t.Errorf("withCoreMLCache(symlink) = %q, want no cache", dir)
		}
		return nil, failure
	})
	if !errors.Is(err, failure) {
		t.Errorf("withCoreMLCache(symlink) error = %v, want %v", err, failure)
	}
}

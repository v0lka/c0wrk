//go:build windows

package toolmanager

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"golang.org/x/sys/windows"
)

func TestIsTransientRemoveError(t *testing.T) {
	tests := map[string]struct {
		err  error
		want bool
	}{
		"sharing violation": {&fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: windows.ERROR_SHARING_VIOLATION}, true},
		"access denied":     {&fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: windows.ERROR_ACCESS_DENIED}, true},
		"lock violation":    {&fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: windows.ERROR_LOCK_VIOLATION}, true},
		"file not found":    {&fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: windows.ERROR_FILE_NOT_FOUND}, false},
		"not an errno":      {errors.New("boom"), false},
		"nil":               {nil, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := isTransientRemoveError(tt.err); got != tt.want {
				t.Errorf("isTransientRemoveError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestRemoveWithTransientRetry(t *testing.T) {
	t.Run("transient refusals are retried until success", func(t *testing.T) {
		calls := 0
		remove := func(path string) error {
			calls++
			if calls < 3 {
				return &fs.PathError{Op: "remove", Path: path, Err: windows.ERROR_SHARING_VIOLATION}
			}
			return nil
		}
		if err := removeWithTransientRetry(context.Background(), `C:\t\rg.exe`, remove); err != nil {
			t.Fatalf("removeWithTransientRetry: %v", err)
		}
		if calls != 3 {
			t.Errorf("calls = %d, want 3 (two transient refusals retried)", calls)
		}
	})
	t.Run("non-transient failure fails fast", func(t *testing.T) {
		boom := errors.New("boom")
		calls := 0
		remove := func(string) error {
			calls++
			return boom
		}
		if err := removeWithTransientRetry(context.Background(), `C:\t\rg.exe`, remove); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1 (no retry for non-transient failures)", calls)
		}
	})
	t.Run("vanished file is success", func(t *testing.T) {
		remove := func(string) error {
			return &fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: fs.ErrNotExist}
		}
		if err := removeWithTransientRetry(context.Background(), `C:\t\rg.exe`, remove); err != nil {
			t.Fatalf("err = %v, want nil (a vanished file is idempotent success)", err)
		}
	})
	t.Run("exhausted retries surface the last error", func(t *testing.T) {
		calls := 0
		sharing := &fs.PathError{Op: "remove", Path: `C:\t\rg.exe`, Err: windows.ERROR_SHARING_VIOLATION}
		remove := func(string) error {
			calls++
			return sharing
		}
		if err := removeWithTransientRetry(context.Background(), `C:\t\rg.exe`, remove); !errors.Is(err, sharing) {
			t.Fatalf("err = %v, want the last removal error %v", err, sharing)
		}
		if calls != removeTransientAttempts {
			t.Errorf("calls = %d, want %d (bounded attempts)", calls, removeTransientAttempts)
		}
	})
}

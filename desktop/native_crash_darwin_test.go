package desktop

import (
	"bytes"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/crashlog"
)

func TestReportNativeCrash(t *testing.T) {
	const previous = crashlog.RunBannerPrefix + "123 version=test ===\n"
	current := crashlog.RunBannerPrefix + strconv.Itoa(os.Getpid()) + " version=test ===\n"
	const head = "SIGSEGV: segmentation violation\nPC=private-marker\nsignal arrived during cgo execution\n\ngoroutine 1 gp=example:\nruntime.cgocall()\n"
	const frame = "github.com/wailsapp/wails/v2/internal/frontend/desktop/darwin._Cfunc_RunMainLoop()\n"
	const fault = previous + head + frame
	for _, tc := range []struct {
		name string
		data string
		warn bool
	}{
		{"main loop", fault + current, true},
		{"other goroutine", previous + head + "\ngoroutine 2 [syscall]:\n" + frame + current, false},
		{"clean", fault + crashlog.ExitBannerPrefix + "0\n" + current, false},
		{"older", fault + previous + current, false},
		{"current", previous + current + head + frame, false},
		{"wrong pid", fault + crashlog.RunBannerPrefix + "0 version=test ===\n", false},
		{"rotated", head + frame + current, false},
		{"outside tail", fault + strings.Repeat("x", nativeCrashTailLimit) + current, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(crashlog.StderrLogPath(dir), []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			reportNativeCrash(slog.New(slog.NewTextHandler(&buf, nil)), dir)
			got := buf.String()
			if !tc.warn {
				if got != "" {
					t.Errorf("reportNativeCrash logged %q, want silence", got)
				}
				return
			}
			if strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "Wails RunMainLoop") || strings.Contains(got, "private-marker") {
				t.Errorf("reportNativeCrash logged %q, want one sanitized main-loop warning", got)
			}
		})
	}
}

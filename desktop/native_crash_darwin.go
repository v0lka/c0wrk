package desktop

import (
	"bytes"
	"log/slog"
	"os"
	"strconv"
	"syscall"

	"github.com/v0lka/c0wrk/backend/crashlog"
	"github.com/v0lka/fl1nt/safeio"
)

const nativeCrashTailLimit = 1 << 20

// reportNativeCrash only classifies existing evidence (specs/domains/crash-logging.md).
func reportNativeCrash(log *slog.Logger, logDir string) {
	f, err := safeio.OpenFileNoFollow(crashlog.StderrLogPath(logDir), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return
	}
	size := min(info.Size(), nativeCrashTailLimit)
	tail := make([]byte, size)
	if _, err := f.ReadAt(tail, info.Size()-size); err != nil {
		return
	}
	if previousMainLoopFault(tail) {
		log.Warn("previous stderr segment shows SIGSEGV during cgo in Wails RunMainLoop; check macOS DiagnosticReports for native frames")
	}
}

func previousMainLoopFault(tail []byte) bool {
	banner := []byte(crashlog.RunBannerPrefix)
	current := bytes.LastIndex(tail, banner)
	if current < 0 || !bytes.HasPrefix(tail[current:], []byte(crashlog.RunBannerPrefix+strconv.Itoa(os.Getpid())+" ")) {
		return false
	}
	start := bytes.LastIndex(tail[:current], banner)
	if start < 0 {
		return false
	}
	prev := tail[start:current]
	if bytes.Contains(prev, []byte(crashlog.ExitBannerPrefix)) {
		return false
	}
	_, dump, ok := bytes.Cut(prev, []byte("\nSIGSEGV: segmentation violation\nPC="))
	if !ok {
		return false
	}
	_, stack, ok := bytes.Cut(dump, []byte("\nsignal arrived during cgo execution\n\ngoroutine 1 "))
	if !ok {
		return false
	}
	// Other goroutines can show an idle main loop even for unrelated faults.
	first, _, _ := bytes.Cut(stack, []byte("\n\n"))
	return bytes.Contains(first, []byte("\ngithub.com/wailsapp/wails/v2/internal/frontend/desktop/darwin._Cfunc_RunMainLoop()\n"))
}

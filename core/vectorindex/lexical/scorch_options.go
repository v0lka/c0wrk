package lexical

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/blevesearch/bleve/v2/index/scorch"
)

// scorchAsyncErrorCallbackName keys this package's entry in scorch's
// process-global async-error callback registry; every writer open passes it
// so scorch routes background errors to reportScorchAsyncError.
const scorchAsyncErrorCallbackName = "c0wrk-lexical"

// Storm thresholds of the terminal state (ADR-167). Scorch reports every
// background failure through ONE callback and classifies none of them, so
// the terminal state is inferred from the report rate: stormThreshold
// reports inside stormWindow on ONE index is a storm — a background loop
// failing faster than any real workload feeds it is wedged, not busy. A
// background-loop panic (scorch.ErrAsyncPanic) is terminal on its own: the
// goroutine is gone and nothing in scorch restarts it.
const (
	stormThreshold = 5
	stormWindow    = time.Second
)

// stormNow is the clock the storm window reads — a var so tests move it
// deterministically instead of sleeping; production never reassigns it.
var stormNow = time.Now

// scorchStoreDir is the segment directory bleve puts under the index dir:
// bleve hands scorch `indexStorePath(dir)` — <dir>/store — as its path
// (bleve index_impl.go), so scorch's async callback reports THAT path and
// resolves its segment references relative to it. The two consumers are
// the storm registry key and the open-time reference check.
const scorchStoreDir = "store"

// indexDirOf normalizes the path scorch reports an async error for into the
// index directory the registry keys on — the same filepath.Clean(dir)
// Open attaches the writer under.
func indexDirOf(path string) string {
	clean := filepath.Clean(path)
	if filepath.Base(clean) == scorchStoreDir {
		return filepath.Dir(clean)
	}
	return clean
}

// init registers the async-error sink before any open: scorch's registry
// contract requires init-time registration (the name lookup at construction
// silently yields nil otherwise).
func init() {
	scorch.RegistryAsyncErrorCallbacks[scorchAsyncErrorCallbackName] = reportScorchAsyncError
}

// asyncErrMu guards asyncErrSink and asyncErrLog: scorch fires the callback
// from its own background goroutines, so the test-installed swap must
// synchronize with them. A nil sink means the default slog reporting; a nil
// log means slog.Default().
var (
	asyncErrMu   sync.RWMutex
	asyncErrSink func(err error, path string)
	asyncErrLog  *slog.Logger
)

// asyncErrLogger returns the process-level logger the default reporting
// path writes through (the sink is init-registered with no instance to
// carry a logger — the top-level boundary slog.Default() is meant for).
func asyncErrLogger() *slog.Logger {
	asyncErrMu.RLock()
	log := asyncErrLog
	asyncErrMu.RUnlock()
	if log == nil {
		return slog.Default()
	}
	return log
}

// reportScorchAsyncError is the sink scorch background loops report through:
// without a registered callback their panics and persistent errors vanish
// into stats counters, and a dead background loop is undiagnosable from a
// dump alone (specs/decisions/130-lexical-scorch-persister-deadlock.md).
//
// The storm accounting (ADR-167) runs BEFORE the test seam, so a swapped
// sink never suppresses the terminal state. Below the threshold a report
// logs at Warn through logScorchAsyncError; at the threshold (or on any
// panic) the index goes terminal — ONE Error line, the writer closed, the
// dir marked for the rebuild-on-open — and later reports of the same storm
// log nothing more.
func reportScorchAsyncError(err error, path string) {
	entry, terminal, first := storms.record(indexDirOf(path), err)
	if terminal {
		if first {
			terminateScorchWriter(entry, err)
		}
		return
	}
	asyncErrMu.RLock()
	sink := asyncErrSink
	asyncErrMu.RUnlock()
	if sink != nil {
		sink(err, path)
		return
	}
	logScorchAsyncError(asyncErrLogger(), err, path)
}

// logScorchAsyncError is the default reporting: a background-loop panic
// kills its goroutine outright, so it logs at Error; other background
// errors (persist retries, cleanup failures) log at Warn. On the default
// path only the sub-threshold reports reach it — a panic is terminal the
// moment it arrives and takes the storm's single Error line instead.
func logScorchAsyncError(log *slog.Logger, err error, path string) {
	level := slog.LevelWarn
	if errors.Is(err, scorch.ErrAsyncPanic) {
		level = slog.LevelError
	}
	log.Log(context.Background(), level, "scorch background error",
		"path", path, "error", err)
}

// scorchOptions returns the runtime options every writer open carries. The
// persister options disable scorch's merger-catch-up pause entirely — the
// pause is the one wait in scorch with no termination guarantee, and a dead
// mergerLoop goroutine turns it into a permanent write hang
// (specs/decisions/130-lexical-scorch-persister-deadlock.md). Keys must match
// scorch's persisterOptions field names: bleve JSON-round-trips the value.
func scorchOptions() map[string]interface{} {
	return map[string]interface{}{
		"scorchPersisterOptions": map[string]interface{}{
			"PersisterNapTimeMSec":      0,
			"PersisterNapUnderNumFiles": math.MaxInt,
		},
		"asyncErrorCallbackName": scorchAsyncErrorCallbackName,
	}
}

// createScorchOptions is the kvconfig a fresh index is CREATED with: only
// the async-error callback name (ADR-167). It must ride the create — a
// create with a nil kvconfig resolves no callback (scorch's `onAsyncError`
// is nil, `fireAsyncError` a no-op), so a fresh index and every index the
// storm quarantine rebuilds would run with no background-error sink, the
// terminal state could never trip on them, and a persister failing on every
// tick would let the leg silently diverge from disk. The persister options
// stay out of the create: their math.MaxInt does not survive the meta's
// float64 round-trip (scorchOptions() applies them per writer open). A
// plain callback name round-trips losslessly into the meta and merges
// identically on reopen. Built by openOrCreate.
func createScorchOptions() map[string]interface{} {
	return map[string]interface{}{
		"asyncErrorCallbackName": scorchAsyncErrorCallbackName,
	}
}

// storms is the process-level registry of lexical index directories the
// async-error terminal state concerns (ADR-167): the live writer per dir
// (so the sink can close the index a storm names) and the terminal mark (so
// the next open quarantines and rebuilds instead of reopening a store its
// own background loops abandoned). Process-level by design — the mark
// outlives the closed writer until the next open consumes it; a restart
// loses it, and the ADR-120/ADR-140 ladder then owns the on-disk state.
var storms stormRegistry

type stormRegistry struct {
	mu   sync.Mutex
	dirs map[string]*stormEntry
}

// stormEntry is one directory's storm accounting. times is the sliding
// window of report instants (bounded by stormThreshold); terminal flips
// once and stays; writer is the live bleveIndex while one is open.
type stormEntry struct {
	dir      string
	times    []time.Time
	terminal bool
	writer   *bleveIndex
	// done is closed once the terminal close finished; nil until terminal.
	done chan struct{}
}

// attach registers w as dir's live writer so a storm can close it. It
// reports whether the entry is ALREADY terminal: scorch starts its
// background loops inside the constructor, so a storm can trip while the
// open that owns w is still running — before there was a writer for the
// sink to close. The Error line was spent when the entry flipped; the
// caller owes the close.
func (r *stormRegistry) attach(dir string, w *bleveIndex) (terminal bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entryLocked(dir)
	e.writer = w
	return e.terminal
}

// detach forgets w as dir's live writer (Close). The terminal mark stays —
// only the next open consumes it; a non-terminal entry dies with its
// writer so branch switches cannot accumulate idle accounting.
func (r *stormRegistry) detach(dir string, w *bleveIndex) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.dirs[dir]
	if e == nil || e.writer != w {
		return
	}
	e.writer = nil
	if !e.terminal {
		delete(r.dirs, dir)
	}
}

// record accounts one background report against dir. It returns the entry,
// whether the entry is TERMINAL as of this report (read under the lock, so
// the caller never touches the flag itself), and whether THIS report flipped
// it terminal — the one caller that owes the Error line and the close. A
// panic is terminal at once; otherwise stormThreshold reports within
// stormWindow are. Reports after the flip change nothing.
func (r *stormRegistry) record(dir string, err error) (entry *stormEntry, terminal, first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entryLocked(dir)
	if e.terminal {
		return e, true, false
	}
	now := stormNow()
	live := e.times[:0]
	for _, t := range e.times {
		if now.Sub(t) <= stormWindow {
			live = append(live, t)
		}
	}
	live = append(live, now)
	e.times = live
	if !errors.Is(err, scorch.ErrAsyncPanic) && len(e.times) < stormThreshold {
		return e, false, false
	}
	e.terminal = true
	e.done = make(chan struct{})
	return e, true, true
}

// marked reports whether dir is a storm-terminated directory the next open
// must quarantine and rebuild.
func (r *stormRegistry) marked(dir string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dirs[dir] != nil && r.dirs[dir].terminal
}

// clear forgets dir's terminal mark: the store was quarantined and rebuilt
// (or no longer exists), so later opens treat the directory as ordinary.
func (r *stormRegistry) clear(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.dirs, dir)
}

func (r *stormRegistry) entryLocked(dir string) *stormEntry {
	if r.dirs == nil {
		r.dirs = make(map[string]*stormEntry)
	}
	e := r.dirs[dir]
	if e == nil {
		e = &stormEntry{dir: dir}
		r.dirs[dir] = e
	}
	return e
}

// terminateScorchWriter is the terminal state's one action (ADR-167): ONE
// Error line naming the directory and the storm, then the live writer is
// closed from a separate goroutine. The goroutine is mandatory — the
// callback runs on the very loop that reported the failure, and bleve's
// Close joins scorch's background loops, so closing in place would make
// that loop wait for itself. The directory stays marked in the registry;
// the next open quarantines and rebuilds it.
func terminateScorchWriter(entry *stormEntry, err error) {
	log := asyncErrLogger()
	storms.mu.Lock()
	w := entry.writer
	reports := len(entry.times)
	storms.mu.Unlock()
	log.Error("scorch background error storm: lexical index closed, it will be rebuilt on next open",
		"path", entry.dir, "reports", reports, "panic", errors.Is(err, scorch.ErrAsyncPanic), "last_error", err)
	if w == nil {
		close(entry.done)
		return
	}
	go func() {
		defer close(entry.done)
		if closeErr := w.closeTerminated(); closeErr != nil {
			log.Warn("closing the storm-terminated lexical index", "path", entry.dir, "error", closeErr)
		}
	}()
}

// quarantineStormDamaged removes the store a storm terminated, under the
// exclusive gate the open already holds, so the open rebuilds the index
// from scratch in its place (the ADR-140 sense of quarantine: the damaged
// construct is removed and rebuilt, never reopened). Every entry goes
// except the gate sentinel — the open holds its flock, and keeping the file
// keeps that lock the lock of the directory bleve is about to write.
func quarantineStormDamaged(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var firstErr error
	for _, entry := range entries {
		if entry.Name() == gateFileName {
			continue
		}
		if err := root.RemoveAll(entry.Name()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

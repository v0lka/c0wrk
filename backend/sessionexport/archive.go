package sessionexport

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/v0lka/sp4rk/pathutil"
	"github.com/v0lka/sp4rk/safeio"
)

// WriteArchive serializes snap into w as the ADR-140 ZIP layout, mirroring
// the on-disk subtrees named in dirs (images/, dumps/, temp/, plans/, logs/,
// workspace/) when the manifest's options request them and the source
// directories are non-empty. Source files are read no-follow and STREAMED
// into their zip entries in bounded chunks — a mirrored file is never
// buffered whole, so peak memory stays chunk-sized regardless of file size —
// and a source file beyond MaxMirrorFileSize fails the whole write; a
// symlink entry is skipped with a warning, never dereferenced (the fork's
// image-copy rule). Mirrored bytes travel verbatim — compressed log/dump
// artifacts are never re-encoded. Returns the uncompressed bytes written
// plus non-fatal warnings; a cap breach fails the whole write.
func WriteArchive(w io.Writer, snap *Snapshot, dirs SourceDirs) (written int64, warnings []string, err error) {
	if snap == nil {
		return 0, nil, errors.New("snapshot is required")
	}
	opts := snap.Manifest.Options
	// The caller's snapshot is read-only input: the write-side manifest
	// fields (schema stamp, export time, counts) land on a local copy, so
	// WriteArchive can be called with a snapshot the caller keeps using.
	manifest := snap.Manifest
	manifest.SchemaVersion = SchemaVersion
	manifest.SchemaMinor = SchemaMinor
	manifest.ExportedAt = time.Now().UTC().Format(time.RFC3339)
	manifest.Counts = map[string]int{
		"messages":    len(snap.Messages),
		"tasks":       len(snap.Tasks),
		"task_steps":  countSteps(snap.Tasks),
		"work_dirs":   len(snap.WorkDirs),
		"terminal":    len(snap.Terminal),
		"bookmarks":   len(snap.Bookmarks),
		"suggestions": len(snap.Suggestions),
	}
	if snap.Review != nil {
		manifest.Counts["review_comments"] = len(snap.Review.Comments)
	}
	// Mirrored-subtree file counts (the import dialog's availability hints)
	// must be in the manifest entry, which is written first, so they are
	// pre-counted with the same regular-file/no-symlink rule mirrorTree
	// applies. A file that vanishes between count and mirror fails the whole
	// write, so a successful archive carries exact counts.
	for _, c := range []struct {
		requested bool
		src       string
		key       string
	}{
		{opts.IncludeTemp, dirs.Temp, "temp_files"},
		{opts.IncludePlans, dirs.Plans, "plans_files"},
		{opts.IncludeLogs, dirs.Logs, "logs_files"},
		{opts.IncludeWorkspace, dirs.Workspace, "workspace_files"},
	} {
		if c.requested {
			manifest.Counts[c.key] = countTreeFiles(c.src)
		}
	}

	zw := zip.NewWriter(w)

	cw := &countingWriter{}
	writeEntry := func(name string, encode func(io.Writer) error) error {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		f, err := zw.CreateHeader(hdr)
		if err != nil {
			return fmt.Errorf("create entry %q: %w", name, err)
		}
		cw.w, cw.n = f, 0
		if err := encode(cw); err != nil {
			return fmt.Errorf("encode entry %q: %w", name, err)
		}
		written += cw.n
		if written > MaxTotalUncompressed {
			return fmt.Errorf("archive exceeds the %d byte total cap", MaxTotalUncompressed)
		}
		return nil
	}
	writeJSON := func(name string, v any) error {
		return writeEntry(name, func(w io.Writer) error {
			return json.NewEncoder(w).Encode(v)
		})
	}
	writeJSONL := func(name string, each func(func(any) error) error) error {
		return writeEntry(name, func(w io.Writer) error {
			enc := json.NewEncoder(w)
			return each(func(v any) error { return enc.Encode(v) })
		})
	}

	if err := writeJSON(ManifestFileName, manifest); err != nil {
		return written, warnings, err
	}
	if err := writeJSON(SessionFileName, snap.Session); err != nil {
		return written, warnings, err
	}
	if err := writeJSONL(MessagesFileName, func(put func(any) error) error {
		for i := range snap.Messages {
			if err := put(snap.Messages[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return written, warnings, err
	}
	if err := writeJSON(TasksFileName, struct {
		Tasks []taskArchiveEntry `json:"tasks"`
	}{taskEntries(snap.Tasks)}); err != nil {
		return written, warnings, err
	}
	if err := writeJSONL(TaskStepsFileName, func(put func(any) error) error {
		for t := range snap.Tasks {
			for s := range snap.Tasks[t].Steps {
				if err := put(taskStepEntry{TaskRef: snap.Tasks[t].SourceTaskID, Step: snap.Tasks[t].Steps[s]}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return written, warnings, err
	}
	if err := writeJSONL(WorkDirsFileName, func(put func(any) error) error {
		for i := range snap.WorkDirs {
			if err := put(snap.WorkDirs[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return written, warnings, err
	}
	if opts.IncludeTerminal {
		if err := writeJSONL(TerminalFileName, func(put func(any) error) error {
			for i := range snap.Terminal {
				if err := put(snap.Terminal[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return written, warnings, err
		}
	}
	if opts.IncludeBookmarks {
		if err := writeJSONL(BookmarksFileName, func(put func(any) error) error {
			for i := range snap.Bookmarks {
				if err := put(snap.Bookmarks[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return written, warnings, err
		}
	}
	if opts.IncludeSuggestions {
		if err := writeJSONL(SuggestionsFileName, func(put func(any) error) error {
			for i := range snap.Suggestions {
				if err := put(snap.Suggestions[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return written, warnings, err
		}
	}
	if snap.Review != nil {
		if err := writeJSON(ReviewFileName, snap.Review); err != nil {
			return written, warnings, err
		}
	}

	// Mirrored subtrees, gated by their options: each is mirrored only when
	// its option is on (appendMirror no-ops on an empty source path).
	for _, m := range []struct {
		requested bool
		src       string
		prefix    string
	}{
		{opts.IncludeImages, dirs.Images, ImagesDirName},
		{opts.IncludeDumps, dirs.Dumps, DumpsDirName},
		{opts.IncludeTemp, dirs.Temp, TempDirName},
		{opts.IncludePlans, dirs.Plans, PlansDirName},
		{opts.IncludeLogs, dirs.Logs, LogsDirName},
		{opts.IncludeWorkspace, dirs.Workspace, WorkspaceDirName},
	} {
		if !m.requested {
			continue
		}
		var werr error
		warnings, _, werr = appendMirror(warnings, m.src, m.prefix, writeEntry)
		if werr != nil {
			return written, warnings, werr
		}
	}

	if err := zw.Close(); err != nil {
		return written, warnings, fmt.Errorf("close archive: %w", err)
	}
	return written, warnings, nil
}

// appendMirror mirrors one directory subtree into the archive under prefix,
// returning the count of mirrored files alongside the warnings. Each file
// streams into its zip entry through a bounded copy — mirrorTree's size
// precheck plus this limit keep a file growing between the two from
// silently passing the cap.
func appendMirror(warnings []string, src, prefix string, writeEntry func(name string, encode func(io.Writer) error) error) (warningsOut []string, count int, err error) {
	more, mirrorErr := mirrorTree(src, func(rel string, r io.ReadCloser) error {
		count++
		return writeEntry(prefix+"/"+rel, func(w io.Writer) error {
			n, werr := io.Copy(w, io.LimitReader(r, maxMirrorFileSize+1))
			if werr != nil {
				return werr
			}
			if n > maxMirrorFileSize {
				return fmt.Errorf("%s/%s exceeds the %d byte mirror cap", prefix, rel, maxMirrorFileSize)
			}
			return nil
		})
	})
	return append(warnings, more...), count, mirrorErr
}

// countTreeFiles counts the regular, non-symlink files mirrorTree would
// mirror under src, without reading their contents. A missing or empty
// directory counts zero; symlinks are excluded exactly like mirrorTree
// skips them (WalkDir never follows symlinks, and a symlinked root yields a
// non-regular entry). Walk errors are tolerated: the count is advisory, and
// any file mirrorTree itself cannot read fails the whole write below.
func countTreeFiles(src string) int {
	if src == "" {
		return 0
	}
	if _, err := os.Lstat(src); err != nil {
		return 0
	}
	n := 0
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// taskStepEntry keeps task_steps rows correlated with their source task in
// the flat task_steps.jsonl file.
type taskStepEntry struct {
	TaskRef string      `json:"task_ref"`
	Step    TaskStepRow `json:"step"`
}

// taskArchiveEntry is the tasks.json row shape: the task snapshot minus the
// steps, which live only in task_steps.jsonl (one row per step, correlated
// by task_ref) so a step-heavy session does not inflate a single JSON file.
type taskArchiveEntry struct {
	SourceTaskID string          `json:"source_task_id"`
	Task         TaskRow         `json:"task"`
	Facts        *JSONRow        `json:"facts,omitempty"`
	Attachments  *JSONRow        `json:"attachments,omitempty"`
	Trajectory   *JSONRow        `json:"trajectory,omitempty"`
	GoalState    *JSONRow        `json:"goal_state,omitempty"`
	E2SState     *JSONRow        `json:"e2s_state,omitempty"`
	Mentions     []string        `json:"mentions,omitempty"`
	Delegations  []DelegationRow `json:"delegations,omitempty"`
}

func taskEntries(tasks []TaskSnapshot) []taskArchiveEntry {
	out := make([]taskArchiveEntry, 0, len(tasks))
	for i := range tasks {
		out = append(out, taskArchiveEntry{
			SourceTaskID: tasks[i].SourceTaskID,
			Task:         tasks[i].Task,
			Facts:        tasks[i].Facts,
			Attachments:  tasks[i].Attachments,
			Trajectory:   tasks[i].Trajectory,
			GoalState:    tasks[i].GoalState,
			E2SState:     tasks[i].E2SState,
			Mentions:     tasks[i].Mentions,
			Delegations:  tasks[i].Delegations,
		})
	}
	return out
}

func taskSnapshots(entries []taskArchiveEntry) []TaskSnapshot {
	out := make([]TaskSnapshot, 0, len(entries))
	for i := range entries {
		out = append(out, TaskSnapshot{
			SourceTaskID: entries[i].SourceTaskID,
			Task:         entries[i].Task,
			Facts:        entries[i].Facts,
			Attachments:  entries[i].Attachments,
			Trajectory:   entries[i].Trajectory,
			GoalState:    entries[i].GoalState,
			E2SState:     entries[i].E2SState,
			Mentions:     entries[i].Mentions,
			Delegations:  entries[i].Delegations,
		})
	}
	return out
}

func countSteps(tasks []TaskSnapshot) int {
	n := 0
	for i := range tasks {
		n += len(tasks[i].Steps)
	}
	return n
}

// platformForbiddenNameChars holds the filename characters this platform
// cannot write (Windows forbids colons and backslashes in names; POSIX
// filesystems accept both). Such names are not zip-slip — they stay
// contained on every platform — so they are the warning class, not the
// refusal class: an entry carrying one is skipped at restore with a warning
// instead of poisoning the whole archive (an archive exported on POSIX may
// legitimately carry a file named report_10:30.md). A variable only so the
// platform-class tests can exercise the Windows rule on any OS; production
// never writes it.
var platformForbiddenNameChars = func() string {
	if runtime.GOOS == "windows" {
		return `\:`
	}
	return ""
}()

// entryNamePlatformLegal reports whether name only uses characters this
// platform can put in a filename.
func entryNamePlatformLegal(name string) bool {
	return !strings.ContainsAny(name, platformForbiddenNameChars)
}

// validateEntryName enforces the zip-slip guard: relative slash-separated
// paths only, no traversal or empty components, no NUL. Platform-hostile
// filename characters (`:`/`\` on Windows) are the separate warning class —
// see entryNamePlatformLegal. Returns the cleaned name.
func validateEntryName(name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("%w: empty entry name", ErrEntryName)
	}
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("%w: %q contains a forbidden character", ErrEntryName, name)
	}
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("%w: %q is absolute", ErrEntryName, name)
	}
	for _, comp := range strings.Split(name, "/") {
		switch comp {
		case "", ".", "..":
			return "", fmt.Errorf("%w: %q has an unsafe path component", ErrEntryName, name)
		}
	}
	return name, nil
}

// entry roles in the archive layout.
type entryKind int

const (
	kindKnownFile entryKind = iota // manifest/table files at the archive root
	kindImages                     // images/<rel> — the session images store
	kindDumps                      // dumps/<rel> — the LLM dump subtree
	kindTemp                       // temp/<rel> — the session temp subtree
	kindPlans                      // plans/<rel> — the orchestrator plan dumps
	kindLogs                       // logs/<rel> — the session log subtree
	kindWorkspace                  // workspace/<rel> — a CHAT session's isolated workspace
	kindUnknown                    // tolerated at open, warned, ignored on import
)

// kindDirName maps a mirrored-subtree kind back to its archive prefix
// ("" for kinds that are not mirrored subtrees).
func kindDirName(kind entryKind) string {
	switch kind {
	case kindImages:
		return ImagesDirName
	case kindDumps:
		return DumpsDirName
	case kindTemp:
		return TempDirName
	case kindPlans:
		return PlansDirName
	case kindLogs:
		return LogsDirName
	case kindWorkspace:
		return WorkspaceDirName
	}
	return ""
}

func classifyEntry(name string) (kind entryKind, rel string) {
	if !strings.Contains(name, "/") {
		switch name {
		case ManifestFileName, SessionFileName, MessagesFileName, TasksFileName,
			TaskStepsFileName, WorkDirsFileName, TerminalFileName, BookmarksFileName,
			SuggestionsFileName, ReviewFileName:
			return kindKnownFile, name
		}
		return kindUnknown, name
	}
	for _, m := range []struct {
		prefix string
		kind   entryKind
	}{
		{ImagesDirName + "/", kindImages},
		{DumpsDirName + "/", kindDumps},
		{TempDirName + "/", kindTemp},
		{PlansDirName + "/", kindPlans},
		{LogsDirName + "/", kindLogs},
		{WorkspaceDirName + "/", kindWorkspace},
	} {
		if r, ok := strings.CutPrefix(name, m.prefix); ok {
			return m.kind, r
		}
	}
	return kindUnknown, name
}

// maxTotalUncompressed is the read-side total cap. It is a variable only so
// the cap-breach test can shrink it; production never writes it — the
// enforced value is MaxTotalUncompressed.
var maxTotalUncompressed = MaxTotalUncompressed

// maxMirrorFileSize is the per-file cap of the mirrored-subtree walk and the
// restore path. It is a variable only so the cap-breach test can shrink it;
// production never writes it — the enforced value is MaxMirrorFileSize.
var maxMirrorFileSize = MaxMirrorFileSize

// readEntry decompresses one entry, bounded by limit (limit+1 read catches a
// stream that overruns the per-entry cap). Two untrusted-input guards sit on
// the bytes actually decompressed: the entry must decompress to exactly its
// declared size, and the running total must stay under the total cap — the
// open-time declared-sum precheck only covers archives that declare their
// sizes honestly. On the current archive/zip the checksum reader already
// refuses a declared-size mismatch mid-read; the explicit checks below keep
// the format-level invariant on OUR boundary, where they are documented and
// testable, and they stay correct across stdlib evolution and a future
// switch of the read path to OpenRaw (which bypasses the checksum reader).
func readEntry(f *zip.File, limit int64, total *int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open entry %q: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read entry %q: %w", f.Name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, limit)
	}
	if declared := f.UncompressedSize64; declared != uint64(len(data)) {
		return nil, fmt.Errorf("entry %q declares %d bytes but decompressed to %d — corrupted or crafted archive",
			f.Name, declared, len(data))
	}
	*total += int64(len(data))
	if *total > maxTotalUncompressed {
		return nil, fmt.Errorf("archive decompresses to %d bytes, over the %d total cap",
			*total, maxTotalUncompressed)
	}
	return data, nil
}

// OpenArchive validates and opens an export archive: zip-slip names, entry
// modes, per-entry/total/entry-count caps, and the manifest's schema version
// (any other major refuses; a higher minor warns). The returned *Archive is
// the only door to the payload.
func OpenArchive(r io.ReaderAt, size int64) (*Archive, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("%w: not a readable ZIP: %w", ErrMalformedManifest, err)
	}
	if len(zr.File) > MaxEntries {
		return nil, fmt.Errorf("archive carries %d entries, over the %d cap", len(zr.File), MaxEntries)
	}

	a := &Archive{zr: zr}
	declared := int64(0)
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue // directory marker
		}
		name, err := validateEntryName(f.Name)
		if err != nil {
			return nil, err
		}
		if !entryNamePlatformLegal(name) {
			a.warnings = append(a.warnings, fmt.Sprintf(
				"entry %q uses a file name this platform cannot write; it will be skipped on import", name))
		}
		if !f.FileInfo().Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %q (mode %s)", ErrSymlinkEntry, name, f.FileInfo().Mode())
		}
		if f.UncompressedSize64 > uint64(MaxEntryUncompressed) {
			return nil, fmt.Errorf("entry %q declares %d bytes, over the %d per-entry cap",
				name, f.UncompressedSize64, MaxEntryUncompressed)
		}
		declared += int64(f.UncompressedSize64)
		if declared > MaxTotalUncompressed {
			return nil, fmt.Errorf("archive declares %d uncompressed bytes, over the %d total cap",
				declared, MaxTotalUncompressed)
		}
		if ek, _ := classifyEntry(name); ek == kindUnknown {
			a.warnings = append(a.warnings, "unknown entry ignored: "+name)
		}
	}

	manifestFile, err := a.entry(ManifestFileName)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedManifest, err)
	}
	data, err := readEntry(manifestFile, MaxManifestBytes, &a.total)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedManifest, err)
	}
	if err := json.Unmarshal(data, &a.manifest); err != nil {
		return nil, fmt.Errorf("%w: manifest.json does not parse: %w", ErrMalformedManifest, err)
	}
	if a.manifest.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("%w: archive schema %d, build schema %d",
			ErrUnsupportedSchema, a.manifest.SchemaVersion, SchemaVersion)
	}
	if a.manifest.SchemaMinor > SchemaMinor {
		a.warnings = append(a.warnings, fmt.Sprintf(
			"archive schema minor %d is newer than this build understands; unknown additions are ignored",
			a.manifest.SchemaMinor))
	}
	return a, nil
}

// Archive is an opened, validated export archive.
type Archive struct {
	zr       *zip.Reader
	manifest Manifest
	warnings []string
	total    int64
}

// Manifest returns the parsed archive manifest.
func (a *Archive) Manifest() Manifest { return a.manifest }

// Warnings returns the non-fatal observations collected at open/parse time.
func (a *Archive) Warnings() []string { return a.warnings }

// HasSubtree reports whether the archive carries at least one entry under
// the named mirrored-subtree prefix (ImagesDirName, DumpsDirName, …). The
// import RPC uses it to warn about a skipped subtree only when the archive
// actually carried content for it.
func (a *Archive) HasSubtree(dir string) bool {
	prefix := dir + "/"
	for _, f := range a.zr.File {
		if strings.HasPrefix(f.Name, prefix) {
			return true
		}
	}
	return false
}

func (a *Archive) entry(name string) (*zip.File, error) {
	for _, f := range a.zr.File {
		if f.Name == name {
			return f, nil
		}
	}
	return nil, fmt.Errorf("archive entry %q is missing", name)
}

// jsonlDecode decodes one JSONL byte slice, calling fn per decoded row.
func jsonlDecode[T any](data []byte, fn func(T)) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	for dec.More() {
		var row T
		if err := dec.Decode(&row); err != nil {
			return err
		}
		fn(row)
	}
	return nil
}

// Snapshot parses every known table entry into an in-memory Snapshot.
// Missing optional tables warn and stay empty; a missing session.json fails
// the parse. A table the manifest's options did not request is simply absent
// — only core-table absence warns.
func (a *Archive) Snapshot() (snapshot *Snapshot, err error) {
	snap := &Snapshot{Manifest: a.manifest}

	sessionFile, err := a.entry(SessionFileName)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedManifest, err)
	}
	sessionData, err := readEntry(sessionFile, MaxEntryUncompressed, &a.total)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(sessionData, &snap.Session); err != nil {
		return nil, fmt.Errorf("session.json does not parse: %w", err)
	}

	read := func(name string, limit int64) ([]byte, error) {
		f, err := a.entry(name)
		if err != nil {
			return nil, err
		}
		return readEntry(f, limit, &a.total)
	}

	// Core tables — absence warns.
	if data, err := read(MessagesFileName, MaxEntryUncompressed); err == nil {
		err = jsonlDecode[MessageRow](data, func(row MessageRow) { snap.Messages = append(snap.Messages, row) })
		if err != nil {
			return nil, fmt.Errorf("messages.jsonl does not parse: %w", err)
		}
	} else {
		a.warnings = append(a.warnings, "core table missing: "+MessagesFileName)
	}
	if data, err := read(TasksFileName, MaxEntryUncompressed); err == nil {
		var body struct {
			Tasks []taskArchiveEntry `json:"tasks"`
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, fmt.Errorf("tasks.json does not parse: %w", err)
		}
		snap.Tasks = taskSnapshots(body.Tasks)
	} else {
		a.warnings = append(a.warnings, "core table missing: "+TasksFileName)
	}
	if data, err := read(TaskStepsFileName, MaxEntryUncompressed); err == nil {
		err = jsonlDecode[taskStepEntry](data, func(row taskStepEntry) {
			for i := range snap.Tasks {
				if snap.Tasks[i].SourceTaskID == row.TaskRef {
					snap.Tasks[i].Steps = append(snap.Tasks[i].Steps, row.Step)
					return
				}
			}
			a.warnings = append(a.warnings, "task_steps row references unknown task: "+row.TaskRef)
		})
		if err != nil {
			return nil, fmt.Errorf("task_steps.jsonl does not parse: %w", err)
		}
	} else {
		a.warnings = append(a.warnings, "core table missing: "+TaskStepsFileName)
	}
	if data, err := read(WorkDirsFileName, MaxEntryUncompressed); err == nil {
		err = jsonlDecode[WorkDirRow](data, func(row WorkDirRow) { snap.WorkDirs = append(snap.WorkDirs, row) })
		if err != nil {
			return nil, fmt.Errorf("work_dirs.jsonl does not parse: %w", err)
		}
	} else {
		a.warnings = append(a.warnings, "core table missing: "+WorkDirsFileName)
	}

	// Optional tables — absence is normal when the option was off.
	optional := []struct {
		name    string
		request func(Options) bool
		parse   func([]byte) error
	}{
		{TerminalFileName, func(o Options) bool { return o.IncludeTerminal }, func(data []byte) error {
			return jsonlDecode[TerminalRow](data, func(row TerminalRow) { snap.Terminal = append(snap.Terminal, row) })
		}},
		{BookmarksFileName, func(o Options) bool { return o.IncludeBookmarks }, func(data []byte) error {
			return jsonlDecode[BookmarkRow](data, func(row BookmarkRow) { snap.Bookmarks = append(snap.Bookmarks, row) })
		}},
		{SuggestionsFileName, func(o Options) bool { return o.IncludeSuggestions }, func(data []byte) error {
			return jsonlDecode[SuggestionRow](data, func(row SuggestionRow) { snap.Suggestions = append(snap.Suggestions, row) })
		}},
	}
	for _, t := range optional {
		data, err := read(t.name, MaxEntryUncompressed)
		switch {
		case err == nil:
			if err := t.parse(data); err != nil {
				return nil, fmt.Errorf("%s does not parse: %w", t.name, err)
			}
		case t.request(a.manifest.Options):
			a.warnings = append(a.warnings, "requested table missing: "+t.name)
		}
	}
	if data, err := read(ReviewFileName, MaxEntryUncompressed); err == nil {
		var review ReviewSnapshot
		if err := json.Unmarshal(data, &review); err != nil {
			return nil, fmt.Errorf("review.json does not parse: %w", err)
		}
		if review.HasState || len(review.Comments) > 0 {
			snap.Review = &review
		}
	}

	if got, want := len(snap.Messages), a.manifest.Counts["messages"]; got != want {
		a.warnings = append(a.warnings, fmt.Sprintf("manifest counts messages=%d, archive carries %d", want, got))
	}
	if got, want := len(snap.Tasks), a.manifest.Counts["tasks"]; got != want {
		a.warnings = append(a.warnings, fmt.Sprintf("manifest counts tasks=%d, archive carries %d", want, got))
	}
	return snap, nil
}

// RestoreFiles writes the archive's mirrored subtrees under the destinations
// in dsts, keyed by subtree name (ImagesDirName, DumpsDirName, TempDirName,
// PlansDirName, LogsDirName, WorkspaceDirName). Destinations are created on
// demand and contained by root; a missing or empty destination skips its
// subtree — the import side's selectivity mechanism (an archive may carry a
// workspace/ subtree a CODE target has no destination for). Each subtree
// entry STREAMS from the zip reader to its destination file — a mirrored
// file never materializes in memory, so the import's peak memory does not
// grow with the biggest entry; the per-entry/total caps and the declared/
// actual size check apply to the streamed bytes. Per-entry failures warn and
// continue — restore degrades to placeholders, matching the fork's
// best-effort image copy.
func (a *Archive) RestoreFiles(root string, dsts map[string]string) (restored int, warnings []string, err error) {
	for _, f := range a.zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		name, err := validateEntryName(f.Name)
		if err != nil {
			return restored, warnings, err
		}
		kind, rel := classifyEntry(name)
		dst := dsts[kindDirName(kind)]
		if dst == "" {
			continue
		}
		if !entryNamePlatformLegal(name) {
			warnings = append(warnings, "entry "+name+" skipped: file name not supported on this platform")
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		within, err := pathutil.IsWithinPath(dst, target)
		if err != nil || !within {
			return restored, warnings, fmt.Errorf("%w: %q escapes %s", ErrEntryName, name, dst)
		}
		if err := a.restoreEntry(f, root, target); err != nil {
			warnings = append(warnings, fmt.Sprintf("entry %s skipped: %v", name, err))
			continue
		}
		restored++
	}
	return restored, warnings, nil
}

// restoreEntry streams one mirrored entry to disk: zip reader → bounded copy
// → destination file created no-follow. A breach of the per-entry or total
// cap, or a declared/actual size mismatch, removes the truncated
// destination — a skipped entry never leaves partial bytes behind.
func (a *Archive) restoreEntry(f *zip.File, root, target string) error {
	if f.UncompressedSize64 > uint64(maxMirrorFileSize) {
		return fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, maxMirrorFileSize)
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open entry %q: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	if err := safeio.MkdirAllRealWithin(root, filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	dst, err := safeio.OpenFileNoFollow(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(rc, maxMirrorFileSize+1))
	if err := dst.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		_ = os.Remove(target)
		if int64(n) > maxMirrorFileSize {
			return fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, maxMirrorFileSize)
		}
		return fmt.Errorf("write %q: %w", f.Name, copyErr)
	}
	if int64(n) > maxMirrorFileSize {
		_ = os.Remove(target)
		return fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, maxMirrorFileSize)
	}
	if declared := f.UncompressedSize64; declared != uint64(n) {
		_ = os.Remove(target)
		return fmt.Errorf("entry %q declares %d bytes but decompressed to %d — corrupted or crafted archive",
			f.Name, declared, n)
	}
	a.total += int64(n)
	if a.total > maxTotalUncompressed {
		_ = os.Remove(target)
		return fmt.Errorf("archive decompresses to %d bytes, over the %d total cap",
			a.total, maxTotalUncompressed)
	}
	return nil
}

// mirrorTree walks src (recursively, sorted) and hands write one open
// no-follow reader per regular file, keyed by the file's slash-relative name
// under src — the bytes stream through it, never a whole-file buffer.
// Symlinks are skipped with a warning; the open itself is kernel-side
// no-follow, so a link swapped in after the listing is refused rather than
// dereferenced. A file whose size is already over maxMirrorFileSize refuses
// before any bytes are archived.
func mirrorTree(src string, write func(rel string, r io.ReadCloser) error) ([]string, error) {
	var warnings []string
	if src == "" {
		return warnings, nil
	}
	if _, err := os.Lstat(src); err != nil {
		if os.IsNotExist(err) {
			return warnings, nil
		}
		return warnings, fmt.Errorf("stat %s: %w", src, err)
	}
	var paths []string
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if walkErr != nil {
		return warnings, fmt.Errorf("walk %s: %w", src, walkErr)
	}
	sort.Strings(paths)
	for _, p := range paths {
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return warnings, fmt.Errorf("rel %s: %w", p, err)
		}
		entry, err := os.Lstat(p)
		if err != nil {
			return warnings, fmt.Errorf("lstat %s: %w", p, err)
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			warnings = append(warnings, "symlink skipped: "+rel)
			continue
		}
		if !entry.Mode().IsRegular() {
			warnings = append(warnings, "non-regular file skipped: "+rel)
			continue
		}
		if entry.Size() > maxMirrorFileSize {
			return warnings, &safeio.TooLargeError{Path: p, Limit: maxMirrorFileSize}
		}
		f, err := safeio.OpenFileNoFollow(p, os.O_RDONLY, 0)
		if err != nil {
			return warnings, fmt.Errorf("read %s: %w", p, err)
		}
		werr := func() error {
			defer func() { _ = f.Close() }()
			return write(filepath.ToSlash(rel), f)
		}()
		if werr != nil {
			return warnings, werr
		}
	}
	return warnings, nil
}

package sessionexport

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/safeio"
)

// WriteArchive serializes snap into w as the ADR-143 ZIP layout, mirroring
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

// taskSnapshotOf converts one streamed tasks.json row into the store-facing
// snapshot shape; Steps stay empty — they travel only in task_steps.jsonl.
func taskSnapshotOf(entry taskArchiveEntry) TaskSnapshot {
	return TaskSnapshot{
		SourceTaskID: entry.SourceTaskID,
		Task:         entry.Task,
		Facts:        entry.Facts,
		Attachments:  entry.Attachments,
		Trajectory:   entry.Trajectory,
		GoalState:    entry.GoalState,
		E2SState:     entry.E2SState,
		Mentions:     entry.Mentions,
		Delegations:  entry.Delegations,
	}
}

func countSteps(tasks []TaskSnapshot) int {
	n := 0
	for i := range tasks {
		n += len(tasks[i].Steps)
	}
	return n
}

// platformForbiddenNameChars holds the printable filename characters this
// platform cannot write (Windows forbids the full Win32 reserved set
// `<>:"|?*\`; POSIX filesystems accept all of them). The C0 control bytes
// 0x00–0x1F are Win32-forbidden as well but live outside this string as
// their own range check — see isControlNameRune — so the set stays
// printable and reviewable. Such names are not zip-slip — they stay
// contained on every platform — so they are the warning class, not the
// refusal class: an entry carrying one warns at open ("will be renamed on
// import") and restores under its sanitized name with a rename report
// instead of poisoning the whole archive (an archive exported on POSIX may
// legitimately carry a file named report_10:30.md). A variable only so the
// platform-class tests can exercise the Windows rule on any OS; production
// never writes it.
var platformForbiddenNameChars = func() string {
	if runtime.GOOS == "windows" {
		return `<>:"|?*\`
	}
	return ""
}()

// windowsNameRules reports whether this build runs on Windows, where the
// DOS device names cannot be written as files and the C0 control bytes
// cannot appear in names (both entryNamePlatformLegal checks sit behind
// this gate — POSIX writes both). A variable like
// platformForbiddenNameChars so the platform-class tests exercise the rule
// deterministically on any OS; production never writes it.
var windowsNameRules = runtime.GOOS == "windows"

// isControlNameRune reports whether r is a C0 control byte (0x00–0x1F) —
// Win32 forbids the whole range in filename components while POSIX accepts
// it, so the check belongs to the Windows name rules and stays out of the
// printable platformForbiddenNameChars set. NUL is already the refusal
// class in validateEntryName, but the range check stays total; DEL (0x7F)
// is outside the range and remains writable.
func isControlNameRune(r rune) bool { return r < 0x20 }

// windowsReservedDeviceNames are the DOS device names a Windows filesystem
// cannot write as a file's last path component — os.OpenFile("workspace/NUL")
// opens the device instead of creating the file, so a restore would report
// success while the bytes vanish. Matching is case- and
// extension-insensitive (NUL.txt is reserved too); a trailing ":stream"
// cannot occur here because the colon is a forbidden character on Windows.
// These names are not zip-slip — they stay contained — so they are the
// warn-and-skip class with the platform characters above, never the refusal
// class.
var windowsReservedDeviceNames = map[string]struct{}{
	"con": {}, "prn": {}, "aux": {}, "nul": {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {},
	"com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {},
	"lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

// entryNamePlatformLegal reports whether name only uses characters this
// platform can put in a filename (on Windows: none of the forbidden
// printables, no C0 control byte) and carries no device name this platform
// cannot write as a file.
func entryNamePlatformLegal(name string) bool {
	if strings.ContainsAny(name, platformForbiddenNameChars) {
		return false
	}
	if !windowsNameRules {
		return true
	}
	if strings.IndexFunc(name, isControlNameRune) >= 0 {
		return false
	}
	last := name
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		last = name[i+1:]
	}
	if i := strings.IndexByte(last, '.'); i >= 0 {
		last = last[:i]
	}
	// Windows device-name matching is case-insensitive (nul == NUL == Nul).
	_, reserved := windowsReservedDeviceNames[strings.ToLower(last)]
	return !reserved
}

// sanitizeWindowsEntryName rewrites rel — one mirrored-subtree entry's
// slash-relative path — into a path the current platform can write, rule by
// rule and component by component:
//
//   - every platformForbiddenNameChars character — on Windows the printable
//     Win32 reserved set `<>:"|?*\` — and every C0 control byte (0x00–0x1F)
//     becomes '_', all under the one "forbidden filename characters"
//     reason (`report_10:30.md` → `report_10_30.md`, `what?.md` →
//     `what_.md`, `report\x01.md` → `report_.md` under the Windows rule
//     set);
//   - trailing dots and spaces are truncated (`foo. ` → `foo`) — Win32
//     silently strips them on create, so keeping them would write the file
//     under a name the archive no longer reports;
//   - a component whose stem (before its first dot) is a
//     windowsReservedDeviceNames name, case-insensitively, gets the '_'
//     prefix (`NUL.txt` → `_NUL.txt`, `con.tar.gz` → `_con.tar.gz`) — an
//     unprefixed name would open the device instead of creating the file;
//   - a component that is empty after the trailing truncation (dots and
//     spaces only, but not exactly "." or ".." — validateEntryName refuses
//     those before this runs) has no name left to save: the whole rel is
//     unsalvageable and returns ("", reason), keeping the warn-and-skip
//     path for that entry alone.
//
// Truncation runs before the device-name check so a component like `CON `
// or `CON.` cannot dodge the check by shedding its trailing character into
// a bare reserved name. The rules are unconditional — the DISPATCH into
// this sanitizer (RestoreFiles) decides which entries need it — so the
// sanitizer alone is the Windows name authority, covering classes
// entryNamePlatformLegal does not check (device names in non-final
// components, trailing dots/spaces). A name that needs no change returns
// itself with an empty reason; a changed one returns the joined list of
// applied rules as its rename reason.
func sanitizeWindowsEntryName(rel string) (clean, reason string) {
	var (
		sawForbidden bool
		sawTrailing  bool
		sawDevice    bool
	)
	parts := strings.Split(rel, "/")
	for i, comp := range parts {
		if strings.ContainsAny(comp, platformForbiddenNameChars) ||
			strings.IndexFunc(comp, isControlNameRune) >= 0 {
			comp = strings.Map(func(r rune) rune {
				if strings.ContainsRune(platformForbiddenNameChars, r) || isControlNameRune(r) {
					return '_'
				}
				return r
			}, comp)
			sawForbidden = true
		}
		if trimmed := strings.TrimRight(comp, ". "); trimmed != comp {
			comp = trimmed
			sawTrailing = true
		}
		if comp == "" {
			return "", fmt.Sprintf("component %q of the entry name has no writable form", parts[i])
		}
		stem := comp
		if j := strings.IndexByte(comp, '.'); j >= 0 {
			stem = comp[:j]
		}
		if _, reserved := windowsReservedDeviceNames[strings.ToLower(stem)]; reserved {
			comp = "_" + comp
			sawDevice = true
		}
		parts[i] = comp
	}
	var applied []string
	if sawForbidden {
		applied = append(applied, "forbidden filename characters")
	}
	if sawDevice {
		applied = append(applied, "Windows reserved device name")
	}
	if sawTrailing {
		applied = append(applied, "trailing dots or spaces")
	}
	if len(applied) == 0 {
		return rel, ""
	}
	return strings.Join(parts, "/"), strings.Join(applied, "; ")
}

// collisionSuffix appends "-N" to name immediately before its extension —
// `report_10_30.md` → `report_10_30-1.md` — so a sanitized name that lands
// on an occupied path keeps its extension and its recognizability. A dot at
// index 0 (`.hidden`) is the name's first character, not an extension
// separator, so such names suffix at the end (`.hidden-1`); dotless names
// do the same.
func collisionSuffix(name string, n int) string {
	suffix := "-" + strconv.Itoa(n)
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[:i] + suffix + name[i:]
	}
	return name + suffix
}

// maxCollisionSuffixAttempts bounds the collision-suffix search per entry:
// after this many occupied candidates the entry is unsalvageable for this
// restore and warns instead of spinning through attacker-shaped directory
// content.
const maxCollisionSuffixAttempts = 1000

// validateEntryName enforces the zip-slip guard: relative slash-separated
// paths only, no traversal or empty components, no NUL. Platform-hostile
// filename characters (the Win32 reserved set plus the C0 control range on
// Windows) are the separate warning class — see entryNamePlatformLegal.
// Returns the cleaned name.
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

// maxManifestBytes is the read-side manifest cap. It is a variable only so
// the cap-breach test can shrink it; production never writes it — the
// enforced value is MaxManifestBytes.
var maxManifestBytes = int64(MaxManifestBytes)

// maxJSONDocBytes is the read-side cap of the buffered single-document table
// entries. It is a variable only so the cap-breach test can shrink it;
// production never writes it — the enforced value is MaxJSONDocBytes.
var maxJSONDocBytes = int64(MaxJSONDocBytes)

// maxEntries is the read-side entry-count cap. It is a variable only so the
// cap-breach test can shrink it; production never writes it — the enforced
// value is MaxEntries.
var maxEntries = MaxEntries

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
	if len(zr.File) > maxEntries {
		return nil, fmt.Errorf("archive carries %d entries, over the %d cap", len(zr.File), maxEntries)
	}

	a := &Archive{zr: zr, warns: NewWarningCollector()}
	declared := int64(0)
	seenNames := make(map[string]struct{}, len(zr.File))
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue // directory marker
		}
		name, err := validateEntryName(f.Name)
		if err != nil {
			return nil, err
		}
		if _, dup := seenNames[name]; dup {
			return nil, fmt.Errorf("archive carries duplicate entry %q", name)
		}
		seenNames[name] = struct{}{}
		if !entryNamePlatformLegal(name) {
			a.warns.Add("platform-illegal entry name", fmt.Sprintf(
				"entry %q uses a file name this platform cannot write; it will be renamed on import", name))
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
			a.warns.Add("unknown entry", "unknown entry ignored: "+name)
		}
	}

	manifestFile, err := a.entry(ManifestFileName)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedManifest, err)
	}
	data, err := readEntry(manifestFile, maxManifestBytes, &a.total)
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
		a.warns.Add("newer archive schema", fmt.Sprintf(
			"archive schema minor %d is newer than this build understands; unknown additions are ignored",
			a.manifest.SchemaMinor))
	}
	// A table the manifest's options requested but the archive does not
	// carry is a corruption signal: warn at open, selection-independently —
	// the streaming passes skip unchecked tables without reading them, so
	// this check cannot live there.
	for _, t := range []struct {
		name      string
		requested bool
	}{
		{TerminalFileName, a.manifest.Options.IncludeTerminal},
		{BookmarksFileName, a.manifest.Options.IncludeBookmarks},
		{SuggestionsFileName, a.manifest.Options.IncludeSuggestions},
	} {
		if t.requested {
			if _, err := a.entry(t.name); err != nil {
				a.warns.Add("missing requested table", "requested table missing: "+t.name)
			}
		}
	}
	return a, nil
}

// Archive is an opened, validated export archive.
type Archive struct {
	zr       *zip.Reader
	manifest Manifest
	// warns bounds the open/parse warning channel per class: entry names are
	// attacker-controlled and one warning can fire per unknown entry up to
	// MaxEntries, so an unbounded slice would scale with the crafted input
	// (sessionexport.WarningCollector).
	warns *WarningCollector
	total int64
	// missingWarned deduplicates the core-table-missing warnings: the table
	// passes may run more than once on one Archive (a materialized Snapshot
	// plus a streaming import), and the warning must not stack.
	missingWarned map[string]struct{}
	// passCounts carries the row counts of the LAST table passes, for
	// CheckManifestCounts' manifest cross-check.
	passMessages int
	passTasks    int
}

// Manifest returns the parsed archive manifest.
func (a *Archive) Manifest() Manifest { return a.manifest }

// Warnings returns the non-fatal observations collected at open/parse time,
// capped per class (sessionexport.MaxWarningsPerClass) with one
// "... and N more ..." summary line per capped class — the channel is fed
// by attacker-controlled names and must not scale with the archive.
func (a *Archive) Warnings() []string {
	if a.warns == nil {
		return nil
	}
	return a.warns.Slice()
}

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
	f, ok := a.entryOptional(name)
	if !ok {
		return nil, fmt.Errorf("archive entry %q is missing", name)
	}
	return f, nil
}

// entryOptional finds an entry by name without treating absence as an error
// — the shape the optional-table reads need (a missing review entry is the
// normal no-review shape, not a failure).
func (a *Archive) entryOptional(name string) (*zip.File, bool) {
	for _, f := range a.zr.File {
		if f.Name == name {
			return f, true
		}
	}
	return nil, false
}

// entryStreamReader streams one table entry's decompressed bytes under the
// same guards readEntry applies to its buffered read: the declared size must
// fit the limit up front, no more than limit bytes may decompress, a
// mid-read failure carries the entry name, and close verifies the declared
// vs. actual size. Decoding rows through it (a json.Decoder over this
// reader) keeps peak memory at the decoder's current-row buffer instead of
// the whole entry — an entry the caps allow to declare 2 GiB decompresses
// through a bounded stream, never into a 2 GiB RAM buffer. Every byte read
// adds to the Archive's running total, which must stay under the total cap.
type entryStreamReader struct {
	a     *Archive
	f     *zip.File
	rc    io.ReadCloser
	limit int64
	n     int64
	// readErr / guardErr remember the first mid-stream failure this reader
	// returned (a wrapped read failure, a per-entry cap breach, a total-cap
	// breach). A json.Decoder driving the reader may deliver buffered bytes
	// and end its loop before surfacing the error, so close replays it — a
	// guard failure can never be lost to a silent decode-loop exit.
	readErr  error
	guardErr error
}

// boundedEntry opens one archive entry as a bounded stream; the caller must
// run the returned reader's close.
func (a *Archive) boundedEntry(f *zip.File, limit int64) (*entryStreamReader, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open entry %q: %w", f.Name, err)
	}
	return &entryStreamReader{a: a, f: f, rc: rc, limit: limit}, nil
}

func (r *entryStreamReader) Read(p []byte) (int, error) {
	if r.n > r.limit {
		return 0, fmt.Errorf("entry %q exceeds the %d byte limit", r.f.Name, r.limit)
	}
	if over := r.limit + 1 - r.n; int64(len(p)) > over {
		p = p[:over] // the limit+1 read catches a stream that overruns the cap
	}
	n, err := r.rc.Read(p)
	r.n += int64(n)
	if r.n > r.limit {
		gerr := fmt.Errorf("entry %q exceeds the %d byte limit", r.f.Name, r.limit)
		if r.guardErr == nil {
			r.guardErr = gerr
		}
		return n, gerr
	}
	r.a.total += int64(n)
	if r.a.total > maxTotalUncompressed {
		gerr := fmt.Errorf("archive decompresses to %d bytes, over the %d total cap",
			r.a.total, maxTotalUncompressed)
		if r.guardErr == nil {
			r.guardErr = gerr
		}
		return n, gerr
	}
	if err != nil && !errors.Is(err, io.EOF) {
		werr := fmt.Errorf("read entry %q: %w", r.f.Name, err)
		if r.readErr == nil {
			r.readErr = werr
		}
		return n, werr
	}
	return n, err
}

// close releases the underlying entry reader and delivers the stream's
// integrity verdict, in precedence order: a cap breach, a mid-stream read
// failure, the declared-vs-actual check — the streamed counterpart of
// readEntry's declared-vs-actual check.
func (r *entryStreamReader) close() error {
	cerr := r.rc.Close()
	if r.guardErr != nil {
		return r.guardErr
	}
	if r.readErr != nil {
		return r.readErr
	}
	if r.n != int64(r.f.UncompressedSize64) {
		return fmt.Errorf("entry %q declares %d bytes but decompressed to %d — corrupted or crafted archive",
			r.f.Name, r.f.UncompressedSize64, r.n)
	}
	return cerr
}

// decodeJSONLStream decodes a JSONL table entry row by row, calling fn with
// each decoded row and its 0-based index. The decoder works against the
// bounded entry reader, so its buffer holds the current row — not the entry.
func decodeJSONLStream[T any](r *entryStreamReader, fn func(T, int) error) error {
	dec := json.NewDecoder(r)
	for i := 0; dec.More(); i++ {
		var row T
		if err := dec.Decode(&row); err != nil {
			return err
		}
		if err := fn(row, i); err != nil {
			return err
		}
	}
	return nil
}

// openTable opens a table entry for a streaming pass. A missing CORE table
// warns once (the archive is damaged in a way the consumer should surface);
// a missing optional table stays silent — OpenArchive already warned when
// the manifest requested it, and silence is the normal shape when it did
// not. ok=false means the pass yields no rows and is not an error.
func (a *Archive) openTable(name string, core bool) (*entryStreamReader, bool, error) {
	f, err := a.entry(name)
	if err != nil {
		if core {
			if a.missingWarned == nil {
				a.missingWarned = make(map[string]struct{})
			}
			if _, dup := a.missingWarned[name]; !dup {
				a.missingWarned[name] = struct{}{}
				a.warns.Add("missing core table", "core table missing: "+name)
			}
		}
		return nil, false, nil
	}
	r, err := a.boundedEntry(f, MaxEntryUncompressed)
	if err != nil {
		return nil, true, err
	}
	return r, true, nil
}

// finishTable closes a pass's entry reader and shapes the failure: a decode
// failure wraps as "<name> does not parse" (the shared refusal message for
// corrupt tables), the close-time integrity verdict (cap breach, mid-stream
// read failure, declared-vs-actual) stays raw — those are read-integrity
// refusals, not parse ones.
func finishTable(r *entryStreamReader, name string, passErr error) error {
	if passErr != nil {
		_ = r.close() // the decode failure is the primary error; release the reader
		return fmt.Errorf("%s does not parse: %w", name, passErr)
	}
	return r.close()
}

// The streaming table passes below are the only decode path for every
// table: Snapshot materializes through them, and the store's streaming
// import consumes rows straight out of them, so no consumer ever buffers a
// table entry whole. Each pass streams under the per-entry and total caps;
// a decode failure names the table, a cap breach fails the pass.

// ImportSessionRow reads session.json — a single small document, buffered
// like the manifest. A missing session.json refuses as ErrMalformedManifest.
func (a *Archive) ImportSessionRow() (SessionRow, error) {
	f, err := a.entry(SessionFileName)
	if err != nil {
		return SessionRow{}, fmt.Errorf("%w: %w", ErrMalformedManifest, err)
	}
	data, err := readEntry(f, maxJSONDocBytes, &a.total)
	if err != nil {
		return SessionRow{}, err
	}
	var row SessionRow
	if err := json.Unmarshal(data, &row); err != nil {
		return SessionRow{}, fmt.Errorf("session.json does not parse: %w", err)
	}
	return row, nil
}

// EachMessage streams messages.jsonl row by row.
func (a *Archive) EachMessage(fn func(row MessageRow, i int) error) error {
	r, ok, err := a.openTable(MessagesFileName, true)
	if err != nil || !ok {
		return err
	}
	a.passMessages = 0
	passErr := decodeJSONLStream[MessageRow](r, func(row MessageRow, i int) error {
		a.passMessages++
		return fn(row, i)
	})
	return finishTable(r, MessagesFileName, passErr)
}

// EachTask streams the tasks.json rows one array element at a time.
func (a *Archive) EachTask(fn func(ts TaskSnapshot, i int) error) error {
	r, ok, err := a.openTable(TasksFileName, true)
	if err != nil || !ok {
		return err
	}
	a.passTasks = 0
	passErr := decodeTasksJSON(r, func(ts TaskSnapshot, i int) error {
		a.passTasks++
		return fn(ts, i)
	})
	return finishTable(r, TasksFileName, passErr)
}

// decodeTasksJSON walks the tasks.json object token by token, decoding one
// taskArchiveEntry at a time out of the "tasks" array; unknown top-level
// fields are skipped exactly like a json.Unmarshal into the known shape
// would ignore them.
func decodeTasksJSON(r *entryStreamReader, fn func(ts TaskSnapshot, i int) error) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("top level is not a JSON object")
	}
	i := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		if key, _ := keyTok.(string); key == "tasks" {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			if d, ok := tok.(json.Delim); !ok || d != '[' {
				return errors.New("tasks field is not a JSON array")
			}
			for dec.More() {
				var entry taskArchiveEntry
				if err := dec.Decode(&entry); err != nil {
					return err
				}
				if err := fn(taskSnapshotOf(entry), i); err != nil {
					return err
				}
				i++
			}
			if _, err := dec.Token(); err != nil { // consume ']'
				return err
			}
		} else {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // consume '}'
	if err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after tasks.json top-level object")
	}
	return nil
}

// EachTaskStep streams task_steps.jsonl row by row; fn receives the source
// task reference the step is correlated by.
func (a *Archive) EachTaskStep(fn func(taskRef string, step TaskStepRow, i int) error) error {
	r, ok, err := a.openTable(TaskStepsFileName, true)
	if err != nil || !ok {
		return err
	}
	passErr := decodeJSONLStream[taskStepEntry](r, func(entry taskStepEntry, i int) error {
		return fn(entry.TaskRef, entry.Step, i)
	})
	return finishTable(r, TaskStepsFileName, passErr)
}

// EachWorkDir streams work_dirs.jsonl row by row.
func (a *Archive) EachWorkDir(fn func(row WorkDirRow, i int) error) error {
	r, ok, err := a.openTable(WorkDirsFileName, true)
	if err != nil || !ok {
		return err
	}
	passErr := decodeJSONLStream[WorkDirRow](r, fn)
	return finishTable(r, WorkDirsFileName, passErr)
}

// EachTerminal streams terminal_commands.jsonl row by row (optional table).
func (a *Archive) EachTerminal(fn func(row TerminalRow, i int) error) error {
	r, ok, err := a.openTable(TerminalFileName, false)
	if err != nil || !ok {
		return err
	}
	passErr := decodeJSONLStream[TerminalRow](r, fn)
	return finishTable(r, TerminalFileName, passErr)
}

// EachBookmark streams bookmarks.jsonl row by row (optional table).
func (a *Archive) EachBookmark(fn func(row BookmarkRow, i int) error) error {
	r, ok, err := a.openTable(BookmarksFileName, false)
	if err != nil || !ok {
		return err
	}
	passErr := decodeJSONLStream[BookmarkRow](r, fn)
	return finishTable(r, BookmarksFileName, passErr)
}

// EachSuggestion streams suggestions.jsonl row by row (optional table).
func (a *Archive) EachSuggestion(fn func(row SuggestionRow, i int) error) error {
	r, ok, err := a.openTable(SuggestionsFileName, false)
	if err != nil || !ok {
		return err
	}
	passErr := decodeJSONLStream[SuggestionRow](r, fn)
	return finishTable(r, SuggestionsFileName, passErr)
}

// ImportReview reads review.json — a single small document, buffered like
// the manifest and session row. It returns nil when the archive carries no
// review entry, or one whose payload is empty (no state, no comments) — the
// same empty-shape filter Snapshot has always applied.
func (a *Archive) ImportReview() (*ReviewSnapshot, error) {
	f, found := a.entryOptional(ReviewFileName)
	if !found {
		return nil, nil
	}
	data, err := readEntry(f, maxJSONDocBytes, &a.total)
	if err != nil {
		return nil, err
	}
	var review ReviewSnapshot
	if err := json.Unmarshal(data, &review); err != nil {
		return nil, fmt.Errorf("review.json does not parse: %w", err)
	}
	if !review.HasState && len(review.Comments) == 0 {
		return nil, nil
	}
	return &review, nil
}

// CheckManifestCounts warns when the manifest's declared messages/tasks
// counts disagree with what the last table passes delivered. The import RPC
// runs it after a streaming import; Snapshot runs it after its own passes.
func (a *Archive) CheckManifestCounts() {
	if got, want := a.passMessages, a.manifest.Counts["messages"]; got != want {
		a.warns.Add("manifest count mismatch", fmt.Sprintf("manifest counts messages=%d, archive carries %d", want, got))
	}
	if got, want := a.passTasks, a.manifest.Counts["tasks"]; got != want {
		a.warns.Add("manifest count mismatch", fmt.Sprintf("manifest counts tasks=%d, archive carries %d", want, got))
	}
}

// Snapshot parses every known table entry into an in-memory Snapshot.
// Missing optional tables warn and stay empty; a missing session.json fails
// the parse. A table the manifest's options did not request is simply absent
// — only core-table absence warns. The tables decode through the streaming
// passes, so this materialization costs no more memory than the resulting
// value — never a second whole-entry buffer on top of it.
func (a *Archive) Snapshot() (snapshot *Snapshot, err error) {
	snap := &Snapshot{Manifest: a.manifest}

	sessionRow, err := a.ImportSessionRow()
	if err != nil {
		return nil, err
	}
	snap.Session = sessionRow

	// Core tables — absence warns (openTable).
	if err := a.EachMessage(func(row MessageRow, _ int) error {
		snap.Messages = append(snap.Messages, row)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := a.EachTask(func(ts TaskSnapshot, _ int) error {
		snap.Tasks = append(snap.Tasks, ts)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := a.EachTaskStep(func(taskRef string, step TaskStepRow, i int) error {
		for i := range snap.Tasks {
			if snap.Tasks[i].SourceTaskID == taskRef {
				snap.Tasks[i].Steps = append(snap.Tasks[i].Steps, step)
				return nil
			}
		}
		a.warns.Add("dangling task step", fmt.Sprintf("task_steps[%d] references unknown task: %s", i, taskRef))
		return nil
	}); err != nil {
		return nil, err
	}
	if err := a.EachWorkDir(func(row WorkDirRow, _ int) error {
		snap.WorkDirs = append(snap.WorkDirs, row)
		return nil
	}); err != nil {
		return nil, err
	}

	// Optional tables — absence is normal when the option was off.
	if err := a.EachTerminal(func(row TerminalRow, _ int) error {
		snap.Terminal = append(snap.Terminal, row)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := a.EachBookmark(func(row BookmarkRow, _ int) error {
		snap.Bookmarks = append(snap.Bookmarks, row)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := a.EachSuggestion(func(row SuggestionRow, _ int) error {
		snap.Suggestions = append(snap.Suggestions, row)
		return nil
	}); err != nil {
		return nil, err
	}
	review, err := a.ImportReview()
	if err != nil {
		return nil, err
	}
	snap.Review = review

	a.CheckManifestCounts()
	return snap, nil
}

// restoreJob is one mirrored-subtree entry selected for restore: the open
// zip entry, its validated full name, the subtree destination it restores
// into, the subtree prefix (for the rename report's archive-relative names)
// and its slash-relative path under that prefix.
type restoreJob struct {
	f      *zip.File
	name   string
	dst    string
	prefix string
	rel    string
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
//
// Names this platform cannot write are RENAMED, never silently dropped: the
// restore runs in two passes. Pass 1 restores the plain-legal entries under
// their archive names with the historical overwrite semantics (two distinct
// legal names cannot map to one path, so the only overwrite is of
// pre-existing destination content). Pass 2 takes every entry dispatched to
// the Windows name authority — windowsNameRules ||
// !entryNamePlatformLegal, which on a Windows host is every entry, because
// sanitizeWindowsEntryName knows classes the platform check does not (device
// names in non-final components, trailing dots/spaces) — through
// sanitizeWindowsEntryName and writes it under its sanitized,
// collision-free name: a candidate occupied on the filesystem, by a pass-1
// target or by an earlier renamed target takes the next collisionSuffix
// variant, and every entry whose final name differs from its archive name
// lands in the returned rename report. The remaining skip classes — a
// component with no writable form, or collisions that outlive
// maxCollisionSuffixAttempts — each warn, so no entry disappears silently.
func (a *Archive) RestoreFiles(root string, dsts map[string]string) (restored int, renamed []RenamedFile, warnings []string, err error) {
	var legal, hostile []restoreJob
	for _, f := range a.zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		name, verr := validateEntryName(f.Name)
		if verr != nil {
			return restored, renamed, warnings, verr
		}
		kind, rel := classifyEntry(name)
		dst := dsts[kindDirName(kind)]
		if dst == "" {
			continue
		}
		job := restoreJob{f: f, name: name, dst: dst, prefix: kindDirName(kind), rel: rel}
		if windowsNameRules || !entryNamePlatformLegal(name) {
			hostile = append(hostile, job)
		} else {
			legal = append(legal, job)
		}
	}

	// Pass 1 — legal entries, behavior unchanged: restore under the archive
	// name (overwrite semantics), reserving every written target so pass 2
	// collides against it.
	occupied := make(map[string]struct{})
	for _, job := range legal {
		target := filepath.Join(job.dst, filepath.FromSlash(job.rel))
		within, werr := pathutil.IsWithinPath(job.dst, target)
		if werr != nil || !within {
			return restored, renamed, warnings, fmt.Errorf("%w: %q escapes %s", ErrEntryName, job.name, job.dst)
		}
		if rerr := a.restoreEntry(job.f, root, target); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("entry %s skipped: %v", job.name, rerr))
			continue
		}
		restored++
		occupied[target] = struct{}{}
	}

	// Pass 2 — sanitized entries: collide against the filesystem, the
	// pass-1 targets and every renamed target already taken. Zip order is
	// preserved within the pass, so two hostile names sanitizing to the
	// same clean name resolve deterministically to name and name-1.
	for _, job := range hostile {
		clean, reason := sanitizeWindowsEntryName(job.rel)
		if clean == "" {
			warnings = append(warnings, fmt.Sprintf("entry %s skipped: %s", job.name, reason))
			continue
		}
		final, suffixed, terr := sanitizedTarget(job.dst, clean, occupied)
		if terr != nil {
			warnings = append(warnings, fmt.Sprintf("entry %s skipped: %v", job.name, terr))
			continue
		}
		target := filepath.Join(job.dst, filepath.FromSlash(final))
		within, werr := pathutil.IsWithinPath(job.dst, target)
		if werr != nil || !within {
			return restored, renamed, warnings, fmt.Errorf("%w: %q escapes %s", ErrEntryName, job.name, job.dst)
		}
		if rerr := a.restoreEntry(job.f, root, target); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("entry %s skipped: %v", job.name, rerr))
			continue
		}
		restored++
		occupied[target] = struct{}{}
		if final == job.rel {
			continue // a Windows-legal name that sanitized to itself: no rename
		}
		if suffixed {
			if reason == "" {
				reason = "collision with an existing name"
			} else {
				reason += "; collision with an existing name"
			}
		}
		renamed = append(renamed, RenamedFile{
			Original: job.name,
			Restored: job.prefix + "/" + final,
			Reason:   reason,
		})
	}
	// The rename report rides the warning channel's bounded-transport rule
	// (MaxWarningsPerClass): entry names are attacker-controlled and the
	// report travels into an RPC payload and a one-node-per-item dialog
	// list, so a hostile archive cannot grow either beyond the per-class
	// cap — the suppression summary keeps the true total visible.
	if len(renamed) > MaxWarningsPerClass {
		warnings = append(warnings, fmt.Sprintf("... and %d more renamed entries suppressed", len(renamed)-MaxWarningsPerClass))
		renamed = renamed[:MaxWarningsPerClass]
	}
	return restored, renamed, warnings, nil
}

// sanitizedTarget resolves clean — a slash-relative sanitized name under
// dst — to a free restore target: the sanitized name itself when
// unoccupied, otherwise the first collisionSuffix variant that is free.
// Occupancy is the union of the filesystem (any entry existing at the path,
// checked no-follow so a swapped-in symlink counts as occupied rather than
// being followed) and the targets this restore already claimed (pass-1
// writes and earlier renamed targets). Returns the winning slash-relative
// name, whether a collision suffix was applied, and an error when every
// candidate up to maxCollisionSuffixAttempts is occupied.
func sanitizedTarget(dst, clean string, occupied map[string]struct{}) (final string, suffixed bool, err error) {
	for n := 0; n <= maxCollisionSuffixAttempts; n++ {
		candidate := clean
		if n > 0 {
			candidate = collisionSuffix(clean, n)
		}
		target := filepath.Join(dst, filepath.FromSlash(candidate))
		if _, taken := occupied[target]; taken {
			continue
		}
		if _, statErr := os.Lstat(target); statErr == nil {
			continue
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return "", false, fmt.Errorf("check target %q: %w", target, statErr)
		}
		return candidate, n > 0, nil
	}
	return "", false, fmt.Errorf("no collision-free name for %q within %d attempts", clean, maxCollisionSuffixAttempts)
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
		if n > maxMirrorFileSize {
			return fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, maxMirrorFileSize)
		}
		return fmt.Errorf("write %q: %w", f.Name, copyErr)
	}
	if n > maxMirrorFileSize {
		_ = os.Remove(target)
		return fmt.Errorf("entry %q exceeds the %d byte limit", f.Name, maxMirrorFileSize)
	}
	if declared := f.UncompressedSize64; declared != uint64(n) {
		_ = os.Remove(target)
		return fmt.Errorf("entry %q declares %d bytes but decompressed to %d — corrupted or crafted archive",
			f.Name, declared, n)
	}
	a.total += n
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

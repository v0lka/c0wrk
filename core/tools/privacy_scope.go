package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/v0lka/fl1nt/pathutil"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// macOS privacy-scope escalation for glob/ripgrep:
// specs/domains/tool-system/builtins.md, "macOS Privacy-Protected Folders",
// and specs/decisions/175-macos-privacy-scope-escalation.md.

// ReasonCodeMacOSPrivacyScope classifies the soft, non-canonical escalation
// raised when a recursive search would traverse macOS privacy-protected
// folders (host-local; specs/architecture/security-model.md).
const ReasonCodeMacOSPrivacyScope sdktools.JudgeReasonCode = "macos_privacy_scope"

// protectedDir is one location whose recursive traversal makes macOS ask the
// user for access. A folder (Desktop, Documents, ...) is a consent unit: a
// root inside it, itself included, passes because it names that folder. A
// tree (~/Library, /Volumes) only holds protected children: its own root
// escalates, while a root strictly below it names one child and passes.
type protectedDir struct {
	path string
	tree bool
}

// isDarwin selects the guarded behavior and descriptions at construction.
var isDarwin = runtime.GOOS == "darwin"

func macOSPrivacyProtectedDirs() []protectedDir {
	dirs := []protectedDir{{path: "/Volumes", tree: true}}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dirs
	}
	for _, name := range []string{"Desktop", "Documents", "Downloads", "Pictures", "Movies", "Music"} {
		dirs = append(dirs, protectedDir{path: filepath.Join(home, name)})
	}
	return append(dirs, protectedDir{path: filepath.Join(home, "Library"), tree: true})
}

// privacyScopeGuard reports whether walking a root crosses a protected
// location; a nil protected list (every non-darwin host) never fires.
type privacyScopeGuard struct {
	protected func() []protectedDir
}

func newPrivacyScopeGuard(darwin bool) privacyScopeGuard {
	if !darwin {
		return privacyScopeGuard{}
	}
	return privacyScopeGuard{protected: macOSPrivacyProtectedDirs}
}

// reason returns the escalation reason for walking root, or "" when the walk
// crosses no protected location. root is resolved as spelled: no lexical
// Clean, so a "symlink/.." spelling resolves the way the walk does.
func (g privacyScopeGuard) reason(root string) string {
	if root == "" || g.protected == nil {
		return ""
	}
	root = pathutil.ResolveExistingPrefix(root)
	var contained []string
	for _, dir := range g.protected() {
		p := pathutil.ResolveExistingPrefix(dir.path)
		if inside, err := pathutil.IsWithinPathFold(p, root); err == nil && inside {
			if !dir.tree || !strings.EqualFold(p, root) {
				return ""
			}
		}
		if inside, err := pathutil.IsWithinPathFold(root, p); err == nil && inside {
			contained = append(contained, p)
		}
	}
	if len(contained) == 0 {
		return ""
	}
	return fmt.Sprintf("a recursive search from %s would traverse macOS privacy-protected folders (%s), "+
		"and macOS asks for access to each of them; when the task needs files there, narrow path to the specific "+
		"folder or file (e.g. ~/Downloads, ~/Library/CloudStorage/<provider>/...) — one macOS consent prompt "+
		"instead of one per folder",
		root, strings.Join(contained, ", "))
}

// searchRoot resolves a tool's `path` exactly as the inner tool does: empty
// means the unresolved workspace, anything else goes through
// builtins.ResolvePath. A result that is not an existing absolute directory
// is not a walk root the guard can reason about ("").
func searchRoot(ctx context.Context, path string) string {
	var root string
	if path == "" {
		root = sdktools.WorkspacePathFrom(ctx)
	} else {
		root = builtins.ResolvePath(ctx, path)
	}
	if !filepath.IsAbs(root) || !isDir(root) {
		return ""
	}
	return root
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// mergePrivacyJudge folds the privacy reason into the inner judge's outcome:
// a Deny (the .aiignore boundary) and a hard escalation keep their verdict
// and code, the privacy reason joining a hard reason's text; otherwise the
// call escalates soft under ReasonCodeMacOSPrivacyScope, carrying any inner
// soft reason (outside_session_roots) along.
func mergePrivacyJudge(inner sdktools.JudgeOutcome, reason string) sdktools.JudgeOutcome {
	if reason == "" || inner.Deny {
		return inner
	}
	escalated := !inner.Allow && inner.Reason != ""
	if escalated && inner.Severity == sdktools.JudgeSeverityHard {
		inner.Reason += "; " + reason
		return inner
	}
	if escalated {
		reason += "; " + inner.Reason
	}
	return sdktools.JudgeOutcome{
		Allow:      false,
		Reason:     reason,
		Severity:   sdktools.JudgeSeveritySoft,
		ReasonCode: ReasonCodeMacOSPrivacyScope,
	}
}

// PrivacyGuardedRipgrepTool is fl1nt's ripgrep with the macOS privacy-scope
// signal merged into its Judge and, on darwin, a description naming it.
type PrivacyGuardedRipgrepTool struct {
	*builtins.RipgrepTool
	guard       privacyScopeGuard
	description string
}

// NewPrivacyGuardedRipgrepTool wraps inner for the host platform.
func NewPrivacyGuardedRipgrepTool(inner *builtins.RipgrepTool) *PrivacyGuardedRipgrepTool {
	return newPrivacyGuardedRipgrepTool(inner, isDarwin)
}

func newPrivacyGuardedRipgrepTool(inner *builtins.RipgrepTool, darwin bool) *PrivacyGuardedRipgrepTool {
	desc := inner.Description()
	if darwin {
		desc = darwinRipgrepDescription
	}
	return &PrivacyGuardedRipgrepTool{RipgrepTool: inner, guard: newPrivacyScopeGuard(darwin), description: desc}
}

// Description is the inner text off darwin and darwinRipgrepDescription on it.
func (t *PrivacyGuardedRipgrepTool) Description() string { return t.description }

// Judge escalates a directory walk root that contains protected folders.
func (t *PrivacyGuardedRipgrepTool) Judge(ctx context.Context, input json.RawMessage) sdktools.JudgeOutcome {
	inner := t.RipgrepTool.Judge(ctx, input)
	var params builtins.RipgrepInput
	if err := json.Unmarshal(input, &params); err != nil {
		return inner
	}
	return mergePrivacyJudge(inner, t.guard.reason(searchRoot(ctx, params.Path)))
}

// PrivacyGuardedGlobTool is fl1nt's glob with the macOS privacy-scope signal
// merged into its Judge and, on darwin, a description naming it; Limits and
// every other method are the inner tool's.
type PrivacyGuardedGlobTool struct {
	*builtins.GlobTool
	guard       privacyScopeGuard
	description string
}

// NewPrivacyGuardedGlobTool wraps inner for the host platform.
func NewPrivacyGuardedGlobTool(inner *builtins.GlobTool) *PrivacyGuardedGlobTool {
	return newPrivacyGuardedGlobTool(inner, isDarwin)
}

func newPrivacyGuardedGlobTool(inner *builtins.GlobTool, darwin bool) *PrivacyGuardedGlobTool {
	desc := inner.Description()
	if darwin {
		desc = darwinGlobDescription
	}
	return &PrivacyGuardedGlobTool{GlobTool: inner, guard: newPrivacyScopeGuard(darwin), description: desc}
}

// Description is the inner text off darwin and darwinGlobDescription on it.
func (t *PrivacyGuardedGlobTool) Description() string { return t.description }

// Judge escalates a pattern that descends below a walk root containing
// protected folders. The walk starts at the pattern's literal prefix, and a
// single-segment remainder only lists that directory.
func (t *PrivacyGuardedGlobTool) Judge(ctx context.Context, input json.RawMessage) sdktools.JudgeOutcome {
	inner := t.GlobTool.Judge(ctx, input)
	var params builtins.GlobInput
	if err := json.Unmarshal(input, &params); err != nil || params.Pattern == "" {
		return inner
	}
	base, rest := doublestar.SplitPattern(params.Pattern)
	if !strings.Contains(rest, "/") && !strings.Contains(rest, "**") {
		return inner
	}
	root := searchRoot(ctx, params.Path)
	if root != "" && base != "." {
		// Raw join, as os.DirFS(root) + base resolves it; Join would Clean.
		root += string(filepath.Separator) + filepath.FromSlash(base)
		if !isDir(root) {
			root = ""
		}
	}
	return mergePrivacyJudge(inner, t.guard.reason(root))
}

// The darwin descriptions restate fl1nt's text (byte-identical elsewhere) in
// the room the 1200-character guard leaves for the privacy hint line;
// TestPrivacyGuardedDescriptions pins the guard, the rubric and the inputs.
const darwinRipgrepDescription = `Purpose: fast regex/literal content search across files, returning "file:line: content" matches with optional context lines. Respects .gitignore and skips binary files.
Use when: you need lines matching known text — identifiers, error messages, config keys, function definitions. For files by name use glob; for meaning-based discovery use semantic_search; to read a match use read_file.
Inputs: pattern (regex or literal) — required; optional context_lines; optional file_pattern (glob filter like *.go); ignore_case; include_hidden; optional path (scope the search to a directory).
Outputs: matched lines with file and line number, plus context when requested; empty output = no matches.
macOS: searching a tree that holds Desktop, Documents, Downloads, ~/Library, /Volumes or similar protected folders (e.g. ~) needs approval — narrow path to the specific folder.
Example: pattern "func TestRouter" with file_pattern "*_test.go" locates the test functions.
Anti-example: inputs are exactly pattern, path, file_pattern, ignore_case, context_lines, include_hidden; not for file discovery by name (glob); case-sensitive unless ignore_case=true; escape regex metacharacters in a literal.`

const darwinGlobDescription = `Purpose: find files and directories by name pattern — * within a level, ** across levels (e.g. **/*.go, src/**/*.ts). Symlinked directories are not traversed, results outside the session roots are dropped, and a walk is bounded (result cap, entry budget, timeout).
Use when: you know the name/extension shape but not the exact path. For one directory's contents use list_directory; to search file contents use ripgrep; to open a found path use read_file.
Inputs: pattern (glob expression) — required, no default; optional path (base directory, defaults to the workspace); optional type filter (files | dirs | all; default files).
Outputs: matching paths; a trailing "/" marks a directory (type: dirs or all).
macOS: a recursive pattern over a tree that holds Desktop, Documents, Downloads, ~/Library, /Volumes or similar protected folders (e.g. ~) needs approval — narrow path to the specific folder.
Example: pattern "**/*.go" with path "core/" finds every Go file in core/.
Anti-example: an empty {} call is invalid — pattern is required; not for content search (ripgrep); not for listing one directory (list_directory); '*' stays within one level — use '**' to recurse.`

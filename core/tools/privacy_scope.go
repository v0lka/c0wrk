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

// Recursive-search guard against macOS privacy (TCC) prompts:
// specs/domains/tool-system/builtins.md, "macOS Privacy-Protected Folders".

// protectedDir is one location whose recursive traversal makes macOS ask the
// user for access. A folder (Desktop, Documents, ...) is a consent unit: a
// root inside it, itself included, passes because the user named it. A tree
// (~/Library, /Volumes) only holds protected children: its own root is
// refused, while a root strictly below it names one child and passes.
type protectedDir struct {
	path string
	tree bool
}

// macOSPrivacyProtectedDirs returns the darwin protected list; nil elsewhere.
func macOSPrivacyProtectedDirs() []protectedDir {
	if runtime.GOOS != "darwin" {
		return nil
	}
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

// privacyScopeGuard refuses a recursive walk whose root contains a protected
// location, per the protectedDir rules.
type privacyScopeGuard struct {
	protected func() []protectedDir
}

func newPrivacyScopeGuard() privacyScopeGuard {
	return privacyScopeGuard{protected: macOSPrivacyProtectedDirs}
}

// refusal returns the model-facing refusal for walking root, or "" to allow.
func (g privacyScopeGuard) refusal(root string) string {
	if root == "" || g.protected == nil {
		return ""
	}
	root = pathutil.ResolveExistingPrefix(filepath.Clean(root))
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
	return fmt.Sprintf("refused: a recursive search from %s would traverse macOS privacy-protected folders (%s), "+
		"and macOS would interrupt the user with an access prompt for each of them. "+
		"Set path to the specific directory that holds the target (for example a project directory), "+
		"or to the protected folder itself only when the user explicitly asked to search it.",
		root, strings.Join(contained, ", "))
}

// searchRoot mirrors the builtins' root resolution: empty means the
// workspace, a relative path is workspace-relative.
func searchRoot(ctx context.Context, path string) string {
	ws := sdktools.WorkspacePathFrom(ctx)
	switch {
	case path == "":
		return ws
	case filepath.IsAbs(path):
		return path
	case ws == "":
		return ""
	default:
		return filepath.Join(ws, path)
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// PrivacyGuardedRipgrepTool is fl1nt's ripgrep with the privacy-scope guard
// in front of Execute; every other method is the inner tool's.
type PrivacyGuardedRipgrepTool struct {
	*builtins.RipgrepTool
	guard privacyScopeGuard
}

// NewPrivacyGuardedRipgrepTool wraps inner with the darwin protected list.
func NewPrivacyGuardedRipgrepTool(inner *builtins.RipgrepTool) *PrivacyGuardedRipgrepTool {
	return &PrivacyGuardedRipgrepTool{RipgrepTool: inner, guard: newPrivacyScopeGuard()}
}

// Execute refuses a directory root that contains protected folders; parse
// and validation errors stay with the inner tool.
func (t *PrivacyGuardedRipgrepTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params builtins.RipgrepInput
	if err := json.Unmarshal(input, &params); err == nil && params.Pattern != "" {
		if root := searchRoot(ctx, params.Path); isDir(root) {
			if msg := t.guard.refusal(root); msg != "" {
				return sdktools.ToolResult{Content: msg, IsError: true}, nil
			}
		}
	}
	return t.RipgrepTool.Execute(ctx, input)
}

// PrivacyGuardedGlobTool is fl1nt's glob with the privacy-scope guard in
// front of Execute; every other method (Limits included) is the inner tool's.
type PrivacyGuardedGlobTool struct {
	*builtins.GlobTool
	guard privacyScopeGuard
}

// NewPrivacyGuardedGlobTool wraps inner with the darwin protected list.
func NewPrivacyGuardedGlobTool(inner *builtins.GlobTool) *PrivacyGuardedGlobTool {
	return &PrivacyGuardedGlobTool{GlobTool: inner, guard: newPrivacyScopeGuard()}
}

// Execute refuses a pattern that descends below a root containing protected
// folders. The walk starts at the pattern's literal prefix, and a
// single-segment remainder only lists that directory, so neither reads a
// protected folder's contents.
func (t *PrivacyGuardedGlobTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params builtins.GlobInput
	if err := json.Unmarshal(input, &params); err == nil && params.Pattern != "" {
		if root := searchRoot(ctx, params.Path); root != "" {
			base, rest := doublestar.SplitPattern(params.Pattern)
			if strings.Contains(rest, "/") || strings.Contains(rest, "**") {
				if walkRoot := filepath.Join(root, filepath.FromSlash(base)); isDir(walkRoot) {
					if msg := t.guard.refusal(walkRoot); msg != "" {
						return sdktools.ToolResult{Content: msg, IsError: true}, nil
					}
				}
			}
		}
	}
	return t.GlobTool.Execute(ctx, input)
}

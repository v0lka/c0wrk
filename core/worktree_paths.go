package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/safeio"
)

// WorktreeRepositoryMarker binds a managed container to its repository; it
// survives tree removal and config changes — specs/domains/session-worktrees.md.
const WorktreeRepositoryMarker = ".c0wrk-worktree-repository"

// IsManagedWorktreePath recognizes a direct child of the legacy container or a
// marked container belonging to repoRoot, independently of current config
// (specs/domains/session-worktrees.md). Callers still validate portable names
// and live git membership before lifecycle operations.
//
// Both the legacy-container and the marker comparison go through
// pathutil.SamePath: the repository root may arrive in git's on-disk
// spelling ("…/flawgate", from a worktree listing) while the container or
// the marker recorded the project's registered spelling ("…/Flawgate") —
// one repository, two spellings on a case-insensitive filesystem. An exact
// string compare classified such a tree as external and the vector routing
// then refused it as "not a managed worktree".
func IsManagedWorktreePath(repoRoot, target string) bool {
	if !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return false
	}
	container := filepath.Dir(target)
	legacy := filepath.Join(repoRoot, WorktreesRelativePath)
	if !pathutil.SamePath(container, legacy) {
		if pathutil.ResolveExistingPrefix(container) != container {
			return false
		}
		marker := filepath.Join(container, WorktreeRepositoryMarker)
		fi, err := os.Lstat(marker)
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
		data, err := safeio.ReadFile(marker)
		if err != nil || !pathutil.SamePath(strings.TrimSpace(string(data)), repoRoot) {
			return false
		}
	}
	return ValidateWorktreeContainerPath(container, target) == nil
}

// IsProjectScopedWorktreePath recognizes a direct child of a project-scoped
// managed container (<...>/<projectID>/<ProjectWorktreesSegment>/<name>) by
// its project-id layout alone — marker-independent, so a recorded binding
// stays decodable after the marker or app-data container is removed
// (specs/domains/session-worktrees.md); containment and symlink-safety still
// hold. Foreign (git-listed) trees keep the stricter IsManagedWorktreePath.
func IsProjectScopedWorktreePath(projectID, target string) bool {
	if projectID == "" || !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return false
	}
	container := filepath.Dir(target)
	if filepath.Base(container) != ProjectWorktreesSegment {
		return false
	}
	if filepath.Base(filepath.Dir(container)) != projectID {
		return false
	}
	return ValidateWorktreeContainerPath(container, target) == nil
}

// ValidateWorktreeContainerPath checks a direct child and refuses redirection
// below the container. System/operator ancestors are resolved by provisioning.
func ValidateWorktreeContainerPath(container, target string) error {
	if !filepath.IsAbs(container) || filepath.Clean(container) != container || filepath.Dir(target) != container {
		return errors.New("worktree must be a direct child of an absolute clean container")
	}
	for _, p := range []string{container, target} {
		fi, err := os.Lstat(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && (!fi.IsDir() || fi.Mode()&os.ModeSymlink != 0) {
			return errors.New("worktree container and tree must be real directories")
		}
	}
	within, err := pathutil.IsWithinPath(container, target)
	if err != nil {
		return err
	}
	if !within {
		return errors.New("worktree escapes its container")
	}
	return nil
}

// MarkWorktreeContainer creates an owner-only repository marker without
// replacing a foreign marker. The caller supplies a validated configured path.
func MarkWorktreeContainer(repoRoot, container string) error {
	if err := ValidateWorktreeContainerPath(container, filepath.Join(container, "probe")); err != nil {
		return err
	}
	if pathutil.ResolveExistingPrefix(container) != container {
		return errors.New("worktree container has a symlinked ancestor")
	}
	if err := safeio.MkdirAllReal(container, 0o700); err != nil {
		return err
	}
	// Reject a link anywhere below the canonical existing ancestor: MkdirAllReal
	// resolves pre-existing links for system compatibility, not authorization.
	if pathutil.ResolveExistingPrefix(container) != container {
		return errors.New("worktree container has a symlinked ancestor")
	}
	// The marker records the repository root in its canonical spelling
	// (symlink-resolved, on-disk letter case) so a later reader comparing
	// either spelling against it agrees; a legacy marker in another
	// spelling of the same repository is honored (SamePath) and never
	// rewritten, while a marker naming a DIFFERENT repository is refused.
	marker := filepath.Join(container, WorktreeRepositoryMarker)
	want := pathutil.CanonicalPath(repoRoot)
	if fi, err := os.Lstat(marker); err == nil && !fi.Mode().IsRegular() {
		return errors.New("worktree repository marker must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := safeio.ReadFile(marker)
	if err == nil {
		if !pathutil.SamePath(strings.TrimSpace(string(data)), want) {
			return errors.New("worktree container belongs to another repository")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return safeio.WriteFileAtomic(marker, []byte(want+"\n"), 0o600)
}

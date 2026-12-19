package backend

// Git-config intake warnings: opening a repository whose .git/config carries
// dangerous keys emits project:git_config_risk before agent work starts.
// Detection only — exec-free text parsing; neutralization happens in the git
// spawn layer, never the UI (specs/architecture/security-model.md,
// specs/decisions/033-git-subprocess-hardening.md). Anything not provably
// clean fails closed into a warning; trusted repositories run raw git
// (specs/decisions/034-git-trust-opt-out.md, 070-git-semantic-trust.md).

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/gittrust"
	"github.com/v0lka/c0wrk/core/workspace"
	"github.com/v0lka/fl1nt/safeio"
)

// Source values carried in a project:git_config_risk payload — what was
// opened when the suspicious config was found.
const (
	GitConfigRiskSourceProject = "project"
	GitConfigRiskSourceWorkdir = "workdir"
	// GitConfigRiskSourceSpawn marks a warning raised by the git spawn
	// layer: a raw-eligible trusted repository's live config no longer
	// matched the semantic fingerprint recorded at trust time, the trust was
	// evicted, and the same reasoned recheck the intake paths run re-emits
	// the warning (ADR-070's recheck, extended to the spawn path).
	GitConfigRiskSourceSpawn = "spawn"
)

// gitConfigRiskNotice is the standing safety note carried with every warning:
// hooks never run and the listed config-driven programs are neutralized on
// every git invocation, remote operations included. It informs without
// implying the config executed.
const gitConfigRiskNotice = "Repository-defined git hooks do not run inside c0wrk: the config-driven programs listed below are blocked or neutralized on every git invocation c0wrk makes, remote operations (pull, push, fetch) included. Continue only if you trust this repository."

// gitConfigDriftReason is the Reason for semantic drift of a trusted
// repository's command-bearing config: trust evicted, repository hardened
// again (inert branch/alias churn never fires this — ADR-070).
const gitConfigDriftReason = "This repository was previously trusted, but its command-bearing git configuration changed since you trusted it — the diff below shows the security-relevant changes only (routine branch-tracking and alias bookkeeping never triggers this warning). The trust has been revoked and the repository is hardened again; re-trust it only if the change is expected."

// gitConfigTrustUnverifiableReason is the Reason when a v1 trust record
// cannot be migrated to the semantic fingerprint (missing/corrupted
// snapshot): revoked fail-closed; re-trusting re-captures a fresh snapshot.
const gitConfigTrustUnverifiableReason = "This repository was previously trusted, but the git-config snapshot recorded at trust time could no longer be read or interpreted, so the trust cannot be carried over. The trust has been revoked and the repository is hardened again; review the repository's current git configuration and re-trust it only if it is the configuration you originally trusted."

// gitConfigTransientDriftReason is the Reason when a spawn-caught trust drift
// has rolled back before the drift handler's recheck: the config reproduces
// the trusted identity again, the record stays, but the attempt (and the one
// hardened spawn it caused) must still reach the user instead of vanishing
// into the recheck's dedup.
const gitConfigTransientDriftReason = "This repository is trusted, and a git operation caught its command-bearing configuration differing from the state recorded at trust time — that operation ran with the hardened settings. By the time the change was rechecked, the configuration matched the trusted state again, so the trust record was kept. If you did not make this change, review the repository's git configuration."

// gitConfigTransientDriftNotice is the standing note for the transient-drift
// notification: unlike the intake and eviction warnings, the trust record
// SURVIVES this incident (the config matched the trusted state again at
// recheck), so the hooks-do-not-run notice would be false here.
const gitConfigTransientDriftNotice = "This repository remains trusted: one git operation ran with the hardened settings after a caught configuration mismatch, and the configuration matched the trusted state again by the time the change was rechecked."

// GitConfigRiskFinding is one detected danger, as delivered to the frontend.
type GitConfigRiskFinding struct {
	// Key is the full dotted config key ("core.fsmonitor",
	// "filter.lfs.process") or a synthetic marker for dangers that are not a
	// single key ("(include directive)", "(config unreadable)").
	Key string `json:"key"`
	// Description is a human-readable explanation of the vector and how
	// c0wrk handles it (produced by the core/workspace scanner).
	Description string `json:"description"`
}

// GitConfigRiskData is the payload of the global project:git_config_risk event.
type GitConfigRiskData struct {
	// Path is the repository WORK-TREE ROOT the warning is attributed to
	// (resolved from the scanned project workspace or work directory via
	// workspace.ResolveWorkTreeRoot, review [52] — the scan walks up to the
	// parent repository, so attribution and trust key on its root).
	Path string `json:"path"`
	// Source is "project" (project switch), "workdir" (added auxiliary
	// working directory), or "spawn" (a git operation caught a trusted
	// repository's config drifted from its recorded trust decision).
	Source string `json:"source"`
	// Notice is the fixed hooks-do-not-run safety note.
	Notice string `json:"notice"`
	// Findings lists every detected key / danger. Never empty when the
	// event fires.
	Findings []GitConfigRiskFinding `json:"findings"`
	// Reason is set only for evicted-trust warnings; empty for ordinary
	// first-time intake warnings.
	Reason string `json:"reason,omitempty"`
	// Diff is a human-readable diff between the trusted snapshot and the
	// current configuration ("" for ordinary first-time warnings).
	Diff string `json:"diff,omitempty"`
}

// gitRepoTrusted reports whether path's repository was marked trusted by the
// user (security.trusted_git_repos). Matching runs across every trust-key
// form of both sides, deliberately WITHOUT prefix/subtree semantics: trust
// is per repository root and must never silently cover a nested repository
// or its parent. No config loaded → nothing is trusted (fail-closed).
func (f *FrontendAPI) gitRepoTrusted(path string) bool {
	_, ok := f.trustedGitRepoEntryFor(path)
	return ok
}

// trustedGitRepoEntryFor returns a COPY of the trusted entry matching any
// trust-key form of path (workspace.TrustProbePaths), or ok=false. It
// exposes the entry — its Fingerprint included — so notifyGitConfigRisk can
// recheck the stored snapshot instead of trusting blindly; a value copy so
// the caller never holds a pointer into the mutex-guarded slice.
func (f *FrontendAPI) trustedGitRepoEntryFor(path string) (config.TrustedGitRepo, bool) {
	candidates := workspace.TrustProbePaths(path)

	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return config.TrustedGitRepo{}, false
	}
	for _, trusted := range f.config.Security.TrustedGitRepos {
		if trustEntryMatchesPath(trusted.Path, candidates) {
			return trusted, true
		}
	}
	return config.TrustedGitRepo{}, false
}

// trustEntryMatchesPath reports whether a stored entry's path denotes the
// same repository as one of the probe candidates: SYMMETRIC across every
// trust-key form of BOTH sides (workspace.TrustProbePaths), so any legacy
// spelling matches a root query and vice versa — what keeps the trust⊥harden
// exclusion, idempotency loops, and removals sound. The canonical forms
// TrustProbePaths produces carry the on-disk letter case for every EXISTING
// root, so a record in the user's casing and a probe arriving in git's
// casing meet on one form on a case-insensitive filesystem with an EXACT
// comparison; there is deliberately no letter-case fold on top — a root
// whose canonical form could not be derived (a vanished root, an unreadable
// ancestor) has no on-disk case to recover and matches only its exact
// lexical form (fail-closed), and a fold would mean probing the
// filesystem's case-sensitivity (DetectCaseInsensitive creates a file)
// per candidate on the git-operation goroutines onGitTrustDrift runs from.
// It may walk symlinks; keep it off hot loops' inner iterations.
func trustEntryMatchesPath(entryPath string, candidates []string) bool {
	for _, form := range workspace.TrustProbePaths(entryPath) {
		for _, c := range candidates {
			if form == c {
				return true
			}
		}
	}
	return false
}

// writeGitConfigSnapshot stores snapshot bytes content-addressed under
// ~/.c0wrk/git-config-snapshots/<fingerprint> (directory created lazily;
// errors when the agent dir is unset — tests that trust a repo must set it).
func (f *FrontendAPI) writeGitConfigSnapshot(fingerprint string, snapshot []byte) error {
	f.seedAcquire()
	if f.agentDir == "" {
		return errors.New("agent dir not set")
	}
	dir := config.GitConfigSnapshotsDir(f.agentDir)
	// REAL directories only (review [108]): os.MkdirAll accepts a
	// symlink-to-directory, so a swapped-in link would redirect snapshot
	// writes and reads outside ~/.c0wrk; a pre-existing operator symlink
	// resolves as intent.
	if err := safeio.MkdirAllReal(dir, 0o755); err != nil {
		return fmt.Errorf("creating git-config snapshot directory: %w", err)
	}
	// safeio.WriteFile refuses non-regular targets (a planted FIFO would
	// block forever); since the write is destructive (O_TRUNC) and Windows
	// resolves a final symlink, that symlink is refused explicitly on every
	// platform instead of relying on the no-follow open.
	snapshotPath := filepath.Join(dir, fingerprint)
	if info, lerr := os.Lstat(snapshotPath); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write git-config snapshot: %s is a symlink", snapshotPath)
	}
	return safeio.WriteFile(snapshotPath, snapshot, 0o644)
}

// readGitConfigSnapshot returns the previously-stored snapshot bytes for a
// fingerprint, or an error when none is stored (or the agent dir is unset).
func (f *FrontendAPI) readGitConfigSnapshot(fingerprint string) ([]byte, error) {
	f.seedAcquire()
	if f.agentDir == "" {
		return nil, errors.New("agent dir not set")
	}
	return safeio.ReadFile(filepath.Join(config.GitConfigSnapshotsDir(f.agentDir), fingerprint))
}

// syncGitTrustRegistry mirrors security.trusted_git_repos into the
// process-wide core/gittrust registry the spawn layer consults before raw
// git (ADR-034). Entries register under their REPOSITORY TRUST ROOT — the
// registry canonicalizes a spelling (symlinks, on-disk letter case) but
// never a worktree→root relation, so a legacy worktree-keyed entry must
// register the main root; an unresolvable pointer chain mirrors verbatim
// (the form degraded probes still reach). Each entry carries the semantic
// fingerprint the trust decision was bound to (ADR-070), which the spawn
// layer re-checks before every raw git; an entry whose identity is empty (a
// v1 record awaiting its next-open migration) registers without one and the
// spawn layer keeps the hardened path. Harden entries never mirror.
// Caller holds configMu in concurrent contexts.
func (f *FrontendAPI) syncGitTrustRegistry() {
	if f.config == nil {
		gittrust.ReplaceEntries(nil)
		return
	}
	entries := make([]gittrust.Entry, 0, len(f.config.Security.TrustedGitRepos))
	for _, r := range f.config.Security.TrustedGitRepos {
		registered := r.Path
		if root := workspace.ResolveGitTrustRoot(r.Path); root != "" {
			registered = root
		}
		entries = append(entries, gittrust.Entry{Root: registered, SemanticFingerprint: r.SemanticFingerprint})
	}
	gittrust.ReplaceEntries(entries)
}

// dedupeTrustedGitRepos collapses trusted_git_repos records that denote the
// SAME repository under different spellings — the residue of the letter-case
// aliasing ADR-158 closed (a root trusted from a worktree recorded the
// git-spelled root beside the user-spelled one already in the list). Run
// once at startup before the first registry mirror. Fail-soft: a list that
// cannot be persisted is logged and left as found, and the canonical
// comparisons (trustEntryMatchesPath) keep honoring every remaining record
// either way. Among duplicates the record with a verifiable semantic
// fingerprint wins over one without, then the first occurrence; a dropped
// record's content-addressed snapshots stay on disk (harmless, and shared
// by fingerprint with the survivor when the identities agree).
func (f *FrontendAPI) dedupeTrustedGitRepos() {
	f.configMu.Lock()
	defer f.configMu.Unlock()
	if f.config == nil {
		return
	}
	entries := f.config.Security.TrustedGitRepos
	kept := make([]config.TrustedGitRepo, 0, len(entries))
	dropped := 0
	for _, candidate := range entries {
		probes := workspace.TrustProbePaths(candidate.Path)
		dup := -1
		for i, k := range kept {
			if trustEntryMatchesPath(k.Path, probes) {
				dup = i
				break
			}
		}
		if dup < 0 {
			kept = append(kept, candidate)
			continue
		}
		if kept[dup].SemanticFingerprint == "" && candidate.SemanticFingerprint != "" {
			kept[dup] = candidate
		}
		dropped++
	}
	if dropped == 0 {
		return
	}
	f.config.Security.TrustedGitRepos = kept
	f.log().Warn("trusted git repositories: collapsed duplicate records naming one repository under different spellings",
		"dropped", dropped, "kept", len(kept))
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist the deduplicated trusted git repositories", "error", err)
	}
}

// migratePathBearingSemanticFingerprints rewrites trusted_git_repos records
// whose semantic fingerprint was computed by the pre-path-free scheme — the
// SHA-256 of the PATH-BEARING SemanticSnapshot — into the path-free identity
// SemanticFingerprint() computes now. Run once at startup, after
// dedupeTrustedGitRepos and BEFORE the first registry mirror: a record left
// in the old format registers an identity no live scan can reproduce, so the
// first raw-eligible spawn would evict the trust and the recheck would warn
// with an EMPTY diff — a wave of false "trust revoked" on upgrade. The
// identity is recovered from the STORED semantic snapshot, never by
// re-scanning (the trust stays bound to the bytes the user reviewed): the
// snapshot re-renders into the path-free projection, and when that hashes
// differently from the recorded fingerprint, the semantic snapshot is stored
// under the new name and the record updated. A missing or corrupted snapshot
// is left untouched — the existing fail-closed path (recheckTrustedGitRepo's
// "(trust unverifiable)" / drift branches) owns it at the next open. An
// already path-free record (a re-run, or one written by this build) hashes
// back to its own fingerprint and changes nothing; a v1 record (empty
// identity) stays with migrateTrustedGitRepoRecord. The list is persisted
// once, under configMu, only when something moved.
func (f *FrontendAPI) migratePathBearingSemanticFingerprints() {
	f.configMu.Lock()
	defer f.configMu.Unlock()
	if f.config == nil {
		return
	}
	migrated := 0
	for i := range f.config.Security.TrustedGitRepos {
		entry := &f.config.Security.TrustedGitRepos[i]
		if entry.SemanticFingerprint == "" {
			continue
		}
		stored, err := f.readGitConfigSnapshot(entry.SemanticFingerprint)
		if err != nil {
			continue
		}
		fingerprint, semantic, err := workspace.SemanticFingerprintFromSnapshot(stored, f.log())
		if err != nil {
			continue
		}
		if fingerprint == entry.SemanticFingerprint {
			continue
		}
		// Old-scheme content address: the pre-path-free fingerprint WAS the
		// SHA-256 of the stored semantic bytes, so a file that no longer
		// hashes to its name is corrupted (or was never an old-format
		// snapshot) — its content must not be carried into a new identity.
		if sum := sha256.Sum256(stored); hex.EncodeToString(sum[:]) != entry.SemanticFingerprint {
			continue
		}
		if err := f.writeGitConfigSnapshot(fingerprint, semantic); err != nil {
			f.log().Warn("failed to store the path-free git-config semantic snapshot", "path", entry.Path, "error", err)
			continue
		}
		entry.SemanticFingerprint = fingerprint
		migrated++
	}
	if migrated == 0 {
		return
	}
	// Persisted UNDER configMu (review [103]): config.Save's yaml.Marshal
	// ranges the live config maps — marshalling outside the lock races a
	// concurrent Settings save into a fatal concurrent map access.
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist the trusted git repositories migrated to the path-free identity", "error", err)
	}
	f.log().Info("trusted git repositories: migrated semantic fingerprints to the path-free identity", "migrated", migrated)
}

// GetTrustedGitRepos returns the trusted repository roots as a defensive
// copy, never nil (JSON []).
func (f *FrontendAPI) GetTrustedGitRepos() []string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return []string{}
	}
	out := make([]string, 0, len(f.config.Security.TrustedGitRepos))
	for _, trusted := range f.config.Security.TrustedGitRepos {
		out = append(out, trusted.Path)
	}
	return out
}

// TrustGitRepo marks a repository root as trusted: its intake warning is
// suppressed and the spawn layer runs raw git for it (ADR-034,
// specs/decisions/070-git-semantic-trust.md). The REPOSITORY TRUST ROOT is
// stored — trusting any path inside a repository trusts it whole, worktrees
// included. The decision binds the byte-level fingerprint AND the semantic
// fingerprint (the DANGEROUS subset, workspace.SemanticSnapshot), both
// stored content-addressed for later rechecks: inert churn refreshes the
// bytes, semantic change evicts. Unscannable → refused fail-closed.
// Idempotent across every trust-key form.
func (f *FrontendAPI) TrustGitRepo(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("path is required")
	}
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return fmt.Errorf("repository path must be absolute: %s", path)
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		return fmt.Errorf("repository directory does not exist: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("repository path is not a directory: %s", cleaned)
	}
	// Normalize to the repository trust root — the form warnings are
	// attributed to, so risk.path round-trips through the trust check (a
	// linked worktree normalizes to the MAIN root its commit surface is
	// shared with).
	if root := workspace.ResolveGitTrustRoot(cleaned); root != "" {
		cleaned = root
	}

	// Fail closed on a nil config before doing any I/O: with no config
	// loaded nothing can be trusted.
	f.configMu.RLock()
	cfgNil := f.config == nil
	f.configMu.RUnlock()
	if cfgNil {
		return errors.New("config not initialized")
	}

	// Capture the snapshot BEFORE mutating config: the decision is bound to
	// the exact bytes the user reviewed — byte-level fingerprint (drift
	// diff, v1→v2 migration) and semantic fingerprint (the lifecycle key).
	scanned, err := workspace.ScanGitConfig(cleaned, f.log())
	if err != nil {
		return fmt.Errorf("cannot fingerprint repository config (fail closed): %w", err)
	}
	scanned.ResolveIncludes(f.log())
	fingerprint := scanned.Fingerprint()
	if err := f.writeGitConfigSnapshot(fingerprint, scanned.Snapshot()); err != nil {
		return fmt.Errorf("cannot store repository config snapshot (fail closed): %w", err)
	}
	semanticFingerprint := scanned.SemanticFingerprint()
	if err := f.writeGitConfigSnapshot(semanticFingerprint, scanned.SemanticSnapshot()); err != nil {
		return fmt.Errorf("cannot store repository config semantic snapshot (fail closed): %w", err)
	}

	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	// Idempotent across every trust-key form: a duplicate record would
	// re-fire the intake warning on the next open.
	candidates := workspace.TrustProbePaths(cleaned)
	for _, trusted := range f.config.Security.TrustedGitRepos {
		if trustEntryMatchesPath(trusted.Path, candidates) {
			return nil
		}
	}
	// A root cannot be both trusted and hardened (validation enforces the
	// exclusion); trusting a hardened root drops the hardening.
	f.removeHardenPathLocked(cleaned)
	f.config.Security.TrustedGitRepos = append(f.config.Security.TrustedGitRepos, config.TrustedGitRepo{Path: cleaned, Fingerprint: fingerprint, SemanticFingerprint: semanticFingerprint})
	f.syncGitTrustRegistry()
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist trusted git repositories", "error", err)
	}
	return nil
}

// RemoveTrustedGitRepo removes a repository root from the trusted list (its
// warning returns on the next open). Idempotent; prunes every trust-key form
// of the path so no spelling becomes an unremovable zombie.
func (f *FrontendAPI) RemoveTrustedGitRepo(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("path is required")
	}
	candidates := workspace.TrustProbePaths(path)

	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	kept := make([]config.TrustedGitRepo, 0, len(f.config.Security.TrustedGitRepos))
	removed := false
	for _, trusted := range f.config.Security.TrustedGitRepos {
		if trustEntryMatchesPath(trusted.Path, candidates) {
			removed = true
			continue
		}
		kept = append(kept, trusted)
	}
	if !removed {
		return nil
	}
	f.config.Security.TrustedGitRepos = kept
	f.syncGitTrustRegistry()
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist trusted git repositories", "error", err)
	}
	return nil
}

// removeTrustedPathLocked removes every trusted entry denoting the same
// repository as cleaned (all trust-key forms), so a legacy-spelled entry
// cannot survive a hardening as a raw-git-eligible zombie. Caller holds
// configMu.Lock; no registry sync or persist — callers do that once after
// all mutations.
func (f *FrontendAPI) removeTrustedPathLocked(cleaned string) bool {
	candidates := workspace.TrustProbePaths(cleaned)
	kept := make([]config.TrustedGitRepo, 0, len(f.config.Security.TrustedGitRepos))
	removed := false
	for _, t := range f.config.Security.TrustedGitRepos {
		if trustEntryMatchesPath(t.Path, candidates) {
			removed = true
			continue
		}
		kept = append(kept, t)
	}
	f.config.Security.TrustedGitRepos = kept
	return removed
}

// removeHardenPathLocked is removeTrustedPathLocked's mirror for hardened
// entries, so a legacy worktree-keyed hardening cannot survive a trust
// decision for the repository root. Caller holds configMu.Lock.
func (f *FrontendAPI) removeHardenPathLocked(cleaned string) bool {
	candidates := workspace.TrustProbePaths(cleaned)
	kept := make([]string, 0, len(f.config.Security.HardenGitRepos))
	removed := false
	for _, h := range f.config.Security.HardenGitRepos {
		if trustEntryMatchesPath(h, candidates) {
			removed = true
			continue
		}
		kept = append(kept, h)
	}
	f.config.Security.HardenGitRepos = kept
	return removed
}

// GetHardenGitRepos returns the hardened repository roots (always
// neutralized, never raw-git eligible) as a defensive copy, never nil.
func (f *FrontendAPI) GetHardenGitRepos() []string {
	f.configMu.RLock()
	defer f.configMu.RUnlock()

	if f.config == nil {
		return []string{}
	}
	out := make([]string, len(f.config.Security.HardenGitRepos))
	copy(out, f.config.Security.HardenGitRepos)
	return out
}

// HardenGitRepo marks a repository root as hardened: never raw-git eligible,
// its warning never suppressed. The inverse of trust — drops and unregisters
// any trusted entry for the same repository (mutual exclusion), normalized
// like TrustGitRepo. Idempotent across every trust-key form.
func (f *FrontendAPI) HardenGitRepo(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("path is required")
	}
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return fmt.Errorf("repository path must be absolute: %s", path)
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		return fmt.Errorf("repository directory does not exist: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("repository path is not a directory: %s", cleaned)
	}
	if root := workspace.ResolveGitTrustRoot(cleaned); root != "" {
		cleaned = root
	}

	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	// Idempotent across every trust-key form (matching as in TrustGitRepo).
	candidates := workspace.TrustProbePaths(cleaned)
	for _, h := range f.config.Security.HardenGitRepos {
		if trustEntryMatchesPath(h, candidates) {
			return nil
		}
	}
	// A root cannot be both hardened and trusted: hardening drops trust (and
	// the spawn-layer raw-git registration).
	f.removeTrustedPathLocked(cleaned)
	f.config.Security.HardenGitRepos = append(f.config.Security.HardenGitRepos, cleaned)
	f.syncGitTrustRegistry()
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist hardened git repositories", "error", err)
	}
	return nil
}

// RemoveHardenGitRepo removes a repository root from the hardened list.
// Idempotent; prunes every trust-key form like RemoveTrustedGitRepo.
func (f *FrontendAPI) RemoveHardenGitRepo(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("path is required")
	}
	candidates := workspace.TrustProbePaths(path)

	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	kept := make([]string, 0, len(f.config.Security.HardenGitRepos))
	removed := false
	for _, h := range f.config.Security.HardenGitRepos {
		if trustEntryMatchesPath(h, candidates) {
			removed = true
			continue
		}
		kept = append(kept, h)
	}
	if !removed {
		return nil
	}
	f.config.Security.HardenGitRepos = kept
	if err := f.persistConfig(); err != nil {
		f.log().Warn("failed to persist hardened git repositories", "error", err)
	}
	return nil
}

// notifyGitConfigRisk scans path's git config and emits project:git_config_risk
// when the config is not provably clean (fail-closed complement of
// GitConfigInfo.Clean; no .git → clean). A trusted repository stays silent
// only while it matches its snapshot — on drift the trust is evicted and the
// repo re-warns with a diff (recheckTrustedGitRepo). Synchronous, emitted
// after project:switched / workdirs:changed ("opened, then warned"); no-op
// without an emitter (tests). Attribution and trust key on the repository
// trust root (ADR-033); the entry lookup and the scan still run on the given
// path — relative core.attributesFile anchors where git runs.
func (f *FrontendAPI) notifyGitConfigRisk(source, path string) {
	f.seedAcquire()
	if f.emitEvent == nil {
		return
	}
	displayPath := path
	if root := workspace.ResolveGitTrustRoot(path); root != "" {
		displayPath = root
	}
	if trusted, ok := f.trustedGitRepoEntryFor(path); ok {
		f.recheckTrustedGitRepo(source, displayPath, trusted, false)
		return
	}
	info, err := workspace.ScanGitConfig(path, f.log())
	if err != nil {
		// Fail closed: an unreadable or oversized config cannot be proven
		// safe, so it is itself a warning.
		f.emitEvent(EventGitConfigRisk, GitConfigRiskData{
			Path:   displayPath,
			Source: source,
			Notice: gitConfigRiskNotice,
			Findings: []GitConfigRiskFinding{{
				Key: "(config unreadable)",
				Description: fmt.Sprintf(
					"The git configuration of the repository at %s could not be read (%v). Treat this repository as untrusted.", displayPath, err),
			}},
		})
		return
	}
	if info.Clean() {
		return
	}

	findings := buildGitConfigFindings(info)

	f.emitEvent(EventGitConfigRisk, GitConfigRiskData{
		Path:     displayPath,
		Source:   source,
		Notice:   gitConfigRiskNotice,
		Findings: findings,
	})
}

// recheckTrustedGitRepo decides whether a trusted repository stays silent.
// The lifecycle keys on the SEMANTIC fingerprint (ADR-070): both fingerprints
// unchanged → silence; bytes differ, semantics not → inert by construction,
// refresh the raw snapshot silently; semantics differ (or unscannable —
// fail closed) → evict and re-warn with the SEMANTIC diff. Pre-semantic
// records are migrated from their raw snapshot first
// (migrateTrustedGitRepoRecord); unrecoverable identity fails closed. The
// scan runs on displayPath — trust is fingerprinted under the resolved root.
//
// driftCaught marks a recheck that follows the spawn layer's EvictDrifted
// (the drift handler path): in that case even a RESTORED config must not
// vanish into the two silent branches below — the drift was real, evicted
// the registry trust, and hardened one spawn, so the minimal spawn-source
// notification is emitted before the dedup (Finding: a transient drift
// otherwise left no user-visible trace at all).
func (f *FrontendAPI) recheckTrustedGitRepo(source, displayPath string, trusted config.TrustedGitRepo, driftCaught bool) {
	f.seedAcquire()
	// v1→v2 migration first: an unrecoverable record fails closed below.
	if trusted.SemanticFingerprint == "" {
		migrated := f.migrateTrustedGitRepoRecord(trusted)
		if migrated == nil {
			f.log().Debug("trusted git repository record cannot be migrated to the semantic fingerprint; evicting (fail closed)", "path", displayPath)
			f.evictTrustedGitRepo(trusted)
			f.emitEvent(EventGitConfigRisk, GitConfigRiskData{
				Path:   displayPath,
				Source: source,
				Notice: gitConfigRiskNotice,
				Reason: gitConfigTrustUnverifiableReason,
				Findings: []GitConfigRiskFinding{{
					Key: "(trust unverifiable)",
					Description: "The trust record of this repository predates the semantic trust model and its recorded snapshot could not be recovered (missing, corrupted, or not written by this scanner). " +
						"Treat this repository as untrusted.",
				}},
			})
			return
		}
		trusted = *migrated
	}

	scanned, err := workspace.ScanGitConfig(displayPath, f.log())
	if err == nil {
		scanned.ResolveIncludes(f.log())
	}

	if err == nil && scanned.SemanticFingerprint() == trusted.SemanticFingerprint {
		if driftCaught {
			// The spawn layer evicted this repository after catching a
			// semantic fingerprint mismatch; the config now reproduces the
			// trusted identity again. Both branches below are silent, so
			// without this emission the whole incident — a caught drift and
			// one hardened spawn — would leave no user-visible trace.
			f.emitEvent(EventGitConfigRisk, GitConfigRiskData{
				Path:   displayPath,
				Source: source,
				Notice: gitConfigTransientDriftNotice,
				Reason: gitConfigTransientDriftReason,
				Findings: []GitConfigRiskFinding{{
					Key:         "(transient drift)",
					Description: "A git operation caught this trusted repository's command-bearing configuration differing from the state recorded at trust time; that operation ran with the hardened settings. The configuration matched the trusted state again by the time it was rechecked, so no trust action was taken.",
				}},
			})
		}
		if scanned.Fingerprint() == trusted.Fingerprint {
			if driftCaught {
				f.log().Debug("spawn-caught git trust drift was transient; the config matches the trusted state again", "path", displayPath)
			} else {
				f.log().Debug("git-config risk warning suppressed: trusted repository unchanged", "path", displayPath)
			}
			return
		}
		// Bytes moved, meaning did not: inert by construction. The raw
		// snapshot refresh itself stays silent (a driftCaught incident was
		// already notified above).
		f.refreshTrustedGitRepoRawSnapshot(displayPath, trusted, scanned)
		return
	}

	// Semantic drift (or unreadable config — fail closed): evict so the
	// spawn layer stops running raw git. Keys on the ENTRY's stored path
	// form, so the record actually leaves the list.
	f.evictTrustedGitRepo(trusted)

	data := GitConfigRiskData{
		Path:   displayPath,
		Source: source,
		Notice: gitConfigRiskNotice,
		Reason: gitConfigDriftReason,
	}

	var currentSemantic []byte
	if err == nil {
		currentSemantic = scanned.SemanticSnapshot()
	}
	if previous, readErr := f.readGitConfigSnapshot(trusted.SemanticFingerprint); readErr == nil {
		data.Diff = workspace.DiffGitConfigSnapshots(previous, currentSemantic)
	}

	switch {
	case err != nil:
		data.Findings = []GitConfigRiskFinding{{
			Key: "(config unreadable)",
			Description: fmt.Sprintf(
				"The repository's git configuration changed since it was trusted and can no longer be read (%v). Treat this repository as untrusted.", err),
		}}
	case scanned.Clean():
		// The config is no longer dangerous; the drift itself is still
		// material because the trust was bound to the old snapshot.
		data.Findings = []GitConfigRiskFinding{{
			Key:         "(config changed)",
			Description: "The repository's git configuration changed since it was trusted.",
		}}
	default:
		data.Findings = buildGitConfigFindings(scanned)
	}

	f.emitEvent(EventGitConfigRisk, data)
}

// migrateTrustedGitRepoRecord recovers a v1 record's semantic fingerprint
// from its stored RAW snapshot — deliberately without re-scanning, so the
// identity describes the bytes the user actually reviewed, whatever the
// repository carries now. On success the record is updated and persisted and
// the semantic snapshot stored; nil means unmigratable (no fingerprint,
// missing/corrupted snapshot, uninterpretable content) and the caller must
// fail closed: evict rather than carry an unverifiable trust.
func (f *FrontendAPI) migrateTrustedGitRepoRecord(trusted config.TrustedGitRepo) *config.TrustedGitRepo {
	if trusted.Fingerprint == "" {
		// Legacy bare-path record: nothing to recover the identity from.
		f.log().Debug("trusted git repository record has no snapshot (legacy); cannot migrate", "path", trusted.Path)
		return nil
	}
	raw, err := f.readGitConfigSnapshot(trusted.Fingerprint)
	if err != nil {
		f.log().Debug("trusted git repository record migration failed: raw snapshot unreadable", "path", trusted.Path, "error", err)
		return nil
	}
	// Content-addressed store: a file that no longer hashes to its name is
	// corrupted — carrying trust over would bind it to unreviewed bytes.
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != trusted.Fingerprint {
		f.log().Debug("trusted git repository record migration failed: raw snapshot does not match its fingerprint (corrupted)", "path", trusted.Path)
		return nil
	}
	semanticFingerprint, semantic, err := workspace.SemanticFingerprintFromSnapshot(raw)
	if err != nil {
		f.log().Debug("trusted git repository record migration failed: snapshot cannot be interpreted", "path", trusted.Path, "error", err)
		return nil
	}
	if err := f.writeGitConfigSnapshot(semanticFingerprint, semantic); err != nil {
		// The identity itself is recovered; only its stored copy is missing,
		// which degrades a future drift diff, never the detection.
		f.log().Warn("failed to store migrated git-config semantic snapshot", "path", trusted.Path, "error", err)
	}

	f.configMu.Lock()
	updated := false
	for i := range f.config.Security.TrustedGitRepos {
		entry := &f.config.Security.TrustedGitRepos[i]
		if filepath.Clean(entry.Path) == filepath.Clean(trusted.Path) &&
			entry.Fingerprint == trusted.Fingerprint && entry.SemanticFingerprint == "" {
			entry.SemanticFingerprint = semanticFingerprint
			updated = true
		}
	}
	if updated {
		// Persisted UNDER configMu (review [103]): config.Save's yaml.Marshal
		// ranges the live config maps — marshalling outside the lock races a
		// concurrent Settings save into a fatal concurrent map access.
		if err := f.persistConfig(); err != nil {
			f.log().Warn("failed to persist migrated trusted git repositories", "error", err)
		}
	}
	f.configMu.Unlock()
	if !updated {
		// The record changed or vanished concurrently — no migration to report.
		return nil
	}
	f.log().Debug("trusted git repository record migrated to the semantic fingerprint", "path", trusted.Path)
	out := trusted
	out.SemanticFingerprint = semanticFingerprint
	return &out
}

// refreshTrustedGitRepoRawSnapshot rebinds a trusted entry to freshly scanned
// bytes after inert drift: only the byte-level fingerprint and its snapshot
// follow the config; the semantic snapshot rewrite is a no-op unless a
// previous write was lost (it heals the store). Nothing is emitted.
func (f *FrontendAPI) refreshTrustedGitRepoRawSnapshot(displayPath string, trusted config.TrustedGitRepo, scanned *workspace.GitConfigInfo) {
	fingerprint := scanned.Fingerprint()
	if err := f.writeGitConfigSnapshot(fingerprint, scanned.Snapshot()); err != nil {
		f.log().Warn("failed to refresh git-config snapshot for trusted repository", "path", displayPath, "error", err)
	}
	if err := f.writeGitConfigSnapshot(trusted.SemanticFingerprint, scanned.SemanticSnapshot()); err != nil {
		f.log().Warn("failed to refresh git-config semantic snapshot for trusted repository", "path", displayPath, "error", err)
	}
	f.configMu.Lock()
	updated := false
	for i := range f.config.Security.TrustedGitRepos {
		entry := &f.config.Security.TrustedGitRepos[i]
		// Match the ENTRY's own stored path, never the display form — a
		// refresh must never touch a different record.
		if filepath.Clean(entry.Path) == filepath.Clean(trusted.Path) && entry.Fingerprint == trusted.Fingerprint {
			entry.Fingerprint = fingerprint
			updated = true
		}
	}
	if updated {
		// Persisted UNDER configMu — review [103], see migrateTrustedGitRepoRecord.
		if err := f.persistConfig(); err != nil {
			f.log().Warn("failed to persist refreshed trusted git repositories", "error", err)
		}
	}
	f.configMu.Unlock()
	if !updated {
		return // the entry was evicted concurrently; nothing to refresh
	}
	f.log().Debug("git-config drift for trusted repository is inert; raw snapshot refreshed", "path", displayPath)
}

// evictTrustedGitRepo removes the trusted entry (by its stored path form, so
// legacy-spelled records still leave the list) and mirrors the removal into
// the gittrust registry so the repository hardens again. Best-effort — the
// caller emits the warning either way.
func (f *FrontendAPI) evictTrustedGitRepo(trusted config.TrustedGitRepo) {
	if err := f.RemoveTrustedGitRepo(trusted.Path); err != nil {
		f.log().Warn("failed to evict drifted trusted git repository", "path", trusted.Path, "error", err)
	}
}

// onGitTrustDrift is the core/gittrust drift handler: the git spawn layer
// caught a trusted repository whose live config no longer reproduces the
// semantic fingerprint recorded at trust time, and has already evicted the
// registry entry. Route through the same recheck the intake paths run, so
// the config record leaves the list — a stale record would re-mirror the
// evicted trust on the next registry sync — and the user receives the same
// reasoned drift warning (diff included) an open-time eviction produces;
// a drift that rolled back before this recheck emits the minimal
// transient-drift notification instead of vanishing into the dedup
// (recheckTrustedGitRepo's driftCaught branches).
// Runs on git-operation goroutines: the registry lock is released before the
// handler fires, and this method takes only configMu, so the lock order
// (registry → config) stays one-directional.
func (f *FrontendAPI) onGitTrustDrift(root string) {
	entry, ok := f.trustedGitRepoEntryFor(root)
	if !ok {
		// No config record behind the registry entry (removed concurrently,
		// or the trust list mutated between the drift and the handler): the
		// registry eviction is the whole job — nothing to re-warn about.
		f.log().Debug("git trust drift for a root with no trusted record", "path", root)
		return
	}
	f.recheckTrustedGitRepo(GitConfigRiskSourceSpawn, root, entry, true)
}

// buildGitConfigFindings renders a scan result into the findings slice the
// warning payload carries: every dangerous key, include directive, malformed
// construct, and (when engaged) the attribute-interpretation disclosure.
func buildGitConfigFindings(info *workspace.GitConfigInfo) []GitConfigRiskFinding {
	findings := make([]GitConfigRiskFinding, 0, len(info.Findings)+len(info.Includes)+len(info.Errors)+1)
	for i := range info.Findings {
		findings = append(findings, GitConfigRiskFinding{
			Key:         info.Findings[i].FullKey,
			Description: info.Findings[i].Description,
		})
	}
	for _, inc := range info.Includes {
		kind := "include"
		if inc.Conditional {
			kind = "includeIf"
		}
		findings = append(findings, GitConfigRiskFinding{
			Key: "(include directive)",
			Description: fmt.Sprintf(
				"Config line %d references an external file via %s (%q). Included files are deliberately not read, so the visible config may be incomplete.",
				inc.Line, kind, inc.Path),
		})
	}
	if len(info.Errors) > 0 {
		parts := make([]string, 0, len(info.Errors))
		for _, e := range info.Errors {
			parts = append(parts, fmt.Sprintf("line %d: %s", e.Line, e.Message))
		}
		findings = append(findings, GitConfigRiskFinding{
			Key: "(config malformed)",
			Description: "The config contains constructs git itself refuses to parse (" +
				strings.Join(parts, "; ") + ").",
		})
	}

	// Review [56]c: disclose the blanket attribute-interpretation kill while
	// it is active (only the include case still engages attr.tree), so a
	// user staring at falsely-modified CRLF files knows why.
	if info.AttributesInterpretationDisabled() {
		findings = append(findings, GitConfigRiskFinding{
			Key: "(attributes disabled)",
			Description: "The configuration is not fully visible (include directives), so c0wrk " +
				"additionally disables ALL git attribute interpretation for its operations as a " +
				"precaution. Benign attributes stop working too: eol/CRLF text normalization is off, " +
				"so text files may be reported as modified (with whole-file diff statistics) even " +
				"though their content is unchanged. This affects only how c0wrk reads the " +
				"repository; no repository-defined program executes.",
		})
	}

	return findings
}

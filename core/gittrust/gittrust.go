// Package gittrust holds the process-wide set of git repository roots the user
// has explicitly trusted (security.trusted_git_repos), each bound to the
// semantic git-config fingerprint the trust decision was captured against.
// Backend mirrors its config into the registry; core/workspace consults it to
// decide whether a repository may spawn raw git — re-checking the bound
// fingerprint so a config that drifted after the decision cannot ride the
// trust — and an empty registry fails closed into the hardened spawn path.
// See specs/architecture/security-model.md (layer 5) and
// specs/decisions/034-git-trust-opt-out.md / 070-git-semantic-trust.md.
package gittrust

import (
	"path/filepath"
	"sync"

	"github.com/v0lka/fl1nt/pathutil"
)

var (
	mu           sync.RWMutex
	roots        = make(map[string]string) // canonical key → semantic fingerprint ("" = no recorded identity)
	driftHandler func(root string)
)

// Entry is one mirrored trusted repository: the registry root (brought to
// the canonical key by the registry itself — see registryKey) plus the
// semantic fingerprint the trust decision bound at TrustGitRepo time. An
// empty SemanticFingerprint marks an entry whose decision cannot be verified
// (a legacy record awaiting its next-open migration): the spawn layer
// refuses raw git for it, fail-closed.
type Entry struct {
	Root                string
	SemanticFingerprint string
}

// registryKey returns the ONE key a root is stored, looked up and evicted
// under: pathutil.CanonicalPath — Clean'd, symlink-resolved and re-spelled
// in the on-disk letter case. A single canonical key per root is what keeps
// the two aliasing families from forking the registry — macOS /var →
// /private/var on the symlink side, the user's "…/Flawgate" against git's
// "…/flawgate" on the case-insensitive side — AND what makes eviction
// complete: an entry registered under one spelling is removed by an
// eviction arriving under any other, because both derive the same key. The
// earlier two-key form (lexical beside resolved) could leave the lexical
// key behind as a zombie trust after an eviction that arrived in the
// resolved spelling. A root whose canonical form cannot be derived (it
// vanished, an ancestor is unreadable) keys on its cleaned spelling, so
// registration and lookup still agree while the root stays unresolvable.
//
// Every operation derives the key BEFORE taking the registry lock, because
// CanonicalPath touches the filesystem — a ReadDir per path component, an
// Lstat per re-spelled component, EvalSymlinks — and Go's RWMutex admits no
// new readers while a writer waits: a Trust/Untrust whose root sits on a
// stalled volume would otherwise block every git spawn's IsTrusted for the
// mount timeout. Under the lock only the map access happens. ok=false for
// the roots that are never registered — "", "." and the filesystem root —
// which are therefore never trusted either.
func registryKey(root string) (key string, ok bool) {
	root = filepath.Clean(root)
	if root == "" || root == "." || root == string(filepath.Separator) {
		return "", false
	}
	return pathutil.CanonicalPath(root), true
}

// Trust adds root (under its canonical key) to the trusted set without a
// semantic fingerprint; callers must pass the repository trust root resolved
// via workspace.ResolveGitTrustRoot. The spawn layer treats a
// fingerprint-less entry as an unverifiable decision and keeps the hardened
// path — tests that exercise raw spawns must register through
// TrustWithFingerprint (or ReplaceEntries) instead.
func Trust(root string) {
	TrustWithFingerprint(root, "")
}

// TrustWithFingerprint registers root (under its canonical key) bound to the
// given semantic fingerprint — the form the backend's registry mirror
// produces. The key is derived before the lock (see registryKey).
func TrustWithFingerprint(root, semanticFingerprint string) {
	key, ok := registryKey(root)
	if !ok {
		return
	}
	mu.Lock()
	roots[key] = semanticFingerprint
	mu.Unlock()
}

// Untrust removes root's canonical key from the trusted set and reports
// whether an entry existed — the signal the drift eviction uses to tell the
// caller that performed the eviction from a racing second. Because every
// spelling of the root derives the same key, an eviction arriving in the
// worktree's or git's spelling removes an entry registered in the user's.
func Untrust(root string) bool {
	key, ok := registryKey(root)
	if !ok {
		return false
	}
	mu.Lock()
	_, existed := roots[key]
	delete(roots, key)
	mu.Unlock()
	return existed
}

// IsTrusted reports whether root's canonical key is registered.
func IsTrusted(root string) bool {
	key, ok := registryKey(root)
	if !ok {
		return false
	}
	mu.RLock()
	_, trusted := roots[key]
	mu.RUnlock()
	return trusted
}

// SemanticFingerprint returns the semantic git-config fingerprint bound to
// root's canonical key. ok=false when root is not registered at all;
// ok=true with an empty fingerprint marks a registered entry without a
// verifiable identity — callers must keep the hardened path for it.
func SemanticFingerprint(root string) (string, bool) {
	key, ok := registryKey(root)
	if !ok {
		return "", false
	}
	mu.RLock()
	fp, registered := roots[key]
	mu.RUnlock()
	return fp, registered
}

// Replace swaps the entire trusted set for the given roots — the backend's
// single mirror point, called with the full list after loading or mutating
// security.trusted_git_repos. An empty or nil slice clears the set
// (fail-closed). Entries registered this way carry no semantic fingerprint:
// production callers mirror through ReplaceEntries instead.
func Replace(trusted []string) {
	entries := make([]Entry, 0, len(trusted))
	for _, r := range trusted {
		entries = append(entries, Entry{Root: r})
	}
	ReplaceEntries(entries)
}

// ReplaceEntries swaps the entire trusted set for the given entries — the
// backend's single mirror point for roots AND their semantic fingerprints,
// called with the full list after loading or mutating
// security.trusted_git_repos. An empty or nil slice clears the set
// (fail-closed).
func ReplaceEntries(entries []Entry) {
	// One canonical key per repository: two config records spelling the same
	// root differently (a legacy case-aliased duplicate) collapse onto one
	// key — they describe one repository, and the load-time dedup keeps such
	// duplicates out of the config in the first place. The collapse keeps the
	// identity-bearing record: the first record establishes the key and a
	// later one wins only when it carries a fingerprint (a re-trust records
	// one), so a fingerprintless duplicate never downgrades a recorded
	// identity to an unverifiable decision. Every key is derived before the
	// lock, as in the per-root operations (see registryKey).
	set := make(map[string]string, len(entries))
	for _, e := range entries {
		key, ok := registryKey(e.Root)
		if !ok {
			continue
		}
		if _, seen := set[key]; !seen || e.SemanticFingerprint != "" {
			set[key] = e.SemanticFingerprint
		}
	}
	mu.Lock()
	roots = set
	mu.Unlock()
}

// Snapshot returns a copy of the trusted roots (canonical keys, unsorted);
// the slice is safe to mutate.
func Snapshot() []string {
	mu.RLock()
	out := make([]string, 0, len(roots))
	for r := range roots {
		out = append(out, r)
	}
	mu.RUnlock()
	return out
}

// SetDriftHandler registers the single callback the spawn layer's drift
// eviction invokes (the backend: remove the config record and re-emit the
// risk warning, so the next registry sync cannot resurrect the evicted
// trust). nil clears. The handler runs OUTSIDE the registry lock and must
// not re-enter EvictDrifted.
func SetDriftHandler(fn func(root string)) {
	mu.Lock()
	driftHandler = fn
	mu.Unlock()
}

// EvictDrifted evicts a repository the spawn layer caught drifting from its
// recorded trust decision (its canonical key, whichever spelling the spawn
// arrived in) and — when THIS call performed the eviction — reports the
// drift to the registered handler outside the registry lock, with the
// cleaned path the spawn arrived in; the handler mirrors config state and
// may re-enter Replace. The registry eviction stands even with no handler:
// raw git refuses immediately, fail-closed. Gating the report on the
// eviction transition keeps a racing second spawn (both caught the same
// drift, one entry) from firing the handler twice — a duplicate user
// warning for one incident. Returns whether this call performed the
// eviction.
func EvictDrifted(root string) bool {
	evicted := Untrust(root)
	if !evicted {
		return false
	}
	mu.RLock()
	fn := driftHandler
	mu.RUnlock()
	if fn != nil {
		fn(filepath.Clean(root))
	}
	return true
}

// Clear removes every trusted root. For tests sharing the process-wide
// registry, so one test's trust decision never leaks into another. Tests
// registering a drift handler must clear it separately via
// SetDriftHandler(nil).
func Clear() {
	mu.Lock()
	roots = make(map[string]string)
	mu.Unlock()
}

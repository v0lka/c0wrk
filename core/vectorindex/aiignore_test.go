package vectorindex

// The query-time .aiignore gate (aiignore.go): a chunk whose source path is
// .aiignore-excluded under the requesting root is never served, whatever the
// index walk admitted — vector, lexical, hybrid and browse alike, from the
// overlay and from the shared corpus — and the gate is rebuilt after a
// watcher hint so an edited rule reaches the next search.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/ignore"
)

// aiIgnorePhrase is shared by every fixture file so each leg ranks all of
// them for it; the excluded secret repeats it, so the lexical leg (BM25 term
// frequency) ranks the secret FIRST — the ordering the pre-trim assertion
// below relies on.
const aiIgnorePhrase = "rendezvous quaternion stabilizes the gyroscope"

// aiIgnoreFixtureFiles is the workspace layout: a root .aiignore excluding
// the secret/ directory, a nested notes/.aiignore excluding private.md, and
// two served files beside the two excluded ones.
var aiIgnoreFixtureFiles = map[string]string{
	".aiignore":        "secret/\n",
	"notes/.aiignore":  "private.md\n",
	"public.go":        "package public\n\n// " + aiIgnorePhrase + "\n",
	"notes/shared.md":  "# notes\n\n" + aiIgnorePhrase + "\n",
	"notes/private.md": "# private\n\n" + aiIgnorePhrase + "\n",
	"secret/keys.go": "package secret\n\n// " + aiIgnorePhrase + "\n" +
		"// " + aiIgnorePhrase + "\n// " + aiIgnorePhrase + "\n",
}

// aiIgnoreExcluded and aiIgnoreServed are the two verdict classes of the
// layout, as workspace-relative slash paths.
var (
	aiIgnoreExcluded = []string{"secret/keys.go", "notes/private.md"}
	aiIgnoreServed   = []string{"public.go", "notes/shared.md"}
)

// aiIgnoreQuery matches every fixture file through the shared phrase.
var aiIgnoreQuery = SearchOptions{Query: "rendezvous quaternion", TopK: 10}

// writeAIIgnoreLayout plants the fixture layout under root.
func writeAIIgnoreLayout(t *testing.T, root string) {
	t.Helper()
	for rel, content := range aiIgnoreFixtureFiles {
		writeFileT(t, filepath.Join(root, filepath.FromSlash(rel)), content)
	}
}

// newAIIgnoreIndexer builds an Indexer over svc under the given honoured
// ignore-file set — nil = both files (vector_index.respect_aiignore on),
// [".gitignore"] = the backend's ResolveVectorIndexingPolicy mapping of
// respect_aiignore off with respect_gitignore on.
func newAIIgnoreIndexer(svc *Service, respectAIIgnore bool) *Indexer {
	var ignoreFiles []string
	if !respectAIIgnore {
		ignoreFiles = []string{".gitignore"}
	}
	return NewIndexer(IndexerConfig{
		Service:     svc,
		ChunkFn:     fakeChunkFunc,
		HashFn:      fakeHashFunc,
		IgnoreFiles: ignoreFiles,
	})
}

// newAIIgnoreFixture indexes the fixture layout into a single-store service
// under the given toggle and returns the service and the workspace root.
func newAIIgnoreFixture(t *testing.T, respectAIIgnore bool) (svc *Service, root string) {
	t.Helper()
	root = t.TempDir()
	writeAIIgnoreLayout(t, root)
	svc, _ = newIdentityService(t, "fp-aiignore")
	if err := newAIIgnoreIndexer(svc, respectAIIgnore).IndexFull(t.Context(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}
	return svc, root
}

// relPaths renders results as workspace-relative slash paths.
func relPaths(t *testing.T, root string, results []SearchResult) []string {
	t.Helper()
	out := make([]string, 0, len(results))
	for _, r := range results {
		rel, err := filepath.Rel(root, r.FilePath)
		if err != nil {
			t.Fatalf("Rel(%q, %q): %v", root, r.FilePath, err)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

// searchRelPaths runs one search and returns the served files as
// workspace-relative slash paths.
func searchRelPaths(t *testing.T, svc *Service, root string, opts SearchOptions) []string {
	t.Helper()
	results, err := svc.HybridSearch(t.Context(), opts)
	if err != nil {
		t.Fatalf("HybridSearch(%s, %q): %v", opts.Mode, opts.Query, err)
	}
	return relPaths(t, root, results)
}

// assertGateVerdicts pins both halves of the gate over one result set: no
// excluded path is served, every served path is.
func assertGateVerdicts(t *testing.T, name string, got []string) {
	t.Helper()
	for _, excluded := range aiIgnoreExcluded {
		if slices.Contains(got, excluded) {
			t.Errorf("%s served the .aiignore-excluded %s: %v", name, excluded, got)
		}
	}
	for _, served := range aiIgnoreServed {
		if !slices.Contains(got, served) {
			t.Errorf("%s dropped the served %s: %v", name, served, got)
		}
	}
}

// cachedAIIgnoreResolver reads the cache's current entry under its lock.
func cachedAIIgnoreResolver(c *aiIgnoreResolverCache) *ignore.Resolver {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resolver
}

// TestHybridSearch_AIIgnoreGateFiltersIndexedExcludedFiles is the headline
// property: with respect_aiignore OFF the walk indexed the excluded paths,
// and the query-time gate still never serves them — in all three modes and
// in the browse enumeration — while the served files come back as before.
func TestHybridSearch_AIIgnoreGateFiltersIndexedExcludedFiles(t *testing.T) {
	svc, root := newAIIgnoreFixture(t, false)

	// Precondition — the state the gate exists for: the excluded paths ARE
	// in the index.
	indexed := indexedRelFiles(t, svc, root)
	for _, excluded := range aiIgnoreExcluded {
		if !indexed[excluded] {
			t.Fatalf("precondition: %s must be indexed under respect_aiignore=false (indexed %v)", excluded, indexed)
		}
	}

	for _, mode := range []SearchMode{ModeVector, ModeLexical, ModeHybrid} {
		t.Run(string(mode), func(t *testing.T) {
			opts := aiIgnoreQuery
			opts.Mode = mode
			assertGateVerdicts(t, string(mode), searchRelPaths(t, svc, root, opts))
		})
	}

	// Browse — the Search RPC's enumeration branch — is gated the same way.
	browsed, err := svc.BrowseWithFilter(t.Context(), 10, "")
	if err != nil {
		t.Fatalf("BrowseWithFilter: %v", err)
	}
	assertGateVerdicts(t, "browse", relPaths(t, root, browsed))

	// Pre-trim, not post-trim: at TopK 1 the lexical leg ranks the secret
	// first (term frequency), so a gate applied AFTER the trim would hand
	// back an empty page; the gate runs before the trim, so the single slot
	// goes to the next eligible hit.
	one := aiIgnoreQuery
	one.Mode, one.TopK = ModeLexical, 1
	if got := searchRelPaths(t, svc, root, one); len(got) != 1 || !slices.Contains(aiIgnoreServed, got[0]) {
		t.Fatalf("TopK 1 lexical must return the next served hit behind the gated secret; got %v", got)
	}
}

// TestHybridSearch_AIIgnoreGateToggleOnLeavesBehaviourUnchanged pins the
// other half: with respect_aiignore ON nothing changes — the walk keeps
// excluding the paths itself, and the gate is a no-op over the served set.
func TestHybridSearch_AIIgnoreGateToggleOnLeavesBehaviourUnchanged(t *testing.T) {
	svc, root := newAIIgnoreFixture(t, true)

	indexed := indexedRelFiles(t, svc, root)
	for _, excluded := range aiIgnoreExcluded {
		if indexed[excluded] {
			t.Fatalf("respect_aiignore=true must keep %s out of the index (indexed %v)", excluded, indexed)
		}
	}
	for _, served := range aiIgnoreServed {
		if !indexed[served] {
			t.Fatalf("respect_aiignore=true must index %s (indexed %v)", served, indexed)
		}
	}

	for _, mode := range []SearchMode{ModeVector, ModeLexical, ModeHybrid} {
		t.Run(string(mode), func(t *testing.T) {
			opts := aiIgnoreQuery
			opts.Mode = mode
			got := searchRelPaths(t, svc, root, opts)
			assertGateVerdicts(t, string(mode), got)
			if len(got) != len(aiIgnoreServed) {
				t.Errorf("%s served %v; want exactly the two indexed served files", mode, got)
			}
		})
	}
}

// TestHybridSearch_AIIgnoreGateCoversCorpusLegs pins the gate on the shared
// corpus's candidate legs (corpusVectorCandidates / corpusLexicalCandidates,
// the §3 twin included): a clean second root at the same commit has an
// EMPTY overlay, so every hit it serves comes from the corpus — and the
// excluded corpus entries stay unserved exactly as on the overlay path.
func TestHybridSearch_AIIgnoreGateCoversCorpusLegs(t *testing.T) {
	h := newViewHarness(t, aiIgnoreFixtureFiles)

	svcA := h.newViewService(nil)
	if err := h.attach(svcA, newAIIgnoreIndexer(svcA, false), h.rootA, "main"); err != nil {
		t.Fatalf("attach A: %v", err)
	}
	svcA.SetReady(true)

	svcB := h.newViewService(nil)
	if err := h.attach(svcB, newAIIgnoreIndexer(svcB, false), h.rootB, "topic"); err != nil {
		t.Fatalf("attach B: %v", err)
	}
	svcB.SetReady(true)
	if n := svcB.GetCollection().Count(); n != 0 {
		t.Fatalf("the clean second root must serve from the corpus alone; its overlay holds %d docs", n)
	}

	for _, mode := range []SearchMode{ModeVector, ModeLexical, ModeHybrid} {
		t.Run(string(mode), func(t *testing.T) {
			opts := aiIgnoreQuery
			opts.Mode = mode
			assertGateVerdicts(t, string(mode), searchRelPaths(t, svcB, h.rootB, opts))
		})
	}
}

// TestInvalidateAIIgnore_NextSearchSeesEditedRules pins the watcher hint's
// effect: after the root rule is lifted and the hint forwarded, the next
// search is evaluated against the CURRENT ignore files — the lifted rule
// stops filtering while the nested rule keeps applying.
func TestInvalidateAIIgnore_NextSearchSeesEditedRules(t *testing.T) {
	svc, root := newAIIgnoreFixture(t, false)
	query := aiIgnoreQuery
	query.Mode = ModeLexical

	if got := searchRelPaths(t, svc, root, query); slices.Contains(got, "secret/keys.go") {
		t.Fatalf("the gate did not drop the .aiignore-excluded file: %v", got)
	}

	if err := os.Remove(filepath.Join(root, ".aiignore")); err != nil {
		t.Fatalf("lifting the root rule: %v", err)
	}
	svc.InvalidateAIIgnore()

	got := searchRelPaths(t, svc, root, query)
	if !slices.Contains(got, "secret/keys.go") {
		t.Errorf("after InvalidateAIIgnore the lifted root rule still filters: %v", got)
	}
	if slices.Contains(got, "notes/private.md") {
		t.Errorf("the nested notes/.aiignore rule must keep applying after the rebuild: %v", got)
	}
}

// TestManagerNotifyFileChange_InvalidatesAIIgnoreGate pins the forwarding:
// the Manager's watcher hint drops the service's cached resolver even when
// its indexing half is a no-op (no indexer configured), and the next search
// rebuilds it.
func TestManagerNotifyFileChange_InvalidatesAIIgnoreGate(t *testing.T) {
	mgr, svc := newTestManager(t)
	t.Cleanup(func() {
		mgr.Shutdown()
		_ = svc.Close()
	})
	ctx := t.Context()
	root := t.TempDir()

	first, err := svc.aiIgnore.resolverFor(ctx, root)
	if err != nil {
		t.Fatalf("resolverFor: %v", err)
	}
	if cachedAIIgnoreResolver(&svc.aiIgnore) != first {
		t.Fatal("precondition: the resolver is not cached")
	}

	mgr.NotifyFileChange()
	if cachedAIIgnoreResolver(&svc.aiIgnore) != nil {
		t.Fatal("NotifyFileChange left the cached .aiignore resolver in place")
	}

	second, err := svc.aiIgnore.resolverFor(ctx, root)
	if err != nil {
		t.Fatalf("resolverFor after the hint: %v", err)
	}
	if second == first {
		t.Fatal("the resolver was not rebuilt after the hint")
	}
}

// TestAIIgnoreResolverCache_PerRootAndInvalidation pins the cache contract:
// one resolver per root is reused, another root gets its own (the cache
// holds one root at a time), and invalidate drops the entry so the next
// call rebuilds.
func TestAIIgnoreResolverCache_PerRootAndInvalidation(t *testing.T) {
	var c aiIgnoreResolverCache
	ctx := t.Context()
	rootA, rootB := t.TempDir(), t.TempDir()

	a1, err := c.resolverFor(ctx, rootA)
	if err != nil {
		t.Fatalf("resolverFor(A): %v", err)
	}
	a2, err := c.resolverFor(ctx, rootA)
	if err != nil {
		t.Fatalf("resolverFor(A) again: %v", err)
	}
	if a1 != a2 {
		t.Fatal("the per-root resolver must be reused, not rebuilt")
	}

	b1, err := c.resolverFor(ctx, rootB)
	if err != nil {
		t.Fatalf("resolverFor(B): %v", err)
	}
	if b1 == a1 || b1.Root() == a1.Root() {
		t.Fatalf("a different root must get its own resolver (A %q, B %q)", a1.Root(), b1.Root())
	}

	a3, err := c.resolverFor(ctx, rootA)
	if err != nil {
		t.Fatalf("resolverFor(A) after B: %v", err)
	}
	if a3 == a1 || a3.Root() != a1.Root() {
		t.Fatal("returning to a root after another root must rebuild it for that root")
	}

	c.invalidate()
	if cachedAIIgnoreResolver(&c) != nil {
		t.Fatal("invalidate must drop the cached resolver")
	}
	a4, err := c.resolverFor(ctx, rootA)
	if err != nil {
		t.Fatalf("resolverFor(A) after invalidate: %v", err)
	}
	if a4 == a3 {
		t.Fatal("the resolver must be rebuilt after invalidate")
	}
}

// TestAIIgnoreResolverCache_BuildErrorNotCached: a failed construction is
// returned to its caller (wrapping its cause) and leaves no entry behind, so
// the next call retries.
func TestAIIgnoreResolverCache_BuildErrorNotCached(t *testing.T) {
	var c aiIgnoreResolverCache
	buildErr := errors.New("resolve failed")
	c.build = func(context.Context, string, ignore.Options) (*ignore.Resolver, error) { return nil, buildErr }
	root := t.TempDir()

	if _, err := c.resolverFor(t.Context(), root); !errors.Is(err, buildErr) {
		t.Fatalf("the build failure must be returned wrapping its cause; got %v", err)
	}
	if cachedAIIgnoreResolver(&c) != nil {
		t.Fatal("a failed build must not be cached")
	}

	c.build = nil
	if _, err := c.resolverFor(t.Context(), root); err != nil {
		t.Fatalf("the next call must retry the build: %v", err)
	}
}

// TestAIIgnoreResolverCache_InvalidationDuringBuildLeavesResultUncached pins
// the non-blocking half of the contract: invalidate never waits behind an
// in-flight build (the watcher hint runs on the tool path), and a build that
// raced an invalidation serves its own caller but is not cached — the next
// search rebuilds against the files the invalidation announced.
func TestAIIgnoreResolverCache_InvalidationDuringBuildLeavesResultUncached(t *testing.T) {
	var c aiIgnoreResolverCache
	root := t.TempDir()
	entered, release := make(chan struct{}), make(chan struct{})
	c.build = func(ctx context.Context, r string, opts ignore.Options) (*ignore.Resolver, error) {
		close(entered)
		<-release
		return ignore.NewResolverWithOptionsContext(ctx, r, opts)
	}

	type outcome struct {
		resolver *ignore.Resolver
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := c.resolverFor(t.Context(), root)
		done <- outcome{resolver: r, err: err}
	}()
	<-entered

	invalidated := make(chan struct{})
	go func() {
		c.invalidate()
		close(invalidated)
	}()
	select {
	case <-invalidated:
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		t.Fatal("invalidate blocked behind the in-flight build")
	}

	close(release)
	got := <-done
	if got.err != nil || got.resolver == nil {
		t.Fatalf("the racing build must still serve its caller; got resolver=%v err=%v", got.resolver, got.err)
	}
	if cachedAIIgnoreResolver(&c) != nil {
		t.Fatal("a build that raced an invalidation must not be cached")
	}
}

// TestAIIgnoreGate_Verdicts pins the gate's own contract over a real
// resolver: excluded paths are ignored, served paths and paths outside the
// root are not, a relative spelling and the empty path name no location, a
// nil gate drops nothing, and concurrent legs share one gate consistently.
func TestAIIgnoreGate_Verdicts(t *testing.T) {
	root := t.TempDir()
	writeAIIgnoreLayout(t, root)
	r, err := ignore.NewResolverWithOptions(root, aiIgnoreOptions)
	if err != nil {
		t.Fatalf("NewResolverWithOptions: %v", err)
	}
	gate := newAIIgnoreGate(r)

	for _, excluded := range aiIgnoreExcluded {
		if !gate.ignored(filepath.Join(root, filepath.FromSlash(excluded))) {
			t.Errorf("excluded %s not ignored", excluded)
		}
	}
	for _, served := range aiIgnoreServed {
		if gate.ignored(filepath.Join(root, filepath.FromSlash(served))) {
			t.Errorf("served %s ignored", served)
		}
	}
	if gate.ignored(filepath.Join(t.TempDir(), "elsewhere.go")) {
		t.Error("a path under another tree is not this root's business")
	}
	if gate.ignored("relative.go") || gate.ignored("") {
		t.Error("a relative spelling or the empty path names no location and is not ignored")
	}

	// Concurrent legs share one gate: every verdict agrees under -race.
	secret := filepath.Join(root, "secret", "keys.go")
	verdicts := make([]bool, 16)
	var wg sync.WaitGroup
	for i := range verdicts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			verdicts[i] = gate.ignored(secret)
		}(i)
	}
	wg.Wait()
	for i, v := range verdicts {
		if !v {
			t.Fatalf("concurrent verdict %d lost the memoized exclusion", i)
		}
	}

	var nilGate *aiIgnoreGate
	if nilGate.ignored(secret) {
		t.Error("a nil gate must drop nothing")
	}
	if newAIIgnoreGate(nil) != nil {
		t.Error("a nil resolver must yield a nil gate")
	}
}

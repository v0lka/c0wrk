package vectorindex

import (
	"context"
	"fmt"
	"sync"

	"github.com/v0lka/fl1nt/ignore"
)

// The query-time .aiignore gate — ADR-162's access boundary applied to
// search. Every candidate a search leg surfaces is dropped when its hydrated
// source path is excluded by an .aiignore rule under the requesting root:
// in vector, lexical and hybrid mode alike, and in the browse enumeration.
//
// The gate is UNCONDITIONAL — it never reads vector_index.respect_aiignore.
// That toggle governs the index WALK alone (what is indexed, and what the
// next pass evicts), and narrowing it to indexing closes a window in which an
// .aiignored chunk is stored and queryable all the same: the toggle turned
// off by choice, or a rule added after the file was indexed and before the
// incremental pass retires it. .aiignore is a hard access deny (ADR-162,
// decision 2), so the query path enforces it independently of what the walk
// happened to admit. .gitignore stays discovery-only and indexing-only: a
// .gitignored path that was indexed is searchable.

// aiIgnoreOptions is the gate's resolver policy: ONLY .aiignore rules are
// compiled and consulted — the hard-deny layer alone, never the .gitignore
// layer the walk honours per respect_gitignore.
var aiIgnoreOptions = ignore.Options{IgnoreFiles: []string{".aiignore"}}

// aiIgnoreGate is the .aiignore gate of ONE search call: the root's cached
// resolver plus a per-call verdict memo, because the candidate fanout holds
// many chunks of one file and each verdict costs a strict path resolution.
// Safe for concurrent use — hybridSearchRRF's legs filter through it in
// parallel. A nil gate drops nothing: hybridSearch supplies a gate whenever
// the service has a bound workspace root, and a rootless service has no tree
// whose .aiignore could apply.
type aiIgnoreGate struct {
	resolver *ignore.Resolver

	mu       sync.Mutex
	verdicts map[string]bool
}

// newAIIgnoreGate wraps resolver in a per-search gate; a nil resolver yields
// a nil gate.
func newAIIgnoreGate(resolver *ignore.Resolver) *aiIgnoreGate {
	if resolver == nil {
		return nil
	}
	return &aiIgnoreGate{resolver: resolver, verdicts: make(map[string]bool)}
}

// ignored reports whether absPath is excluded by an .aiignore rule under the
// gate's root. The verdict is the resolver's hard-deny half
// (IgnoredByAIIgnore): .gitignore rules and their negations never enter it,
// a path whose real location cannot be proven is reported ignored (fail
// closed), and a path outside the root, a relative spelling or the empty
// path is not ignored — there is nothing under this root to evaluate.
func (g *aiIgnoreGate) ignored(absPath string) bool {
	if g == nil || absPath == "" {
		return false
	}
	g.mu.Lock()
	verdict, memoized := g.verdicts[absPath]
	g.mu.Unlock()
	if memoized {
		return verdict
	}
	verdict = g.resolver.IgnoredByAIIgnore(absPath, false)
	g.mu.Lock()
	g.verdicts[absPath] = verdict
	g.mu.Unlock()
	return verdict
}

// aiIgnoreResolverCache is the Service's lazily built .aiignore-only
// resolver for its bound workspace root: ONE per root, built by the first
// search that needs it and reused by every later search under the same root.
//
// The build runs OUTSIDE the cache mutex (a concurrent cold search may build
// its own; the last to finish wins), so InvalidateAIIgnore — which the
// watcher hint calls from the file-mutating tool path — never waits behind a
// build. A build failure is returned and never cached: the next search
// retries. An invalidation that lands mid-build leaves the result uncached
// (the generation check), so a resolver that walked during an .aiignore edit
// serves only the search that built it and is rebuilt by the next one.
type aiIgnoreResolverCache struct {
	// build constructs a resolver for root; nil = the fl1nt constructor.
	// Tests substitute it to drive the failure and the mid-build
	// invalidation paths; it is read under mu and set before first use.
	build func(ctx context.Context, root string, opts ignore.Options) (*ignore.Resolver, error)

	mu       sync.Mutex
	root     string
	resolver *ignore.Resolver
	// gen counts invalidations; a build captures it before it starts.
	gen uint64
}

// resolverFor returns the .aiignore-only resolver for root, building it on a
// miss. The mutex is a LEAF: nothing is acquired while it is held, and it is
// never held across the build.
func (c *aiIgnoreResolverCache) resolverFor(ctx context.Context, root string) (*ignore.Resolver, error) {
	c.mu.Lock()
	if c.resolver != nil && c.root == root {
		r := c.resolver
		c.mu.Unlock()
		return r, nil
	}
	build, gen := c.build, c.gen
	c.mu.Unlock()
	if build == nil {
		build = ignore.NewResolverWithOptionsContext
	}

	r, err := build(ctx, root, aiIgnoreOptions)
	if err != nil {
		return nil, fmt.Errorf("building the .aiignore search filter for root %q: %w", root, err)
	}

	c.mu.Lock()
	if c.gen == gen {
		c.root, c.resolver = root, r
	}
	c.mu.Unlock()
	return r, nil
}

// invalidate drops the cached resolver so the next search rebuilds it against
// the current ignore files. It never blocks on a build.
func (c *aiIgnoreResolverCache) invalidate() {
	c.mu.Lock()
	c.gen++
	c.root, c.resolver = "", nil
	c.mu.Unlock()
}

// aiIgnoreGateFor returns the per-search .aiignore gate for root: nil for an
// unbound root (""), otherwise a gate over the cached per-root resolver. The
// caller holds s.mu (read) — the root is read under it — and the cache's own
// leaf mutex is taken and released here, so a concurrent invalidation is
// never ordered against the Service lock.
func (s *Service) aiIgnoreGateFor(ctx context.Context, root string) (*aiIgnoreGate, error) {
	if root == "" {
		return nil, nil
	}
	r, err := s.aiIgnore.resolverFor(ctx, root)
	if err != nil {
		return nil, err
	}
	return newAIIgnoreGate(r), nil
}

// InvalidateAIIgnore drops the query-time .aiignore gate's cached resolver:
// the next search rebuilds it against the current ignore files. The
// Manager's watcher hint (NotifyFileChange) calls it on every file change,
// because an edited or added .aiignore must reach the search path before the
// next result is served — the index walk's own eviction (the next
// incremental pass) governs only what stays indexed.
func (s *Service) InvalidateAIIgnore() {
	s.aiIgnore.invalidate()
}

package vectorindex

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bmatcuk/doublestar/v4"
	chromem "github.com/philippgille/chromem-go"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
)

// SearchMode selects which backends are used for a hybrid search call.
type SearchMode string

const (
	// ModeHybrid queries the vector and lexical indices in parallel and
	// fuses their ranked lists with Reciprocal Rank Fusion (k=60).
	ModeHybrid SearchMode = "hybrid"
	// ModeVector queries only the vector (chromem) index; the result
	// scores are cosine similarities from chromem.
	ModeVector SearchMode = "vector"
	// ModeLexical queries only the lexical (bleve/BM25) index; the
	// result scores are BM25 scores from bleve.
	ModeLexical SearchMode = "lexical"
)

// rrfK is the Reciprocal Rank Fusion constant popularized by Cormack,
// Clarke and Buettcher (TREC 2009). 60 is the conventional default and
// is robust across a wide range of query and corpus sizes.
const rrfK = 60

// defaultHybridFanout is the minimum per-side fanout used when callers
// ask for a small TopK. A larger fanout on each side gives RRF more
// candidates to fuse, which materially improves recall at the cost of
// slightly more CPU.
const defaultHybridFanout = 100

// defaultFanoutMultiplier scales topK into a per-side candidate pool.
const defaultFanoutMultiplier = 4

// defaultVectorScoreRatio is the relative cosine cutoff below which vector
// hits are discarded before fusion (a hit survives at ≥ this fraction of the
// top post-filter similarity; 0 disables it). See specs/domains/workspace.md.
const defaultVectorScoreRatio = 0.25

// defaultLexicalScoreRatio is the relative BM25 cutoff below which lexical
// hits are discarded before fusion (0 disables it); a relative threshold is
// more robust than an absolute one because BM25 magnitudes vary by query.
const defaultLexicalScoreRatio = 0.1

// HybridConfig holds the Reciprocal Rank Fusion tunables. Zero integer
// fields (RRFK, FanoutMultiplier, FanoutMin) fall back to built-in defaults
// via ResolveHybridConfig; zero thresholds mean "disabled" — every hit
// passes the gate — so a zero HybridConfig (tests) does no score filtering.
// Production sets thresholds via config.VectorIndexConfig.
type HybridConfig struct {
	// RRFK is the RRF constant k (default 60).
	RRFK int
	// FanoutMultiplier scales topK into the per-side candidate pool
	// (default 4). The effective fanout is max(topK*FanoutMultiplier,
	// FanoutMin).
	FanoutMultiplier int
	// FanoutMin is the minimum per-side fanout (default 100).
	FanoutMin int
	// VectorScoreFloor is an absolute cosine-similarity floor. Hits
	// with similarity below this value are discarded before fusion.
	// 0 disables the absolute floor.
	VectorScoreFloor float64
	// VectorScoreRatio is a relative cosine cutoff: a hit is discarded
	// when its similarity is below VectorScoreRatio × top similarity
	// among the post-filter vector hits. 0 disables the relative
	// cutoff. This suppresses noise-tail hits that are weakly semantic
	// yet still receive an RRF contribution.
	VectorScoreRatio float64
	// LexicalScoreRatio is a relative BM25 cutoff: a hit is discarded
	// when its BM25 score is below LexicalScoreRatio × top BM25 among
	// the post-filter lexical hits. 0 disables the cutoff.
	LexicalScoreRatio float64
}

// DefaultHybridConfig returns the built-in HybridConfig; the thresholds are
// enabled to suppress noise-tail promotion in RRF (0 disables a threshold).
func DefaultHybridConfig() HybridConfig {
	return HybridConfig{
		RRFK:              rrfK,
		FanoutMultiplier:  defaultFanoutMultiplier,
		FanoutMin:         defaultHybridFanout,
		VectorScoreFloor:  0,
		VectorScoreRatio:  defaultVectorScoreRatio,
		LexicalScoreRatio: defaultLexicalScoreRatio,
	}
}

// ResolveHybridConfig fills zero-valued integer fields with built-in
// defaults. Threshold fields are returned as-is: 0 means "disabled".
func ResolveHybridConfig(hc HybridConfig) HybridConfig {
	if hc.RRFK == 0 {
		hc.RRFK = rrfK
	}
	if hc.FanoutMultiplier == 0 {
		hc.FanoutMultiplier = defaultFanoutMultiplier
	}
	if hc.FanoutMin == 0 {
		hc.FanoutMin = defaultHybridFanout
	}
	return hc
}

// SearchOptions controls HybridSearch behavior.
//
// Query may contain `+token` sugar (e.g. "pattern +MatcherFactory") to
// append must-match tokens in addition to MustMatch.
type SearchOptions struct {
	Query       string
	TopK        int
	Mode        SearchMode
	FilePattern string
	MustMatch   []string
}

// ParseMode maps a mode string (from frontend or tool input) to a SearchMode.
// Unknown values (including empty string) map to ModeHybrid; the service
// auto-falls-back to vector when lexical is unavailable.
func ParseMode(s string) SearchMode {
	switch s {
	case string(ModeVector):
		return ModeVector
	case string(ModeLexical):
		return ModeLexical
	case string(ModeHybrid), "":
		return ModeHybrid
	default:
		return ModeHybrid
	}
}

// ParseQuery splits the raw user query into a base query (passed to both
// retrievers) and a list of `+token` must-match terms (applied as a
// post-filter on result content). Terms that are just a bare "+" or the
// empty string are ignored.
func ParseQuery(raw string) (base string, mustMatch []string) {
	fields := strings.Fields(raw)
	baseParts := make([]string, 0, len(fields))
	for _, f := range fields {
		if strings.HasPrefix(f, "+") && len(f) > 1 {
			mustMatch = append(mustMatch, f[1:])
			continue
		}
		baseParts = append(baseParts, f)
	}
	return strings.Join(baseParts, " "), mustMatch
}

// HybridSearch runs a hybrid vector + lexical search per opts.Mode and fuses
// the ranked lists with Reciprocal Rank Fusion; it blocks via WaitReady.
// Auto-fallback (see specs/domains/workspace.md): ModeHybrid degrades to
// ModeVector when the lexical index is empty/unavailable; ModeLexical
// returns an empty slice (or an error when no lexical index was ever
// opened).
func (s *Service) HybridSearch(ctx context.Context, opts SearchOptions) ([]SearchResult, error) {
	res, err := s.hybridSearch(ctx, opts, true)
	if err != nil {
		s.healDamagedLeg(ctx, err)
	}
	return res, err
}

// HybridSearchNoWait never waits for readiness: it returns ErrNotReady
// immediately when the index is not ready. It is the form for callers that
// gate readiness themselves, so an incremental pass starting between their
// gate and the search cannot block them until the pass finishes.
func (s *Service) HybridSearchNoWait(ctx context.Context, opts SearchOptions) ([]SearchResult, error) {
	res, err := s.hybridSearch(ctx, opts, false)
	if err != nil {
		s.healDamagedLeg(ctx, err)
	}
	return res, err
}

// hybridSearch implements HybridSearch; wait selects the blocking (WaitReady)
// or non-blocking (ErrNotReady) readiness gate. See the public wrappers for
// the contracts.
func (s *Service) hybridSearch(ctx context.Context, opts SearchOptions, wait bool) ([]SearchResult, error) {
	if wait {
		if err := s.WaitReady(ctx); err != nil {
			return nil, fmt.Errorf("waiting for index readiness: %w", err)
		}
	} else if !s.IsReady() {
		return nil, ErrNotReady
	}

	mode := opts.Mode
	if mode == "" {
		mode = ModeHybrid
	}
	topK := opts.TopK
	if topK <= 0 {
		topK = 10
	}

	baseQuery, sugarMust := ParseQuery(opts.Query)
	mustMatch := make([]string, 0, len(opts.MustMatch)+len(sugarMust))
	mustMatch = append(mustMatch, opts.MustMatch...)
	mustMatch = append(mustMatch, sugarMust...)

	// Hold the read lock across the whole search, including every lexical
	// query: bleveIndex has no internal synchronization, and its Close (taken
	// under the write lock by a switch, park eviction or Service.Close) nils
	// the underlying index, so a pointer used after release races the close.
	// Mirrors browseWithFilter; the chromem collection rides the same hold.
	s.mu.RLock()
	defer s.mu.RUnlock()

	col := s.current.collection
	lex := s.current.lexical
	// A fuse-tripped overlay leg is CLOSED (the DEGRADE fuse closed its
	// bleve index after legFuseLimit consecutive damages — see
	// healDamagedLeg): querying a closed index is undefined, so the leg is
	// treated as absent and the mode resolution below degrades honestly to
	// the remaining legs.
	if lex != nil && s.current.overlayLexDisabled.Load() {
		lex = nil
	}

	if col == nil {
		return nil, errors.New("no collection available; call SetProject and SwitchBranch first")
	}
	if baseQuery == "" {
		return []SearchResult{}, nil
	}

	// Resolve effective mode with auto-fallback.
	//
	// ADR-104 view model: the lexical side of a search is the UNION of the
	// overlay's lexical index and the shared corpus's read-only lexical leg
	// (lexicalOnlySearch / hybridSearchRRF). A clean tree serves EVERYTHING
	// from the corpus, so an empty overlay lexical index must NOT disable
	// the lexical side or degrade hybrid to vector-only — the fallback fires
	// only when BOTH legs are absent/empty.
	effectiveMode := mode
	if mode == ModeHybrid || mode == ModeLexical {
		overlayCount := uint64(0)
		var overlayCountErr error
		if lex != nil {
			overlayCount, overlayCountErr = lex.Count()
			if overlayCountErr != nil {
				if errors.Is(overlayCountErr, lexical.ErrSegmentDamaged) {
					// A count that proves segment damage is the leg's
					// verdict too: classify it like a query-time damage so
					// the wrapper heals the store instead of silently
					// degrading every search on a leg nobody repairs.
					return nil, s.damagedLegErr(QuarantineOverlayStore, "overlay-lexical", overlayCountErr, lex)
				}
				s.logger.Warn("lexical count failed; treating the overlay lexical leg as empty", "error", overlayCountErr)
			}
		}
		corpusLexReady := false
		var corpusCountErr error
		if cv := s.current.corpus; cv != nil && cv.lexical != nil && !s.current.corpusLexDisabled.Load() {
			var n uint64
			n, corpusCountErr = cv.lexical.Count()
			if corpusCountErr == nil && n > 0 {
				corpusLexReady = true
			} else if corpusCountErr != nil {
				if errors.Is(corpusCountErr, lexical.ErrSegmentDamaged) {
					// The corpus leg's count-time twin of the overlay
					// classification above.
					return nil, s.damagedLegErr(QuarantineCorpusStore, "corpus-lexical", corpusCountErr, nil)
				}
				// The asymmetric twin of the overlay leg's Warn above: a
				// transient DocCount failure is never silently folded into
				// "not ready" — it is logged, and ModeLexical fails closed
				// with it below when the corpus leg was the lexical side.
				s.logger.Warn("corpus lexical count failed; treating the corpus lexical leg as absent", "error", corpusCountErr)
			}
		}
		switch {
		case lex == nil && !corpusLexReady:
			if mode == ModeLexical {
				return nil, errors.New("lexical index not available")
			}
			effectiveMode = ModeVector
		case overlayCountErr != nil && !corpusLexReady:
			// Both lexical legs are unusable: lexical-only fails closed and
			// hybrid degrades to vector (both count failures are
			// Warn-logged above).
			if mode == ModeLexical {
				return nil, fmt.Errorf("lexical count: %w", overlayCountErr)
			}
			effectiveMode = ModeVector
		case overlayCountErr != nil:
			// Keep hybrid and lexical-only alive on the corpus lexical leg;
			// the overlay leg is GENUINELY skipped — lex = nil reaches the
			// search functions, so the broken overlay index is never
			// queried (the comment and the code now agree).
			lex = nil
		case overlayCount == 0 && !corpusLexReady:
			if mode == ModeLexical {
				if corpusCountErr != nil {
					// A clean overlay makes the corpus leg the whole
					// lexical side: its transient count failure must not
					// masquerade as an authoritative empty success.
					return nil, fmt.Errorf("corpus lexical count: %w", corpusCountErr)
				}
				return []SearchResult{}, nil
			}
			effectiveMode = ModeVector
		}
	}

	// One content resolver per search call: must-match filtering and final
	// top-K hydration reconstruct chunk text from the source files (stored
	// documents carry no content — see strippedForCommit), with a per-call
	// path cache shared by both retrieval sides.
	resolver := newContentResolver(s.maxFileSize, s.maxChunkSize)

	// Dispatch to the appropriate path.
	switch effectiveMode {
	case ModeVector:
		return s.vectorOnlySearch(ctx, col, baseQuery, topK, opts.FilePattern, mustMatch, resolver)
	case ModeLexical:
		return s.lexicalOnlySearch(ctx, col, lex, baseQuery, topK, opts.FilePattern, mustMatch, resolver)
	case ModeHybrid:
		return s.hybridSearchRRF(ctx, col, lex, baseQuery, topK, opts.FilePattern, mustMatch, resolver)
	default:
		return nil, fmt.Errorf("unknown search mode %q", mode)
	}
}

// vectorOnlySearch runs a chromem-only query over the root's view — its
// overlay plus the visible slice of the shared corpus (ADR-104 stage 2) —
// and returns results with their raw cosine similarity scores. Corpus
// candidates are visibility-filtered per root BEFORE the merged ranking and
// the top-K trim, so the rank space sees one per-root world. A diverged
// path is invisible in the corpus and served by the overlay — but a stale
// overlay duplicate (e.g. a retirement that outlived a transient failure)
// can share an ID with a visible corpus entry, so the merge dedups by ID
// with the corpus version (the root's current bytes) winning.
func (s *Service) vectorOnlySearch(
	ctx context.Context,
	col *chromem.Collection,
	query string,
	topK int,
	filePattern string,
	mustMatch []string,
	resolver *contentResolver,
) ([]SearchResult, error) {
	fanout := hybridFanout(topK, s.hybridConfig)
	count := col.Count()
	if count == 0 && s.current.corpus == nil {
		return []SearchResult{}, nil
	}

	// The chromem legs of the vector-only path run under the same panic
	// guards as the RRF path's (guardLeg): a chromem blow-up degrades into
	// that leg's error instead of unwinding the process.
	var corpusResults []chromem.Result
	if cErr := s.guardLeg("corpus-vector", func() error {
		var err error
		corpusResults, err = s.corpusVectorCandidates(ctx, query, fanout, filePattern, mustMatch, resolver)
		return err
	}); cErr != nil {
		return nil, cErr
	}
	// The vector-only path's post-merge tail runs under the same aggregate
	// guard the RRF path's post-fusion phase carries (mode-independent
	// perimeter): the per-hit filter reads files through the content
	// resolver and hydrateSearchContent reads them again after the trim.
	// The chromem query itself keeps its own leg guard, so a query panic is
	// still attributed to the vector leg — the inner recover wins, the
	// aggregate guard only ever sees what the inner guards let through.
	var out []SearchResult
	if aErr := s.guardLeg("aggregate", func() error {
		// Same-ID dedup across the two legs (they share the DocumentID
		// space): the corpus entry carries the root's CURRENT bytes (its
		// visibility gate matched the sidecar hash), so a stale overlay
		// duplicate — e.g. one left behind by a failed retirement — is
		// dropped, not double-ranked.
		merged := make([]chromem.Result, 0, fanout)
		seen := make(map[string]struct{}, len(corpusResults)+count)
		for _, r := range corpusResults {
			seen[r.ID] = struct{}{}
			merged = append(merged, r)
		}
		if count > 0 {
			vecFanout := fanout
			if vecFanout > count {
				vecFanout = count
			}
			var results []chromem.Result
			if qErr := s.guardLeg("vector", func() error {
				var err error
				results, err = col.Query(ctx, query, vecFanout, nil, nil)
				return err
			}); qErr != nil {
				return fmt.Errorf("vector search: %w", qErr)
			}
			for _, r := range results {
				if !passesFilters(r, filePattern, mustMatch, s.current.workspaceRoot, resolver, s.logger) {
					continue
				}
				if _, dup := seen[r.ID]; dup {
					continue
				}
				seen[r.ID] = struct{}{}
				merged = append(merged, r)
			}
		}

		// Rank the merged candidate list by similarity BEFORE the trim — the
		// final top-K must see every pre-fusion survivor of the view.
		sort.SliceStable(merged, func(i, j int) bool {
			return merged[i].Similarity > merged[j].Similarity
		})
		if len(merged) > topK {
			merged = merged[:topK]
		}

		out = make([]SearchResult, 0, len(merged))
		for i, r := range merged {
			sr := resultToSearchResult(r, s.current.workspaceRoot)
			sr.VectorScore = r.Similarity
			sr.VectorRank = i + 1
			out = append(out, sr)
		}
		hydrateSearchContent(out, resolver)
		return nil
	}); aErr != nil {
		return nil, aErr
	}
	return out, nil
}

// lexicalOnlySearch runs a bleve-only query over the root's view — its
// overlay lexical index plus the visible slice of the shared corpus's
// read-only lexical index (ADR-104 stage 2) — enriches each hit from the
// matching chromem collection (overlay hits from the overlay, corpus hits
// from the corpus), merges the candidates by BM25 score BEFORE the top-K
// trim, and returns results with their scores. Corpus legibility: BM25
// statistics are corpus-shape-dependent (ADR-104 §3), so the two indices'
// scores are not strictly comparable; the merged ranking is the pragmatic
// stage-2 union and the RRF path fuses ranks, which are score-order-stable.
func (s *Service) lexicalOnlySearch(
	ctx context.Context,
	col *chromem.Collection,
	lex lexical.Index,
	query string,
	topK int,
	filePattern string,
	mustMatch []string,
	resolver *contentResolver,
) ([]SearchResult, error) {
	fanout := hybridFanout(topK, s.hybridConfig)

	type mergedHit struct {
		result chromem.Result
		score  float32
	}

	// The corpus leg runs under the same panic guard as the RRF path's
	// (guardLeg): the bleve engine's own guard converts a torn segment into
	// the sentinel before the classification below, and the leg guard
	// catches everything else a corpus candidate can raise (a chromem
	// enrichment panic, a resolver panic).
	var corpusHits []corpusLexicalHit
	if cErr := s.guardLeg("corpus-lexical", func() error {
		var err error
		corpusHits, err = s.corpusLexicalCandidates(ctx, query, fanout, filePattern, mustMatch, resolver)
		return err
	}); cErr != nil {
		// A damaged corpus segment must heal, not wedge the search: the
		// typed verdict routes the wrapper's self-healing at the corpus
		// store (see healDamagedLeg).
		if errors.Is(cErr, lexical.ErrSegmentDamaged) {
			return nil, s.damagedLegErr(QuarantineCorpusStore, "corpus-lexical", cErr, nil)
		}
		return nil, cErr
	}
	// Same-ID dedup across the two legs (they share the DocumentID space):
	// the corpus hit carries the root's CURRENT bytes (visibility-gated),
	// so a stale overlay duplicate is dropped, not double-ranked.
	merged := make([]mergedHit, 0, fanout)
	seen := make(map[string]struct{}, len(corpusHits)+fanout)
	for _, c := range corpusHits {
		seen[c.doc.ID] = struct{}{}
		merged = append(merged, mergedHit{
			result: chromem.Result{ID: c.doc.ID, Metadata: c.doc.Metadata, Content: c.doc.Content},
			score:  c.score,
		})
	}

	if lex != nil {
		// The whole overlay leg body — the bleve query AND the chromem
		// enrichment of each hit — runs under the leg guard: the bleve
		// engine's own guard converts a torn segment into the sentinel
		// (classified inside), and the leg guard catches a chromem
		// enrichment panic on top of it.
		if lErr := s.guardLeg("lexical", func() error {
			hits, err := lex.Query(ctx, query, fanout)
			if err != nil {
				// The overlay leg's twin of the corpus classification above: a
				// damaged segment routes the healing at THIS root's overlay.
				if errors.Is(err, lexical.ErrSegmentDamaged) {
					return s.damagedLegErr(QuarantineOverlayStore, "overlay-lexical", err, lex)
				}
				return fmt.Errorf("lexical search: %w", err)
			}
			for _, h := range hits {
				doc, getErr := col.GetByID(ctx, h.ID)
				if getErr != nil {
					// Drift between lexical and vector; reconciliation will
					// repair on next project open.
					s.logger.Debug("lexical hit missing in chromem", "id", h.ID, "error", getErr)
					continue
				}
				r := chromem.Result{ID: doc.ID, Metadata: doc.Metadata, Content: doc.Content}
				if !passesFilters(r, filePattern, mustMatch, s.current.workspaceRoot, resolver, s.logger) {
					continue
				}
				if _, dup := seen[doc.ID]; dup {
					continue
				}
				seen[doc.ID] = struct{}{}
				merged = append(merged, mergedHit{result: r, score: h.Score})
			}
			return nil
		}); lErr != nil {
			return nil, lErr
		}
	}

	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].score > merged[j].score
	})
	if len(merged) > topK {
		merged = merged[:topK]
	}

	out := make([]SearchResult, 0, len(merged))
	for i, m := range merged {
		sr := resultToSearchResult(m.result, s.current.workspaceRoot)
		sr.Score = m.score
		sr.LexicalScore = m.score
		sr.LexicalRank = i + 1
		out = append(out, sr)
	}
	hydrateSearchContent(out, resolver)
	return out, nil
}

// fusedEntry holds intermediate per-document data during Reciprocal Rank Fusion.
type fusedEntry struct {
	result       chromem.Result
	vectorScore  float32
	lexicalScore float32
	vectorRank   int
	lexicalRank  int
	score        float64
}

// guardLeg runs one hybrid-search leg body under a panic guard. A panic
// raised inside the engine a leg calls into — chromem's similarity search,
// the corpus lexical leg's bleve query, the content resolver — must
// degrade into that leg's error, not unwind the whole process. recover()
// only reaches panics of its own goroutine, so every leg goroutine routes
// its body through this helper: it executes inside the panicking
// goroutine, which is what lets the deferred recover see the panic.
func (s *Service) guardLeg(leg string, run func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log := s.logger
			if log == nil {
				log = slog.Default()
			}
			log.Error("panic recovered in hybrid search leg", "leg", leg, "panic", r)
			err = fmt.Errorf("panic in %s search leg: %v", leg, r)
		}
	}()
	return run()
}

// legFuseLimit is the DEGRADE fuse of the search path's self-healing
// (specs/domains/workspace.md, shared corpus): legFuseLimit consecutive
// damages of ONE store's lexical leg within the process exhaust the store's
// self-healing budget — quarantine #1 and #2 each scheduled a rebuild, and
// a store whose fresh rebuild damages again proves the defect is not a
// one-off. The leg is then closed and excluded from service until the app
// restarts, so a defect every rebuild reproduces cannot livelock the search
// into quarantine→rebuild→quarantine forever.
const legFuseLimit = 2

// damagedLeg is one search leg's damage verdict: the STAGE that failed
// decides the store the repair may rebuild — the same discipline as the
// attach path's tagging (QuarantineScopeOf): the corpus lexical leg names
// the shared snapshot store, the overlay lexical leg names this root's
// private overlay.
type damagedLeg struct {
	scope   QuarantineScope
	snapKey string
	rootKey string
	leg     string
	cause   error

	// The bound store the damage came from, captured at classification
	// time under the search's read hold: an overlay verdict names the
	// lexical.Index the damaged query ran on, a corpus verdict the
	// *CorpusHandle it consulted. healOneLeg counts a fuse strike only
	// while the state still binds THIS store — two concurrent observers of
	// one incident classify against the same doomed handle, and the heal
	// that runs second must not burn the strike the first heal's
	// quarantine already spent on it (one recoverable torn segment must
	// not permanently disable a leg a single quarantine + rebuild would
	// heal).
	overlayLexical lexical.Index
	corpusHandle   *CorpusHandle
}

// damagedLegError is the typed verdict of a search whose lexical leg(s)
// returned lexical.ErrSegmentDamaged. Usually exactly one leg; when BOTH
// lexical legs damage in one hybrid search, the verdict carries BOTH
// entries, so a single healing pass quarantines (and, past the fuse,
// excludes) each named store — dropping the second verdict would leave
// that store unquarantined until further searches damage it again. The
// error wraps every leg's cause, so errors.Is(err,
// lexical.ErrSegmentDamaged) holds for callers, while the scope/keys let
// the lock-free HybridSearch wrapper run QuarantineStoreView after the
// search's read hold is released.
type damagedLegError struct {
	// ps is the projectState whose search proved the damage — the fuse
	// bookkeeping targets THIS state even if a concurrent switch displaces
	// s.current before the healing runs.
	ps   *projectState
	legs []damagedLeg
}

func (e *damagedLegError) Error() string {
	parts := make([]string, 0, len(e.legs))
	for _, l := range e.legs {
		parts = append(parts, fmt.Sprintf("%s search leg damaged (%s store): %v", l.leg, l.scope, l.cause))
	}
	return strings.Join(parts, "; ")
}

// Unwrap exposes every leg's cause: the sentinel stays matchable through
// the verdict (errors.Is / Transient / Repairable all read through), for
// each damaged leg independently.
func (e *damagedLegError) Unwrap() []error {
	out := make([]error, 0, len(e.legs))
	for _, l := range e.legs {
		out = append(out, l.cause)
	}
	return out
}

// damagedLegErr builds the typed verdict for one damaged lexical leg.
// overlayLex is the lexical handle the damaged overlay leg ran on (nil for
// the corpus scope — the corpus identity is captured from the state's bound
// handle below). Caller must hold s.mu (read) — the state pointer, the
// store keys and the bound-store identities are captured under it, so the
// post-search healing acts on exactly the state and stores the damaged
// search consulted. In legacy single-store mode (no view model) the working
// store IS the overlay-equivalent, so the branch key stands in for the root
// key.
func (s *Service) damagedLegErr(scope QuarantineScope, leg string, cause error, overlayLex lexical.Index) *damagedLegError {
	d := &damagedLegError{ps: s.current}
	l := damagedLeg{scope: scope, leg: leg, cause: cause, overlayLexical: overlayLex}
	if cv := s.current.corpus; cv != nil {
		l.snapKey = cv.key
		if scope == QuarantineCorpusStore {
			l.corpusHandle = cv
		}
	}
	l.rootKey = s.current.rootKey
	if l.rootKey == "" {
		l.rootKey = s.current.currentBranch
	}
	d.legs = append(d.legs, l)
	return d
}

// healDamagedLeg runs the search path's self-healing for the damaged
// lexical leg(s) a verdict names: each named store is quarantined (the next
// attach or pass rebuilds it — the same ladder the attach path runs), and
// the DEGRADE fuse trips after legFuseLimit consecutive damages of the same
// store, closing and excluding the leg until the app restarts. A verdict
// carrying BOTH lexical legs (one hybrid search damaged both) heals each
// store in the same pass. Transient errors never reach here (only a
// damagedLegError matches).
//
// Runs OUTSIDE s.mu — the search's read hold is released by the time the
// HybridSearch wrapper calls here, which is what makes the quarantine's and
// the trip's write locking legal. It serializes on the state's legFuseMu, a
// LEAF lock (never taken while holding s.mu in any mode), so its
// legFuseMu→s.mu order cannot invert against a reader.
func (s *Service) healDamagedLeg(ctx context.Context, err error) {
	var d *damagedLegError
	if !errors.As(err, &d) {
		return
	}
	ps := d.ps
	if ps == nil {
		return
	}
	log := s.logger
	if log == nil {
		log = slog.Default()
	}

	ps.legFuseMu.Lock()
	defer ps.legFuseMu.Unlock()
	for _, leg := range d.legs {
		s.healOneLeg(ctx, ps, leg, log)
	}
}

// healOneLeg runs the fuse bookkeeping and the store quarantine for ONE
// damaged leg. Caller holds ps.legFuseMu (see healDamagedLeg).
func (s *Service) healOneLeg(ctx context.Context, ps *projectState, d damagedLeg, log *slog.Logger) {
	var streak *atomic.Int32
	var disabled *atomic.Bool
	var reason *string
	switch d.scope {
	case QuarantineCorpusStore:
		streak, disabled, reason = &ps.corpusLexDamageStreak, &ps.corpusLexDisabled, &ps.corpusLexFuseReason
	case QuarantineOverlayStore:
		streak, disabled, reason = &ps.overlayLexDamageStreak, &ps.overlayLexDisabled, &ps.overlayLexFuseReason
	default:
		return
	}
	if disabled.Load() {
		// The fuse already tripped for this store: the leg is excluded from
		// service and cannot be damaged again — this verdict raced the trip.
		return
	}

	// Incident dedup: only damage from the leg's CURRENTLY-BOUND store
	// counts a strike. Two searches in flight on one project can both walk
	// the same damaged postings and return two verdicts naming one store;
	// the heals serialize here on legFuseMu, and the first heal's
	// QuarantineStoreView releases the corpus binding / closes the working
	// overlay store before the second heal runs — the second verdict names
	// a handle the state no longer binds, so counting it would burn BOTH
	// strikes of the fuse on ONE incident and permanently disable a leg
	// that a single quarantine + rebuild would have healed. An ordinary
	// rebind (branch switch, re-attach) between classification and healing
	// lands in the same branch: the strike is not the current store's to
	// count. The quarantine below still runs — re-quarantining an already
	// quarantined store is idempotent, and a rebound-away store deserves
	// the repair regardless. The bindings are read under s.mu (legFuseMu→
	// s.mu is the sanctioned order — see the fuse fields on projectState).
	s.mu.Lock()
	boundOverlay, boundCorpus := ps.lexical, ps.corpus
	s.mu.Unlock()
	countStrike := true
	switch d.scope {
	case QuarantineOverlayStore:
		countStrike = d.overlayLexical == nil || boundOverlay == d.overlayLexical
	case QuarantineCorpusStore:
		countStrike = d.corpusHandle == nil || boundCorpus == d.corpusHandle
	}
	if !countStrike {
		log.Debug("vector search: a damaged-leg verdict names a store the state no longer binds — one incident observed twice; the fuse strike is not counted, the store is still quarantined",
			"scope", d.scope.String(), "leg", d.leg, "snapshot", d.snapKey, "root_key", d.rootKey)
	}
	n := int32(0)
	if countStrike {
		n = streak.Add(1)
	}
	if n < legFuseLimit {
		log.Warn("vector search: a lexical leg hit a damaged segment; quarantining the store so the next pass rebuilds it",
			"scope", d.scope.String(), "leg", d.leg, "snapshot", d.snapKey, "root_key", d.rootKey,
			"streak", n, "error", d.cause)
		if qErr := s.QuarantineStoreView(ctx, d.snapKey, d.rootKey, d.scope); qErr != nil {
			log.Warn("vector search: the damaged store could not be quarantined",
				"scope", d.scope.String(), "error", qErr)
		}
		return
	}

	// Fuse tripped: close and exclude the leg, then run the store's second
	// (final) quarantine — the rebuild it schedules still lands, but with
	// the leg excluded nothing queries it again until the app restarts, and
	// every later search serves the remaining legs (vector-only in effect).
	*reason = fmt.Sprintf("%s lexical leg disabled after %d consecutive segment damages: %v", d.scope, n, d.cause)
	disabled.Store(true)
	log.Warn("vector search: the DEGRADE fuse tripped — closing the leg and excluding it from service until the app restarts",
		"scope", d.scope.String(), "leg", d.leg, "snapshot", d.snapKey, "root_key", d.rootKey,
		"streak", n, "error", d.cause)
	if d.scope == QuarantineOverlayStore {
		// Only the overlay leg is this state's own resident and can be
		// closed here. The corpus leg's bleve handle belongs to the shared
		// registry handle other roots read too — it is excluded per state
		// by the flag (corpusLexicalCandidates refuses it) and closed by
		// the handle's ordinary lifecycle, never mutated from a search.
		s.mu.Lock()
		if s.current == ps {
			if lex := ps.lexical; lex != nil {
				if cErr := lex.Close(); cErr != nil {
					log.Warn("vector search: closing the damaged overlay lexical leg failed", "error", cErr)
				}
				ps.lexical = nil
			}
			s.publishIndexAvailabilityLocked()
		}
		s.mu.Unlock()
	}
	if qErr := s.QuarantineStoreView(ctx, d.snapKey, d.rootKey, d.scope); qErr != nil {
		log.Warn("vector search: the damaged store could not be quarantined",
			"scope", d.scope.String(), "error", qErr)
	}
}

// hybridSearchRRF runs vector and lexical queries in parallel, fuses their
// ranked lists with Reciprocal Rank Fusion (k=60), and returns the top-K
// results after pre-fusion filters and score gates. See specs/domains/workspace.md.
func (s *Service) hybridSearchRRF(
	ctx context.Context,
	col *chromem.Collection,
	lex lexical.Index,
	query string,
	topK int,
	filePattern string,
	mustMatch []string,
	resolver *contentResolver,
) ([]SearchResult, error) {
	fanout := hybridFanout(topK, s.hybridConfig)

	vecCount := col.Count()
	vecFanout := fanout
	if vecFanout > vecCount {
		vecFanout = vecCount
	}

	var (
		vecResults []chromem.Result
		lexHits    []lexical.Hit
		corpusVec  []chromem.Result
		corpusLex  []corpusLexicalHit
		vecErr     error
		lexErr     error
		cVecErr    error
		cLexErr    error
		wg         sync.WaitGroup
	)
	// Whether a lexical leg was actually QUERIED decides its fuse streak's
	// fate (a healthy query resets it — see after the Wait): the overlay leg
	// runs when the caller passed an index (hybridSearch already gated a
	// fuse-tripped one to nil), the corpus leg when the handle carries a
	// live lexical index the fuse has not excluded.
	overlayLexQueried := lex != nil
	corpusLexQueried := false
	if cv := s.current.corpus; cv != nil && cv.lexical != nil && !s.current.corpusLexDisabled.Load() {
		corpusLexQueried = true
	}

	if vecFanout > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vecErr = s.guardLeg("vector", func() error {
				var err error
				vecResults, err = col.Query(ctx, query, vecFanout, nil, nil)
				return err
			})
		}()
	}
	if lex != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lexErr = s.guardLeg("lexical", func() error {
				var err error
				lexHits, err = lex.Query(ctx, query, fanout)
				return err
			})
		}()
	}
	// The corpus legs (ADR-104 stage 2): the shared read-only handle serves
	// both sides; candidates arrive visibility-filtered per root, so the
	// fusion below only ever sees this root's view.
	if cv := s.current.corpus; cv != nil {
		wg.Add(2)
		go func() {
			defer wg.Done()
			cVecErr = s.guardLeg("corpus-vector", func() error {
				var err error
				corpusVec, err = s.corpusVectorCandidates(ctx, query, fanout, filePattern, mustMatch, resolver)
				return err
			})
		}()
		go func() {
			defer wg.Done()
			cLexErr = s.guardLeg("corpus-lexical", func() error {
				var err error
				corpusLex, err = s.corpusLexicalCandidates(ctx, query, fanout, filePattern, mustMatch, resolver)
				return err
			})
		}()
	}
	wg.Wait()

	// A leg that served a healthy query proves its store recovered (the
	// rebuild landed): the "consecutive" in the fuse's count means one
	// healthy query breaks the streak — two damages with healthy service
	// between them are two independent incidents, not one persistent
	// defect. Lock-free atomic resets (the healing path owns the paired
	// increments under legFuseMu); a tripped leg is never queried, so it
	// never resets itself back into service.
	if overlayLexQueried && lexErr == nil {
		s.current.overlayLexDamageStreak.Store(0)
	}
	if corpusLexQueried && cLexErr == nil {
		s.current.corpusLexDamageStreak.Store(0)
	}

	// Damaged legs are classified BEFORE the plain error returns: the typed
	// verdict (see damagedLegErr) carries the quarantine scope and the store
	// keys captured under this read hold, and routes HybridSearch's wrapper
	// at the self-healing path instead of letting the search fail with a
	// bare engine error nobody repairs. When BOTH lexical legs damaged in
	// this search, ONE verdict carries both stores — a single healing pass
	// quarantines (and, past the fuse, excludes) each; returning only the
	// overlay verdict would leave the corpus store unquarantined until a
	// later search damaged it again (the overlay leg heals first here, but
	// its rebuilt store is not served until the NEXT attach, so the corpus
	// verdict could sit unhealed across several searches).
	var verdict *damagedLegError
	if lexErr != nil && errors.Is(lexErr, lexical.ErrSegmentDamaged) {
		verdict = s.damagedLegErr(QuarantineOverlayStore, "overlay-lexical", lexErr, lex)
	}
	if cLexErr != nil && errors.Is(cLexErr, lexical.ErrSegmentDamaged) {
		corpusVerdict := s.damagedLegErr(QuarantineCorpusStore, "corpus-lexical", cLexErr, nil)
		if verdict == nil {
			verdict = corpusVerdict
		} else {
			verdict.legs = append(verdict.legs, corpusVerdict.legs...)
		}
	}
	if verdict != nil {
		return nil, verdict
	}

	if vecErr != nil {
		return nil, fmt.Errorf("vector search: %w", vecErr)
	}
	if lexErr != nil {
		return nil, fmt.Errorf("lexical search: %w", lexErr)
	}
	if cVecErr != nil {
		return nil, cVecErr
	}
	if cLexErr != nil {
		return nil, cLexErr
	}

	// Per-side filters apply BEFORE fusing so the rank spaces are comparable
	// (see specs/domains/workspace.md). The vector candidates of both stores
	// merge into ONE similarity-ordered list (cosine scores share one
	// embedding space), so RRF ranks reflect the view, not the store split.
	// Same-ID dedup across the two legs (they share the DocumentID space),
	// mirroring vectorOnlySearch: the corpus entry carries the root's CURRENT
	// bytes (its visibility gate matched the sidecar hash), so a stale
	// overlay duplicate — e.g. a retirement that outlived a transient
	// failure — is dropped, not double-ranked (a second occurrence would
	// earn a second vector-side RRF contribution and corrupt the fusion).
	vecAll := make([]chromem.Result, 0, len(vecResults)+len(corpusVec))
	seenVec := make(map[string]struct{}, len(corpusVec)+len(vecResults))
	for _, r := range corpusVec {
		seenVec[r.ID] = struct{}{}
		vecAll = append(vecAll, r)
	}
	for _, r := range vecResults {
		if _, dup := seenVec[r.ID]; dup {
			continue
		}
		seenVec[r.ID] = struct{}{}
		vecAll = append(vecAll, r)
	}
	sort.SliceStable(vecAll, func(i, j int) bool {
		return vecAll[i].Similarity > vecAll[j].Similarity
	})

	// The post-fusion aggregation + hydration runs under the leg guard too —
	// the search-path invariant ("a leg panic becomes that leg's error; the
	// search always completes with a verdict") has no mode-shaped holes: the
	// aggregators enrich hits through the same engines the leg closures
	// guard (aggregateLexicalHits' chromem GetByID per overlay hit,
	// passesFilters' content-resolver file reads), and hydrateSearchContent
	// reads files after the trim — the identical work the lexical-only path
	// already runs under its leg guard, so the containment perimeter no
	// longer differs by mode.
	var out []SearchResult
	if aErr := s.guardLeg("aggregate", func() error {
		agg := make(map[string]*fusedEntry, len(vecAll)+len(lexHits)+len(corpusLex))

		aggregateVectorHits(agg, vecAll, filePattern, mustMatch, s.current.workspaceRoot, s.hybridConfig, s.logger, resolver)
		aggregateLexicalHits(ctx, col, agg, lexHits, filePattern, mustMatch, s.current.workspaceRoot, s.hybridConfig, s.logger, resolver)
		aggregateCorpusLexicalHits(agg, corpusLex, s.hybridConfig)

		out = make([]SearchResult, 0, len(agg))
		for _, e := range agg {
			sr := resultToSearchResult(e.result, s.current.workspaceRoot)
			sr.Score = float32(e.score)
			sr.VectorScore = e.vectorScore
			sr.LexicalScore = e.lexicalScore
			sr.VectorRank = e.vectorRank
			sr.LexicalRank = e.lexicalRank
			out = append(out, sr)
		}

		sort.SliceStable(out, func(i, j int) bool {
			return out[i].Score > out[j].Score
		})

		if len(out) > topK {
			out = out[:topK]
		}
		hydrateSearchContent(out, resolver)
		return nil
	}); aErr != nil {
		return nil, aErr
	}
	return out, nil
}

// aggregateVectorHits adds vector results into the RRF aggregation map in
// two passes: filter (collecting the top similarity among survivors), then
// the score gate, 1-based ranks, and the RRF contribution 1/(RRFK+rank).
// Gate failures never enter agg, so weak tail hits cannot earn a double RRF
// boost by also appearing lexically. See specs/domains/workspace.md.
func aggregateVectorHits(
	agg map[string]*fusedEntry,
	vecResults []chromem.Result,
	filePattern string,
	mustMatch []string,
	root string,
	hc HybridConfig,
	logger *slog.Logger,
	resolver *contentResolver,
) {
	// First pass: path/mustmatch filter, collect survivors + top sim.
	survivors := make([]chromem.Result, 0, len(vecResults))
	var maxSim float32
	for _, r := range vecResults {
		if !passesFilters(r, filePattern, mustMatch, root, resolver, logger) {
			continue
		}
		survivors = append(survivors, r)
		if r.Similarity > maxSim {
			maxSim = r.Similarity
		}
	}

	// Second pass: score gate, rank, aggregate.
	vecRank := 0
	for _, r := range survivors {
		if !passesVectorScoreGate(r.Similarity, maxSim, hc) {
			continue
		}
		vecRank++
		entry := agg[r.ID]
		if entry == nil {
			entry = &fusedEntry{result: r}
			agg[r.ID] = entry
		}
		entry.vectorScore = r.Similarity
		entry.vectorRank = vecRank
		entry.score += 1.0 / float64(hc.RRFK+vecRank)
	}
}

// aggregateLexicalHits adds lexical results into the RRF aggregation map,
// mirroring aggregateVectorHits: resolve via chromem.GetByID (entries created
// here are removed again when the gate drops them), filter, collect
// survivors, apply the relative BM25 gate, rank, contribute. Hits missing
// from chromem or failing filters are skipped; a zero threshold disables the
// gate. See specs/domains/workspace.md.
func aggregateLexicalHits(
	ctx context.Context,
	col *chromem.Collection,
	agg map[string]*fusedEntry,
	lexHits []lexical.Hit,
	filePattern string,
	mustMatch []string,
	root string,
	hc HybridConfig,
	logger *slog.Logger,
	resolver *contentResolver,
) {
	type survivor struct {
		h       lexical.Hit
		entry   *fusedEntry
		created bool
	}
	survivors := make([]survivor, 0, len(lexHits))
	var maxScore float32
	for _, h := range lexHits {
		entry := agg[h.ID]
		created := false
		if entry == nil {
			doc, getErr := col.GetByID(ctx, h.ID)
			if getErr != nil {
				logger.Debug("lexical hit missing in chromem", "id", h.ID, "error", getErr)
				continue
			}
			r := chromem.Result{ID: doc.ID, Metadata: doc.Metadata, Content: doc.Content}
			if !passesFilters(r, filePattern, mustMatch, root, resolver, logger) {
				continue
			}
			entry = &fusedEntry{result: r}
			agg[h.ID] = entry
			created = true
		}
		survivors = append(survivors, survivor{h: h, entry: entry, created: created})
		if h.Score > maxScore {
			maxScore = h.Score
		}
	}

	lexRank := 0
	for _, sv := range survivors {
		if !passesLexicalScoreGate(sv.h.Score, maxScore, hc) {
			if sv.created {
				delete(agg, sv.h.ID)
			}
			continue
		}
		lexRank++
		sv.entry.lexicalScore = sv.h.Score
		sv.entry.lexicalRank = lexRank
		sv.entry.score += 1.0 / float64(hc.RRFK+lexRank)
	}
}

// aggregateCorpusLexicalHits adds the corpus lexical leg into the RRF
// aggregation. The candidates are already visibility-filtered and
// passesFilters-screened (corpusLexicalCandidates) and carry their
// pre-resolved corpus documents, so this mirrors aggregateLexicalHits minus
// the chromem lookup. The relative BM25 gate spans the corpus list's own
// maximum: BM25 statistics are corpus-shape-dependent (ADR-104 §3) and the
// overlay's maximum is not a meaningful threshold for the corpus's scores.
// An ID the OVERLAY lexical leg already fused (lexicalRank != 0) is
// skipped: the two stores share the DocumentID space, and a stale overlay
// duplicate of a corpus document must not earn a second lexical-side RRF
// contribution (the overlay's rank stays authoritative for that ID).
func aggregateCorpusLexicalHits(
	agg map[string]*fusedEntry,
	hits []corpusLexicalHit,
	hc HybridConfig,
) {
	var maxScore float32
	for _, h := range hits {
		if h.score > maxScore {
			maxScore = h.score
		}
	}
	lexRank := 0
	for _, h := range hits {
		if !passesLexicalScoreGate(h.score, maxScore, hc) {
			continue
		}
		entry := agg[h.doc.ID]
		if entry != nil && entry.lexicalRank != 0 {
			continue // the overlay lexical leg already fused this ID
		}
		if entry == nil {
			r := chromem.Result{ID: h.doc.ID, Metadata: h.doc.Metadata, Content: h.doc.Content}
			entry = &fusedEntry{result: r}
			agg[h.doc.ID] = entry
		}
		lexRank++
		entry.lexicalScore = h.score
		entry.lexicalRank = lexRank
		entry.score += 1.0 / float64(hc.RRFK+lexRank)
	}
}

// hybridFanout returns the per-side RRF fanout max(topK×FanoutMultiplier,
// FanoutMin); a larger candidate pool than topK materially improves recall.
func hybridFanout(topK int, hc HybridConfig) int {
	fanout := topK * hc.FanoutMultiplier
	if fanout < hc.FanoutMin {
		fanout = hc.FanoutMin
	}
	return fanout
}

// matchFilePathPattern tests whether a file path matches a glob pattern with
// three strategies — direct doublestar match, "**/" prefix for relative
// patterns, basename match — because file_path is stored absolute while
// users type relative patterns like "*.md" or "src/**".
//
// It mirrors the frontend pathFilter logic (picomatch with contains:true plus
// basename testing) so the sidebar filter behaves like the file-tree filter;
// this FE↔Go parity contract is specified in specs/domains/workspace.md
// (file-pattern matching parity).
func matchFilePathPattern(pattern, filePath string) bool {
	// Normalize to forward slashes for doublestar (which always uses /).
	fp := filepath.ToSlash(filePath)

	// Direct match — handles **/*.go, /absolute/path, etc.
	if matched, _ := doublestar.Match(pattern, fp); matched {
		return true
	}
	// Try with **/ prefix for relative patterns — this makes "*.md" match
	// files at any directory depth, and "src/**" match any src/ directory.
	if !strings.HasPrefix(pattern, "/") && !strings.HasPrefix(pattern, "**/") {
		if matched, _ := doublestar.Match("**/"+pattern, fp); matched {
			return true
		}
	}
	// Try matching against the basename — this is a fallback for patterns
	// like "*.md" that should match the file's name regardless of path.
	if base := filepath.Base(fp); base != fp {
		if matched, _ := doublestar.Match(pattern, base); matched {
			return true
		}
	}
	return false
}

// passesFilters returns true if the chromem result satisfies the file-path
// glob filter (if any) and all must-match tokens. Must-match checks stored
// content first; content-less documents (see strippedForCommit) are
// reconstructed via resolver — lazily, with the per-call path cache keeping
// multi-token checks at one file read, resolving the occurrence coordinate
// against root (per-request hydration, ADR-104 L4). A file that cannot be
// reconstructed is a filter MISS — never matched against the diagnostic
// placeholder, whose embedded path and words would otherwise admit a
// substring token — so must_match excludes deleted files from filtered
// results (ADR-049). The glob filter matches the root-relative coordinate
// first (users type relative patterns like "src/**") and falls back to the
// stored absolute path.
func passesFilters(r chromem.Result, filePattern string, mustMatch []string, root string, resolver *contentResolver, logger *slog.Logger) bool {
	if filePattern != "" {
		if !matchFilePathPattern(filePattern, r.Metadata[relPathMetaKey]) &&
			!matchFilePathPattern(filePattern, r.Metadata["file_path"]) {
			return false
		}
	}
	for _, tok := range mustMatch {
		if tok == "" {
			continue
		}
		if strings.Contains(r.Content, tok) {
			continue
		}
		content := r.Content
		if content == "" && resolver != nil {
			startLine, _ := strconv.Atoi(r.Metadata["start_line"])
			endLine, _ := strconv.Atoi(r.Metadata["end_line"])
			reconstructed, ok := resolver.chunkContentOK(sourcePath(r.Metadata, root), startLine, endLine)
			if !ok {
				return false
			}
			content = reconstructed
		}
		if !strings.Contains(content, tok) {
			return false
		}
	}
	return true
}

// passesVectorScoreGate reports whether a hit survives the pre-fusion vector
// gate: below the absolute floor (VectorScoreFloor) OR below the relative
// cutoff (VectorScoreRatio × maxSim) rejects. Zero thresholds disable the
// gate; a zero maxSim disables the relative cutoff (a degenerate vector list
// rejects nothing).
func passesVectorScoreGate(sim, maxSim float32, hc HybridConfig) bool {
	if hc.VectorScoreFloor == 0 && hc.VectorScoreRatio == 0 {
		return true
	}
	if hc.VectorScoreFloor > 0 && float64(sim) < hc.VectorScoreFloor {
		return false
	}
	if hc.VectorScoreRatio > 0 && maxSim > 0 && float64(sim) < hc.VectorScoreRatio*float64(maxSim) {
		return false
	}
	return true
}

// passesLexicalScoreGate reports whether a hit survives the pre-fusion
// lexical gate: below LexicalScoreRatio × maxScore rejects. A zero ratio or
// a zero maxScore disables the gate (a degenerate lexical list rejects
// nothing).
func passesLexicalScoreGate(score, maxScore float32, hc HybridConfig) bool {
	if hc.LexicalScoreRatio == 0 {
		return true
	}
	if maxScore <= 0 {
		return true
	}
	return float64(score) >= hc.LexicalScoreRatio*float64(maxScore)
}

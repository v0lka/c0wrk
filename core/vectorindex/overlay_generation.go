package vectorindex

import (
	"path/filepath"
	"sync"
)

// Publication sets are shared by physical storage root. The registry mutex
// guards membership and refs; it must never be held while waiting for a set.
var overlayPublications = struct {
	sync.Mutex
	sets map[string]*overlayPublicationSet
}{sets: make(map[string]*overlayPublicationSet)}

// A set stays registered while any current or parked binding, lock holder,
// or lock waiter references it, or while a removal remains pending. Take the
// set lock after Service.mu; only the last release can inspect pending without
// the set lock, because all operations pin the set before waiting for it.
type overlayPublicationSet struct {
	sync.Mutex
	path    string
	refs    int
	live    map[string]*overlayPublication
	pending map[string]string
}

// The token distinguishes same-era opens, including those by other services.
type overlayPublication struct {
	set        *overlayPublicationSet
	generation string
}

func canonicalStorePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func sameStoreGeneration(a, b string) bool {
	return a == b || (a != "" && b != "" && canonicalStorePath(a) == canonicalStorePath(b))
}

func pinOverlayPublications(storage string) *overlayPublicationSet {
	path := canonicalStorePath(storage)
	overlayPublications.Lock()
	defer overlayPublications.Unlock()
	p := overlayPublications.sets[path]
	if p == nil {
		p = &overlayPublicationSet{
			path: path, live: make(map[string]*overlayPublication), pending: make(map[string]string),
		}
		overlayPublications.sets[path] = p
	}
	p.refs++
	return p
}

func lockOverlayPublications(storage string) *overlayPublicationSet {
	p := pinOverlayPublications(storage)
	p.Lock()
	return p
}

func (p *overlayPublicationSet) unlockAndUnpin() {
	p.Unlock()
	p.unpin()
}

func (p *overlayPublicationSet) unpin() {
	overlayPublications.Lock()
	defer overlayPublications.Unlock()
	p.refs--
	if p.refs == 0 && len(p.pending) == 0 {
		delete(overlayPublications.sets, p.path)
	}
}

func (p *overlayPublicationSet) bind(key, gen string) *overlayPublication {
	overlayPublications.Lock()
	p.refs++
	overlayPublications.Unlock()
	token := &overlayPublication{set: p, generation: gen}
	p.live[key] = token
	return token
}

func (ps *projectState) releaseOverlayPublication() {
	if token := ps.overlayPublication; token != nil {
		ps.overlayPublication = nil
		token.set.unpin()
	}
}

// overlayIsCurrent requires the owning Service's lock.
func (ps *projectState) overlayIsCurrent() bool {
	if ps.overlayPublication == nil {
		return true
	}
	p := ps.overlayPublication.set
	p.Lock()
	defer p.Unlock()
	return p.live[ps.currentBranch] == ps.overlayPublication
}

// saveFileHashesIfCurrent holds the publication lock across a lifecycle flush
// so a retired binding cannot recreate artifacts after quarantine.
func (ps *projectState) saveFileHashesIfCurrent() error {
	if ps.overlayPublication != nil {
		p := ps.overlayPublication.set
		p.Lock()
		defer p.Unlock()
		if p.live[ps.currentBranch] != ps.overlayPublication {
			return nil
		}
	}
	return ps.saveFileHashes()
}

func (p *overlayPublicationSet) finishRemoval(storage, key string) error {
	if gen, ok := p.pending[key]; ok {
		if err := removeObservedStore(storage, key, gen, QuarantineOverlayStore); err != nil {
			return err
		}
		delete(p.pending, key)
	}
	return nil
}

func (p *overlayPublicationSet) quarantine(storage, key, gen string) error {
	delete(p.live, key)
	p.pending[key] = gen
	return p.finishRemoval(storage, key)
}

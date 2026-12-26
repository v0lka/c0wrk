package lexical

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"

	bolt "go.etcd.io/bbolt"

	"github.com/blevesearch/bleve/v2/util"
)

// checkZapFooters runs under the lexical gate. Zapx v17 slices the mapped
// segment using footer offsets, and a panic there bypasses its mmap cleanup.
// Reject out-of-range v17 footer fields before Scorch can map any segment.
//
// It also verifies that every segment the persisted snapshots reference
// exists (ADR-167): scorch's fail-soft loader drops a snapshot whose segment
// will not open and silently falls back to an older snapshot — or to an
// empty index — so a dangling reference is refused here as store damage
// (`ErrSegmentDamaged`, the ADR-120/ADR-140 quarantine-and-rebuild class)
// instead of surfacing as a quiet data loss. Orphan `.zap` files no snapshot
// references are NOT damage: scorch's own cleanup owns them.
func checkZapFooters(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	entries, err := fs.ReadDir(root.FS(), "store")
	if errors.Is(err, fs.ErrNotExist) {
		return nil // let Bleve diagnose missing store files
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || path.Ext(entry.Name()) != ".zap" {
			continue
		}
		name := path.Join("store", entry.Name())
		if err := checkZapFooter(root, name); err != nil {
			return fmt.Errorf("checking segment %s: %w", name, err)
		}
	}
	return checkReferencedSegments(dir, root)
}

func checkZapFooter(root *os.Root, name string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}

	// Zapx v17 fixed footer: writer-ID length, docs, stored-index offset,
	// sections-index offset, chunk mode, format version, CRC (big-endian).
	var footer [40]byte
	size := info.Size()
	if size < 8 {
		return fmt.Errorf("%w: truncated zap version and CRC", ErrSegmentDamaged)
	}
	n := min(size, int64(len(footer)))
	if _, err := f.ReadAt(footer[int64(len(footer))-n:], size-n); err != nil {
		return err
	}
	if binary.BigEndian.Uint32(footer[32:36]) != 17 {
		return nil // leave other segment formats to Bleve
	}
	bodySize := size - int64(len(footer)) - int64(binary.BigEndian.Uint32(footer[:4]))
	sections := binary.BigEndian.Uint64(footer[20:28])
	if bodySize <= 0 || sections == 0 || sections >= uint64(bodySize) {
		return fmt.Errorf("%w: invalid zap v17 footer (section index offset %d, body size %d)", ErrSegmentDamaged, sections, bodySize)
	}
	return nil
}

// checkReferencedSegments fails the open when a snapshot in root.bolt
// references a segment file that is not a regular file under the index's
// store directory. A missing root.bolt is left to Bleve (the same courtesy
// the missing store directory gets above); a path that escapes the directory
// fails the same way a missing one does — os.Root refuses it.
func checkReferencedSegments(dir string, root *os.Root) error {
	rootBolt := filepath.Join(scorchStoreDir, "root.bolt")
	if _, err := root.Stat(rootBolt); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	refs, err := referencedSegments(dir)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		rel := filepath.Join(scorchStoreDir, ref)
		info, err := root.Stat(rel)
		if err != nil {
			return fmt.Errorf("%w: snapshot references missing segment %q: %w", ErrSegmentDamaged, rel, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: snapshot references non-regular segment %q", ErrSegmentDamaged, rel)
		}
	}
	return nil
}

// referencedSegments lists, sorted and de-duplicated, the segment names every
// snapshot in the store's root.bolt references, relative to the store
// directory — the layout scorch v2.6.0 reads back in
// `loadZapFileNames`/`loadSegment` (persister.go): the snapshots bucket holds
// one bucket per snapshot epoch; each snapshot bucket holds the meta-data and
// internal buckets plus one bucket per segment, whose path key carries what
// scorch resolves as <scorch path>/<path>, scorch's path being the store
// directory. The bucket opens read-only with a bounded flock wait: the
// lexical gate already serializes c0wrk's own openers, and a foreign
// plain-bleve holder must refuse within gateWait, never hang the open.
func referencedSegments(dir string) ([]string, error) {
	db, err := bolt.Open(filepath.Join(dir, scorchStoreDir, "root.bolt"), 0o400, &bolt.Options{ReadOnly: true, Timeout: gateWait})
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	seen := make(map[string]struct{})
	err = db.View(func(tx *bolt.Tx) error {
		snapshots := tx.Bucket(util.BoltSnapshotsBucket)
		if snapshots == nil {
			return nil
		}
		return snapshots.ForEach(func(sk, _ []byte) error {
			snapshot := snapshots.Bucket(sk)
			if snapshot == nil {
				return nil
			}
			return snapshot.ForEach(func(segk, _ []byte) error {
				if len(segk) == 0 || segk[0] == util.BoltInternalKey[0] || segk[0] == util.BoltMetaDataKey[0] {
					return nil
				}
				segment := snapshot.Bucket(segk)
				if segment == nil {
					return nil
				}
				if p := segment.Get(util.BoltPathKey); len(p) > 0 {
					seen[string(p)] = struct{}{}
				}
				return nil
			})
		})
	})
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths, nil
}

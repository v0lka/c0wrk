package lexical

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
)

// checkZapFooters runs under the lexical gate. Zapx v17 slices the mapped
// segment using footer offsets, and a panic there bypasses its mmap cleanup.
// Reject out-of-range v17 footer fields before Scorch can map any segment.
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
	return nil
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

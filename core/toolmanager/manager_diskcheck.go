package toolmanager

import "fmt"

// diskSpaceShortageError is the cross-OS verdict of the pre-download
// disk-space guard (specs/domains/tool-manager.md): nil when free meets
// minFree (equality is not a shortage), otherwise the canonical error — one
// text on every platform, both byte counts truncated to whole MB.
func diskSpaceShortageError(free, minFree int64) error {
	if free >= minFree {
		return nil
	}
	return fmt.Errorf("only %d MB free (need at least %d MB)", free/(1024*1024), minFree/(1024*1024))
}

//go:build !darwin && !linux && !windows

package storageprobe

// statfsVolume is the neutral fallback for platforms without a dedicated
// reader (neither darwin, linux nor windows): reading a mount class
// reliably means shelling out to df/stat -f, which is heavier than an
// advisory probe deserves and can hang on exactly the wedged mounts it
// looks for. Report nothing rather than guess. Linux is covered by
// statfs_linux.go (syscall.Statfs f_type — a kernel-side call, no
// subprocess), darwin and windows by their dedicated readers.
func statfsVolume(path string) (volumeClass, error) {
	return volumeClass{}, nil
}

// configDirFindings has no platform-specific config-dir check on the
// platforms without one (darwin and linux carry sync-root containment,
// windows needs none).
func configDirFindings(path string) []Finding {
	return nil
}

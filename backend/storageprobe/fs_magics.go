package storageprobe

// Linux statfs f_type classification, kept untagged so the table-driven
// tests run (and the map stays referenced) on every host — see the
// paritization roadmap principle P1/P3. The values are stable ABI magic
// numbers, verified against the kernel uapi header
// include/uapi/linux/magic.h (torvalds/linux master, 2026-12-27).

// linuxNetworkFSMagics maps statfs f_type magic numbers of network and
// shared filesystems to their short names. Source: uapi linux/magic.h.
// Deliberately narrow: out-of-tree network filesystems (lustre, gpfs, …)
// are not in the uapi header and stay unclassified — the probe reports
// nothing rather than guessing (the statfs_other.go rationale), and FUSE
// access paths to them are covered by the mountinfo leg instead.
var linuxNetworkFSMagics = map[int64]string{
	0x5346414F: "afs",   // AFS_SUPER_MAGIC (OpenAFS)
	0x6B414653: "afs",   // AFS_FS_MAGIC (in-kernel kAFS)
	0x00c36400: "ceph",  // CEPH_SUPER_MAGIC
	0x73757245: "coda",  // CODA_SUPER_MAGIC
	0xFF534D42: "cifs",  // CIFS_SUPER_NUMBER (the first four bytes of SMB PDUs)
	0x564c:     "ncp",   // NCP_SUPER_MAGIC (Netware — legacy)
	0x6969:     "nfs",   // NFS_SUPER_MAGIC
	0x7461636f: "ocfs2", // OCFS2_SUPER_MAGIC (cluster/shared storage)
	0x517B:     "smb",   // SMB_SUPER_MAGIC (smbfs — legacy)
	0xFE534D42: "smb2",  // SMB2_SUPER_MAGIC
	0x01021997: "9p",    // V9FS_MAGIC (Plan 9 network FS)
}

// linuxLocalFSMagics lists filesystem magics the probe must classify as
// LOCAL — the false-positive guard. They carry no network semantics and
// must never enter linuxNetworkFSMagics; the test pins both sides of the
// table (a stray network magic that collides with a local one, or a typo
// that drifts onto a local value, fails loudly). Source: uapi
// linux/magic.h. Notably tmpfs 0x01021994 and 9p 0x01021997 are adjacent
// values — the near-collision the table test exists to catch.
var linuxLocalFSMagics = map[int64]string{
	0xEF53:     "ext2/3/4",  // EXT2/3/4_SUPER_MAGIC
	0x9123683E: "btrfs",     // BTRFS_SUPER_MAGIC
	0x58465342: "xfs",       // XFS_SUPER_MAGIC ("XFSB")
	0x01021994: "tmpfs",     // TMPFS_MAGIC
	0x794c7630: "overlayfs", // OVERLAYFS_SUPER_MAGIC (CI containers)
	0x2011BAB0: "exfat",     // EXFAT_SUPER_MAGIC
	0x4d44:     "msdos",     // MSDOS_SUPER_MAGIC
	0x9660:     "isofs",     // ISOFS_SUPER_MAGIC
	0xca451a4e: "bcachefs",  // BCACHEFS_SUPER_MAGIC
	0xF2F52010: "f2fs",      // F2FS_SUPER_MAGIC
	0x3434:     "nilfs2",    // NILFS_SUPER_MAGIC
	0x858458f6: "ramfs",     // RAMFS_MAGIC
	0x73717368: "squashfs",  // SQUASHFS_MAGIC
	0x15013346: "udf",       // UDF_SUPER_MAGIC
	0x65735546: "fuse",      // FUSE_SUPER_MAGIC — handled via mountinfo, never "local"
}

// linuxMagicName decodes a statfs f_type value into the network filesystem
// name it identifies; ok is false for every local or unknown filesystem.
// Pure — unit-tested on any host.
func linuxMagicName(magic int64) (name string, ok bool) {
	name, ok = linuxNetworkFSMagics[magic]
	return name, ok
}

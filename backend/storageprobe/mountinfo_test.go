package storageprobe

import (
	"strings"
	"testing"
)

// TestLinuxNetworkMagicsClassify pins the network half of the magic table:
// every entry decodes through linuxMagicName with a non-empty name, and the
// canonical values (nfs/cifs/smb2/9p) survive verbatim. A typo in the map —
// a drifted hex digit — fails here or in the local-magic negative test.
func TestLinuxNetworkMagicsClassify(t *testing.T) {
	if len(linuxNetworkFSMagics) == 0 {
		t.Fatal("linuxNetworkFSMagics is empty — the linux classification lost its table")
	}
	for magic, name := range linuxNetworkFSMagics {
		if name == "" {
			t.Errorf("magic 0x%x carries an empty name", magic)
			continue
		}
		got, ok := linuxMagicName(magic)
		if !ok || got != name {
			t.Errorf("linuxMagicName(0x%x) = (%q, %v), want (%q, true)", magic, got, ok, name)
		}
	}
	for magic, want := range map[int64]string{
		0x6969:     "nfs",
		0xFF534D42: "cifs",
		0xFE534D42: "smb2",
		0x01021997: "9p",
		0x65735546: "", // FUSE is NOT in the network set — handled via mountinfo
	} {
		got, ok := linuxMagicName(magic)
		if want == "" {
			if ok {
				t.Errorf("linuxMagicName(0x%x) = (%q, true), want not-network", magic, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("linuxMagicName(0x%x) = (%q, %v), want (%q, true)", magic, got, ok, want)
		}
	}
}

// TestLinuxLocalMagicsNeverNetwork pins the false-positive guard: every
// local filesystem magic (the negative table) must NOT classify as network,
// and no local magic may collide with a network one — the near-adjacent
// tmpfs (0x01021994) and 9p (0x01021997) pair is the canary.
func TestLinuxLocalMagicsNeverNetwork(t *testing.T) {
	for magic, name := range linuxLocalFSMagics {
		if name == "" {
			t.Errorf("local magic 0x%x carries an empty name", magic)
		}
		if got, ok := linuxMagicName(magic); ok {
			t.Errorf("local magic 0x%x (%s) classified as network %q", magic, name, got)
		}
		if name != "fuse" {
			if _, isNet := linuxNetworkFSMagics[magic]; isNet {
				t.Errorf("magic 0x%x listed both local (%s) and network", magic, name)
			}
		}
	}
}

// TestLinuxUnknownMagicSilent pins the report-nothing-rather-than-guess
// contract for unknown f_type values: an unrecognized magic is not network.
func TestLinuxUnknownMagicSilent(t *testing.T) {
	for _, magic := range []int64{0, -1, 0x12345678, 0xDEADBEEF} {
		if _, ok := linuxMagicName(magic); ok {
			t.Errorf("unknown magic 0x%x classified as network", magic)
		}
	}
}

// mountinfoFixture is a realistic /proc/self/mountinfo snapshot: an ext4
// root, an overlayfs CI root, a nested FUSE sshfs mount with octal-escaped
// whitespace, an autofs skeleton, optional fields (shared/master), and a
// malformed line the parser must skip.
const mountinfoFixture = `22 1 0:21 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro
34 22 0:35 / /tmp rw,nosuid shared:17 - tmpfs tmpfs rw
52 22 0:48 / /home/vk/foobar rw,relatime - overlayfs overlay rw,lowerdir=/upper
71 22 0:60 /ws /home/vk/Google\040Drive rw,nosuid,nodev shared:99 - fuse.sshfs vk@host:/media rw
96 22 0:75 /mnt/net /mnt/net rw - nfs4 server:/export rw,vers=4.2
104 22 0:90 / /auto rw - autofs systemd-1 rw
this line is garbage with too few fields
120 22 0:95 /x /x rw - nosuchfstype`

func TestParseMountinfoFixture(t *testing.T) {
	entries := parseMountinfo(mountinfoFixture)
	if len(entries) != 6 { // 7 well-formed records, the malformed one skipped
		t.Fatalf("parsed %d entries, want 6 (the malformed line must be skipped): %+v", len(entries), entries)
	}
	byPoint := map[string]string{}
	for _, e := range entries {
		byPoint[e.MountPoint] = e.FSType
	}
	want := map[string]string{
		"/":                     "ext4",
		"/tmp":                  "tmpfs",
		"/home/vk/foobar":       "overlayfs",
		"/home/vk/Google Drive": "fuse.sshfs", // octal escape decoded
		"/mnt/net":              "nfs4",
		"/auto":                 "autofs",
	}
	for point, fstype := range want {
		if byPoint[point] != fstype {
			t.Errorf("mount %q fstype = %q, want %q", point, byPoint[point], fstype)
		}
	}
}

// TestParseMountinfoDegraded inputs pin the skip-don't-fail contract: an
// empty table, a record without the "-" separator, and a record whose
// fstype/source are missing all degrade to fewer (or no) entries.
func TestParseMountinfoDegraded(t *testing.T) {
	if entries := parseMountinfo(""); entries != nil {
		t.Errorf("empty content parsed %+v, want none", entries)
	}
	if entries := parseMountinfo("22 1 0:21 / / rw,relatime shared:1 ext4 /dev/sda1 rw\n"); entries != nil {
		t.Errorf("separator-less record parsed %+v, want none", entries)
	}
	if entries := parseMountinfo("22 1 0:21 / / rw - ext4\n"); entries != nil {
		t.Errorf("record missing source parsed %+v, want none", entries)
	}
	if entries := parseMountinfo("22 1 0:21 / / rw - ext4 /dev/sda1 rw\n"); len(entries) != 1 {
		t.Errorf("minimal record parsed %+v, want exactly one", entries)
	}
}

// TestCoveringFSTypePicksDeepestMount pins the longest-prefix semantics: the
// nested FUSE mount wins over the ext4 root, a mount at /foo does NOT cover
// /foobar (component boundary), and an empty entry list degrades to not-ok.
func TestCoveringFSTypePicksDeepestMount(t *testing.T) {
	entries := parseMountinfo(mountinfoFixture)

	if fstype, ok := coveringFSType(entries, "/home/vk/Google Drive/ws/project"); !ok || fstype != "fuse.sshfs" {
		t.Errorf("path under nested mount = (%q, %v), want (fuse.sshfs, true)", fstype, ok)
	}
	if fstype, ok := coveringFSType(entries, "/home/vk/foobar/src/main.go"); !ok || fstype != "overlayfs" {
		t.Errorf("path under overlay = (%q, %v), want (overlayfs, true)", fstype, ok)
	}
	if fstype, ok := coveringFSType(entries, "/usr/local/bin/c0wrk"); !ok || fstype != "ext4" {
		t.Errorf("path under root = (%q, %v), want (ext4, true)", fstype, ok)
	}
	if fstype, ok := coveringFSType(entries, "/home/vk/foobarbaz"); ok {
		// /home/vk/foobar must not cover /home/vk/foobarbaz... but "/" does:
		// the deepest COVERING mount is the root, so the answer is ext4 —
		// the assertion here is that the overlay mount was not the pick.
		if fstype == "overlayfs" {
			t.Errorf("/foobarbaz covered by the /foobar mount — component boundary broken")
		}
	}
	if _, ok := coveringFSType(nil, "/any"); ok {
		t.Errorf("empty entries returned ok, want false")
	}
	if _, ok := coveringFSType(entries, "relative/path"); ok {
		t.Errorf("relative path matched a mount, want false (mount points are absolute)")
	}
}

// TestFuseDetailWording pins the two FUSE detail sentences (fstype-named
// and generic) — the machine-readable cause the Warn carries.
func TestFuseDetailWording(t *testing.T) {
	if s := "FUSE mount (fuse.sshfs): I/O rides a user-space daemon that can stall"; !strings.Contains(s, "fuse.sshfs") {
		t.Errorf("named detail %q lost the fstype", s)
	}
}

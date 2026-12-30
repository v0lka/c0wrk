package desktop

import (
	"bytes"
	"os"
	"testing"
	"testing/fstest"
)

// pngSignature is the leading 8 bytes of every PNG stream (RFC 2083 §11.1
// file signature), used to sanity-check the embedded asset before the
// byte-for-byte drift comparison.
var pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

func TestNotificationIconPNG_MatchesBuildAppicon(t *testing.T) {
	embedded, err := applicationIcons.ReadFile("icon/appicon.png")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(embedded, pngSignature) {
		t.Fatal("embedded fallback is not a PNG")
	}

	onDisk, err := os.ReadFile("../build/appicon-default.png")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(embedded, onDisk) {
		t.Error("desktop/icon/appicon.png drifted from build/appicon-default.png")
	}
}

func TestLoadApplicationIcon(t *testing.T) {
	icons := fstest.MapFS{"icon/appicon.png": {Data: []byte("default")}}
	if got := loadApplicationIcon(icons); string(got) != "default" {
		t.Fatalf("clean checkout icon = %q, want default", got)
	}
	icons["icon/appicon-build.png"] = &fstest.MapFile{Data: []byte("staged")}
	if got := loadApplicationIcon(icons); string(got) != "staged" {
		t.Fatalf("Wails icon = %q, want staged", got)
	}
}

func TestLinuxWindowUsesEmbeddedApplicationIcon(t *testing.T) {
	opts := webviewGpuPolicyOptions("linux", t.TempDir(), true, nil)
	if opts == nil || !bytes.HasPrefix(opts.Icon, pngSignature) {
		t.Fatal("missing Linux window PNG")
	}
	if !bytes.Equal(opts.Icon, applicationIconPNG) {
		t.Error("Linux window and notification icons differ")
	}
}

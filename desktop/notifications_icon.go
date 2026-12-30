package desktop

import (
	"embed"
	"io/fs"
)

// The literal path requires the fallback at compile time. The glob also
// picks up the optional Wails build output (specs/architecture/layers.md).
//
//go:embed icon/appicon.png icon/appicon*.png
var applicationIcons embed.FS

var applicationIconPNG = loadApplicationIcon(applicationIcons)

func loadApplicationIcon(icons fs.ReadFileFS) []byte {
	for _, name := range []string{"icon/appicon-build.png", "icon/appicon.png"} {
		if data, err := icons.ReadFile(name); err == nil {
			return data
		}
	}
	return nil
}

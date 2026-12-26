//go:build darwin

package backend

/*
#cgo LDFLAGS: -framework CoreText -framework CoreFoundation

#include <CoreText/CoreText.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>

// c0wrkFontFamilyForKind resolves one desktop font kind through
// CTFontCreateUIFontForLanguage (the host's default size and language) and
// copies its family name into a malloc'd 256-byte NUL-terminated UTF-8
// buffer left in *nameOut. The whole CoreFoundation Create/Copy lifecycle
// (the font, the copied family name) is released before returning, so Go
// never holds a CF reference. Returns 1 on success; 0 when the font cannot
// be created, the family name cannot be copied, the name exceeds 255 bytes
// (no system UI family approaches that cap) or the buffer cannot be
// allocated.
static int c0wrkFontFamilyForKind(CTFontUIFontType kind, char **nameOut) {
	*nameOut = NULL;
	CTFontRef font = CTFontCreateUIFontForLanguage(kind, 0.0, NULL);
	if (font == NULL) {
		return 0;
	}
	CFStringRef family = CTFontCopyFamilyName(font);
	CFRelease(font);
	if (family == NULL) {
		return 0;
	}
	char *buf = malloc(256);
	if (buf == NULL) {
		CFRelease(family);
		return 0;
	}
	if (!CFStringGetCString(family, buf, 256, kCFStringEncodingUTF8)) {
		free(buf);
		CFRelease(family);
		return 0;
	}
	CFRelease(family);
	*nameOut = buf;
	return 1;
}

// c0wrkSystemFontFree releases the c0wrkSystemFontPair buffers (NULL-safe).
static void c0wrkSystemFontFree(char *ui, char *mono) {
	free(ui);
	free(mono);
}

// c0wrkSystemFontPair resolves the desktop's two system font families in one
// call: kCTFontUIFontSystem (the system interface font) into *uiOut,
// kCTFontUIFontUserFixedPitch (the fixed-pitch default) into *monoOut. On
// success both are malloc'd NUL-terminated UTF-8 family names the caller
// releases through c0wrkSystemFontFree. Returns 1 only when BOTH
// resolutions succeed; on 0 any buffer already produced is released and
// both outputs stay NULL.
static int c0wrkSystemFontPair(char **uiOut, char **monoOut) {
	*uiOut = NULL;
	*monoOut = NULL;
	if (c0wrkFontFamilyForKind(kCTFontUIFontSystem, uiOut) == 0) {
		return 0;
	}
	if (c0wrkFontFamilyForKind(kCTFontUIFontUserFixedPitch, monoOut) == 0) {
		c0wrkSystemFontFree(*uiOut, NULL);
		*uiOut = NULL;
		return 0;
	}
	return 1;
}
*/
import "C" //nolint:gocritic // dupImport false positive: the C pseudo-package import alongside the Go import below

import "errors"

// readSystemFonts returns the desktop's system UI and fixed-pitch family
// names resolved through CoreText — CTFontCreateUIFontForLanguage for
// kCTFontUIFontSystem / kCTFontUIFontUserFixedPitch, family names via
// CTFontCopyFamilyName; final names (the point size is dropped — c0wrk owns
// its type scale). The system-ui family surfaces as the hidden
// dot-prefixed CoreText name (.AppleSystemUIFont); see the spec's risk note
// on webview resolution. CoreText is a system framework, so an error (font
// creation, family copy, allocation failure) is the rare "mechanism
// unusable" outcome the RPC reports as the zero response — both families
// resolve together or not at all. In-process, no child process exists to
// bound. See specs/domains/frontend/fonts.md.
func readSystemFonts() (systemFontPair, error) {
	var (
		ui   *C.char
		mono *C.char
	)
	if C.c0wrkSystemFontPair(&ui, &mono) == 0 { //nolint:gocritic // dupSubExpr false positive on the cgo-mangled call expression
		return systemFontPair{}, errors.New("CoreText system font resolution failed")
	}
	defer C.c0wrkSystemFontFree(ui, mono)

	return systemFontPair{
		UI:   C.GoString(ui),
		Mono: C.GoString(mono),
	}, nil
}

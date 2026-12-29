//go:build darwin

package backend

/*
#cgo LDFLAGS: -framework CoreText -framework CoreFoundation

#include <CoreText/CoreText.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

// c0wrkFontCollect enumerates the available-fonts collection through
// CoreText: every descriptor's kCTFontFamilyNameAttribute (UTF-8, NUL
// terminated) plus its traits' kCTFontSymbolicTrait & kCTFontTraitMonoSpace
// fixed-pitch bit. The whole CoreFoundation Create/Copy lifecycle (the
// collection, the descriptor array, every copied attribute) is released
// before returning, so Go never holds a CF reference.
//
// On success returns 1 and sets *countOut to the entry count, *namesOut to a
// malloc'd run of that many NUL-terminated UTF-8 family names and *fixedOut
// to a malloc'd byte-per-name fixed-pitch flag array (1 = mono, same order);
// both stay NULL when the count is zero, and the caller releases them with
// c0wrkFontFree. Returns 0 when the collection or the descriptor array
// cannot be created or a malloc fails. Family names of 255 bytes or more are
// skipped (no installed family name approaches that cap).
static int c0wrkFontCollect(char **namesOut, uint8_t **fixedOut, CFIndex *countOut) {
	*namesOut = NULL;
	*fixedOut = NULL;
	*countOut = 0;
	CTFontCollectionRef collection = CTFontCollectionCreateFromAvailableFonts(NULL);
	if (collection == NULL) {
		return 0;
	}
	CFArrayRef descriptors = CTFontCollectionCreateMatchingFontDescriptors(collection);
	if (descriptors == NULL) {
		CFRelease(collection);
		return 0;
	}
	CFIndex capacity = CFArrayGetCount(descriptors);
	char *names = NULL;
	uint8_t *fixed = NULL;
	if (capacity > 0) {
		names = malloc((size_t)capacity * 256);
		fixed = malloc((size_t)capacity);
		if (names == NULL || fixed == NULL) {
			free(names);
			free(fixed);
			CFRelease(descriptors);
			CFRelease(collection);
			return 0;
		}
	}
	char *out = names;
	CFIndex written = 0;
	for (CFIndex i = 0; i < capacity; i++) {
		CTFontDescriptorRef desc = (CTFontDescriptorRef)CFArrayGetValueAtIndex(descriptors, i);
		CFTypeRef nameAttr = CTFontDescriptorCopyAttribute(desc, kCTFontFamilyNameAttribute);
		if (nameAttr == NULL) {
			continue;
		}
		if (!CFStringGetCString((CFStringRef)nameAttr, out, 256, kCFStringEncodingUTF8)) {
			CFRelease(nameAttr);
			continue;
		}
		CFTypeRef traits = CTFontDescriptorCopyAttribute(desc, kCTFontTraitsAttribute);
		SInt32 symbolic = 0;
		int isFixed = 0;
		if (traits != NULL) {
			CFNumberRef num = (CFNumberRef)CFDictionaryGetValue((CFDictionaryRef)traits, kCTFontSymbolicTrait);
			if (num != NULL && CFNumberGetValue(num, kCFNumberSInt32Type, &symbolic)) {
				isFixed = (symbolic & kCTFontTraitMonoSpace) != 0;
			}
			CFRelease(traits);
		}
		CFRelease(nameAttr);
		out += strlen(out) + 1;
		fixed[written] = (uint8_t)isFixed;
		written++;
	}
	CFRelease(descriptors);
	CFRelease(collection);
	*namesOut = names;
	*fixedOut = fixed;
	*countOut = written;
	return 1;
}

// c0wrkFontFree releases the c0wrkFontCollect buffers (NULL-safe).
static void c0wrkFontFree(char *names, uint8_t *fixed) {
	free(names);
	free(fixed);
}
*/
import "C" //nolint:gocritic // dupImport false positive: the C pseudo-package import alongside the Go imports below

import (
	"errors"
	"unsafe" //nolint:gocritic // dupImport false positive (cgo import mangling)
)

// listFontFamilies returns the deduplicated, case-insensitively sorted
// installed family names; monospace=true narrows to the families whose
// CoreText traits carry the kCTFontTraitMonoSpace bit. CoreText is a system
// framework, so an error (collection or allocation failure) is the rare
// "mechanism unusable" outcome the RPC reports as Available=false, never
// "zero fonts installed". See specs/domains/fonts.md.
func listFontFamilies(monospace bool) ([]string, error) {
	entries, err := coreTextFontEntries()
	if err != nil {
		return nil, err
	}
	return fontFamiliesFromEntries(entries, monospace), nil
}

// coreTextFontEntries runs the CoreText enumeration and converts the flat
// C buffers (NUL-separated names, byte-per-name fixed-pitch flags) into
// fontEntry records; the buffers are released on return.
func coreTextFontEntries() ([]fontEntry, error) {
	var (
		names *C.char
		fixed *C.uint8_t
		count C.CFIndex
	)
	if C.c0wrkFontCollect(&names, &fixed, &count) == 0 { //nolint:gocritic // dupSubExpr false positive on the cgo-mangled call expression
		return nil, errors.New("CoreText font enumeration failed")
	}
	defer C.c0wrkFontFree(names, fixed)

	entries := make([]fontEntry, 0, int(count))
	flags := unsafe.Slice(fixed, count)
	p := unsafe.Pointer(names)
	for i := C.CFIndex(0); i < count; i++ {
		name := C.GoString((*C.char)(p))
		p = unsafe.Add(p, len(name)+1)
		entries = append(entries, fontEntry{name: name, fixedPitch: flags[i] != 0})
	}
	return entries, nil
}

package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// trayIconAssetSide pins the raster size of the committed tray assets; it
// must stay in lockstep with SIZE in scripts/regen-tray-icons.sh.
const trayIconAssetSide = 64

// trayAssetSpec pairs an embedded tray asset with the glyph color the
// regeneration script bakes into it.
var trayAssetSpecs = []struct {
	name  string
	raw   []byte
	glyph color.RGBA
}{
	{"dark", trayDarkIconPNG, color.RGBA{R: 0x1F, G: 0x24, B: 0x2A, A: 0xFF}},         // #1F242A
	{"light", trayLightIconPNG, color.RGBA{R: 0xB3, G: 0xBB, B: 0xC7, A: 0xFF}},       // #B3BBC7
	{"template", trayTemplateIconPNG, color.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xFF}}, // #000000
}

// trayDotCenterColors pins the composed dot color per status: the default
// light-theme semantic tokens (frontend/src/index.css). A palette change in
// desktop/tray_icon.go must update this table deliberately.
var trayDotCenterColors = map[trayDotStatus]color.NRGBA{
	trayDotError:   {R: 0xE4, G: 0x56, B: 0x49, A: 0xFF},
	trayDotWarning: {R: 0xC1, G: 0x84, B: 0x01, A: 0xFF},
	trayDotOK:      {R: 0x50, G: 0xA1, B: 0x4F, A: 0xFF},
	trayDotIdle:    {R: 0x69, G: 0x6C, B: 0x77, A: 0xFF},
}

// decodeTrayBase decodes an embedded tray asset as NRGBA, for use as a
// comparison reference in composer tests.
func decodeTrayBase(t *testing.T, v trayIconVariant) *image.NRGBA {
	t.Helper()
	raw, err := baseTrayIconPNG(v)
	if err != nil {
		t.Fatalf("baseTrayIconPNG(%d): %v", int(v), err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decoding embedded tray icon (variant %d): %v", int(v), err)
	}
	nrgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("embedded tray icon (variant %d): expected *image.NRGBA, got %T", int(v), img)
	}
	return nrgba
}

// assertImagesEqual fails on the first pixel where got differs from want.
func assertImagesEqual(t *testing.T, got, want *image.NRGBA, context string) {
	t.Helper()
	if got.Bounds() != want.Bounds() {
		t.Fatalf("%s: bounds differ: got %v, want %v", context, got.Bounds(), want.Bounds())
	}
	for y := want.Bounds().Min.Y; y < want.Bounds().Max.Y; y++ {
		for x := want.Bounds().Min.X; x < want.Bounds().Max.X; x++ {
			if got.NRGBAAt(x, y) != want.NRGBAAt(x, y) {
				t.Fatalf("%s: pixel (%d,%d) differs: got %v, want %v",
					context, x, y, got.NRGBAAt(x, y), want.NRGBAAt(x, y))
			}
		}
	}
}

// TestTrayIconAssets_PinsMonochromeContract guards the committed PNGs
// against regeneration drift: wrong size, a leaked palette color (the SVG
// recolor missed a fill), a blank render, or a rasterization that eats into
// the transparent bottom-left corner the status dot is composed onto.
func TestTrayIconAssets_PinsMonochromeContract(t *testing.T) {
	for _, spec := range trayAssetSpecs {
		t.Run(spec.name, func(t *testing.T) {
			if len(spec.raw) < len(pngSignature) || !bytes.HasPrefix(spec.raw, pngSignature) {
				t.Fatalf("tray asset %s is not a PNG: first bytes % x", spec.name, spec.raw[:len(pngSignature)])
			}
			img, err := png.Decode(bytes.NewReader(spec.raw))
			if err != nil {
				t.Fatalf("decoding tray asset %s: %v", spec.name, err)
			}
			nrgba, ok := img.(*image.NRGBA)
			if !ok {
				t.Fatalf("tray asset %s: expected *image.NRGBA, got %T", spec.name, img)
			}
			b := nrgba.Bounds()
			if b.Dx() != trayIconAssetSide || b.Dy() != trayIconAssetSide {
				t.Fatalf("tray asset %s is %dx%d, want %dx%d (keep SIZE in scripts/regen-tray-icons.sh in sync)",
					spec.name, b.Dx(), b.Dy(), trayIconAssetSide, trayIconAssetSide)
			}
			covered := 0
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					c := nrgba.NRGBAAt(x, y)
					if c.A == 0 {
						continue
					}
					covered++
					// cairo composites in 8-bit premultiplied space, so
					// antialiased edges deviate from the target color by a
					// rounding step (verified ≤1 on the shipped assets);
					// a leaked palette color is off by tens or more.
					if premultChannelDelta(c, spec.glyph) > 2 {
						t.Fatalf("tray asset %s: pixel (%d,%d) %v is not the monochrome glyph color %v",
							spec.name, x, y, c, spec.glyph)
					}
				}
			}
			if covered < trayIconAssetSide*trayIconAssetSide/5 {
				t.Errorf("tray asset %s covers only %d of %d pixels; the render is blank or clipped",
					spec.name, covered, trayIconAssetSide*trayIconAssetSide)
			}
			// The dot zone (the composed dot's center neighborhood) must
			// stay fully transparent in the base so the composed dot color
			// is exact.
			cx, cy, _ := trayDotGeometry(trayIconAssetSide)
			for y := cy - 2; y <= cy+2; y++ {
				for x := cx - 2; x <= cx+2; x++ {
					if c := nrgba.NRGBAAt(x, y); c.A != 0 {
						t.Errorf("tray asset %s: dot zone pixel (%d,%d) is %v, want fully transparent",
							spec.name, x, y, c)
					}
				}
			}
		})
	}
}

// premultChannelDelta returns the largest per-channel difference between a
// pixel and a solid color, both in 8-bit premultiplied space.
func premultChannelDelta(c color.NRGBA, solid color.RGBA) int {
	maxDelta := 0
	channels := [3]struct{ got, want uint8 }{
		{c.R, solid.R}, {c.G, solid.G}, {c.B, solid.B},
	}
	for _, ch := range channels {
		got := int(ch.got) * int(c.A) / 255
		want := int(ch.want) * int(c.A) / 255
		d := got - want
		if d < 0 {
			d = -d
		}
		if d > maxDelta {
			maxDelta = d
		}
	}
	return maxDelta
}

// trayGlyphSamplePoints pins the app-icon geometry of the glyph
// (build/tray-glyph.svg, canvas px): opaque ink in each of the three
// figures — the triangle's protruding apex wedge and left sliver, the
// plate, the circle — and fully transparent pixels in the moats that
// separate them: along the plate's outline (cut from the triangle BEHIND
// the plate, so the plate's contour reads across it) and around the
// circle (cut from the plate).
var trayGlyphSamplePoints = []struct {
	x, y int
	ink  bool // want fully opaque glyph ink
	why  string
}{
	{21, 10, true, "triangle apex wedge (over the plate's top edge)"},
	{13, 26, true, "triangle left sliver (left of the plate's left edge)"},
	{30, 30, true, "square plate"},
	{25, 40, true, "square plate"},
	{48, 47, true, "circle"},
	{21, 17, false, "plate top-edge moat crossing the triangle's wedge"},
	{18, 26, false, "plate left-edge moat along the triangle's sliver"},
	{42, 40, false, "circle-to-plate moat"},
	{2, 2, false, "canvas margin"},
	{13, 51, false, "status-dot zone"},
}

// TestTrayIconAssets_PinShapeSeparation guards the shape separation and
// layering of the glyph: the original app-icon composition (the triangle
// BEHIND the square plate, the circle over the plate's corner, geometry
// mapped 1:1 from build/appicon.svg) must still read as three separate
// figures in a single monochrome color, because transparent moats cut
// from the under figure along the over figure's outline trace the
// plate's contour across the triangle and the circle against the plate
// (the separation lives in the alpha mask, never in a second color). A
// regressed asset — the shapes merged back into one silhouette — fails
// here even though the monochrome contract above still holds.
func TestTrayIconAssets_PinShapeSeparation(t *testing.T) {
	for _, spec := range trayAssetSpecs {
		t.Run(spec.name, func(t *testing.T) {
			img, err := png.Decode(bytes.NewReader(spec.raw))
			if err != nil {
				t.Fatalf("decoding tray asset %s: %v", spec.name, err)
			}
			nrgba, ok := img.(*image.NRGBA)
			if !ok {
				t.Fatalf("tray asset %s: expected *image.NRGBA, got %T", spec.name, img)
			}
			for _, p := range trayGlyphSamplePoints {
				a := nrgba.NRGBAAt(p.x, p.y).A
				if p.ink && a != 0xFF {
					t.Errorf("tray asset %s: %s pixel (%d,%d) has alpha %d, want fully opaque",
						spec.name, p.why, p.x, p.y, a)
				}
				if !p.ink && a != 0 {
					t.Errorf("tray asset %s: %s pixel (%d,%d) has alpha %d, want fully transparent",
						spec.name, p.why, p.x, p.y, a)
				}
			}
		})
	}
}

// TestTrayDotGeometry_PinsBottomLeftCorner pins the dot layout: a bold dot
// (≥25% of the side) inset into the bottom-left quadrant, fully inside the
// square, with the pinned 64px values spelled out.
func TestTrayDotGeometry_PinsBottomLeftCorner(t *testing.T) {
	cx, cy, radius := trayDotGeometry(trayIconAssetSide)
	if cx != 13 || cy != 51 || radius != 9 {
		t.Fatalf("trayDotGeometry(64) = (%d,%d,r%d), want (13,51,r9)", cx, cy, radius)
	}
	for _, side := range []int{trayIconAssetSide, 128} {
		cx, cy, radius := trayDotGeometry(side)
		if cx-radius < 0 || cx+radius >= side || cy-radius < 0 || cy+radius >= side {
			t.Errorf("side %d: dot (center %d,%d r %d) escapes the %dx%d square", side, cx, cy, radius, side, side)
		}
		if cx >= side/2 || cy < side/2 {
			t.Errorf("side %d: dot center (%d,%d) is not in the bottom-left quadrant", side, cx, cy)
		}
		if 2*radius+1 < side/4 {
			t.Errorf("side %d: dot diameter %d is below the bold floor (%d)", side, 2*radius+1, side/4)
		}
	}
}

// TestComposeTrayIcon_WithoutDotMatchesBase: absence (trayDotNone) and an
// unrecognized status both leave the decoded base untouched.
func TestComposeTrayIcon_WithoutDotMatchesBase(t *testing.T) {
	for _, v := range []trayIconVariant{trayVariantDark, trayVariantLight, trayVariantTemplate} {
		base := decodeTrayBase(t, v)
		for name, status := range map[string]trayDotStatus{
			"none":    trayDotNone,
			"unknown": trayDotStatus(42),
		} {
			composed, err := composeTrayImage(v, status)
			if err != nil {
				t.Fatalf("composeTrayImage(%d, %s): %v", int(v), name, err)
			}
			assertImagesEqual(t, composed, base, "variant "+name)
		}
	}
}

// TestComposeTrayIcon_DotPositionAndColors verifies the composed dot for
// every variant × status: the exact pinned color at the dot center, base
// pixels just outside the dot, and a glyph pixel left untouched.
func TestComposeTrayIcon_DotPositionAndColors(t *testing.T) {
	cx, cy, radius := trayDotGeometry(trayIconAssetSide)
	outside := [4]image.Point{
		{X: cx - radius - 2, Y: cy},
		{X: cx + radius + 2, Y: cy},
		{X: cx, Y: cy - radius - 2},
		{X: cx, Y: cy + radius + 2},
	}
	// Solid plate interior of the glyph (the sample points are pinned by
	// TestTrayIconAssets_PinShapeSeparation).
	glyphSample := image.Point{X: 30, Y: 30}
	for _, v := range []trayIconVariant{trayVariantDark, trayVariantLight, trayVariantTemplate} {
		base := decodeTrayBase(t, v)
		if c := base.NRGBAAt(glyphSample.X, glyphSample.Y); c.A != 0xFF {
			t.Fatalf("variant %d: glyph sample pixel (%d,%d) is %v, want opaque (sample is vacuous otherwise)", int(v), glyphSample.X, glyphSample.Y, c)
		}
		seen := map[color.NRGBA]bool{}
		for status, want := range trayDotCenterColors {
			composed, err := composeTrayImage(v, status)
			if err != nil {
				t.Fatalf("composeTrayImage(%d, %d): %v", int(v), int(status), err)
			}
			if got := composed.NRGBAAt(cx, cy); got != want {
				t.Errorf("variant %d status %d: dot center (%d,%d) is %v, want %v",
					int(v), int(status), cx, cy, got, want)
			}
			seen[want] = true
			for _, p := range outside {
				if got, basePix := composed.NRGBAAt(p.X, p.Y), base.NRGBAAt(p.X, p.Y); got != basePix {
					t.Errorf("variant %d status %d: pixel %v outside the dot is %v, want the base's %v",
						int(v), int(status), p, got, basePix)
				}
			}
			if got, basePix := composed.NRGBAAt(glyphSample.X, glyphSample.Y), base.NRGBAAt(glyphSample.X, glyphSample.Y); got != basePix {
				t.Errorf("variant %d status %d: glyph sample pixel (%d,%d) is %v, want the base's %v",
					int(v), int(status), glyphSample.X, glyphSample.Y, got, basePix)
			}
		}
		if len(seen) != len(trayDotCenterColors) {
			t.Errorf("variant %d: the four statuses do not map to four distinct colors (%d distinct)", int(v), len(seen))
		}
	}
}

// TestComposeTrayIconPNG_RoundTripsAndRejectsUnknownVariant checks the
// byte-level entry point: encoded output decodes back to the composed image
// pixel-for-pixel, and an unknown variant is an error rather than a
// fallback icon.
func TestComposeTrayIconPNG_RoundTripsAndRejectsUnknownVariant(t *testing.T) {
	for _, tc := range []struct {
		v      trayIconVariant
		status trayDotStatus
	}{
		{trayVariantDark, trayDotNone},
		{trayVariantLight, trayDotWarning},
		{trayVariantTemplate, trayDotError},
	} {
		raw, err := composeTrayIconPNG(tc.v, tc.status)
		if err != nil {
			t.Fatalf("composeTrayIconPNG(%d, %d): %v", int(tc.v), int(tc.status), err)
		}
		if len(raw) < len(pngSignature) || !bytes.HasPrefix(raw, pngSignature) {
			t.Fatalf("composeTrayIconPNG(%d, %d) did not return a PNG", int(tc.v), int(tc.status))
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decoding composed icon (%d, %d): %v", int(tc.v), int(tc.status), err)
		}
		composed, err := composeTrayImage(tc.v, tc.status)
		if err != nil {
			t.Fatalf("composeTrayImage(%d, %d): %v", int(tc.v), int(tc.status), err)
		}
		decodedNRGBA, ok := decoded.(*image.NRGBA)
		if !ok {
			t.Fatalf("composed icon (%d, %d): expected *image.NRGBA, got %T", int(tc.v), int(tc.status), decoded)
		}
		assertImagesEqual(t, decodedNRGBA, composed, "PNG round trip")
	}
	if _, err := composeTrayIconPNG(trayIconVariant(7), trayDotNone); err == nil {
		t.Error("composeTrayIconPNG with an unknown variant returned no error")
	}
}

package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

// trayIconAssetSide pins the raster size of the committed tray assets; it
// must stay in lockstep with SIZE in scripts/regen-tray-icons.sh.
const trayIconAssetSide = 64

// trayAssetSpec pairs an embedded tray asset with the glyph ink the
// regeneration script bakes into it (straight-alpha color: color + ink
// opacity; the ink rationale is specified in specs/domains/tray.md,
// "Icons and the status fill").
var trayAssetSpecs = []struct {
	variant trayIconVariant
	name    string
	raw     []byte
	glyph   color.NRGBA
}{
	{trayVariantDark, "dark", trayDarkIconPNG, color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 217}},              // black, ink opacity 0.85 (light OS theme)
	{trayVariantLight, "light", trayLightIconPNG, color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 235}},           // white, ink opacity 0.92 (dark OS theme)
	{trayVariantTemplate, "template", trayTemplateIconPNG, color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xFF}}, // black at full opacity — the alpha-mask source
}

// variantInkAlpha returns the ink opacity baked into the variant's asset
// (trayAssetSpecs is the single source; an unknown variant falls back to
// the template's full opacity).
func variantInkAlpha(v trayIconVariant) uint8 {
	for _, s := range trayAssetSpecs {
		if s.variant == v {
			return s.glyph.A
		}
	}
	return 0xFF
}

// trayFillCenterColors pins the composed fill color per status: the default
// light-theme semantic tokens (frontend/src/index.css). A palette change in
// desktop/tray_icon.go must update this table deliberately.
var trayFillCenterColors = map[trayDotStatus]color.NRGBA{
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
// recolor missed a fill), a blank render, or a rasterization that hollows
// the circle interior the status fill is composed over.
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
						t.Fatalf("tray asset %s: pixel (%d,%d) %v is not the monochrome glyph ink %v",
							spec.name, x, y, c, spec.glyph)
					}
				}
			}
			if covered < trayIconAssetSide*trayIconAssetSide/5 {
				t.Errorf("tray asset %s covers only %d of %d pixels; the render is blank or clipped",
					spec.name, covered, trayIconAssetSide*trayIconAssetSide)
			}
			// The fill zone and the contour ring must carry the variant's
			// solid ink in the base: the fill drawn over it is opaque, so
			// the composed fill color is exact, and the ring stays visible
			// around it. Ring samples sit beyond the fill's antialiased
			// edge (radius+0.5) but inside the disk's solid interior.
			fx, fy, _ := trayStatusFillGeometry(trayIconAssetSide)
			fillCx, fillCy := int(math.Round(fx)), int(math.Round(fy))
			for y := fillCy - 2; y <= fillCy+2; y++ {
				for x := fillCx - 2; x <= fillCx+2; x++ {
					if c := nrgba.NRGBAAt(x, y); c.A != spec.glyph.A {
						t.Errorf("tray asset %s: fill zone pixel (%d,%d) is %v, want the variant's solid ink alpha %d",
							spec.name, x, y, c, spec.glyph.A)
					}
				}
			}
			for _, p := range [][2]int{{46, 41}, {50, 41}} {
				if c := nrgba.NRGBAAt(p[0], p[1]); c.A != spec.glyph.A {
					t.Errorf("tray asset %s: contour ring pixel (%d,%d) is %v, want the variant's solid ink alpha %d",
						spec.name, p[0], p[1], c, spec.glyph.A)
				}
			}
		})
	}
}

// premultChannelDelta returns the largest per-channel difference between a
// pixel and a solid ink color, both in 8-bit premultiplied space (both
// inputs are straight-alpha NRGBA).
func premultChannelDelta(c, solid color.NRGBA) int {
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
	ink  bool // want the variant's solid ink (at its ink alpha)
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
	{13, 51, false, "bottom-left canvas margin (no composed element lives there)"},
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
				if p.ink && a != spec.glyph.A {
					t.Errorf("tray asset %s: %s pixel (%d,%d) has alpha %d, want the variant's solid ink alpha %d",
						spec.name, p.why, p.x, p.y, a, spec.glyph.A)
				}
				if !p.ink && a != 0 {
					t.Errorf("tray asset %s: %s pixel (%d,%d) has alpha %d, want fully transparent",
						spec.name, p.why, p.x, p.y, a)
				}
			}
		})
	}
}

// The icon circle's own geometry, pinned independently from
// build/tray-glyph.svg (the app icon's r64.4 contour disk at scale 65/521,
// the 52-unit glyph rasterized onto the 64px canvas at offset 6): center
// canvas (48.6442, 47.575), radius 8.0345.
const (
	pinnedCircleCenterX = 48.6442
	pinnedCircleCenterY = 47.575
	pinnedCircleRadius  = 8.0345
)

// TestTrayStatusFillGeometry_PinsIconCircle pins the fill layout: the fill
// is the concentric inner disk of the icon circle (the app icon's green
// r48 disk geometry — center in the bottom-right quadrant, on the plate's
// corner), with the pinned 64px values spelled out, and its antialiased
// edge clear of the contour ring's solid ink.
func TestTrayStatusFillGeometry_PinsIconCircle(t *testing.T) {
	const epsilon = 1e-9
	cx, cy, radius := trayStatusFillGeometry(trayIconAssetSide)
	if math.Abs(cx-pinnedCircleCenterX) > epsilon || math.Abs(cy-pinnedCircleCenterY) > epsilon || math.Abs(radius-5.9885) > epsilon {
		t.Fatalf("trayStatusFillGeometry(64) = (%.4f,%.4f,r%.4f), want (%.4f,%.4f,r5.9885)",
			cx, cy, radius, pinnedCircleCenterX, pinnedCircleCenterY)
	}
	for _, side := range []int{trayIconAssetSide, 128} {
		cx, cy, radius := trayStatusFillGeometry(side)
		if cx < float64(side)/2 || cy < float64(side)/2 {
			t.Errorf("side %d: fill center (%.4f,%.4f) is not in the bottom-right quadrant", side, cx, cy)
		}
		// Concentric with the contour disk; the fill's antialiased edge
		// (radius+0.5) stays inside the contour's solid zone (≤ radius-0.5),
		// so the ring reads at full strength around the fill.
		wantCx := pinnedCircleCenterX * float64(side) / trayIconAssetSide
		wantCy := pinnedCircleCenterY * float64(side) / trayIconAssetSide
		wantR := pinnedCircleRadius * float64(side) / trayIconAssetSide
		if math.Abs(cx-wantCx) > epsilon || math.Abs(cy-wantCy) > epsilon {
			t.Errorf("side %d: fill center (%.4f,%.4f) is not the icon circle's center (%.4f,%.4f)",
				side, cx, cy, wantCx, wantCy)
		}
		if radius+0.5 > wantR-0.5 {
			t.Errorf("side %d: fill radius %.4f +0.5 AA edge reaches into the contour ring's solid zone (contour radius %.4f)",
				side, radius, wantR)
		}
		if cx+radius+0.5 >= float64(side) || cy+radius+0.5 >= float64(side) {
			t.Errorf("side %d: fill (center %.4f,%.4f r %.4f) escapes the %dx%d square", side, cx, cy, radius, side, side)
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

// TestComposeTrayIcon_FillPositionAndColors verifies the composed fill for
// every variant × status: the exact pinned color at the fill center, and
// base pixels kept untouched around it — the contour ring on both sides of
// the fill, the disk's own antialiased edge, the circle-to-plate moat, the
// bottom-left margin, and a plate interior pixel.
func TestComposeTrayIcon_FillPositionAndColors(t *testing.T) {
	fx, fy, _ := trayStatusFillGeometry(trayIconAssetSide)
	fillCenter := image.Point{X: int(math.Round(fx)), Y: int(math.Round(fy))}
	staysBase := []image.Point{
		{X: 46, Y: 41}, // contour ring, left of the fill's antialiased edge
		{X: 50, Y: 41}, // contour ring, above the fill's antialiased edge
		{X: 56, Y: 48}, // the contour disk's own antialiased edge
		{X: 42, Y: 40}, // circle-to-plate moat
		{X: 13, Y: 51}, // bottom-left margin — nothing composed there
		{X: 30, Y: 30}, // plate interior
	}
	for _, v := range []trayIconVariant{trayVariantDark, trayVariantLight, trayVariantTemplate} {
		base := decodeTrayBase(t, v)
		if c := base.NRGBAAt(fillCenter.X, fillCenter.Y); c.A != variantInkAlpha(v) {
			t.Fatalf("variant %d: fill center pixel %v is %v, want the variant's solid ink alpha %d (the exact-color assertion below is vacuous otherwise)",
				int(v), fillCenter, c, variantInkAlpha(v))
		}
		seen := map[color.NRGBA]bool{}
		for status, want := range trayFillCenterColors {
			composed, err := composeTrayImage(v, status)
			if err != nil {
				t.Fatalf("composeTrayImage(%d, %d): %v", int(v), int(status), err)
			}
			if got := composed.NRGBAAt(fillCenter.X, fillCenter.Y); got != want {
				t.Errorf("variant %d status %d: fill center %v is %v, want %v",
					int(v), int(status), fillCenter, got, want)
			}
			seen[want] = true
			for _, p := range staysBase {
				if got, basePix := composed.NRGBAAt(p.X, p.Y), base.NRGBAAt(p.X, p.Y); got != basePix {
					t.Errorf("variant %d status %d: pixel %v outside the fill is %v, want the base's %v",
						int(v), int(status), p, got, basePix)
				}
			}
		}
		if len(seen) != len(trayFillCenterColors) {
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

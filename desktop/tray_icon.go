package desktop

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
)

// Tray glyph assets, rasterized from build/tray-glyph.svg (a monochrome
// echo of the app icon: the original composition mapped 1:1 — the
// triangle BEHIND the square plate, the circle over the plate's corner —
// with the under figure cut by a transparent moat along the over
// figure's outline, so the plate's contour reads across the triangle and
// the circle against the plate in a single color) by
// scripts/regen-tray-icons.sh (rsvg-convert) and committed here because the
// embed directive cannot reference files outside the package.
// tray_icon_test.go pins the asset contract (64px square, single-ink glyph,
// separated shapes with the original layering, a solid-ink circle interior
// the runtime status fill repaints over) so
// regenerating with a changed palette, geometry or broken renderer fails
// the build instead of shipping a broken tray icon.
//
//go:embed icon/tray-dark.png
var trayDarkIconPNG []byte

//go:embed icon/tray-light.png
var trayLightIconPNG []byte

//go:embed icon/tray-template.png
var trayTemplateIconPNG []byte

// trayIconVariant selects which monochrome glyph a tray icon is composed
// from; the dark/light pair serves every platform's appearance following
// (the macOS menu bar's own appearance, the Windows theme pair, the Linux
// portal color-scheme).
type trayIconVariant int

const (
	trayVariantDark     trayIconVariant = iota // black ink (opacity 0.85) for a light tray surface
	trayVariantLight                           // white ink (opacity 0.92) for a dark tray surface
	trayVariantTemplate                        // black glyph at full opacity, macOS NSImage template
)

// The dark/light ink values live in scripts/regen-tray-icons.sh's variant
// table (pinned by tray_icon_test.go); the ink rationale is specified in
// specs/domains/tray.md, "Icons and the status fill".

// trayVariantForAppearance maps the tray surface's effective appearance to
// the glyph variant: a dark bar takes the light ink, a light bar the dark
// one — the shared mapping both darwin legs read through (the native
// pushIcon's re-read and the gogpu controller's branch), so an inversion
// fails a pin instead of shipping invisible ink.
func trayVariantForAppearance(dark bool) trayIconVariant {
	if dark {
		return trayVariantLight
	}
	return trayVariantDark
}

// trayDotStatus selects the status whose color fills the icon's circle (the
// glyph's dark disk over the plate's bottom-right corner); the color
// mapping mirrors the live-sessions badge cluster
// (frontend ActiveSessionsBadge): error → red, attention → yellow,
// active → green, paused → gray.
type trayDotStatus int

const (
	trayDotNone    trayDotStatus = iota // no fill — the plain glyph
	trayDotError                        // red — failed session or pending attention
	trayDotWarning                      // yellow — waiting on the user
	trayDotOK                           // green — healthy activity
	trayDotIdle                         // gray — paused or idle
)

// trayDotPalette holds the fill colors: the default light-theme semantic
// tokens (frontend/src/index.css — destructive, warning, success,
// muted-foreground). One fixed set, not the app theme: the tray renders on
// the OS chrome, whose appearance the app cannot follow, and these values
// stay readable over both glyph inks on both a light and a dark menu bar.
var trayDotPalette = map[trayDotStatus]color.RGBA{
	trayDotError:   {R: 0xE4, G: 0x56, B: 0x49, A: 0xFF},
	trayDotWarning: {R: 0xC1, G: 0x84, B: 0x01, A: 0xFF},
	trayDotOK:      {R: 0x50, G: 0xA1, B: 0x4F, A: 0xFF},
	trayDotIdle:    {R: 0x69, G: 0x6C, B: 0x77, A: 0xFF},
}

// Status-fill geometry, mirrored from the glyph source (build/tray-glyph.svg:
// the app icon's own figures at scale 65/521, the 52-unit glyph rasterized
// onto the 64px canvas at offset 6 — scripts/regen-tray-icons.sh). The
// icon's circle — the dark contour disk over the plate's bottom-right
// corner — is centered at canvas (48.6442, 47.575) with radius 8.0345 (the
// app icon's r64.4 disk); the FILL the status repaints is the concentric
// disk of radius 5.9885 (the app icon's green r48 disk, dropped from the
// monochrome glyph). Expressed as fractions of the icon side, so a
// differently sized asset would keep the same proportions.
const (
	trayFillCenterXRatio = (6.0 + 42.6442) / 64.0
	trayFillCenterYRatio = (6.0 + 41.5750) / 64.0
	trayFillRadiusRatio  = 5.9885 / 64.0
)

// trayStatusFillGeometry returns the status fill's center and radius in
// pixels for a square icon of the given side: concentric with the icon
// circle, at the fill radius — the drawn disk covers the circle's fill
// completely and stops short of the contour ring, which stays the glyph's
// own ink.
func trayStatusFillGeometry(side int) (cx, cy, radius float64) {
	s := float64(side)
	return trayFillCenterXRatio * s, trayFillCenterYRatio * s, trayFillRadiusRatio * s
}

// baseTrayIconPNG returns the embedded base asset for a variant.
func baseTrayIconPNG(v trayIconVariant) ([]byte, error) {
	switch v {
	case trayVariantDark:
		return trayDarkIconPNG, nil
	case trayVariantLight:
		return trayLightIconPNG, nil
	case trayVariantTemplate:
		return trayTemplateIconPNG, nil
	default:
		return nil, fmt.Errorf("unknown tray icon variant %d", int(v))
	}
}

// composeTrayIconPNG composes the tray icon for a variant and status and
// returns it as PNG bytes (tray APIs take encoded icon data). Decoding,
// compositing and encoding 64px assets per call is cheap; the composer
// stays stateless and the embedded bytes are never mutated.
func composeTrayIconPNG(v trayIconVariant, status trayDotStatus) ([]byte, error) {
	img, err := composeTrayImage(v, status)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encoding tray icon PNG: %w", err)
	}
	return buf.Bytes(), nil
}

// composeTrayImage decodes the variant's embedded base into a fresh NRGBA
// copy and, unless the status is trayDotNone, paints the status fill over
// the icon's circle.
func composeTrayImage(v trayIconVariant, status trayDotStatus) (*image.NRGBA, error) {
	raw, err := baseTrayIconPNG(v)
	if err != nil {
		return nil, err
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decoding embedded tray icon (variant %d): %w", int(v), err)
	}
	bounds := decoded.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(out, out.Bounds(), decoded, bounds.Min, draw.Src)
	if status != trayDotNone {
		drawTrayStatusFill(out, status)
	}
	return out, nil
}

// drawTrayStatusFill paints the status fill onto dst (assumed square): a
// status-colored disk at trayStatusFillGeometry, composited over the
// glyph's opaque circle disk with an antialiased circular alpha mask — the
// interior replaces the glyph ink exactly, the soft edge blends into the
// contour ring. An unrecognized status draws nothing rather than a
// wrong-colored fill.
func drawTrayStatusFill(dst *image.NRGBA, status trayDotStatus) {
	fillColor, ok := trayDotPalette[status]
	if !ok {
		return
	}
	b := dst.Bounds()
	cx, cy, radius := trayStatusFillGeometry(b.Dx())
	// The mask spans the fill's bounding box, one pixel out on each side to
	// carry the antialiased edge, and shares dst coordinates (mp = r.Min =
	// (0,0)): a mask pixel (x, y) lands on dst (x, y), and DrawMask clips
	// to the mask bounds, so nothing outside the fill's box is touched.
	x0 := int(math.Floor(cx-radius)) - 1
	y0 := int(math.Floor(cy-radius)) - 1
	x1 := int(math.Ceil(cx+radius)) + 1
	y1 := int(math.Ceil(cy+radius)) + 1
	mask := image.NewAlpha(image.Rect(x0, y0, x1+1, y1+1))
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			coverage := radius + 0.5 - math.Hypot(float64(x)-cx, float64(y)-cy)
			switch {
			case coverage >= 1:
				mask.SetAlpha(x, y, color.Alpha{A: 0xFF})
			case coverage > 0:
				mask.SetAlpha(x, y, color.Alpha{A: uint8(math.Round(0xFF * coverage))})
			}
		}
	}
	draw.DrawMask(dst, b, image.NewUniform(fillColor), image.Point{},
		mask, image.Point{}, draw.Over)
}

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
// tray_icon_test.go pins the asset contract (64px square, single-color
// glyph, separated shapes with the original layering, transparent
// bottom-left dot zone) so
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
// from; the dark/light pair serves the Windows and Linux appearance themes.
type trayIconVariant int

const (
	trayVariantDark     trayIconVariant = iota // #1F242A glyph for a light OS theme
	trayVariantLight                           // #B3BBC7 glyph for a dark OS theme
	trayVariantTemplate                        // black glyph, macOS NSImage template
)

// trayDotStatus selects the status dot composed over the glyph's transparent
// bottom-left corner; the color mapping mirrors the live-sessions badge
// cluster (frontend ActiveSessionsBadge): error → red, attention → yellow,
// active → green, paused → gray.
type trayDotStatus int

const (
	trayDotNone    trayDotStatus = iota // no dot — the plain glyph
	trayDotError                        // red — failed session or pending attention
	trayDotWarning                      // yellow — waiting on the user
	trayDotOK                           // green — healthy activity
	trayDotIdle                         // gray — paused or idle
)

// trayDotPalette holds the dot colors: the default light-theme semantic
// tokens (frontend/src/index.css — destructive, warning, success,
// muted-foreground). One fixed set, not the app theme: the tray renders on
// the OS chrome, whose appearance the app cannot follow, and these values
// stay readable over both a light and a dark menu bar.
var trayDotPalette = map[trayDotStatus]color.RGBA{
	trayDotError:   {R: 0xE4, G: 0x56, B: 0x49, A: 0xFF},
	trayDotWarning: {R: 0xC1, G: 0x84, B: 0x01, A: 0xFF},
	trayDotOK:      {R: 0x50, G: 0xA1, B: 0x4F, A: 0xFF},
	trayDotIdle:    {R: 0x69, G: 0x6C, B: 0x77, A: 0xFF},
}

// Status-dot geometry as fractions of the icon side, so a differently sized
// asset would keep the same proportions.
const (
	trayDotDiameterRatio = 0.30 // "bold": the dot spans ~30% of the icon
	trayDotInsetRatio    = 1.0 / 16.0
)

// trayDotGeometry returns the dot's center and radius in pixels for a
// square icon of the given side. The dot sits in the bottom-left corner,
// over the margin the rasterized glyph leaves transparent there.
func trayDotGeometry(side int) (cx, cy, radius int) {
	diameter := int(math.Round(trayDotDiameterRatio * float64(side)))
	radius = diameter / 2
	inset := int(math.Round(trayDotInsetRatio * float64(side)))
	cx = inset + radius
	cy = side - inset - radius
	return cx, cy, radius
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
// copy and, unless the status is trayDotNone, draws the status dot into
// the bottom-left corner.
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
		drawTrayStatusDot(out, status)
	}
	return out, nil
}

// drawTrayStatusDot paints the status dot onto dst (assumed square) with an
// antialiased circular alpha mask composited via draw.DrawMask. An
// unrecognized status draws nothing rather than a wrong-colored dot.
func drawTrayStatusDot(dst *image.NRGBA, status trayDotStatus) {
	dotColor, ok := trayDotPalette[status]
	if !ok {
		return
	}
	cx, cy, radius := trayDotGeometry(dst.Bounds().Dx())
	mask := image.NewAlpha(image.Rect(0, 0, 2*radius+1, 2*radius+1))
	for y := 0; y <= 2*radius; y++ {
		for x := 0; x <= 2*radius; x++ {
			dist := math.Hypot(float64(x-radius), float64(y-radius))
			coverage := float64(radius) + 0.5 - dist
			switch {
			case coverage >= 1:
				mask.SetAlpha(x, y, color.Alpha{A: 0xFF})
			case coverage > 0:
				mask.SetAlpha(x, y, color.Alpha{A: uint8(math.Round(0xFF * coverage))})
			}
		}
	}
	// mask pixel (radius, radius) — the circle center — lands on dst (cx, cy).
	draw.DrawMask(dst, dst.Bounds(), image.NewUniform(dotColor), image.Point{},
		mask, image.Point{X: radius - cx, Y: radius - cy}, draw.Over)
}

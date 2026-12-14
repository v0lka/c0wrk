#!/usr/bin/env bash
# Regenerates the monochrome tray-icon assets in desktop/icon/ from
# build/tray-glyph.svg via rsvg-convert (librsvg; brew install librsvg).
#
# Outputs (committed — rerun only when the glyph source or the geometry
# below changes; desktop/tray_icon_test.go pins the contract):
#   desktop/icon/tray-dark.png     #000000 ink @ opacity 0.85 — light OS theme
#   desktop/icon/tray-light.png    #FFFFFF ink @ opacity 0.92 — dark OS theme
#   desktop/icon/tray-template.png #000000 ink @ opacity 1.00 — macOS NSImage template
#
# The glyph source is a dedicated monochrome SVG (the color app icon
# build/appicon.svg is NOT a tray source) whose composition, moats and
# geometry contract are documented in build/tray-glyph.svg and
# specs/domains/tray.md ("Icons and the status fill"). It carries exactly
# two placeholders this script replaces per variant: the fill color and
# the ink group's opacity. A hex color outside the placeholder, a second
# opacity attribute, or a missing placeholder fails the run, so a glyph
# edit can never silently leak color or the wrong opacity into the
# monochrome assets (the masks' named white/black fills carry no hex).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
SVG_PATH="$ROOT/build/tray-glyph.svg"
OUT_DIR="$ROOT/desktop/icon"

# Canvas geometry: 64px page, glyph rasterized at 52px offset by 6px — the
# glyph fills ~77% of the canvas (macOS menu-bar guidance); the circle disk
# stays solid ink so the runtime status fill composed by
# desktop/tray_icon.go can repaint the app icon's fill zone over it.
readonly SIZE=64
readonly GLYPH=52
readonly OFFSET=6

# The two placeholders of build/tray-glyph.svg; each variant replaces them
# wholesale.
readonly PLACEHOLDER='#1F242A'
readonly OPACITY_PLACEHOLDER='opacity="1"'

command -v rsvg-convert >/dev/null 2>&1 || {
  echo "error: rsvg-convert not found — install librsvg (brew install librsvg)" >&2
  exit 1
}
[[ -f "$SVG_PATH" ]] || { echo "error: $SVG_PATH not found" >&2; exit 1; }

# render_variant <glyph-color> <ink-opacity> <out-path> — swaps the
# placeholders for the variant color and opacity and rasterizes the glyph
# onto the padded square page.
render_variant() {
  local glyph_color="$1" ink_opacity="$2" out_path="$3" svg
  svg="$(cat "$SVG_PATH")"
  # Exactly one opacity attribute, or the placeholder swap below goes
  # wrong (a second opacity attribute would survive the replacement and
  # compose unpredictably).
  local opacity_attrs
  opacity_attrs="$(printf '%s' "$svg" | grep -o 'opacity="' | wc -l | tr -d ' ')"
  [[ "$opacity_attrs" == 1 ]] || {
    echo "error: build/tray-glyph.svg carries $opacity_attrs opacity attributes, want exactly 1 (the ink-group placeholder)" >&2
    exit 1
  }
  # Unquoted replacement on purpose: in ${var//pat/repl} quotes inside the
  # replacement are kept literally (quoted => fill=""#000000""), while the
  # quoted pattern below correctly matches the literal hex string. The
  # opacity replacement inverts the trick: escaped quotes produce the
  # LITERAL quotes the XML attribute needs (repl => opacity="0.85").
  svg="${svg//"$PLACEHOLDER"/$glyph_color}"
  svg="${svg//"$OPACITY_PLACEHOLDER"/opacity=\"$ink_opacity\"}"
  local leftover
  leftover="$(printf '%s' "$svg" | grep -oE '#[0-9A-Fa-f]{3,8}' | sort -u | grep -vxF "$glyph_color" || true)"
  if [[ -n "$leftover" ]]; then
    echo "error: build/tray-glyph.svg carries colors beyond the placeholder $PLACEHOLDER:" >&2
    while IFS= read -r line; do echo "  $line" >&2; done <<<"$leftover"
    echo "  keep the tray glyph monochrome — separation comes from the transparent moats, not color" >&2
    exit 1
  fi
  if printf '%s' "$svg" | grep -q 'opacity="1"'; then
    echo "error: build/tray-glyph.svg ink-group placeholder not found (no opacity=\"1\" left to replace)" >&2
    exit 1
  fi
  printf '%s' "$svg" | rsvg-convert -a \
    --page-width "$SIZE" --page-height "$SIZE" \
    --width "$GLYPH" --height "$GLYPH" \
    --left "$OFFSET" --top "$OFFSET" \
    -o "$out_path"
}

mkdir -p "$OUT_DIR"
render_variant '#000000' '0.85' "$OUT_DIR/tray-dark.png"
render_variant '#FFFFFF' '0.92' "$OUT_DIR/tray-light.png"
render_variant '#000000' '1.0' "$OUT_DIR/tray-template.png"
echo "regenerated tray-dark.png tray-light.png tray-template.png (${SIZE}px, glyph ${GLYPH}px @ ${OFFSET}px) in $OUT_DIR"

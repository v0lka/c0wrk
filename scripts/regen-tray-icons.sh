#!/usr/bin/env bash
# Regenerates the monochrome tray-icon assets in desktop/icon/ from
# build/tray-glyph.svg via rsvg-convert (librsvg; brew install librsvg).
#
# Outputs (committed — rerun only when the glyph source or the geometry
# below changes; desktop/tray_icon_test.go pins the contract):
#   desktop/icon/tray-dark.png     #1F242A glyph — light OS theme
#   desktop/icon/tray-light.png    #B3BBC7 glyph — dark OS theme
#   desktop/icon/tray-template.png #000000 glyph — macOS NSImage template
#
# The glyph source is a dedicated monochrome SVG (the color app icon
# build/appicon.svg is NOT a tray source): the app-icon composition mapped
# 1:1 onto the glyph canvas and layered as the original draws it — the
# triangle BEHIND the square plate, the circle over the plate's corner —
# with a 3-unit transparent moat cut from the under figure along the over
# figure's outline, so the plate's contour reads across the triangle and
# the circle reads against the plate even in a single color. It carries
# exactly one fill color — the placeholder below, replaced per variant. A
# hex color outside the placeholder fails the run, so a glyph edit can
# never silently leak color into the monochrome tray assets (the mask's
# named white/black fills carry no hex).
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

# The single placeholder fill of build/tray-glyph.svg; each variant
# replaces it wholesale.
readonly PLACEHOLDER='#1F242A'

command -v rsvg-convert >/dev/null 2>&1 || {
  echo "error: rsvg-convert not found — install librsvg (brew install librsvg)" >&2
  exit 1
}
[[ -f "$SVG_PATH" ]] || { echo "error: $SVG_PATH not found" >&2; exit 1; }

# render_variant <glyph-color> <out-path> — swaps the placeholder for the
# variant color and rasterizes the glyph onto the padded square page.
render_variant() {
  local glyph_color="$1" out_path="$2" svg
  svg="$(cat "$SVG_PATH")"
  # Unquoted replacement on purpose: in ${var//pat/repl} quotes inside the
  # replacement are kept literally (quoted => fill=""#000000""), while the
  # quoted pattern below correctly matches the literal hex string.
  svg="${svg//"$PLACEHOLDER"/$glyph_color}"
  local leftover
  leftover="$(printf '%s' "$svg" | grep -oE '#[0-9A-Fa-f]{3,8}' | sort -u | grep -vxF "$glyph_color" || true)"
  if [[ -n "$leftover" ]]; then
    echo "error: build/tray-glyph.svg carries colors beyond the placeholder $PLACEHOLDER:" >&2
    while IFS= read -r line; do echo "  $line" >&2; done <<<"$leftover"
    echo "  keep the tray glyph monochrome — separation comes from the transparent moats, not color" >&2
    exit 1
  fi
  printf '%s' "$svg" | rsvg-convert -a \
    --page-width "$SIZE" --page-height "$SIZE" \
    --width "$GLYPH" --height "$GLYPH" \
    --left "$OFFSET" --top "$OFFSET" \
    -o "$out_path"
}

mkdir -p "$OUT_DIR"
render_variant '#1F242A' "$OUT_DIR/tray-dark.png"
render_variant '#B3BBC7' "$OUT_DIR/tray-light.png"
render_variant '#000000' "$OUT_DIR/tray-template.png"
echo "regenerated tray-dark.png tray-light.png tray-template.png (${SIZE}px, glyph ${GLYPH}px @ ${OFFSET}px) in $OUT_DIR"

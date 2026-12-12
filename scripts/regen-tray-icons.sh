#!/usr/bin/env bash
# Regenerates the monochrome tray-icon assets in desktop/icon/ from
# build/appicon.svg via rsvg-convert (librsvg; brew install librsvg).
#
# Outputs (committed — rerun only when the appicon, the palette or the
# geometry below changes; desktop/tray_icon_test.go pins the contract):
#   desktop/icon/tray-dark.png     #1F242A glyph — light OS theme
#   desktop/icon/tray-light.png    #B3BBC7 glyph — dark OS theme
#   desktop/icon/tray-template.png #000000 glyph — macOS NSImage template
#
# Every fill/stroke color of the SVG is replaced with the variant color, so
# the glyph keeps its geometry and drops the palette. A hex color outside
# the known palette fails the run — an appicon refresh cannot silently leak
# color into the monochrome tray assets.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
SVG_PATH="$ROOT/build/appicon.svg"
OUT_DIR="$ROOT/desktop/icon"

# Canvas geometry: 64px page, glyph rasterized at 52px offset by 6px — the
# glyph fills ~77% of the canvas (macOS menu-bar guidance) and leaves the
# bottom-left corner transparent for the runtime status dot composed by
# desktop/tray_icon.go.
readonly SIZE=64
readonly GLYPH=52
readonly OFFSET=6

# Full fill/stroke palette of build/appicon.svg; each entry is replaced.
readonly APPICON_COLORS=('#1F242A' '#59BBF4' '#B3BBC7' '#98CB7F')

command -v rsvg-convert >/dev/null 2>&1 || {
  echo "error: rsvg-convert not found — install librsvg (brew install librsvg)" >&2
  exit 1
}
[[ -f "$SVG_PATH" ]] || { echo "error: $SVG_PATH not found" >&2; exit 1; }

# render_variant <glyph-color> <out-path> — recolors the SVG to a single
# color and rasterizes it onto the padded square page.
render_variant() {
  local glyph_color="$1" out_path="$2" svg
  svg="$(cat "$SVG_PATH")"
  local c
  for c in "${APPICON_COLORS[@]}"; do
    # Unquoted replacement on purpose: in ${var//pat/repl} quotes inside the
    # replacement are kept literally (quoted => fill=""#000000""), while the
    # quoted pattern below correctly matches the literal hex string.
    svg="${svg//"$c"/$glyph_color}"
  done
  local leftover
  leftover="$(printf '%s' "$svg" | grep -oE '#[0-9A-Fa-f]{3,8}' | sort -u | grep -vxF "$glyph_color" || true)"
  if [[ -n "$leftover" ]]; then
    echo "error: build/appicon.svg carries colors outside APPICON_COLORS:" >&2
    while IFS= read -r line; do echo "  $line" >&2; done <<<"$leftover"
    echo "  add them to APPICON_COLORS so the tray glyph stays monochrome" >&2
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

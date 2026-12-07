#!/usr/bin/env python3
# Usage: pip install uharfbuzz fonttools && python3 tools/make_brand.py assets/brand
"""Generate Crosswind brand SVGs (mark, glyph, wordmark lockups) with outlined text."""
import sys, os
import uharfbuzz as hb
from fontTools.ttLib import TTFont
from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.pens.transformPen import TransformPen

OUT = sys.argv[1]
FONT = "/usr/share/fonts/opentype/inter/InterDisplay-SemiBold.otf"
os.makedirs(OUT, exist_ok=True)

BLUE, CYAN = "#2f6fed", "#16b8c9"
INK_LIGHT, INK_DARK = "#0f1b2d", "#f2f6fb"

GLYPH = '''<g fill="none" stroke="{c}" stroke-width="4.2" stroke-linecap="round">
    <path d="M10 24 H29 C35 24 35 15.5 29.5 16"/>
    <path d="M10 32 H37"/>
    <path d="M16 40 H27 C33 40 33 48.5 27.5 48"/>
    <path d="M44.5 25 A9 9 0 0 1 44.5 39"/>
    <path d="M50.5 19.5 A16 16 0 0 1 50.5 44.5" opacity="{o}"/>
  </g>'''

def grad(gid):
    return (f'<linearGradient id="{gid}" x1="0" y1="0" x2="64" y2="64" gradientUnits="userSpaceOnUse">'
            f'<stop offset="0" stop-color="{BLUE}"/><stop offset="1" stop-color="{CYAN}"/></linearGradient>')

def tile(gid="cw-bg"):
    return f'<rect width="64" height="64" rx="15" fill="url(#{gid})"/>\n  ' + GLYPH.format(c="#fff", o=".7")

def write(name, s):
    with open(os.path.join(OUT, name), "w") as f:
        f.write(s)

# 1. App mark (tile)
write("crosswind-mark.svg", f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" role="img" aria-label="Crosswind">
  <defs>{grad("cw-bg")}</defs>
  {tile()}
</svg>
''')
# 2. Monochrome glyph (no tile), uses currentColor
write("crosswind-glyph.svg", f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="4 10 52 44" role="img" aria-label="Crosswind">
  {GLYPH.format(c="currentColor", o=".6")}
</svg>
''')

# 3. Wordmark outlines via HarfBuzz shaping
def wordmark_path(text, size):
    blob = hb.Blob.from_file_path(FONT)
    face = hb.Face(blob); font = hb.Font(face)
    upem = face.upem
    buf = hb.Buffer(); buf.add_str(text); buf.guess_segment_properties()
    hb.shape(font, buf, {"kern": True, "liga": True})
    tt = TTFont(FONT); gs = tt.getGlyphSet(); order = tt.getGlyphOrder()
    scale = size / upem
    pen = SVGPathPen(gs)
    x = 0
    # slight negative tracking for display
    track = -0.012 * upem
    for info, pos in zip(buf.glyph_infos, buf.glyph_positions):
        gname = order[info.codepoint]
        tp = TransformPen(pen, (scale, 0, 0, -scale, (x + pos.x_offset) * scale, 0))
        gs[gname].draw(tp)
        x += pos.x_advance + track
    capH = tt["OS/2"].sCapHeight * scale
    return pen.getCommands(), (x - track) * scale, capH

def lockup(ink, name):
    size = 44
    d, width, capH = wordmark_path("Crosswind", size)
    mark = 64; gap = 18
    W = mark + gap + width; H = mark
    # baseline so cap height is vertically centred on the mark
    base = H / 2 + capH / 2
    gid = "cw-bg-" + name
    svg = f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W:.1f} {H}" role="img" aria-label="Crosswind">
  <defs>{grad(gid)}</defs>
  {tile(gid)}
  <path transform="translate({mark + gap} {base:.2f})" fill="{ink}" d="{d}"/>
</svg>
'''
    write(f"crosswind-lockup-{name}.svg", svg)
    return W

lockup(INK_LIGHT, "light")
lockup(INK_DARK, "dark")
d, w, capH = wordmark_path("Crosswind", 44)
write("crosswind-wordmark.svg", f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 {-capH-12:.1f} {w:.1f} {capH+24:.1f}" role="img" aria-label="Crosswind">
  <path fill="currentColor" d="{d}"/>
</svg>
''')
print("ok", w)

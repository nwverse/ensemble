#!/usr/bin/env python3
"""Draw the services' avatar tiles: internal/names/tiles/<file>.png from internal/names/tiles/tiles.json.

Most tiles are a plain square of the service's color with its one or two letters in white, centred. A tile with a
"mark" field draws its bundled official vector mark in white on the tile's color instead:
  - grokbot: official round grokbot.svg (viewBox="0 0 24 24") from lobehub/lobe-icons
    (https://github.com/lobehub/lobe-icons/blob/master/packages/static-svg/icons/grokbot.svg,
    MIT License, Copyright (c) 2023 LobeHub).

The table in internal/names/names.go is the source; refresh tiles.json from it first, then draw:

  UPDATE_TILES=1 go test ./internal/names -run TestTilesFollowTheTable
  python3 -I scripts/avatar-tiles.py [font]
  python3 -I scripts/avatar-tiles.py --only grok_bot

font is a bold font with Latin and Chinese letters (default: Noto Sans CJK SC Bold, index 2 of NotoSansCJK-Bold.ttc).
Letter tiles need Pillow; mark tiles use an exact pure-Python 8x8 supersampled even-odd rasterizer with no external
dependencies. TestTilesFollowTheTable checks every tile is there, the right size and the right color.
"""
import argparse
import json
import math
import os
import re
import struct
import zlib

SIZE = 128  # pixels a side: a 40 px header avatar at 3x
SCALE = 4  # letter tiles drawn this much larger, then reduced, for smooth edges
MARK_SUPERSAMPLE = 8  # 8x8 = 64 samples/px for crisp anti-aliased vector curves
BEZIER_STEPS = 64  # subdivisions per cubic Bezier segment (<0.001 px error at 1024 px)
FONT = "/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc"
FONT_INDEX = 2  # Simplified Chinese in Noto's collection

# Bundled vector marks: name -> (viewBox side, SVG path `d` rendered with fill-rule="evenodd").
#
# grokbot: verbatim path from lobehub/lobe-icons packages/static-svg/icons/grokbot.svg
# (MIT License, Copyright (c) 2023 LobeHub). Centered at (12, 12) with outer radius ~10.335 in 24x24,
# leaving a uniform ~7% margin so circular and rounded-square avatars never clip the silhouette.
MARKS = {
    "grokbot": (
        24.0,
        "M 21.675 8.364 C 22.181 9.711 22.401 11.160 22.318 12.596 C 22.240 13.947 21.893 15.281 21.305 16.500 "
        "C 19.286 20.674 14.707 23.000 10.145 22.167 C 9.064 21.970 8.015 21.599 7.049 21.073 "
        "C 6.010 20.506 5.070 19.758 4.283 18.874 C 3.438 17.927 2.772 16.824 2.325 15.636 "
        "C 1.819 14.289 1.599 12.840 1.682 11.404 C 1.760 10.053 2.107 8.719 2.695 7.500 "
        "C 4.714 3.326 9.293 1.000 13.855 1.833 C 14.936 2.030 15.985 2.401 16.951 2.927 "
        "C 17.990 3.494 18.930 4.242 19.717 5.126 C 20.562 6.073 21.228 7.177 21.675 8.364 Z "
        "M 12.012 6.137 L 12.309 6.139 L 12.599 6.198 L 12.871 6.314 L 13.114 6.485 L 13.310 6.706 "
        "L 13.490 6.943 L 13.665 7.183 L 13.838 7.423 L 14.010 7.666 L 14.178 7.911 L 14.344 8.157 "
        "L 14.509 8.405 L 14.670 8.653 L 14.830 8.903 L 14.986 9.155 L 15.124 9.418 L 15.206 9.703 "
        "L 15.222 9.998 L 15.171 10.290 L 15.052 10.562 L 14.872 10.797 L 14.641 10.982 L 14.374 11.108 "
        "L 14.083 11.168 L 13.787 11.160 L 13.500 11.086 L 13.235 10.954 L 13.003 10.767 L 12.817 10.537 "
        "L 12.659 10.287 L 12.497 10.037 L 12.334 9.790 L 12.170 9.542 L 12.003 9.296 L 11.837 9.051 "
        "L 11.667 8.807 L 11.495 8.565 L 11.322 8.323 L 11.148 8.084 L 10.978 7.839 L 10.869 7.565 "
        "L 10.839 7.271 L 10.890 6.979 L 11.016 6.712 L 11.209 6.486 L 11.449 6.312 L 11.721 6.195 Z "
        "M 16.385 4.055 L 16.653 4.082 L 16.911 4.159 L 17.157 4.272 L 17.386 4.412 L 17.600 4.576 "
        "L 17.793 4.764 L 17.972 4.967 L 18.144 5.175 L 18.313 5.386 L 18.475 5.601 L 18.633 5.818 "
        "L 18.787 6.041 L 18.934 6.267 L 19.077 6.495 L 19.214 6.728 L 19.347 6.963 L 19.474 7.200 "
        "L 19.594 7.441 L 19.685 7.696 L 19.736 7.960 L 19.734 8.229 L 19.659 8.486 L 19.488 8.692 "
        "L 19.239 8.788 L 18.971 8.769 L 18.720 8.673 L 18.494 8.528 L 18.293 8.347 L 18.119 8.141 "
        "L 17.972 7.915 L 17.846 7.677 L 17.716 7.442 L 17.582 7.206 L 17.442 6.976 L 17.298 6.748 "
        "L 17.150 6.523 L 16.997 6.300 L 16.838 6.083 L 16.676 5.868 L 16.508 5.655 L 16.336 5.449 "
        "L 16.158 5.245 L 16.001 5.026 L 15.884 4.783 L 15.837 4.519 L 15.911 4.264 L 16.121 4.101 Z"
    ),
}


def color(hexstr):
    return tuple(int(hexstr[i:i + 2], 16) for i in (1, 3, 5))


def parse_svg_subpaths(path_d):
    subpaths = []
    for raw in path_d.split("Z"):
        raw = raw.strip()
        if not raw:
            continue
        tokens = re.findall(r"[A-Za-z]|-?\d+(?:\.\d+)?", raw)
        pts = []
        i = 0
        cmd = None
        cur = (0.0, 0.0)
        while i < len(tokens):
            if tokens[i].isalpha():
                cmd = tokens[i]
                i += 1
            if cmd == "M":
                cur = (float(tokens[i]), float(tokens[i + 1]))
                pts.append(cur)
                i += 2
                cmd = "L"
            elif cmd == "L":
                cur = (float(tokens[i]), float(tokens[i + 1]))
                pts.append(cur)
                i += 2
            elif cmd == "C":
                x1, y1 = float(tokens[i]), float(tokens[i + 1])
                x2, y2 = float(tokens[i + 2]), float(tokens[i + 3])
                x3, y3 = float(tokens[i + 4]), float(tokens[i + 5])
                x0, y0 = cur
                for k in range(1, BEZIER_STEPS + 1):
                    t = k / BEZIER_STEPS
                    mt = 1.0 - t
                    x = mt**3 * x0 + 3 * mt**2 * t * x1 + 3 * mt * t**2 * x2 + t**3 * x3
                    y = mt**3 * y0 + 3 * mt**2 * t * y1 + 3 * mt * t**2 * y2 + t**3 * y3
                    pts.append((x, y))
                cur = (x3, y3)
                i += 6
            else:
                raise ValueError(f"unsupported SVG path command: {cmd!r}")
        if len(pts) >= 3:
            subpaths.append(pts)
    return subpaths


def write_png_rgb(path, size, rows):
    def chunk(ctype, data):
        crc = zlib.crc32(ctype + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + ctype + data + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", size, size, 8, 2, 0, 0, 0)
    raw = b"".join(b"\x00" + row for row in rows)
    idat = zlib.compress(raw, 9)
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", idat) + chunk(b"IEND", b""))


def write_mark_tile(spec, out):
    mark = spec["mark"]
    if mark not in MARKS:
        raise KeyError(f"unknown mark {mark!r}")
    viewbox, path_d = MARKS[mark]
    bg = color(spec["color"])
    fg = (255, 255, 255)
    ss = MARK_SUPERSAMPLE
    scale = (SIZE * ss) / viewbox

    edges = []
    for sp in parse_svg_subpaths(path_d):
        n = len(sp)
        for i in range(n):
            x0, y0 = sp[i][0] * scale, sp[i][1] * scale
            x1, y1 = sp[(i + 1) % n][0] * scale, sp[(i + 1) % n][1] * scale
            if y0 == y1:
                continue
            if y0 > y1:
                x0, y0, x1, y1 = x1, y1, x0, y0
            edges.append((y0, y1, x0, (x1 - x0) / (y1 - y0)))

    w_ss = SIZE * ss
    inv = 1.0 / (ss * ss)
    rows = []
    for py in range(SIZE):
        cov = [0] * SIZE
        for sy in range(ss):
            y = py * ss + sy + 0.5
            xs = [x0 + (y - y0) * slope for y0, y1, x0, slope in edges if y0 <= y < y1]
            xs.sort()
            for k in range(0, len(xs) - 1, 2):
                start = max(0, int(math.floor(xs[k] + 0.5)))
                end = min(w_ss, int(math.floor(xs[k + 1] + 0.5)))
                for sx in range(start, end):
                    cov[sx // ss] += 1
        row = bytearray(SIZE * 3)
        for px in range(SIZE):
            alpha = cov[px] * inv
            o = px * 3
            if alpha <= 0.0:
                row[o], row[o + 1], row[o + 2] = bg
            elif alpha >= 1.0:
                row[o], row[o + 1], row[o + 2] = fg
            else:
                row[o] = round(bg[0] + (fg[0] - bg[0]) * alpha)
                row[o + 1] = round(bg[1] + (fg[1] - bg[1]) * alpha)
                row[o + 2] = round(bg[2] + (fg[2] - bg[2]) * alpha)
        rows.append(bytes(row))
    write_png_rgb(out, SIZE, rows)


def write_letter_tile(spec, font_path, index, out):
    from PIL import Image, ImageDraw, ImageFont

    big = SIZE * SCALE
    img = Image.new("RGB", (big, big), color(spec["color"]))
    letters = spec["letters"]
    wide = any(ord(ch) > 0x2E80 for ch in letters)
    # a Chinese character fills more of the square than two Latin letters
    size = int(big * (0.50 if wide else 0.44))
    font = ImageFont.truetype(font_path, size, index=index)
    draw = ImageDraw.Draw(img)
    left, top, right, bottom = draw.textbbox((0, 0), letters, font=font)
    x = (big - (right - left)) / 2 - left
    y = (big - (bottom - top)) / 2 - top
    draw.text((x, y), letters, font=font, fill=(255, 255, 255))
    img.resize((SIZE, SIZE), Image.LANCZOS).save(out, optimize=True)


def main():
    parser = argparse.ArgumentParser(description="Draw service avatar tiles from tiles.json.")
    parser.add_argument("font", nargs="?", default=FONT, help="path to bold TTF/TTC font for letter tiles")
    parser.add_argument("--only", action="append", default=[], help="regenerate only the named tile file(s)")
    args = parser.parse_args()

    root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "internal", "names", "tiles")
    index = FONT_INDEX if args.font.endswith(".ttc") else 0
    with open(os.path.join(root, "tiles.json"), encoding="utf-8") as f:
        specs = json.load(f)
    wanted = set(args.only)
    known = {s["file"] for s in specs}
    if unknown := sorted(wanted - known):
        parser.error(f"unknown tile(s): {', '.join(unknown)}")
    for spec in specs:
        if wanted and spec["file"] not in wanted:
            continue
        out = os.path.join(root, spec["file"] + ".png")
        if spec.get("mark"):
            write_mark_tile(spec, out)
        else:
            write_letter_tile(spec, args.font, index, out)
        print(out)


if __name__ == "__main__":
    main()

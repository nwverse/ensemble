#!/usr/bin/env python3
"""Draw the services' avatar tiles: internal/names/tiles/<file>.png from internal/names/tiles/tiles.json.

Most tiles are a plain square of the service's color with its one or two letters in white, centred. A tile with a
"mark" field draws its bundled official vector mark in white on the tile's color instead:
  - grokbot: official round grokbot.svg (viewBox="0 0 24 24") from lobehub/lobe-icons
    (https://github.com/lobehub/lobe-icons/blob/master/packages/static-svg/icons/grokbot.svg,
    MIT License, Copyright (c) 2023 LobeHub).
  - chatgpt / chatgpt_work / chatgpt_chat: official ChatGPT blossom favicon.svg (viewBox="0 0 180 180")
    from chatgpt.com, with optional circular-safe corner badges for Work (amber briefcase) and Chat (blue bubble).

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

# Official ChatGPT blossom favicon path from chatgpt.com (viewBox="0 0 180 180").
CHATGPT_PATH = (
    "M101.228 164.247C96.2776 164.247 91.5751 163.307 87.1201 161.426C82.6651 159.545 78.7051 156.921 75.2401 153.555"
    "C71.4781 154.842 67.5676 155.486 63.5086 155.486C56.8756 155.486 50.7376 153.852 45.0946 150.585"
    "C39.4516 147.318 34.8976 142.863 31.4326 137.22C28.0666 131.577 26.3836 125.291 26.3836 118.361"
    "C26.3836 115.49 26.7796 112.371 27.5716 109.005C23.6116 105.342 20.5426 101.135 18.3646 96.3828"
    "C16.1866 91.5318 15.0976 86.4828 15.0976 81.2358C15.0976 75.8898 16.2361 70.7418 18.5131 65.7918"
    "C20.7901 60.8418 23.9581 56.5848 28.0171 53.0208C32.1751 49.3578 36.9766 46.8333 42.4216 45.4473"
    "C43.5106 39.8043 45.7876 34.7553 49.2526 30.3003C52.8166 25.7463 57.1726 22.1823 62.3206 19.6083"
    "C67.4686 17.0343 72.9631 15.7473 78.8041 15.7473C83.7541 15.7473 88.4566 16.6878 92.9116 18.5688"
    "C97.3666 20.4498 101.327 23.0733 104.792 26.4393C108.554 25.1523 112.464 24.5088 116.523 24.5088"
    "C123.156 24.5088 129.294 26.1423 134.937 29.4093C140.58 32.6763 145.085 37.1313 148.451 42.7743"
    "C151.916 48.4173 153.648 54.7038 153.648 61.6338C153.648 64.5048 153.252 67.6233 152.46 70.9893"
    "C156.42 74.6523 159.489 78.9093 161.667 83.7603C163.845 88.5123 164.934 93.5118 164.934 98.7588"
    "C164.934 104.105 163.796 109.253 161.519 114.203C159.242 119.153 156.024 123.459 151.866 127.122"
    "C147.807 130.686 143.055 133.161 137.61 134.547C136.521 140.19 134.195 145.239 130.631 149.694"
    "C127.166 154.248 122.859 157.812 117.711 160.386C112.563 162.96 107.069 164.247 101.228 164.247Z"
    "M64.5481 145.685C69.4981 145.685 73.8046 144.645 77.4676 142.566L105.386 126.528"
    "C106.376 125.835 106.871 124.895 106.871 123.707V110.936L70.9336 131.577"
    "C68.7556 132.864 66.5776 132.864 64.3996 131.577L36.3331 115.391"
    "C36.3331 115.688 36.2836 116.034 36.1846 116.43C36.1846 116.826 36.1846 117.42 36.1846 118.212"
    "C36.1846 123.261 37.3726 127.914 39.7486 132.171C42.2236 136.329 45.6391 139.596 49.9951 141.972"
    "C54.3511 144.447 59.2021 145.685 64.5481 145.685Z"
    "M66.0331 121.479C66.6271 121.776 67.1716 121.925 67.6666 121.925C68.1616 121.925 68.6566 121.776 69.1516 121.479"
    "L80.2891 115.094L44.5006 94.3038C42.3226 93.0168 41.2336 91.0863 41.2336 88.5123V56.2878"
    "C36.2836 58.4658 32.3236 61.8318 29.3536 66.3858C26.3836 70.8408 24.8986 75.7908 24.8986 81.2358"
    "C24.8986 86.0868 26.1361 90.7398 28.6111 95.1948C31.0861 99.6498 34.3036 103.016 38.2636 105.293L66.0331 121.479Z"
    "M101.228 154.446C106.475 154.446 111.227 153.258 115.484 150.882C119.741 148.506 123.107 145.239 125.582 141.081"
    "C128.057 136.923 129.294 132.27 129.294 127.122V95.0463C129.294 93.8583 128.799 92.9673 127.809 92.3733"
    "L116.523 85.8393V127.271C116.523 129.845 115.434 131.775 113.256 133.062L85.1896 149.249"
    "C90.0406 152.714 95.3866 154.446 101.228 154.446Z"
    "M106.871 100.095V79.8993L90.09 70.3953L73.1611 79.8993V100.095L90.09 109.599L106.871 100.095Z"
    "M63.5086 52.7238C63.5086 50.1498 64.5976 48.2193 66.7756 46.9323L94.8421 30.7458"
    "C89.9911 27.2808 84.6451 25.5483 78.8041 25.5483C73.5571 25.5483 68.8051 26.7363 64.5481 29.1123"
    "C60.2911 31.4883 56.9251 34.7553 54.4501 38.9133C52.0741 43.0713 50.8861 47.7243 50.8861 52.8723V84.7998"
    "C50.8861 85.9878 51.3811 86.9283 52.3711 87.6213L63.5086 94.1553V52.7238Z"
    "M138.947 123.707C143.897 121.529 147.807 118.163 150.678 113.609C153.648 109.055 155.133 104.105 155.133 98.7588"
    "C155.133 93.9078 153.896 89.2548 151.421 84.7998C148.946 80.3448 145.728 76.9788 141.768 74.7018L113.999 58.6638"
    "C113.405 58.2678 112.86 58.1193 112.365 58.2183C111.87 58.2183 111.375 58.3668 110.88 58.6638L99.7426 64.9008"
    "L135.68 85.8393C136.769 86.4333 137.561 87.2253 138.056 88.2153C138.65 89.1063 138.947 90.1953 138.947 91.4823"
    "V123.707Z"
    "M109.098 48.2688C111.276 46.8828 113.454 46.8828 115.632 48.2688L143.847 64.7523"
    "C143.847 64.0593 143.847 63.1683 143.847 62.0793C143.847 57.3273 142.659 52.8228 140.283 48.5658"
    "C138.006 44.2098 134.69 40.7448 130.334 38.1708C126.077 35.5968 121.127 34.3098 115.484 34.3098"
    "C110.534 34.3098 106.227 35.3493 102.564 37.4283L74.6461 53.4663C73.6561 54.1593 73.1611 55.0998 73.1611 56.2878"
    "V69.0588L109.098 48.2688Z"
)

# Simple 24x24 glyphs for ChatGPT mode corner badges (positioned inside the 128px circular safe zone).
WORK_BADGE_PATH = (
    "M4 9 C4 7.9 4.9 7 6 7 L8 7 L8 6 C8 4.9 8.9 4 10 4 L14 4 C15.1 4 16 4.9 16 6 L16 7 L18 7 "
    "C19.1 7 20 7.9 20 9 L20 18 C20 19.1 19.1 20 18 20 L6 20 C4.9 20 4 19.1 4 18 Z "
    "M10 6 L10 7 L14 7 L14 6 Z"
)
CHAT_BADGE_PATH = (
    "M5 5 C3.9 5 3 5.9 3 7 L3 15 C3 16.1 3.9 17 5 17 L7 17 L7 20.5 L11.5 17 L19 17 "
    "C20.1 17 21 16.1 21 15 L21 7 C21 5.9 20.1 5 19 5 Z"
)

# Bundled vector marks: name -> dict with viewbox, path, optional scale (default 1.0), and optional corner badge.
#
# grokbot: verbatim path from lobehub/lobe-icons packages/static-svg/icons/grokbot.svg
# (MIT License, Copyright (c) 2023 LobeHub). Centered at (12, 12) with outer radius ~10.335 in 24x24,
# leaving a uniform ~7% margin so circular and rounded-square avatars never clip the silhouette.
MARKS = {
    "grokbot": {
        "viewbox": 24.0,
        "path": (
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
    },
    "chatgpt": {
        "viewbox": 180.0,
        "path": CHATGPT_PATH,
        "scale": 0.90,
    },
    "chatgpt_work": {
        "viewbox": 180.0,
        "path": CHATGPT_PATH,
        "scale": 0.90,
        "badge": {
            "color": "#D97706",
            "path": WORK_BADGE_PATH,
            "viewbox": 24.0,
            "cx": 93.0,
            "cy": 93.0,
            "r_outer": 23.0,
            "r_inner": 19.0,
            "glyph_size": 24.0,
        },
    },
    "chatgpt_chat": {
        "viewbox": 180.0,
        "path": CHATGPT_PATH,
        "scale": 0.90,
        "badge": {
            "color": "#2563EB",
            "path": CHAT_BADGE_PATH,
            "viewbox": 24.0,
            "cx": 93.0,
            "cy": 93.0,
            "r_outer": 23.0,
            "r_inner": 19.0,
            "glyph_size": 24.0,
        },
    },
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
            elif cmd == "H":
                cur = (float(tokens[i]), cur[1])
                pts.append(cur)
                i += 1
            elif cmd == "V":
                cur = (cur[0], float(tokens[i]))
                pts.append(cur)
                i += 1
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


def rasterize_alpha(path_d, viewbox, size, ss, scale_mul=1.0, ox=0.0, oy=0.0):
    scale = (size * ss * scale_mul) / viewbox
    ox_ss = ox * ss
    oy_ss = oy * ss
    edges = []
    for sp in parse_svg_subpaths(path_d):
        n = len(sp)
        for i in range(n):
            x0, y0 = sp[i][0] * scale + ox_ss, sp[i][1] * scale + oy_ss
            x1, y1 = sp[(i + 1) % n][0] * scale + ox_ss, sp[(i + 1) % n][1] * scale + oy_ss
            if y0 == y1:
                continue
            if y0 > y1:
                x0, y0, x1, y1 = x1, y1, x0, y0
            edges.append((y0, y1, x0, (x1 - x0) / (y1 - y0)))

    w_ss = size * ss
    inv = 1.0 / (ss * ss)
    grid = []
    for py in range(size):
        cov = [0] * size
        for sy in range(ss):
            y = py * ss + sy + 0.5
            xs = [x0 + (y - y0) * slope for y0, y1, x0, slope in edges if y0 <= y < y1]
            xs.sort()
            for k in range(0, len(xs) - 1, 2):
                start = max(0, int(math.floor(xs[k] + 0.5)))
                end = min(w_ss, int(math.floor(xs[k + 1] + 0.5)))
                for sx in range(start, end):
                    cov[sx // ss] += 1
        grid.append([c * inv for c in cov])
    return grid


def blend_rgb(bg, fg, alpha):
    if alpha <= 0.0:
        return bg
    if alpha >= 1.0:
        return fg
    return (
        round(bg[0] + (fg[0] - bg[0]) * alpha),
        round(bg[1] + (fg[1] - bg[1]) * alpha),
        round(bg[2] + (fg[2] - bg[2]) * alpha),
    )


def write_mark_tile(spec, out):
    mark = spec["mark"]
    if mark not in MARKS:
        raise KeyError(f"unknown mark {mark!r}")
    cfg = MARKS[mark]
    viewbox = cfg["viewbox"]
    path_d = cfg["path"]
    scale_mul = cfg.get("scale", 1.0)
    offset = SIZE * (1.0 - scale_mul) / 2.0
    bg = color(spec["color"])
    fg = (255, 255, 255)
    ss = MARK_SUPERSAMPLE

    pixels = [[bg for _ in range(SIZE)] for _ in range(SIZE)]
    main_alpha = rasterize_alpha(path_d, viewbox, SIZE, ss, scale_mul=scale_mul, ox=offset, oy=offset)
    for py in range(SIZE):
        for px in range(SIZE):
            a = main_alpha[py][px]
            if a > 0.0:
                pixels[py][px] = blend_rgb(pixels[py][px], fg, a)

    badge = cfg.get("badge")
    if badge:
        bc = color(badge["color"])
        cx, cy = badge["cx"], badge["cy"]
        r_outer, r_inner = badge["r_outer"], badge["r_inner"]
        for py in range(SIZE):
            for px in range(SIZE):
                d = math.hypot(px + 0.5 - cx, py + 0.5 - cy)
                if d < r_outer + 0.5:
                    a_out = min(1.0, max(0.0, r_outer + 0.5 - d))
                    pixels[py][px] = blend_rgb(pixels[py][px], bg, a_out)
                if d < r_inner + 0.5:
                    a_in = min(1.0, max(0.0, r_inner + 0.5 - d))
                    pixels[py][px] = blend_rgb(pixels[py][px], bc, a_in)
        gsize = badge["glyph_size"]
        glyph_alpha = rasterize_alpha(
            badge["path"],
            badge["viewbox"],
            SIZE,
            ss,
            scale_mul=gsize / SIZE,
            ox=cx - gsize / 2.0,
            oy=cy - gsize / 2.0,
        )
        for py in range(SIZE):
            for px in range(SIZE):
                a = glyph_alpha[py][px]
                if a > 0.0:
                    pixels[py][px] = blend_rgb(pixels[py][px], fg, a)

    rows = []
    for py in range(SIZE):
        row = bytearray(SIZE * 3)
        for px in range(SIZE):
            o = px * 3
            row[o], row[o + 1], row[o + 2] = pixels[py][px]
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

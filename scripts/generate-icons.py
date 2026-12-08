#!/usr/bin/env python3
"""Generate crisp antialiased LaughingGhost Skip PNG icons (16, 48, 128)."""

from pathlib import Path
from PIL import Image, ImageDraw

OUT_DIR = Path(__file__).resolve().parent.parent / "extension" / "icons"
OUT_DIR.mkdir(parents=True, exist_ok=True)

BG = (11, 17, 29, 255)
CYAN = (34, 211, 238, 255)


def sample_cubic(p0, p1, p2, p3, steps=24):
    pts = []
    for i in range(steps + 1):
        t = i / steps
        mt = 1 - t
        x = mt**3 * p0[0] + 3 * mt**2 * t * p1[0] + 3 * mt * t**2 * p2[0] + t**3 * p3[0]
        y = mt**3 * p0[1] + 3 * mt**2 * t * p1[1] + 3 * mt * t**2 * p2[1] + t**3 * p3[1]
        pts.append((x, y))
    return pts


def render_icon(size: int) -> Image.Image:
    scale = 4
    s = size * scale
    k = s / 340.0
    img = Image.new("RGBA", (s, s), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)

    # Rounded dark obsidian badge
    pad = int(s * 0.03)
    radius = int(s * 0.22)
    d.rounded_rectangle([pad, pad, s - pad, s - pad], radius=radius, fill=BG)

    # Outer ring
    r_outer = 140 * k
    cx, cy = 170 * k, 170 * k
    d.ellipse(
        [cx - r_outer, cy - r_outer, cx + r_outer, cy + r_outer],
        outline=CYAN,
        width=max(2, int(10 * k)),
    )

    # Knockout gap behind visor on right side of ring
    # Build smooth cubic-bezier crown+visor polygon (matching our SVG emblem)
    segs = [
        ((84, 153), (81, 122), (96, 95), (124, 82)),
        ((124, 82), (119, 93), (123, 98), (133, 93)),
        ((133, 93), (146, 74), (172, 62), (202, 68)),
        ((202, 68), (186, 78), (186, 88), (198, 88)),
        ((198, 88), (215, 86), (232, 91), (248, 102)),
        ((248, 102), (236, 107), (236, 115), (248, 118)),
        ((248, 118), (274, 121), (300, 124), (322, 135)),
        ((322, 135), (300, 145), (274, 149), (254, 151)),
        ((254, 151), (214, 140), (126, 140), (84, 153)),
    ]
    crown_pts = []
    for p0, p1, p2, p3 in segs:
        crown_pts.extend((x * k, y * k) for x, y in sample_cubic(p0, p1, p2, p3, steps=20))

    # Draw BG knockout outline around visor so ring cleanly breaks behind it
    d.polygon(crown_pts, fill=BG, outline=BG)
    d.line(crown_pts + [crown_pts[0]], fill=BG, width=max(4, int(14 * k)), joint="curve")

    # Lower smiling face outline
    r_face = 84 * k
    fcy = 174 * k
    d.arc(
        [cx - r_face, fcy - r_face, cx + r_face, fcy + r_face],
        start=-14,
        end=194,
        fill=CYAN,
        width=max(2, int(12 * k)),
    )

    # Solid Ghost-Flame Crown & Sweeping Soul-Visor
    d.polygon(crown_pts, fill=CYAN)

    # Smiling eyes (crisp rounded upward arcs)
    eye_stroke = max(2, int(11 * k))
    for ex in (136 * k, 204 * k):
        ew, eh = 34 * k, 32 * k
        ey = 186 * k
        d.arc(
            [ex - ew / 2, ey - eh / 2, ex + ew / 2, ey + eh / 2],
            start=200,
            end=340,
            fill=CYAN,
            width=eye_stroke,
        )

    # Signature wide Laughing grin (flat top + semicircular bottom)
    gx1, gx2 = 112 * k, 228 * k
    gy = 204 * k
    gh = 44 * k
    grin_w = max(2, int(11 * k))
    d.line([(gx1, gy), (gx2, gy)], fill=CYAN, width=grin_w)
    d.arc(
        [gx1, gy - gh, gx2, gy + gh],
        start=0,
        end=180,
        fill=CYAN,
        width=grin_w,
    )

    return img.resize((size, size), Image.Resampling.LANCZOS)


def main():
    for sz in (16, 48, 128):
        out = OUT_DIR / f"icon{sz}.png"
        render_icon(sz).save(out, format="PNG")
        print(f"Generated {out}")


if __name__ == "__main__":
    main()

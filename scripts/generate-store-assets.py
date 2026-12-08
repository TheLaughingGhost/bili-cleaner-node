#!/usr/bin/env python3
"""Generate required Chrome Web Store graphic assets (1280x800 screenshot, 440x280 small promo, 1400x560 marquee)."""

from pathlib import Path
from PIL import Image, ImageDraw, ImageFont

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "store-assets"
OUT.mkdir(parents=True, exist_ok=True)
ICON_128 = ROOT / "extension" / "icons" / "icon128.png"

BG = (11, 17, 29)
PANEL = (15, 23, 42)
CARD = (17, 24, 39)
BORDER = (30, 41, 59)
CYAN = (34, 211, 238)
CYAN_DIM = (14, 116, 144)
TEXT = (241, 245, 249)
MUTED = (148, 163, 184)
GREEN = (34, 197, 94)
YELLOW = (234, 179, 8)
INDIGO = (99, 102, 241)
ROSE = (244, 63, 94)


def load_font(size: int, bold: bool = False):
    candidates = [
        "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf" if bold else "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
        "/usr/share/fonts/truetype/liberation/LiberationSans-Bold.ttf" if bold else "/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf",
    ]
    for path in candidates:
        if Path(path).exists():
            return ImageFont.truetype(path, size)
    return ImageFont.load_default()


def draw_grid_bg(img: Image.Image):
    d = ImageDraw.Draw(img)
    w, h = img.size
    for x in range(0, w, 40):
        d.line([(x, 0), (x, h)], fill=(18, 28, 46), width=1)
    for y in range(0, h, 40):
        d.line([(0, y), (w, y)], fill=(18, 28, 46), width=1)


def make_screenshot():
    w, h = 1280, 800
    img = Image.new("RGB", (w, h), BG)
    draw_grid_bg(img)
    d = ImageDraw.Draw(img)
    icon = Image.open(ICON_128).convert("RGBA").resize((68, 68), Image.Resampling.LANCZOS)

    f_h1 = load_font(38, bold=True)
    f_h2 = load_font(22, bold=True)
    f_body = load_font(18)
    f_small = load_font(15)
    f_mono = load_font(15, bold=True)

    # Top header banner
    img.paste(icon, (64, 46), icon)
    d.text((150, 48), "Bili-Cleaner", fill=TEXT, font=f_h1)
    d.text((150, 94), "Video Fragments Skipper + Tabbed UI Cleaner  |  312,836+ Videos Indexed", fill=CYAN, font=f_body)

    # Left: Mock video player window with Bili-Cleaner timeline overlay & skip toast
    px, py, pw, ph = 64, 152, 740, 560
    d.rounded_rectangle([px, py, px + pw, py + ph], radius=16, fill=PANEL, outline=BORDER, width=2)
    # Player screen area
    d.rounded_rectangle([px + 20, py + 20, px + pw - 20, py + 410], radius=10, fill=(7, 11, 20), outline=(28, 42, 66), width=2)
    # Subtle play emblem center
    d.polygon([(px + 345, py + 185), (px + 345, py + 245), (px + 402, py + 215)], fill=(30, 48, 72))
    d.text((px + 44, py + 40), "BV19PBwYaEoB  ·  Bili-Cleaner Player Overlay", fill=MUTED, font=f_small)

    # Skip Toast inside player
    tx, ty, tw, th = px + 260, py + 286, 440, 46
    d.rounded_rectangle([tx, ty, tx + tw, ty + th], radius=9, fill=(11, 17, 29), outline=CYAN, width=2)
    d.rounded_rectangle([tx + 12, ty + 11, tx + 96, ty + 35], radius=5, fill=GREEN)
    d.text((tx + 22, ty + 14), "SPONSOR", fill=BG, font=load_font(13, bold=True))
    d.text((tx + 108, ty + 14), "Skipped 01:54 -> 03:34", fill=TEXT, font=f_small)
    d.rounded_rectangle([tx + 350, ty + 10, tx + 426, ty + 36], radius=6, outline=CYAN, width=2)
    d.text((tx + 368, ty + 14), "Undo", fill=CYAN, font=f_small)

    # Bottom HUD bar inside player
    hx, hy, hw, hh = px + 40, py + 344, pw - 80, 54
    d.rounded_rectangle([hx, hy, hx + hw, hy + hh], radius=10, fill=(11, 17, 29), outline=CYAN_DIM, width=2)
    d.text((hx + 14, hy + 8), "Bili-Cleaner Timeline   ·   4 segments", fill=CYAN, font=load_font(13, bold=True))
    d.text((hx + hw - 220, hy + 8), "[ Frame Step: , / .   Skip ]", fill=MUTED, font=load_font(12))
    # Colored segment progress track
    bx, by, bw, bh = hx + 14, hy + 34, hw - 28, 10
    d.rounded_rectangle([bx, by, bx + bw, by + bh], radius=5, fill=(30, 41, 59))
    d.rounded_rectangle([bx + 10, by, bx + 78, by + bh], radius=4, fill=CYAN)      # intro
    d.rounded_rectangle([bx + 210, by, bx + 365, by + bh], radius=4, fill=GREEN)   # sponsor
    d.rounded_rectangle([bx + 445, by, bx + 455, by + bh], radius=4, fill=ROSE)    # highlight
    d.rounded_rectangle([bx + 545, by, bx + 622, by + bh], radius=4, fill=INDIGO)  # outro

    # Feature pills below video screen
    pills = [
      ("Auto-Skip & Mute", GREEN),
      ("UI Elements Cleaner", CYAN),
      ("Regex Feed Filters", INDIGO),
      ("Frame Step (, / .)", YELLOW),
    ]
    cx = px + 24
    f_pill = load_font(13, bold=True)
    for label, col in pills:
        pw_chip = 166
        d.rounded_rectangle([cx, py + 440, cx + pw_chip, py + 482], radius=8, fill=CARD, outline=col, width=2)
        d.text((cx + pw_chip // 2, py + 461), label, fill=TEXT, font=f_pill, anchor="mm")
        cx += pw_chip + 12

    d.text((px + 24, py + 506), "Open-source GPL-3.0  ·  Toggle every cleaner & skip rule in tabbed Preferences.", fill=MUTED, font=f_small)

    # Right: Tabbed Cleaner Preferences Card Mockup
    rx, ry, rw, rh = 836, 152, 380, 560
    d.rounded_rectangle([rx, ry, rx + rw, ry + rh], radius=16, fill=PANEL, outline=CYAN_DIM, width=2)
    icon_sm = icon.resize((36, 36), Image.Resampling.LANCZOS)
    img.paste(icon_sm, (rx + 18, ry + 18), icon_sm)
    d.text((rx + 64, ry + 18), "Bili-Cleaner", fill=TEXT, font=f_h2)
    d.text((rx + 64, ry + 44), "Cleaner & Skipper Preferences", fill=MUTED, font=f_mono)

    # Standard Tabs bar
    d.line([(rx, ry + 76), (rx + rw, ry + 76)], fill=BORDER, width=2)
    d.text((rx + 20, ry + 88), "UI Cleaner", fill=CYAN, font=load_font(14, bold=True))
    d.text((rx + 118, ry + 88), "Filters", fill=MUTED, font=load_font(14, bold=True))
    d.text((rx + 190, ry + 88), "Patterns", fill=MUTED, font=load_font(14, bold=True))
    d.text((rx + 282, ry + 88), "Player", fill=MUTED, font=load_font(14, bold=True))
    d.line([(rx + 16, ry + 114), (rx + 106, ry + 114)], fill=CYAN, width=3)

    # Toggle rows
    rows = [
        ("ON", GREEN, "Hide Ad & Promo Cards", "Sponsored feed & creative cards"),
        ("ON", GREEN, "Hide Video Clutter", "Sidebar ads, VIP, notes & banners"),
        ("ON", GREEN, "Filter Spam Comments", "Shadow DOM + regex patterns"),
        ("ON", CYAN, "Frame Stepper (, / .)", "60 FPS precision playback"),
    ]
    sy = ry + 132
    for tag, col, title, desc in rows:
        d.rounded_rectangle([rx + 18, sy, rx + rw - 18, sy + 56], radius=9, fill=CARD, outline=BORDER, width=1)
        d.rounded_rectangle([rx + 30, sy + 16, rx + 76, sy + 40], radius=12, fill=col)
        d.text((rx + 53, sy + 28), tag, fill=BG, font=load_font(12, bold=True), anchor="mm")
        d.text((rx + 92, sy + 12), title, fill=TEXT, font=load_font(15, bold=True))
        d.text((rx + 92, sy + 33), desc, fill=MUTED, font=load_font(12))
        sy += 68

    # Edge node status card
    d.rounded_rectangle([rx + 18, ry + 424, rx + rw - 18, ry + 536], radius=10, fill=(10, 18, 32), outline=CYAN_DIM, width=2)
    d.text((rx + 32, ry + 438), "bili-cleaner.thelaughingghost.workers.dev", fill=CYAN, font=load_font(13, bold=True))
    d.text((rx + 32, ry + 464), "312,836 videos · 464,747 segments", fill=TEXT, font=f_small)
    d.text((rx + 32, ry + 488), "256 O(1) edge shards + live D1 votes", fill=MUTED, font=load_font(13))
    d.text((rx + 32, ry + 510), "Zero tracking · k-anonymity SHA-256 lookup", fill=MUTED, font=load_font(13))

    out_path = OUT / "screenshot-1280x800.png"
    img.save(out_path, format="PNG")
    print(f"Generated {out_path}")


def make_promo(size, filename, title_size, sub_size, icon_size):
    w, h = size
    img = Image.new("RGB", (w, h), BG)
    draw_grid_bg(img)
    d = ImageDraw.Draw(img)
    d.rounded_rectangle([12, 12, w - 12, h - 12], radius=18, outline=CYAN_DIM, width=3)

    icon = Image.open(ICON_128).convert("RGBA").resize((icon_size, icon_size), Image.Resampling.LANCZOS)
    f_title = load_font(title_size, bold=True)
    f_sub = load_font(sub_size)

    if w >= 1000:
        img.paste(icon, (96, (h - icon_size) // 2), icon)
        tx = 96 + icon_size + 52
        d.text((tx, h // 2 - 74), "Bili-Cleaner", fill=TEXT, font=f_title)
        d.text((tx, h // 2 + 8), "Video Fragments Skipper + Tabbed UI Elements Cleaner", fill=CYAN, font=f_sub)
        d.text((tx, h // 2 + 54), "312K+ Videos  ·  Ad & Comment Filters  ·  Frame Stepper  ·  Open Source", fill=MUTED, font=load_font(22))
    else:
        img.paste(icon, ((w - icon_size) // 2, 26), icon)
        d.text((w // 2, 146), "Bili-Cleaner", fill=TEXT, font=f_title, anchor="mt")
        d.text((w // 2, 192), "Video Skipper & UI Cleaner", fill=CYAN, font=f_sub, anchor="mt")
        d.text((w // 2, 224), "312K+ Videos · Zero Tracking", fill=MUTED, font=load_font(15), anchor="mt")

    out_path = OUT / filename
    img.save(out_path, format="PNG")
    print(f"Generated {out_path}")


def main():
    make_screenshot()
    make_promo((440, 280), "promo-small-440x280.png", 30, 18, 96)
    make_promo((1400, 560), "promo-marquee-1400x560.png", 64, 30, 220)


if __name__ == "__main__":
    main()

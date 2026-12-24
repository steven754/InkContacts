#!/usr/bin/env python3
"""Generate the InkContacts （墨联） fnOS icon.

Design: deep-ink rounded square, a paper-white address book with binding
rings and index tabs, a bold contact avatar silhouette with entry lines,
and a small vermilion seal stamped with 联. Flat shapes only, drawn at
1024px and downscaled so the silhouette stays readable at 64px.
"""
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

S = 1024
INK = (30, 38, 44, 255)        # 深墨
PAPER = (246, 240, 226, 255)   # 宣纸米白
SPINE = (58, 74, 82, 255)      # 书脊蓝灰
LINE = (148, 156, 158, 255)    # 条目线
SEAL = (196, 52, 40, 255)      # 朱红
GOLD = (201, 162, 75, 255)
TEAL = (64, 122, 116, 255)

FONT = "/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc"


def draw() -> Image.Image:
    img = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)

    # Background: deep-ink rounded square.
    d.rounded_rectangle([0, 0, S, S], radius=200, fill=INK)

    # Index tabs peeking out on the right edge of the book.
    for i, color in enumerate((SEAL, GOLD, TEAL)):
        y = 300 + i * 170
        d.rounded_rectangle([740, y, 850, y + 110], radius=28, fill=color)

    # Address book body.
    book = [232, 168, 796, 856]
    d.rounded_rectangle(book, radius=52, fill=PAPER)

    # Spine band on the left.
    spine = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    sd = ImageDraw.Draw(spine)
    sd.rounded_rectangle(book, radius=52, fill=SPINE)
    img.alpha_composite(Image.composite(
        spine, Image.new("RGBA", (S, S), (0, 0, 0, 0)),
        _mask(lambda md: md.rectangle([book[0], 0, 336, S], fill=255))))
    d = ImageDraw.Draw(img)

    # Binding rings: paper dots punched through the spine.
    for y in (300, 512, 724):
        d.ellipse([262, y - 34, 330, y + 34], fill=PAPER)
        d.ellipse([282, y - 14, 310, y + 14], fill=INK)

    # Contact avatar: head + shoulders, centred on the page.
    cx = 566
    d.ellipse([cx - 92, 272, cx + 92, 456], fill=INK)          # head
    d.pieslice([cx - 168, 428, cx + 168, 700], 180, 360, fill=INK)  # shoulders

    # Contact entry lines under the avatar.
    for i, w in enumerate((300, 228, 264)):
        y = 640 + i * 72
        d.rounded_rectangle([cx - w // 2, y, cx + w // 2, y + 34],
                            radius=17, fill=LINE)

    # Vermilion seal with 联， overlapping the book's lower-right corner.
    seal = [668, 700, 856, 888]
    d.rounded_rectangle(seal, radius=36, fill=SEAL)
    try:
        font = ImageFont.truetype(FONT, 132)
        d.text(((seal[0] + seal[2]) / 2, (seal[1] + seal[3]) / 2), "联",
               font=font, fill=PAPER, anchor="mm")
    except OSError:
        pass  # seal stays a plain vermilion stamp without a CJK font

    return img


def _mask(fn) -> Image.Image:
    m = Image.new("L", (S, S), 0)
    fn(ImageDraw.Draw(m))
    return m


def main() -> None:
    here = Path(__file__).resolve().parent
    icon = draw()
    targets = {
        here / "ICON.PNG": 64,
        here / "ICON_256.PNG": 256,
        here / "app/ui/images/icon_64.png": 64,
        here / "app/ui/images/icon_256.png": 256,
    }
    for path, size in targets.items():
        path.parent.mkdir(parents=True, exist_ok=True)
        icon.resize((size, size), Image.LANCZOS).save(path)
        print(f"wrote {path} ({size}x{size})")


if __name__ == "__main__":
    main()

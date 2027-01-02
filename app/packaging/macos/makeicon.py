#!/usr/bin/env python3
# The .icns icon for the macOS app, drawn from packaging/linux/agent-mesh-desktop.svg (its shapes and
# colours, nothing embedded): a rounded square, the triangle of three nodes. Sizes into an .iconset
# folder iconutil reads. Needs Pillow, or rsvg-convert (package.sh prefers that when it is there).
import sys

from PIL import Image, ImageDraw

FILL = (0x8B, 0xE9, 0xFD)
DARK = (0x21, 0x22, 0x2C)


def one(size):
    img = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    s = size / 64.0
    d.rounded_rectangle([0, 0, size - 1, size - 1], radius=14 * s, fill=FILL + (255,))
    pts = [(20 * s, 40 * s), (44 * s, 40 * s), (32 * s, 18 * s)]
    d.line(pts + [pts[0]], fill=DARK + (255,), width=max(1, round(4 * s)), joint="curve")
    for x, y in pts:
        r = 6 * s
        d.ellipse([x - r, y - r, x + r, y + r], fill=DARK + (255,))
    return img


def main():
    out = sys.argv[1]
    sizes = [(16, "icon_16x16.png"), (32, "icon_16x16@2x.png"), (32, "icon_32x32.png"), (64, "icon_32x32@2x.png"),
             (128, "icon_128x128.png"), (256, "icon_128x128@2x.png"), (256, "icon_256x256.png"),
             (512, "icon_256x256@2x.png"), (512, "icon_512x512.png"), (1024, "icon_512x512@2x.png")]
    for size, name in sizes:
        one(size).save(f"{out}/{name}")


if __name__ == "__main__":
    main()

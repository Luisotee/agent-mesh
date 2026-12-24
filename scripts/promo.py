#!/usr/bin/env python3
"""Frames the README's pictures as promo images (`uv run --no-project --with pillow python scripts/promo.py docs/media`).

    promo.py <media dir>

Reads <media dir>/desktop-{run,chat,knowledge}.png and android-{leads,project,chat}.png (the pictures of a made-up run: `desktop/scripts/shots.sh`,
`android/README.md` "Pictures for the README") and writes <media dir>/promo/*.jpg: each picture in a window or a phone, on a
Dracula gradient, with a headline; and <media dir>/social-preview.png (1280x640, GitHub's social preview, from hero.poster.jpg). Pillow only; nothing is read but those pictures.
"""
import os
import sys

from PIL import Image, ImageDraw, ImageFilter, ImageFont

W, H = 1800, 1440
BG_TOP, BG_BOTTOM = (40, 42, 54), (68, 52, 110)  # Dracula background into its purple
FG, MUTED = (248, 248, 242), (189, 147, 249)

SANS = ['/usr/share/fonts/opentype/inter/Inter-Bold.otf', '/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf']
SANS_REGULAR = ['/usr/share/fonts/opentype/inter/Inter-Regular.otf', '/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf']


def font(paths, size):
    for p in paths:
        if os.path.exists(p):
            return ImageFont.truetype(p, size)
    return ImageFont.load_default()


def gradient(w, h):
    img = Image.new('RGB', (w, h))
    px = ImageDraw.Draw(img)
    for y in range(h):
        t = y / (h - 1)
        px.line([(0, y), (w, y)], fill=tuple(round(a + (b - a) * t) for a, b in zip(BG_TOP, BG_BOTTOM)))
    return img


def rounded(img, radius):
    mask = Image.new('L', img.size, 0)
    ImageDraw.Draw(mask).rounded_rectangle([0, 0, img.width - 1, img.height - 1], radius, fill=255)
    out = img.convert('RGBA')
    out.putalpha(mask)
    return out


def shadow(canvas, box, radius, blur=40, offset=(0, 24), alpha=150):
    layer = Image.new('RGBA', canvas.size, (0, 0, 0, 0))
    x0, y0, x1, y1 = box
    ImageDraw.Draw(layer).rounded_rectangle([x0 + offset[0], y0 + offset[1], x1 + offset[0], y1 + offset[1]], radius, fill=(0, 0, 0, alpha))
    canvas.alpha_composite(layer.filter(ImageFilter.GaussianBlur(blur)))


def headline(canvas, title, sub, x, y):
    d = ImageDraw.Draw(canvas)
    d.text((x, y), title, font=font(SANS, 72), fill=FG)
    d.text((x, y + 96), sub, font=font(SANS_REGULAR, 34), fill=MUTED)


def window(shot, out, title, sub):
    """The picture in a window with a title bar, centred under the headline."""
    canvas = gradient(W, H).convert('RGBA')
    headline(canvas, title, sub, 120, 60)
    bar = 44
    width = 1560
    height = round(shot.height * width / shot.width)
    pic = shot.convert('RGB').resize((width, height), Image.Resampling.LANCZOS)
    win = Image.new('RGB', (width, height + bar), (30, 31, 41))
    win.paste(pic, (0, bar))
    d = ImageDraw.Draw(win)
    for i, c in enumerate([(255, 85, 85), (255, 184, 108), (80, 250, 123)]):
        d.ellipse([24 + i * 34, 13, 42 + i * 34, 31], fill=c)
    x, y = (W - width) // 2, H - win.height - 70
    shadow(canvas, (x, y, x + width, y + win.height), 22)
    canvas.alpha_composite(rounded(win, 22), (x, y))
    save(canvas, out)


def phones(shots, out, title, sub):
    """One to three phone screens side by side under the headline, each in a bezel."""
    h = 1300
    canvas = gradient(W, h).convert('RGBA')
    headline(canvas, title, sub, 120, 60)
    bezel, radius = 16, 64
    top = 250
    avail = h - top - 50
    n = len(shots)
    for i, shot in enumerate(shots):
        screen_h = avail - 2 * bezel
        screen_w = round(shot.width * screen_h / shot.height)
        pic = rounded(shot.convert('RGB').resize((screen_w, screen_h), Image.Resampling.LANCZOS), radius - bezel)
        body = Image.new('RGBA', (screen_w + 2 * bezel, avail), (10, 10, 14, 255))
        body = rounded(body.convert('RGB'), radius)
        body.alpha_composite(pic, (bezel, bezel))
        gap = 60
        total = n * body.width + (n - 1) * gap
        x = (W - total) // 2 + i * (body.width + gap)
        shadow(canvas, (x, top, x + body.width, top + avail), radius)
        canvas.alpha_composite(body, (x, top))
    save(canvas, out)


def social(shot, out):
    """GitHub's social preview (1280x640): the name, the pitch and the app's window bleeding off the right edge."""
    w, h = 1280, 640
    canvas = gradient(w, h).convert('RGBA')
    d = ImageDraw.Draw(canvas)
    d.text((70, 96), 'agent-mesh', font=font(SANS, 92), fill=FG)
    for i, line in enumerate(['Delegate work to coding agents', 'that live in your other repos.', 'Review what they send back.']):
        d.text((74, 224 + i * 52), line, font=font(SANS_REGULAR, 36), fill=(226, 226, 236) if i < 2 else MUTED)
    d.text((74, 520), 'Claude Code  ·  Antigravity  ·  OpenCode', font=font(SANS_REGULAR, 26), fill=(150, 156, 190))
    bar, width = 34, 800
    height = round(shot.height * width / shot.width)
    pic = shot.convert('RGB').resize((width, height), Image.Resampling.LANCZOS)
    win = Image.new('RGB', (width, height + bar), (30, 31, 41))
    win.paste(pic, (0, bar))
    wd = ImageDraw.Draw(win)
    for i, c in enumerate([(255, 85, 85), (255, 184, 108), (80, 250, 123)]):
        wd.ellipse([16 + i * 26, 10, 30 + i * 26, 24], fill=c)
    x, y = 640, 150
    shadow(canvas, (x, y, x + win.width, y + win.height), 18, blur=30, offset=(-10, 20))
    canvas.alpha_composite(rounded(win, 18), (x, y))
    os.makedirs(os.path.dirname(out), exist_ok=True)
    canvas.convert('RGB').save(out, 'PNG', optimize=True)
    print(f'{out}: {os.path.getsize(out) // 1024} KB')


def save(canvas, path):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    canvas.convert('RGB').save(path, 'JPEG', quality=86, optimize=True, progressive=True)
    print(f'{path}: {os.path.getsize(path) // 1024} KB')


def main(media):
    out = os.path.join(media, 'promo')
    desktop = [
        ('desktop-run.png', 'promo-plan.jpg', 'A worker plans. You approve.', 'The plan lands in your app before a line of code changes.'),
        ('desktop-chat.png', 'promo-chat.jpg', 'Every agent, in its own repo.', 'Chat or CLI on the same process, the run as a pipeline beside it.'),
        ('desktop-knowledge.png', 'promo-knowledge.jpg', 'Your servers, told once.', 'Hosts, notes and secrets every agent is told about, never shown again.'),
    ]
    hero = os.path.join(media, 'hero.poster.jpg')
    if os.path.exists(hero):
        social(Image.open(hero), os.path.join(media, 'social-preview.png'))
    for src, dst, title, sub in desktop:
        p = os.path.join(media, src)
        if os.path.exists(p):
            window(Image.open(p), os.path.join(out, dst), title, sub)
    android = [p for p in (os.path.join(media, f'android-{n}.png') for n in ('leads', 'project', 'chat')) if os.path.exists(p)]
    if android:
        phones([Image.open(p) for p in android[:3]], os.path.join(out, 'promo-android.jpg'), 'The same run, in your pocket.', 'Every lead, the ones that need you first. Answer from your phone.')


if __name__ == '__main__':
    main(sys.argv[1] if len(sys.argv) > 1 else os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'docs', 'media'))

#!/usr/bin/env python3
"""Turns the README's frame bursts into small animated WebP clips (`desktop/scripts/shots.sh` runs it).

    clips.py <media dir>

For each folder <media dir>/frames/<clip>/ (PNG frames and a clips.json with each frame's duration in ms, the frame
to use as the poster, and optionally `width` and `maxhold`, the longest a frame may stay on screen in ms) it writes <media dir>/<clip>.webp and <clip>.poster.jpg: frames scaled to 960 px wide, identical
neighbours merged (a still screen costs one frame), every clip held a moment on its last frame. Pillow only. Fails when a
clip is over 1.5 MB: the README's media budget (CONTRIBUTING.md).
"""
import glob
import json
import os
import sys

from PIL import Image

WIDTH = 960
LIMIT = 1_500_000
END_HOLD = 1800  # ms on the last frame before the loop restarts


def build(folder, out):
    with open(os.path.join(folder, 'clips.json')) as f:
        meta = json.load(f)
    width = meta.get('width', WIDTH)
    paths = sorted(glob.glob(os.path.join(folder, '*.png')))
    frames, durations = [], []
    for path, ms in zip(paths, meta['durations']):
        im = Image.open(path).convert('RGB')
        im = im.resize((width, round(im.height * width / im.width)), Image.Resampling.LANCZOS)
        if frames and frames[-1].tobytes() == im.tobytes():
            durations[-1] += ms
        else:
            frames.append(im)
            durations.append(ms)
    if not frames:
        sys.exit(f'{folder}: no PNG frames next to clips.json')
    durations = [min(d, meta.get('maxhold', d)) for d in durations]  # a long wait on one screen is cut, the clip stays short
    durations[-1] += END_HOLD
    name = os.path.basename(folder)
    target = os.path.join(out, f'{name}.webp')
    frames[0].save(target, save_all=True, append_images=frames[1:], duration=durations, loop=0, quality=72, method=6, minimize_size=True)
    poster = Image.open(paths[min(meta.get('poster', 0), len(paths) - 1)]).convert('RGB')
    poster = poster.resize((width, round(poster.height * width / poster.width)), Image.Resampling.LANCZOS)
    poster.save(os.path.join(out, f'{name}.poster.jpg'), 'JPEG', quality=82, optimize=True, progressive=True)
    size = os.path.getsize(target)
    print(f'{target}: {len(paths)} frames, {len(frames)} kept, {sum(durations) / 1000:.1f} s, {size // 1024} KB')
    if size > LIMIT:
        sys.exit(f'{target} is {size} bytes, over the {LIMIT}-byte budget: shorten the clip or capture fewer changes')


def main(out):
    folders = sorted(d for d in glob.glob(os.path.join(out, 'frames', '*')) if os.path.exists(os.path.join(d, 'clips.json')))
    for folder in folders:
        build(folder, out)


if __name__ == '__main__':
    main(sys.argv[1])

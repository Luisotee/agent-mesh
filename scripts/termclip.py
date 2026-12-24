#!/usr/bin/env python3
"""Records a real shell session as frames for the README's `cli` clip (`uv run --no-project --with pillow --with pyte python scripts/termclip.py <media dir> <hold dir>`).

`app/scripts/pictures.py --hold <hold dir>` keeps its throwaway host up and writes <hold dir>/env.sh (the built `mesh` on PATH and
the host's state dir). This runs a real bash in a pty against that host, types the commands below at a human pace, and renders
the pty's screen (pyte) to PNG frames in <media dir>/frames/cli/, which `scripts/clips.py` turns into <media dir>/cli.webp.
The output on screen is whatever the real `mesh` printed for the made-up run: nothing is typed into the clip but the
commands. Never point it at a real host.
"""
import fcntl
import json
import os
import pty
import re
import select
import struct
import subprocess
import sys
import termios
import time

import pyte
from PIL import Image, ImageDraw, ImageFont

COLS, ROWS = 104, 30
FONT_PATH = '/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf'
FONT_BOLD = '/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf'
SIZE = 17
BG, FG = (40, 42, 54), (248, 248, 242)
BAR = (30, 31, 41)
PALETTE = {'black': (33, 34, 44), 'red': (255, 85, 85), 'green': (80, 250, 123), 'brown': (241, 250, 140), 'blue': (189, 147, 249),
           'magenta': (255, 121, 198), 'cyan': (139, 233, 253), 'white': (248, 248, 242), 'default': FG}

# What the clip types: the commands someone would run to see what their agents are doing.
COMMANDS = ['mesh overview --run-id {run}', 'mesh log --run-id {run} | tail -6']
PROMPT = '\\[\x1b[38;2;80;250;123m\\]~/shop-web\\[\x1b[0m\\] \\[\x1b[38;2;189;147;249m\\]$\\[\x1b[0m\\] '  # \[ \] mark the colour codes as zero-width for bash


def render(screen, font, bold, cw, ch):
    pad, bar = 18, 40
    img = Image.new('RGB', (COLS * cw + 2 * pad, ROWS * ch + 2 * pad + bar), BG)
    d = ImageDraw.Draw(img)
    d.rectangle([0, 0, img.width, bar], fill=BAR)
    for i, c in enumerate([(255, 85, 85), (255, 184, 108), (80, 250, 123)]):
        d.ellipse([18 + i * 28, 13, 34 + i * 28, 29], fill=c)
    d.text((img.width // 2, 12), 'terminal', font=font, fill=(98, 114, 164), anchor='ma')
    for y in range(ROWS):
        line = screen.buffer[y]
        for x in range(COLS):
            c = line[x]
            if c.data == ' ' and not c.reverse:
                continue
            fg = PALETTE.get(c.fg, None) or (tuple(int(c.fg[i:i + 2], 16) for i in (0, 2, 4)) if re.fullmatch(r'[0-9a-f]{6}', c.fg) else FG)
            xy = (pad + x * cw, bar + pad + y * ch)
            if c.reverse:
                d.rectangle([xy[0], xy[1], xy[0] + cw, xy[1] + ch], fill=FG)
                fg = BG
            d.text(xy, c.data, font=bold if c.bold else font, fill=fg)
    cx, cy = screen.cursor.x, screen.cursor.y
    d.rectangle([pad + cx * cw, bar + pad + cy * ch, pad + (cx + 1) * cw - 2, bar + pad + (cy + 1) * ch - 2], outline=FG)
    return img


def main(media, hold):
    env_file = os.path.join(hold, 'env.sh')
    out = os.path.join(media, 'frames', 'cli')
    os.makedirs(out, exist_ok=True)
    font, bold = ImageFont.truetype(FONT_PATH, SIZE), ImageFont.truetype(FONT_BOLD, SIZE)
    cw = round(font.getlength('M'))
    ch = SIZE + 5
    screen = pyte.Screen(COLS, ROWS)
    stream = pyte.ByteStream(screen)
    home = os.path.join(hold, 'term-home')
    os.makedirs(home, exist_ok=True)
    rc = os.path.join(home, 'bashrc')
    open(rc, 'w').write(f". '{env_file}'\nmesh() {{ command mesh --state \"$MESH_STATE\" \"$@\"; }}\nPS1='{PROMPT}'\n")
    env = {'HOME': home, 'TERM': 'xterm-256color', 'PATH': '/usr/local/bin:/usr/bin:/bin', 'COLUMNS': str(COLS), 'LINES': str(ROWS), 'LANG': 'C.UTF-8'}
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack('HHHH', ROWS, COLS, 0, 0))
    def tty():
        os.setsid()
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)

    proc = subprocess.Popen(['bash', '--noprofile', '--rcfile', rc, '-i'], stdin=slave, stdout=slave, stderr=slave, env=env, cwd=home, close_fds=True, preexec_fn=tty)
    os.close(slave)
    frames, starts = [], []
    poster = 0

    def pump(seconds):
        end = time.time() + seconds
        last = None
        while time.time() < end:
            r, _, _ = select.select([master], [], [], 0.04)
            if r:
                try:
                    data = os.read(master, 65536)
                except OSError:
                    return
                stream.feed(data)
            state = tuple(''.join(screen.buffer[y][x].data for x in range(COLS)) for y in range(ROWS)) + (screen.cursor.x, screen.cursor.y)
            if state != last:
                last = state
                starts.append(time.time())
                frames.append(render(screen, font, bold, cw, ch))

    pump(1.0)
    out_agents = subprocess.run(['bash', '-c', f". '{env_file}'; command mesh --state \"$MESH_STATE\" agents"], env=env, capture_output=True, text=True).stdout
    run = re.search(r'"runId":\s*"([a-z0-9]+)"', out_agents).group(1)
    for cmd in (c.format(run=run) for c in COMMANDS):
        for key in cmd:
            os.write(master, key.encode())
            pump(0.07)
        pump(0.5)
        os.write(master, b'\r')
        pump(2.2)
        poster = len(frames) - 1 if cmd.startswith('mesh overview') else poster
        pump(2.0)
    os.write(master, b'exit\r')
    proc.wait(timeout=5)
    end = time.time()
    for i, f in enumerate(frames):
        f.save(os.path.join(out, f'{i:03d}.png'))
    durations = [round(((starts[i + 1] if i + 1 < len(starts) else end) - s) * 1000) for i, s in enumerate(starts)]
    json.dump({'durations': durations, 'poster': poster}, open(os.path.join(out, 'clips.json'), 'w'))
    print(f'{len(frames)} frames in {out}')


if __name__ == '__main__':
    main(sys.argv[1], sys.argv[2])

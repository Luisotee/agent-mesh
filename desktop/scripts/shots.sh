#!/usr/bin/env bash
# Takes the README's desktop pictures (`pnpm shots` runs this): stages a run on a throwaway meshd with the fake
# Claude CLI (e2e/readme.shots.ts), on a virtual display, then writes docs/media/desktop-{run,chat,knowledge}.png and the
# animated desktop-run.webp. Needs a built app (`pnpm build`), Go and buf (as the e2e tests do), xvfb-run, and
# uv or Pillow for the animation. SHOTS_OUT=<dir> writes somewhere else.
set -euo pipefail
cd "$(dirname "$0")/.."
export SHOTS_OUT="${SHOTS_OUT:-$PWD/../docs/media}"
command -v xvfb-run >/dev/null 2>&1 || { echo "shots: install xvfb (sudo apt-get install -y xvfb)" >&2; exit 1; }
rm -rf "$SHOTS_OUT/frames"
# 1440x1010 is the viewport the pictures are taken at; the virtual screen must be larger.
env -u WAYLAND_DISPLAY xvfb-run -a -s "-screen 0 1600x1100x24" pnpm exec vitest run --config vitest.shots.config.ts
animate='
import glob, os, sys
from PIL import Image
out = sys.argv[1]
frames = [Image.open(f).convert("RGB") for f in sorted(glob.glob(os.path.join(out, "frames", "*.png")))]
frames[0].save(os.path.join(out, "desktop-run.webp"), save_all=True, append_images=frames[1:], duration=3200, loop=0, quality=80, method=6)
'
if command -v uv >/dev/null 2>&1; then
  uv run --no-project --with pillow python -c "$animate" "$SHOTS_OUT"
else
  python3 -c "$animate" "$SHOTS_OUT"
fi
rm -rf "$SHOTS_OUT/frames"
ls -l "$SHOTS_OUT"/desktop-*

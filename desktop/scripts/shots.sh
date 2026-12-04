#!/usr/bin/env bash
# Takes the README's desktop pictures (`pnpm shots` runs this): stages a run on a throwaway meshd with the fake
# Claude CLI (e2e/readme.shots.ts), on a virtual display, then writes docs/media/desktop-{run,chat,knowledge}.png and the
# animated clips (hero, chat-cli: frame bursts that scripts/clips.py turns into small WebP files) (cli and the phone's android.webp are recorded in a held session, see android/README.md). Needs a built app (`pnpm build`), Go and buf (as the e2e tests do), xvfb-run, and
# uv or Pillow for the animation. SHOTS_OUT=<dir> writes somewhere else.
set -euo pipefail
cd "$(dirname "$0")/.."
export SHOTS_OUT="${SHOTS_OUT:-$PWD/../docs/media}"
command -v xvfb-run >/dev/null 2>&1 || { echo "shots: install xvfb (sudo apt-get install -y xvfb)" >&2; exit 1; }
rm -rf "$SHOTS_OUT/frames"
# 1440x1010 is the viewport the pictures are taken at; the virtual screen must be larger.
env -u WAYLAND_DISPLAY xvfb-run -a -s "-screen 0 1600x1100x24" pnpm exec vitest run --config vitest.shots.config.ts
uv_py() { if command -v uv >/dev/null 2>&1; then uv run --no-project --with pillow python "$@"; else python3 "$@"; fi; }
uv_py ../scripts/clips.py "$SHOTS_OUT"
rm -rf "$SHOTS_OUT/frames"
ls -l "$SHOTS_OUT"/desktop-* "$SHOTS_OUT"/*.webp

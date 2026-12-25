#!/usr/bin/env bash
# Takes each language's shared-link picture, the first screen of its page at 1200 by 630, into
# public/site/preview-<tag>.png, in a container with Noto, so that Chinese, Japanese and Korean have their letters.
# By hand, after the first screen or a translation changes: `pnpm build`, this, commit the pictures, `pnpm build`.
set -euo pipefail
site="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
[[ -f "$site/dist/index.html" ]] || { echo "previews.sh: no build: pnpm build first" >&2; exit 1; }
image=agent-mesh-previews
printf 'FROM debian:trixie-slim\nRUN apt-get update -qq && apt-get install -y -qq --no-install-recommends chromium fonts-noto-cjk fonts-noto-core python3 >/dev/null\n' \
  | docker build -q -t "$image" - >/dev/null
# shellcheck disable=SC2016 # the script is the container's
docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$site/dist:/dist:ro" -v "$site/public/site:/out" "$image" bash -ec '
  python3 -m http.server --directory /dist --bind 127.0.0.1 8000 >/dev/null 2>&1 &
  sleep 1
  for page in /dist/*/index.html; do
    [ -f "$page" ] || continue
    tag=$(basename "$(dirname "$page")")
    chromium --headless --no-sandbox --disable-gpu --hide-scrollbars --accept-lang="$tag" --virtual-time-budget=8000 \
      --window-size=1200,630 --screenshot="/out/preview-$tag.png" "http://127.0.0.1:8000/$tag/" 2>/dev/null
    echo "public/site/preview-$tag.png"
  done
'

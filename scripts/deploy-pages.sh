#!/usr/bin/env bash
# Publishes the hosted web client to Cloudflare Pages (Direct Upload: no Git integration, no remote build): builds the
# page from this checkout with desktop/scripts/build-hosted.sh (which needs Go and pnpm) and uploads desktop/dist-hosted
# with `wrangler pages deploy`. desktop/public-web/_headers carries the page's response headers. Run it per release from
# the commit on main that was released (docs/releases.md, "Publish the page"); a deploy is atomic, and the previous one
# stays in the Pages project's history for a rollback.
#
#   CLOUDFLARE_ACCOUNT_ID=<id> CLOUDFLARE_API_TOKEN=<token> scripts/deploy-pages.sh
#
# The token needs "Cloudflare Pages: Edit" on that account and nothing else. Give it in the environment, or as
# CLOUDFLARE_API_TOKEN_FILE (a 0600 file outside any repo): it is never an argument and is not kept anywhere by this
# script. Optional: PAGES_PROJECT (default agent-mesh), PAGES_BRANCH (the production branch, default main),
# VITE_DEFAULT_RELAY (the relay the sign-in offers first, default https://relay.agent-mesh.luisotee.com) and
# WRANGLER_VERSION (pinned, run through npx). The project is made once: `npx wrangler pages project create
# "$PAGES_PROJECT" --production-branch main`.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
project="${PAGES_PROJECT:-agent-mesh}"
branch="${PAGES_BRANCH:-main}"
wrangler_version="${WRANGLER_VERSION:-4.172.1}"
export VITE_DEFAULT_RELAY="${VITE_DEFAULT_RELAY:-https://relay.agent-mesh.luisotee.com}"

if [[ -z "${CLOUDFLARE_API_TOKEN:-}" && -n "${CLOUDFLARE_API_TOKEN_FILE:-}" ]]; then
  [[ -r "$CLOUDFLARE_API_TOKEN_FILE" ]] || { echo "deploy-pages.sh: cannot read CLOUDFLARE_API_TOKEN_FILE" >&2; exit 1; }
  CLOUDFLARE_API_TOKEN="$(<"$CLOUDFLARE_API_TOKEN_FILE")"
fi
[[ -n "${CLOUDFLARE_API_TOKEN:-}" ]] || { echo "deploy-pages.sh: set CLOUDFLARE_API_TOKEN (or CLOUDFLARE_API_TOKEN_FILE)" >&2; exit 1; }
[[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ]] || { echo "deploy-pages.sh: set CLOUDFLARE_ACCOUNT_ID (a Pages-only token cannot look it up)" >&2; exit 1; }
command -v npx >/dev/null || { echo "deploy-pages.sh: npx is not on PATH (Node)" >&2; exit 1; }
export CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID
# No usage reports from wrangler: the page and its build are the whole upload.
export WRANGLER_SEND_METRICS=false

[[ -z "$(git -C "$repo" status --porcelain)" ]] || echo "deploy-pages.sh: warning: the working tree is dirty; the page is built from it" >&2
page="$("$repo/desktop/scripts/build-hosted.sh")"
[[ -f "$page/_headers" ]] || { echo "deploy-pages.sh: $page/_headers is missing: the page would go out without its CSP" >&2; exit 1; }
commit="$(git -C "$repo" rev-parse HEAD)"
cd "$repo"
npx --yes "wrangler@$wrangler_version" pages deploy "$page" --project-name "$project" --branch "$branch" \
  --commit-hash "$commit" --commit-message "agent-mesh ${commit:0:12}"

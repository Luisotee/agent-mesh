#!/usr/bin/env bash
# Publishes the hosted web client to Cloudflare Pages (Direct Upload: no Git integration, no remote build): builds the
# page from this checkout with desktop/scripts/build-hosted.sh (which needs Go and pnpm) and uploads desktop/dist-hosted
# with `wrangler pages deploy`. desktop/public-web/_headers carries the page's response headers. Run it per release from
# the commit on main that was released (docs/releases.md, "Publish the page"); a deploy is atomic, and the previous one
# stays in the Pages project's history for a rollback.
#
#   scripts/deploy-pages.sh
#
# The credentials are CLOUDFLARE_API_TOKEN (a token with "Cloudflare Pages: Edit" on the account and nothing else) and
# CLOUDFLARE_ACCOUNT_ID (a Pages-only token cannot look it up). If they are not in the environment, the script sources
# `~/.config/agent-mesh-release/cloudflare-pages.env` (CLOUDFLARE_PAGES_ENV names another file), a 0600 file beside the
# release signing key, never in a repo. The token is never an argument and this script keeps it nowhere else. If
# neither has it, the token may be stored as an env secret: `mesh secret list` shows stored secrets by name, kind
# and purpose (never a value), so check there before deciding it is missing. Optional:
# PAGES_PROJECT (default agent-mesh), PAGES_BRANCH (the production branch, default main), VITE_DEFAULT_RELAY (the relay
# the sign-in offers first, default https://relay.agent-mesh.luisotee.com) and WRANGLER_VERSION (pinned, run through
# npx). The project is made once (docs/releases.md, "Publish the page"). Needs a clean tree
# (the deployment is labelled with HEAD) and Node 22.12 or newer (wrangler 4).
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
project="${PAGES_PROJECT:-agent-mesh}"
branch="${PAGES_BRANCH:-main}"
wrangler_version="${WRANGLER_VERSION:-4.172.1}"
export VITE_DEFAULT_RELAY="${VITE_DEFAULT_RELAY:-https://relay.agent-mesh.luisotee.com}"

env_file="${CLOUDFLARE_PAGES_ENV:-$HOME/.config/agent-mesh-release/cloudflare-pages.env}"
if [[ -z "${CLOUDFLARE_API_TOKEN:-}" && -r "$env_file" ]]; then
  [[ -z "$(find "$env_file" -perm /077)" ]] || { echo "deploy-pages.sh: $env_file must be mode 0600" >&2; exit 1; }
  set -a
  # shellcheck source=/dev/null
  . "$env_file"
  set +a
fi
[[ -n "${CLOUDFLARE_API_TOKEN:-}" ]] || { echo "deploy-pages.sh: no CLOUDFLARE_API_TOKEN (environment or $env_file; check \`mesh secret list\` for a stored Cloudflare token before deciding it is missing)" >&2; exit 1; }
[[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ]] || { echo "deploy-pages.sh: no CLOUDFLARE_ACCOUNT_ID (environment or $env_file; check \`mesh secret list\` for a stored Cloudflare account id before deciding it is missing)" >&2; exit 1; }
command -v npx >/dev/null || { echo "deploy-pages.sh: npx is not on PATH (Node)" >&2; exit 1; }
node -e 'const [a, b] = process.versions.node.split(".").map(Number); process.exit(a > 22 || (a === 22 && b >= 12) ? 0 : 1)' \
  || { echo "deploy-pages.sh: wrangler 4 needs Node 22.12 or newer (this is $(node -v))" >&2; exit 1; }
# No usage reports from wrangler: the page and its build are the whole upload.
export WRANGLER_SEND_METRICS=false

[[ -z "$(git -C "$repo" status --porcelain)" ]] || { echo "deploy-pages.sh: the working tree is dirty: deploy a clean, released commit" >&2; exit 1; }
# The build runs code from node_modules: it never gets the token.
page="$(env -u CLOUDFLARE_API_TOKEN -u CLOUDFLARE_ACCOUNT_ID "$repo/desktop/scripts/build-hosted.sh")"
[[ -f "$page/_headers" ]] || { echo "deploy-pages.sh: $page/_headers is missing: the page would go out without its CSP" >&2; exit 1; }
commit="$(git -C "$repo" rev-parse HEAD)"
# wrangler writes a cache and logs into its working directory: a scratch one, never the checkout.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" CLOUDFLARE_ACCOUNT_ID="$CLOUDFLARE_ACCOUNT_ID" npx --yes "wrangler@$wrangler_version" pages deploy "$page" --project-name "$project" --branch "$branch" \
  --commit-hash "$commit" --commit-message "agent-mesh ${commit:0:12}"

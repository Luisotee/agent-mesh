#!/usr/bin/env bash
# Publishes the hosted web client to Cloudflare Pages (Direct Upload: no Git integration, no remote build): builds the
# page from this checkout with web/scripts/build-hosted.sh (which needs Go and pnpm) and uploads web/dist-hosted
# with `wrangler pages deploy`. web/public-web/_headers carries the page's response headers. Run it per release from
# the commit on main that was released (docs/releases.md, "Publish the page"); a deploy is atomic, and the previous one
# stays in the Pages project's history for a rollback.
#
#   scripts/deploy-pages.sh [--account-id <id>] [--posthog-key <phc_…>]
#
# `--posthog-key` is the landing page's public project key (site/ counts its own visits with it; the web client has no
# analytics), passed to its build as VITE_POSTHOG_KEY; an argument for the same reason as the account id.
#
# The credentials are CLOUDFLARE_API_TOKEN (a token with "Cloudflare Pages: Edit" on the account and nothing else) and
# CLOUDFLARE_ACCOUNT_ID (a Pages-only token cannot look it up). If they are not in the environment, the script sources
# `~/.config/agent-mesh-release/cloudflare-pages.env` (CLOUDFLARE_PAGES_ENV names another file), a 0600 file beside the
# release signing key, never in a repo. The account id may instead be `--account-id <id>` (or, failing that, the
# environment): `mesh secret run` gives the program only the secret's variable, dropping the caller's environment and
# setting HOME to a per-run directory where the env file is not, while arguments pass through. The token is never an
# argument and this script keeps it nowhere else. If neither the environment nor the env file has the token, check
# `mesh secret list` for a stored Cloudflare token before deciding it is missing (it runs only through
# `mesh secret run`). Optional:
# PAGES_PROJECT (default agent-mesh), PAGES_BRANCH (the production branch, default main), VITE_DEFAULT_RELAY (the relay
# the sign-in offers first, default https://relay.agent-mesh.luisotee.com) and WRANGLER_VERSION (pinned, run through
# npx). The project is made once (docs/releases.md, "Publish the page"). Needs no tracked or staged
# changes (the deployment is labelled with HEAD; untracked files are not checked, so a local file the
# global git ignore covers does not depend on HOME being the real home, as it is not under
# `mesh secret run`) and Node 22.12 or newer (wrangler 4).
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
project="${PAGES_PROJECT:-agent-mesh}"
branch="${PAGES_BRANCH:-main}"
wrangler_version="${WRANGLER_VERSION:-4.172.1}"
export VITE_DEFAULT_RELAY="${VITE_DEFAULT_RELAY:-https://relay.agent-mesh.luisotee.com}"

usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
  exit "${1:-2}"
}

# The account-id argument beats the environment and the env file: it is the one way in under `mesh secret run`.
account_id_arg="" account_id_given=0
posthog_key="${VITE_POSTHOG_KEY:-}"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --account-id)
      [[ $# -ge 2 ]] || { echo "deploy-pages.sh: --account-id needs a value" >&2; usage 2; }
      account_id_arg="$2" account_id_given=1; shift 2 ;;
    --account-id=*) account_id_arg="${1#--account-id=}" account_id_given=1; shift ;;
    --posthog-key)
      [[ $# -ge 2 ]] || { echo "deploy-pages.sh: --posthog-key needs a value" >&2; usage 2; }
      posthog_key="$2"; shift 2 ;;
    --posthog-key=*) posthog_key="${1#--posthog-key=}"; shift ;;
    -h|--help) usage 0 ;;
    *) echo "deploy-pages.sh: unknown argument: $1" >&2; usage 2 ;;
  esac
done

env_file="${CLOUDFLARE_PAGES_ENV:-$HOME/.config/agent-mesh-release/cloudflare-pages.env}"
if [[ -z "${CLOUDFLARE_API_TOKEN:-}" && -r "$env_file" ]]; then
  [[ -z "$(find "$env_file" -perm /077)" ]] || { echo "deploy-pages.sh: $env_file must be mode 0600" >&2; exit 1; }
  set -a
  # shellcheck source=/dev/null
  . "$env_file"
  set +a
fi
if [[ "$account_id_given" -eq 1 ]]; then
  CLOUDFLARE_ACCOUNT_ID="$account_id_arg"
fi
[[ -n "${CLOUDFLARE_API_TOKEN:-}" ]] || { echo "deploy-pages.sh: no CLOUDFLARE_API_TOKEN (environment or $env_file; check \`mesh secret list\` for a stored Cloudflare token before deciding it is missing)" >&2; exit 1; }
[[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ]] || { echo "deploy-pages.sh: no CLOUDFLARE_ACCOUNT_ID (--account-id, environment or $env_file)" >&2; exit 1; }
command -v npx >/dev/null || { echo "deploy-pages.sh: npx is not on PATH (Node)" >&2; exit 1; }
node -e 'const [a, b] = process.versions.node.split(".").map(Number); process.exit(a > 22 || (a === 22 && b >= 12) ? 0 : 1)' \
  || { echo "deploy-pages.sh: wrangler 4 needs Node 22.12 or newer (this is $(node -v))" >&2; exit 1; }
# No usage reports from wrangler: the page and its build are the whole upload.
export WRANGLER_SEND_METRICS=false
[[ -z "$posthog_key" ]] || export VITE_POSTHOG_KEY="$posthog_key"

# Tracked and staged changes only: untracked files are not checked, so one the global git ignore covers
# (read from the real HOME) cannot block a deploy whose HOME is a scratch dir (`mesh secret run`).
[[ -z "$(git -C "$repo" status --porcelain --untracked-files=no)" ]] || { echo "deploy-pages.sh: the working tree is dirty: deploy a clean, released commit" >&2; exit 1; }
# What the builds copy into the site as it is goes out even when git does not track it, ignored files too.
[[ -z "$(git -C "$repo" ls-files --others -- web/public-web site/public)" ]] || { echo "deploy-pages.sh: untracked files under web/public-web or site/public would be uploaded: remove them" >&2; exit 1; }
# The hosted parts ship complete or not at all (docs/languages.md): only web, site and the daemon's notices and
# settings (release notes included) gate a deploy, so an unreleased app or Android string cannot block a page fix.
# Pure Python over repo files: no mesh calls, and it never gets the token (as under `mesh secret run`).
command -v python3 >/dev/null || { echo "deploy-pages.sh: python3 is not on PATH (needed to check translations)" >&2; exit 1; }
gate_rc=0
env -u CLOUDFLARE_API_TOKEN -u CLOUDFLARE_ACCOUNT_ID python3 "$repo/scripts/lang.py" missing --parts web,site,daemon >&2 || gate_rc=$?
if [[ $gate_rc -eq 1 ]]; then
  echo "deploy-pages.sh: translations are missing: scripts/lang.py translate all --parts web,site,daemon, commit, then deploy" >&2; exit 1
elif [[ $gate_rc -ne 0 ]]; then
  echo "deploy-pages.sh: the translation check failed (exit $gate_rc): fix it, then deploy" >&2; exit 1
fi
# The build runs code from node_modules: it never gets the token.
page="$(env -u CLOUDFLARE_API_TOKEN -u CLOUDFLARE_ACCOUNT_ID "$repo/web/scripts/build-hosted.sh")"
[[ -f "$page/_headers" ]] || { echo "deploy-pages.sh: $page/_headers is missing: the page would go out without its CSP" >&2; exit 1; }
commit="$(git -C "$repo" rev-parse HEAD)"
# wrangler writes a cache and logs into its working directory: a scratch one, never the checkout.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" CLOUDFLARE_ACCOUNT_ID="$CLOUDFLARE_ACCOUNT_ID" npx --yes "wrangler@$wrangler_version" pages deploy "$page" --project-name "$project" --branch "$branch" \
  --commit-hash "$commit" --commit-message "agent-mesh ${commit:0:12}"

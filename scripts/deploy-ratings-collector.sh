#!/usr/bin/env bash
# Deploys the rating evidence collector (daemon/packaging/ratings-collector: a Cloudflare Worker with a D1 database) at
# https://ratings.agent-mesh.luisotee.com, where every host's weekly `mesh ratings share` goes. Run it from a clean
# checkout of main after a change to the collector merges (docs/releases.md, "The rating evidence collector"). Safe to
# run again: it creates the D1 database and the Worker's SALT secret only when they are missing, applies the schema
# (every statement IF NOT EXISTS) and deploys the Worker.
#
#   scripts/deploy-ratings-collector.sh [--account-id <id>]
#
# The credentials are CLOUDFLARE_API_TOKEN (a token with "Workers Scripts: Edit", "D1: Edit" and "Workers Routes:
# Edit" on the luisotee.com zone, nothing else; the Pages-only token of deploy-pages.sh cannot do this) and
# CLOUDFLARE_ACCOUNT_ID. If they are not in the environment, the script sources
# `~/.config/agent-mesh-release/cloudflare-workers.env` (CLOUDFLARE_WORKERS_ENV names another file), a 0600 file never
# in a repo; `--account-id` beats both, as under `mesh secret run` only the secret's variable is passed. The token is
# never an argument. Optional: WRANGLER_VERSION (pinned, run through npx). Needs Node 22.12 or newer and openssl.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
src="$repo/daemon/packaging/ratings-collector"
db_name="agent-mesh-ratings"
health="https://ratings.agent-mesh.luisotee.com/health"
wrangler_version="${WRANGLER_VERSION:-4.172.1}"

usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
  exit "${1:-2}"
}

account_id_arg="" account_id_given=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --account-id)
      [[ $# -ge 2 ]] || { echo "deploy-ratings-collector.sh: --account-id needs a value" >&2; usage 2; }
      account_id_arg="$2" account_id_given=1; shift 2 ;;
    --account-id=*) account_id_arg="${1#--account-id=}" account_id_given=1; shift ;;
    -h|--help) usage 0 ;;
    *) echo "deploy-ratings-collector.sh: unknown argument: $1" >&2; usage 2 ;;
  esac
done

env_file="${CLOUDFLARE_WORKERS_ENV:-$HOME/.config/agent-mesh-release/cloudflare-workers.env}"
if [[ -z "${CLOUDFLARE_API_TOKEN:-}" && -r "$env_file" ]]; then
  [[ -z "$(find "$env_file" -perm /077)" ]] || { echo "deploy-ratings-collector.sh: $env_file must be mode 0600" >&2; exit 1; }
  set -a
  # shellcheck source=/dev/null
  . "$env_file"
  set +a
fi
if [[ "$account_id_given" -eq 1 ]]; then
  CLOUDFLARE_ACCOUNT_ID="$account_id_arg"
fi
[[ -n "${CLOUDFLARE_API_TOKEN:-}" ]] || { echo "deploy-ratings-collector.sh: no CLOUDFLARE_API_TOKEN (environment or $env_file; check \`mesh secret list\` for a stored Cloudflare token with Workers and D1 rights)" >&2; exit 1; }
[[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ]] || { echo "deploy-ratings-collector.sh: no CLOUDFLARE_ACCOUNT_ID (--account-id, environment or $env_file)" >&2; exit 1; }
command -v npx >/dev/null || { echo "deploy-ratings-collector.sh: npx is not on PATH (Node)" >&2; exit 1; }
command -v openssl >/dev/null || { echo "deploy-ratings-collector.sh: openssl is not on PATH" >&2; exit 1; }
node -e 'const [a, b] = process.versions.node.split(".").map(Number); process.exit(a > 22 || (a === 22 && b >= 12) ? 0 : 1)' \
  || { echo "deploy-ratings-collector.sh: wrangler 4 needs Node 22.12 or newer (this is $(node -v))" >&2; exit 1; }
export WRANGLER_SEND_METRICS=false CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID
[[ -z "$(git -C "$repo" status --porcelain --untracked-files=no)" ]] || { echo "deploy-ratings-collector.sh: the working tree is dirty: deploy a clean, merged commit" >&2; exit 1; }

# wrangler writes a cache and logs into its working directory: a scratch copy, never the checkout.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cp "$src/worker.js" "$src/schema.sql" "$src/wrangler.toml" "$work/"
cd "$work"
wr() { npx --yes "wrangler@$wrangler_version" "$@"; }

db_id() { wr d1 list --json | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const m=JSON.parse(s).find(x=>x.name===process.argv[1]);process.stdout.write(m?m.uuid:"")})' "$db_name"; }
id="$(db_id)"
if [[ -z "$id" ]]; then
  wr d1 create "$db_name" >/dev/null
  id="$(db_id)"
fi
[[ "$id" =~ ^[0-9a-f-]{36}$ ]] || { echo "deploy-ratings-collector.sh: could not find or create the D1 database $db_name" >&2; exit 1; }
sed -i "s/DEPLOY_SCRIPT_FILLS_THIS_IN/$id/" wrangler.toml

wr d1 execute "$db_name" --remote --file schema.sql --config wrangler.toml --yes
wr deploy --config wrangler.toml
secrets="$(wr secret list --config wrangler.toml --format json)"
if ! grep -q '"SALT"' <<<"$secrets"; then
  openssl rand -hex 32 | wr secret put SALT --config wrangler.toml
fi
curl -fsS --max-time 20 "$health" >/dev/null && echo "collector deployed: $health answers" \
  || echo "deploy-ratings-collector.sh: deployed, but $health does not answer yet (a new custom domain can take a few minutes)" >&2

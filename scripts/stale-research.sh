#!/usr/bin/env bash
# List research docs under docs/ whose "As of: YYYY-MM-DD" line is older than --days (default 30).
# Always exits 0: a time-based failure would break a check on a calendar date.
set -uo pipefail

days=30
while [ $# -gt 0 ]; do
  case "$1" in
    --days) [ $# -ge 2 ] || { echo "stale-research: --days needs a number" >&2; exit 0; }; shift; days="$1" ;;
    --days=*) days="${1#--days=}" ;;
    *) echo "stale-research: unknown argument $1" >&2; exit 0 ;;
  esac
  shift
done
case "$days" in
  ''|*[!0-9]*) echo "stale-research: --days needs a number, got '$days'" >&2; exit 0 ;;
esac

repo=$(cd "$(dirname "$0")/.." && pwd)
today=$(date +%s)
today_days=$(( today / 86400 ))

# Portable date-to-epoch-days: GNU date first, BSD date second.
to_days() {
  local stamp
  stamp=$(date -u -d "$1" +%s 2>/dev/null) || stamp=$(date -u -j -f "%Y-%m-%d" "$1" +%s 2>/dev/null) || return 1
  echo $(( stamp / 86400 ))
}

find "$repo/docs" -name '*.md' -print0 2>/dev/null | sort -z | while IFS= read -r -d '' file; do
  stamp=$(grep -m1 -E '^[[:space:]]*As of:[[:space:]]*[0-9]{4}-[0-9]{2}-[0-9]{2}' "$file" 2>/dev/null | sed -E 's/.*As of:[[:space:]]*([0-9]{4}-[0-9]{2}-[0-9]{2}).*/\1/' || true)
  [ -n "$stamp" ] || continue
  then=$(to_days "$stamp") || continue
  age=$(( today_days - then ))
  if [ "$age" -gt "$days" ] || { [ "$days" -eq 0 ] && [ "$age" -ge 0 ]; }; then
    rel="${file#"$repo"/}"
    echo "stale: $rel (as of $stamp, $age days)"
  fi
done
exit 0

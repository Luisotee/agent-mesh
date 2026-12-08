#!/bin/sh
# inside.sh: runs collect.sh, the server-audit skill's inside pass, on the server.
#
#   sh inside.sh <config-paths-file> <ssh command...> > inside.txt
#
# The config paths come from the knowledge store, which an agent may have written, so they never reach a shell as
# words of a command: they are read from the file (one a line), only letters, digits and / . _ - pass, and they go
# to the server in front of the script on stdin. The remote command is always the same.
set -eu

[ $# -ge 2 ] || { echo "usage: sh inside.sh <config-paths-file> <ssh command...>" >&2; exit 2; }
list=$1
shift
[ -r "$list" ] || { echo "inside.sh: cannot read $list" >&2; exit 2; }
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

LC_ALL=C
configs=""
while IFS= read -r p || [ -n "$p" ]; do
	case "$p" in
		'') continue ;;
		*[!A-Za-z0-9/._-]*) printf 'inside.sh: left out (characters not allowed): %s\n' "$(printf '%s' "$p" | tr -c '[:print:]' '?')" >&2 ;;
		/*) configs="$configs $p" ;;
		*) printf 'inside.sh: left out (not an absolute path): %s\n' "$p" >&2 ;;
	esac
done < "$list"

{ printf "AUDIT_CONFIGS='%s'\n" "${configs# }"; cat "$here/collect.sh"; } | "$@" 'sudo -n sh -s'

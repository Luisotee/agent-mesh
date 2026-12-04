#!/bin/sh
# outside.sh ADDRESS OUTDIR: the server-audit skill's outside pass, run on the auditor's own machine as an attacker
# would see the server: nmap (every TCP port, the common UDP ones, then versions), ssh-audit on each SSH port,
# testssl.sh on each TLS port, nuclei on each web port (exposed panels, misconfigurations, known CVEs; the DoS,
# intrusive and brute-force templates are left out). The raw output of each tool goes to OUTDIR.
#
# ADDRESS is read from the knowledge store by the agent at run time; it is an argument and is never written to a
# repo. It refuses an address that is one of this machine's own, and anything that is not a name or an IP.
#
# Tools (nothing is installed on the system; a tool that cannot run is "not checked" in the output, never "fine"):
#   nmap 7.98, testssl.sh 3.2 (the 3.2.5 release) and nuclei v3.11.1: Docker images pinned by digest.
#   ssh-audit 3.9.0: `uvx`, in uv's cache.
# Nuclei's templates are cached in $OUTSIDE_CACHE (default ~/.cache/agent-mesh/server-audit) between runs.
#
# POSIX sh only.

NMAP_IMG=instrumentisto/nmap@sha256:96f6ed194519b62421a1a1c57809e65a7f94d2aa1c8c25676f247e5e148c0827
TESTSSL_IMG=ghcr.io/testssl/testssl.sh@sha256:3016ddbe55c426d25a68364be6a19f7cb91cde335cb7b094df70ec67d6214ce4
NUCLEI_IMG=projectdiscovery/nuclei@sha256:582d5546902e67052097cb2d07296c642d50a1afc5e44623cb038845df9a32eb
SSHAUDIT_VER=3.9.0

have() { command -v "$1" >/dev/null 2>&1; }
say() { printf '%s\n' "$*"; }
section() { printf '\n== %s ==\n' "$1"; }
skip() { printf '(%s)\n' "$1"; }

[ "$#" = 2 ] || { echo "usage: outside.sh ADDRESS OUTDIR" >&2; exit 2; }
ADDR=$1
OUT=$2
case "$ADDR" in
	"" | -* | *[!A-Za-z0-9.:-]*) echo "outside.sh: the address must be a name or an IP (not starting with a dash)" >&2; exit 2 ;;
esac
have docker || { echo "outside.sh: docker is needed (nmap, testssl and nuclei run as pinned images)" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "outside.sh: docker does not answer" >&2; exit 2; }

# never scan this machine: its own addresses (and loopback) are refused
if have getent; then
	resolved=$(getent ahosts "$ADDR" 2>/dev/null | awk '{print $1}' | sort -u)
	mine=$( { have ip && ip -o addr 2>/dev/null | awk '{print $4}' | cut -d/ -f1; echo 127.0.0.1; echo ::1; } | sort -u)
	for a in $resolved; do
		if printf '%s\n' "$mine" | grep -qxF "$a"; then echo "outside.sh: $ADDR is this machine: refused" >&2; exit 2; fi
	done
fi

mkdir -p "$OUT" || exit 2
OUT=$(cd "$OUT" && pwd)
CACHE=${OUTSIDE_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/agent-mesh/server-audit}
mkdir -p "$CACHE"

section tools
pulled=""
for img in "$NMAP_IMG" "$TESTSSL_IMG" "$NUCLEI_IMG"; do
	if ! docker image inspect "$img" >/dev/null 2>&1; then
		if docker pull -q "$img" >/dev/null 2>&1; then pulled="$pulled ${img%%@*}"; else skip "could not pull ${img%%@*}: its pass is not checked"; fi
	fi
done
say "pulled by this run:${pulled:- nothing (all already present)}"
if have uvx; then say "ssh-audit $SSHAUDIT_VER: through uvx (uv's cache)"; else skip "uvx not installed: ssh-audit is not checked"; fi

nmap_run() { docker run --rm -v "$OUT:/out" "$NMAP_IMG" "$@"; }

section nmap-tcp
if docker image inspect "$NMAP_IMG" >/dev/null 2>&1; then
	nmap_run -Pn -sS -p- -T4 --open -oA /out/nmap-tcp "$ADDR" 2>&1 | grep -E '^(PORT|[0-9]+/|Nmap scan|Host is|All )' 
	ports=$(grep '^Host:.*Ports:' "$OUT/nmap-tcp.gnmap" 2>/dev/null | sed 's/.*Ports: //' | tr ',' '\n' | awk -F/ '$2 ~ /open/ {gsub(/ /,"",$1); print $1}' | paste -sd, -)
	if [ -n "$ports" ]; then
		section nmap-versions
		nmap_run -Pn -sV -p "$ports" -oA /out/nmap-sv "$ADDR" 2>&1 | grep -E '^(PORT|[0-9]+/|Service Info)'
	else
		skip "no open TCP port was found (or the host did not answer: see nmap-tcp.nmap)"
	fi
	section nmap-udp
	skip "UDP: the 50 most common ports only; open|filtered is not open"
	nmap_run -Pn -sU --top-ports 50 -T4 --max-retries 1 --open -oA /out/nmap-udp "$ADDR" 2>&1 | grep -E '^(PORT|[0-9]+/|All )'
else
	skip "nmap not run: its image is missing"
	ports=""
fi

# ports whose nmap service name matches a pattern
svc_ports() {
	[ -s "$OUT/nmap-sv.gnmap" ] || return 0
	grep '^Host:.*Ports:' "$OUT/nmap-sv.gnmap" | sed 's/.*Ports: //' | tr ',' '\n' | sed 's/^ *//' \
		| awk -F/ -v re="$1" '$2 == "open" && $3 == "tcp" && $5 ~ re {print $1}'
}

section ssh-audit
if have uvx; then
	found=0
	for p in $(svc_ports '^ssh$'); do
		found=1
		say "-- port $p"
		uvx --quiet --from "ssh-audit==$SSHAUDIT_VER" ssh-audit -n -p "$p" "$ADDR" >"$OUT/ssh-audit-$p.txt" 2>&1
		grep -E '^\(|^# |\[(fail|warn)\]' "$OUT/ssh-audit-$p.txt" | head -n 60
	done
	[ "$found" = 1 ] || skip "no SSH port found by nmap -sV"
else
	skip "ssh-audit not run: uvx missing"
fi

section testssl
found=0
for p in $(svc_ports 'ssl|https'); do
	found=1
	say "-- port $p"
	docker run --rm "$TESTSSL_IMG" --quiet --color 0 --warnings off "$ADDR:$p" >"$OUT/testssl-$p.txt" 2>&1
	grep -E 'NOT ok|VULNERABLE|expired|expires|self-signed|weak|deprecated|TLS 1 |SSLv|Protocols|HSTS|Overall' "$OUT/testssl-$p.txt" | head -n 60
done
[ "$found" = 1 ] || skip "no TLS port found by nmap -sV"

section nuclei
# web ports only: plain http services, and TLS ports whose service is http (nmap names them `ssl|http`); a TLS
# port of another service (a database, a mail server) is not a web target
: >"$OUT/nuclei-targets.txt"
tls_web=$(svc_ports 'ssl[|]http|^https')
for p in $(svc_ports '^http'); do
	if printf '%s\n' "$tls_web" | grep -qx "$p"; then continue; fi
	printf 'http://%s:%s\n' "$ADDR" "$p" >>"$OUT/nuclei-targets.txt"
done
for p in $tls_web; do printf 'https://%s:%s\n' "$ADDR" "$p" >>"$OUT/nuclei-targets.txt"; done
sort -u "$OUT/nuclei-targets.txt" -o "$OUT/nuclei-targets.txt"
if [ -s "$OUT/nuclei-targets.txt" ]; then
	docker run --rm -v "$CACHE:/root" -v "$OUT:/out" "$NUCLEI_IMG" -l /out/nuclei-targets.txt \
		-tags exposure,panel,cve,misconfig -exclude-tags dos,intrusive,bruteforce -rl 50 -silent -nc -o /out/nuclei.txt >/dev/null 2>"$OUT/nuclei.err"
	if [ -s "$OUT/nuclei.txt" ]; then head -n 100 "$OUT/nuclei.txt"; else skip "nuclei found nothing (or did not run: see nuclei.err)"; fi
else
	skip "no web port found by nmap -sV"
fi

# the nmap and nuclei containers ran as root: give the files back
if docker image inspect "$NMAP_IMG" >/dev/null 2>&1; then
	docker run --rm -v "$OUT:/out" -v "$CACHE:/cache" --entrypoint chown "$NMAP_IMG" -R "$(id -u):$(id -g)" /out /cache >/dev/null 2>&1
fi

section finished
say "raw output in $OUT: $(find "$OUT" -maxdepth 1 -type f -exec basename {} \; | sort | tr '\n' ' ')"

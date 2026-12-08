#!/bin/sh
# collect.sh: the server-audit skill's inside pass. It READS a host's security state, with the standard tools where
# there is one, and prints sections (`== name ==`). It changes nothing on the host: every tool runs from one temp dir
# that is removed on every exit, and nothing is installed. No secret is printed: no key bodies (fingerprints only),
# no password hashes, no environment; a final filter masks `password=…`-style values, `scheme://user:pass@` and PEM
# blocks as a second line of defence.
#
# Run it as root over ssh, the script on stdin (a root run is what the tools need; a non-root run skips them):
#   sh inside.sh <file of config paths> ssh <host> > inside.txt
# AUDIT_CONFIGS (set by inside.sh): config files of the services the knowledge store names; never keys or .env.
#
# Tools (each pinned by version and sha256, fetched from its release page; a failed download or hash is "not checked"):
#   Lynis 3.1.7, Trivy 0.76.2 (rootfs and every running image), docker-bench-security (a pinned commit, when Docker runs).
# The only network use is that download. A section that did not run says so: "not checked", never "fine".
#
# POSIX sh only. Every command is guarded by `have`, so a host without it gets a "not installed" line.

LC_ALL=C
PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"
export LC_ALL PATH
umask 077

LYNIS_VER=3.1.7
LYNIS_URL="https://github.com/CISOfy/lynis/archive/refs/tags/$LYNIS_VER.tar.gz"
LYNIS_SHA=48d829d0dc2c583a3e838cc09a7190b69a3af844bcb913c7cf9c0226b04b95c5
TRIVY_VER=0.76.2
TRIVY_BASE="https://github.com/aquasecurity/trivy/releases/download/v$TRIVY_VER"
TRIVY_SHA_64BIT=bc0fc726e017b8927a62b2d3531d7a84ee01769daf5c99ed866dced54089fdbf
TRIVY_SHA_ARM64=ab9d51f86e6a5fb936f605faff6b593ac51bc378fff4d3e8b9d58358b9c367c3
DB_COMMIT=154869da6418089decf7e1ab0cfca0e1cdfc5c49
DB_URL="https://github.com/docker/docker-bench-security/archive/$DB_COMMIT.tar.gz"
DB_SHA=31b29ac13d36a4cfc155bd5c434ca09dad54518da162f860fba1eda2b6aefcc2
# guards (not measurements): the free disk in KB a download needs, the disk and the memory Trivy needs
NEED_KB=300000
TRIVY_NEED_KB=1500000
TRIVY_NEED_MEM_KB=600000

TMP=""
have() { command -v "$1" >/dev/null 2>&1; }
section() { printf '\n== %s ==\n' "$1"; }
skip() { printf '(%s)\n' "$1"; }
is_root() { [ "$(id -u 2>/dev/null)" = 0 ]; }
bounded() { s=$1; shift; if have timeout; then timeout "$s" "$@"; else "$@"; fi; }
cleanup() { [ -n "$TMP" ] && rm -rf "$TMP"; TMP=""; }

# show_capped N TEXT: the first N lines of captured output, and a line saying so when it was cut.
show_capped() {
	printf '%s\n' "$2" | head -n "$1"
	[ "$(printf '%s\n' "$2" | grep -c '')" -gt "$1" ] && skip "truncated at $1 lines"
	return 0
}

# NOPASSWD (a sudoers keyword, not a secret) is set aside while the filter runs: `PASSWD:` inside it would match.
redact() {
	sed -E \
		-e 's#NOPASSWD#NOPAS%SWD#g' \
		-e 's#(://[^/:@[:space:]]+):[^/@[:space:]]+@#\1:[redacted]@#g' \
		-e 's#([Pp][Aa][Ss][Ss]([Ww][Oo][Rr][Dd]|[Ww][Dd])?|[Ss][Ee][Cc][Rr][Ee][Tt]|[Tt][Oo][Kk][Ee][Nn]|[Aa][Pp][Ii][_-]?[Kk][Ee][Yy]|[Pp][Rr][Ii][Vv][Aa][Tt][Ee][_-]?[Kk][Ee][Yy])([A-Za-z0-9_-]*[[:space:]]*=[[:space:]]*)[^[:space:]]+#\1\3[redacted]#g' \
		-e 's#([Pp][Aa][Ss][Ss]([Ww][Oo][Rr][Dd]|[Ww][Dd])?|[Ss][Ee][Cc][Rr][Ee][Tt]|[Tt][Oo][Kk][Ee][Nn]|[Aa][Pp][Ii][_-]?[Kk][Ee][Yy]|[Pp][Rr][Ii][Vv][Aa][Tt][Ee][_-]?[Kk][Ee][Yy])([A-Za-z0-9_-]*:[[:space:]]+)[^[:space:]]+#\1\3[redacted]#g' \
		-e 's#([Pp][Aa][Ss][Ss]([Ww][Oo][Rr][Dd]|[Ww][Dd])?|[Ss][Ee][Cc][Rr][Ee][Tt]|[Tt][Oo][Kk][Ee][Nn]|[Aa][Pp][Ii][_-]?[Kk][Ee][Yy]|[Pp][Rr][Ii][Vv][Aa][Tt][Ee][_-]?[Kk][Ee][Yy])([A-Za-z0-9_-]*:)[^/[:space:]][^[:space:]]*#\1\3[redacted]#g' \
		-e 's#\$(1|2[abxy]?|5|6|7|y|gy|apr1|argon2id|argon2i|argon2d)\$[A-Za-z0-9./+=$,]{16,}#[redacted hash]#g' \
		-e 's#NOPAS%SWD#NOPASSWD#g' | awk '
		/-----BEGIN [A-Z ]*PRIVATE KEY-----/ { print "[pem block redacted]"; if ($0 !~ /-----END/) pem = 1; next }
		pem { if ($0 ~ /-----END [A-Z ]*PRIVATE KEY-----/) pem = 0; next }
		{ print }
		END { if (pem) print "(a private-key block had no end line: the rest of the output is withheld)" }'
}

# fetch URL SHA256 OUT: a download that is kept only when its sha256 is the pinned one.
fetch() {
	if have curl; then curl -fsSL --max-time 180 -o "$3" "$1" 2>/dev/null || return 1
	elif have wget; then wget -q -T 180 -O "$3" "$1" 2>/dev/null || return 1
	else return 1; fi
	have sha256sum || return 1
	[ "$(sha256sum "$3" | awk '{print $1}')" = "$2" ]
}

# have_work: the temp dir exists and this is root, else say so ("not checked").
have_work() {
	if [ -n "$TMP" ] && is_root; then return 0; fi
	skip "not run: needs root and the temp dir"
	return 1
}

free_kb() { df -Pk "${TMP:-/var/tmp}" 2>/dev/null | awk 'NR==2 {print $4}'; }

meta() {
	section meta
	date -u '+utc %Y-%m-%dT%H:%M:%SZ' 2>/dev/null
	printf 'user: uid=%s\n' "$(id -u 2>/dev/null)"
	have hostname && printf 'hostname: %s\n' "$(hostname 2>/dev/null)"
	uname -srm 2>/dev/null
	grep -E '^(PRETTY_NAME|VERSION_ID)=' /etc/os-release 2>/dev/null
	have uptime && uptime 2>/dev/null
	if [ -e /var/run/reboot-required ] || [ -e /run/reboot-required ]; then
		echo "reboot-required: yes"
		cat /var/run/reboot-required.pkgs 2>/dev/null
	else
		echo "reboot-required: no"
	fi
	echo "-- disk before (df -h /)"
	df -h / 2>/dev/null | tail -n 1
	is_root || skip "needs root: the tools below are not run and root-only reads are skipped"
}

workdir() {
	section workdir
	TMP=$(mktemp -d /var/tmp/mesh-audit.XXXXXX 2>/dev/null) || { TMP=""; skip "could not make a temp dir under /var/tmp: the tools are not run"; return; }
	chmod 700 "$TMP"
	kb=$(free_kb)
	printf 'temp dir: %s (free: %s KB)\n' "$TMP" "${kb:-unknown}"
	if [ -z "$kb" ] || [ "$kb" -lt "$NEED_KB" ]; then
		rm -rf "$TMP"; TMP=""
		skip "less than ${NEED_KB} KB free under /var/tmp: the tools are not run"
	fi
}

listening() {
	section listening-sockets
	if have ss; then
		ss -H -tulpn 2>/dev/null || ss -H -tuln 2>/dev/null || skip "ss failed: listening sockets not checked"
		is_root || skip "needs root: process names of other users' sockets are hidden"
	elif have netstat; then
		netstat -tuln 2>/dev/null || skip "netstat failed: listening sockets not checked"
	else
		skip "neither ss nor netstat is installed"
	fi
}

firewall() {
	section firewall
	found=0
	if have ufw; then found=1; echo "-- ufw"; ufw status verbose 2>/dev/null || skip "needs root"; fi
	if have nft; then found=1; echo "-- nft"; if out=$(nft list ruleset 2>/dev/null); then show_capped 120 "$out"; else skip "needs root"; fi; fi
	if have iptables; then
		found=1
		echo "-- iptables policies and the INPUT chain"
		iptables -S 2>/dev/null | grep -E '^-P|^-A INPUT' | head -n 60 || skip "needs root"
	fi
	if have firewall-cmd; then found=1; echo "-- firewalld"; firewall-cmd --list-all 2>/dev/null || skip "firewalld not running, or needs root"; fi
	[ "$found" = 1 ] || skip "no firewall tool found"
	have fail2ban-client && { echo "-- fail2ban"; fail2ban-client status 2>/dev/null || skip "needs root or not running"; }
}

sshd_config() {
	section sshd
	if have sshd; then
		sshd -T 2>/dev/null | grep -E '^(port|listenaddress|permitrootlogin|passwordauthentication|kbdinteractiveauthentication|pubkeyauthentication|permitemptypasswords|x11forwarding|allowtcpforwarding|allowagentforwarding|maxauthtries|logingracetime|clientaliveinterval|allowusers|allowgroups|denyusers|usepam|authenticationmethods|authorizedkeysfile|authorizedkeyscommand) ' \
			|| skip "needs root: sshd -T could not read the effective config"
	else
		skip "sshd not installed"
	fi
}

sudoers() {
	section sudoers
	echo "-- rules without a password (NOPASSWD or !authenticate; comments left out)"
	if [ -r /etc/sudoers ]; then
		out=$(grep -rHnE 'NOPASSWD|!authenticate' /etc/sudoers /etc/sudoers.d 2>/dev/null | grep -vE ':[0-9]+:[[:space:]]*#')
		if [ -n "$out" ]; then printf '%s\n' "$out"; else echo "(none found)"; fi
	else
		skip "needs root: /etc/sudoers is mode 0440"
	fi
}

authorized_keys() {
	section authorized-keys
	have ssh-keygen || { skip "ssh-keygen not installed: key files not listed"; return; }
	for f in /root/.ssh/authorized_keys /root/.ssh/authorized_keys2 /home/*/.ssh/authorized_keys /home/*/.ssh/authorized_keys2 /etc/ssh/authorized_keys.d/*; do
		[ -f "$f" ] || continue
		printf -- '-- %s (mode %s)\n' "$f" "$(stat -c %a "$f" 2>/dev/null || echo unknown)"
		ssh-keygen -l -f "$f" 2>/dev/null || skip "could not read it"
		printf 'keys without options: %s\n' "$(grep -vE '^[[:space:]]*(#|$)' "$f" 2>/dev/null | grep -cE '^(ssh-|ecdsa-|sk-)')"
	done
	is_root || skip "needs root: other users' authorized_keys are not readable"
	skip "not covered: homes outside /home, and an AuthorizedKeysFile or AuthorizedKeysCommand other than the usual: see the sshd section"
}

services() {
	section services
	have systemctl || { skip "systemctl not installed"; return; }
	echo "-- running"
	systemctl list-units --type=service --state=running --no-legend --no-pager --plain --full 2>/dev/null | awk '{print $1}'
	echo "-- failed"
	systemctl list-units --state=failed --no-legend --no-pager --plain --full 2>/dev/null | awk '{print $1}'
}

schedules() {
	section cron-and-timers
	echo "-- systemd timers"
	if have systemctl; then systemctl list-timers --all --no-legend --no-pager 2>/dev/null | awk '{print $NF, "(next:", $1, $2")"}' | head -n 60; else skip "systemctl not installed"; fi
	echo "-- /etc/crontab and /etc/cron.d (comments left out)"
	for f in /etc/crontab /etc/cron.d/*; do [ -f "$f" ] && { printf '# %s\n' "$f"; grep -vE '^[[:space:]]*(#|$)' "$f" 2>/dev/null; }; done
	echo "-- cron.hourly/daily/weekly/monthly (names)"
	ls /etc/cron.hourly /etc/cron.daily /etc/cron.weekly /etc/cron.monthly 2>/dev/null
	echo "-- user crontabs (users with one; the commands are shown, secrets are masked)"
	if is_root; then
		cut -d: -f1 /etc/passwd 2>/dev/null | while read -r u; do
			out=$(crontab -l -u "$u" 2>/dev/null | grep -vE '^[[:space:]]*(#|$)')
			if [ -n "$out" ]; then printf '# %s\n%s\n' "$u" "$out"; fi
		done
	else
		skip "needs root: other users' crontabs"
	fi
}

updates() {
	section automatic-updates
	if have apt-get; then
		echo "-- apt periodic settings"
		cat /etc/apt/apt.conf.d/20auto-upgrades 2>/dev/null || echo "no 20auto-upgrades file"
		have apt-config && apt-config dump 2>/dev/null | grep -E '^(APT::Periodic::(Update-Package-Lists|Unattended-Upgrade)|Unattended-Upgrade::(Allowed-Origins|Automatic-Reboot|Remove-Unused))' | head -n 20
		echo "-- timers and the last run"
		have systemctl && systemctl is-enabled apt-daily.timer apt-daily-upgrade.timer 2>/dev/null
		tail -n 8 /var/log/unattended-upgrades/unattended-upgrades.log 2>/dev/null || skip "no unattended-upgrades log, or needs root"
		echo "-- pending upgrades (simulated; nothing is installed; as of the last apt update, which this does not run)"
		[ -d /var/lib/apt/lists ] && printf 'apt lists last changed: %s\n' "$(stat -c %y /var/lib/apt/lists 2>/dev/null | cut -d. -f1)"
		if sim=$(apt-get -s -o Debug::NoLocking=1 dist-upgrade 2>/dev/null); then
			up=$(printf '%s\n' "$sim" | grep '^Inst ')
			printf 'total: %s\n' "$(printf '%s\n' "$up" | grep -c '^Inst')"
			echo "-- of them from a security pocket"
			printf '%s\n' "$up" | grep -i -- '-security' | awk '{print $2, $3, $4}'
		else
			skip "the upgrade simulation failed: pending upgrades not checked"
		fi
		have pro && { echo "-- ubuntu pro security status"; pro security-status 2>/dev/null | head -n 20; }
	elif have dnf; then
		echo "-- dnf-automatic"
		systemctl is-enabled dnf-automatic.timer dnf-automatic-install.timer 2>/dev/null
		echo "-- security advisories (cached metadata, no refresh)"
		if out=$(dnf -C -q updateinfo list security 2>/dev/null); then show_capped 60 "$out"; else skip "no cached dnf metadata: advisories not checked"; fi
	else
		skip "no known package manager (apt, dnf)"
	fi
}

containers() {
	section containers
	if have docker; then
		docker ps --format '{{.Names}}	{{.Image}}	{{.Ports}}	{{.Status}}' 2>/dev/null || { skip "docker is installed but not readable by this user"; return; }
		echo "-- per container: privileged, network and pid mode, user, capabilities, devices, binds and mounts (the environment is never read)"
		for c in $(docker ps -q 2>/dev/null); do
			docker inspect --format '{{.Name}} privileged={{.HostConfig.Privileged}} network={{.HostConfig.NetworkMode}} pid={{.HostConfig.PidMode}} user={{.Config.User}} capadd={{.HostConfig.CapAdd}} devices={{.HostConfig.Devices}} binds={{.HostConfig.Binds}} mounts={{.HostConfig.Mounts}}' "$c" 2>/dev/null
		done
		echo "-- images (created)"
		if out=$(docker images --format '{{.Repository}}:{{.Tag}}	{{.CreatedSince}}' 2>/dev/null); then show_capped 40 "$out"; else skip "docker images could not be read"; fi
	elif have podman; then
		podman ps --format '{{.Names}}	{{.Image}}	{{.Ports}}	{{.Status}}' 2>/dev/null || skip "podman is installed but not readable by this user"
	else
		skip "no container runtime found"
	fi
}

# never_read PATH: a file whose content is a key, a password hash or a credential, by its full path.
never_read() {
	case "$1" in
		/proc/*|/sys/*|/dev/*|*/secrets/*|*/.ssh/*|/root/.*|/home/*/.*) return 0 ;;
	esac
	case "${1##*/}" in
		.env*|*.env|*.pem|*.key|id_*|ssh_host_*_key|shadow*|gshadow*|opasswd*|.pgpass|.netrc|*htpasswd*|*credentials*|*secret*|*password*|*passwd*|*token*|*apikey*|*api_key*|*api-key*|*.p12|*.pfx|*.jks|*.keystore) return 0 ;;
	esac
	return 1
}

# The name given and the file it resolves to are both checked: whoever can write a project's folder can make its
# compose file a link to /etc/shadow, which root would follow.
configs() {
	section service-configs
	if [ -z "${AUDIT_CONFIGS:-}" ]; then skip "AUDIT_CONFIGS is empty: no service config was named by the knowledge store"; return; fi
	set -f # the names are split on spaces, never expanded as patterns
	for f in $AUDIT_CONFIGS; do
		real=$(readlink -f "$f" 2>/dev/null) || real=""
		if [ -z "$real" ] || [ ! -f "$real" ] || [ ! -r "$real" ]; then skip "$f: not a readable file"; continue; fi
		if never_read "$f" || never_read "$real"; then skip "$f: a key, .env, password or credentials file is never read"; continue; fi
		printf -- '-- %s (mode %s)\n' "$f" "$(stat -c %a "$real" 2>/dev/null)"
		[ "$real" = "$f" ] || printf '(resolves to %s)\n' "$real"
		grep -vE '^[[:space:]]*(#|$)' "$real" 2>/dev/null | head -n 200
	done
	set +f
}

lynis() {
	section lynis
	have_work || return
	fetch "$LYNIS_URL" "$LYNIS_SHA" "$TMP/lynis.tgz" || { skip "lynis $LYNIS_VER not run: the download or its sha256 failed"; return; }
	tar -xzf "$TMP/lynis.tgz" -C "$TMP" --no-same-owner 2>/dev/null || { skip "lynis not run: could not unpack it"; return; }
	(cd "$TMP/lynis-$LYNIS_VER" && bounded 900 sh ./lynis audit system --quiet --no-colors --no-log \
		--report-file "$TMP/lynis.dat" >/dev/null 2>&1)
	rc=$?
	[ -s "$TMP/lynis.dat" ] || { skip "lynis not run: no report came out (exit $rc)"; return; }
	printf 'lynis %s, exit %s\n' "$LYNIS_VER" "$rc"
	grep -E '^hardening_index=' "$TMP/lynis.dat"
	grep -E '^warning\[\]=' "$TMP/lynis.dat" | head -n 60
	grep -E '^suggestion\[\]=' "$TMP/lynis.dat" | head -n 100
}

trivy() {
	section trivy
	have_work || return
	case "$(uname -m)" in
		x86_64) arch=64bit; sha=$TRIVY_SHA_64BIT ;;
		aarch64|arm64) arch=ARM64; sha=$TRIVY_SHA_ARM64 ;;
		*) skip "trivy not run: no build for $(uname -m)"; return ;;
	esac
	kb=$(free_kb); mem=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo 2>/dev/null)
	if [ -z "$kb" ] || [ "$kb" -lt "$TRIVY_NEED_KB" ] || [ -z "$mem" ] || [ "$mem" -lt "$TRIVY_NEED_MEM_KB" ]; then
		skip "trivy not run: needs ${TRIVY_NEED_KB} KB of disk and ${TRIVY_NEED_MEM_KB} KB of free memory (have ${kb:-?} and ${mem:-?}): scan the images from the auditor's machine instead"
		return
	fi
	fetch "$TRIVY_BASE/trivy_${TRIVY_VER}_Linux-$arch.tar.gz" "$sha" "$TMP/trivy.tgz" || { skip "trivy $TRIVY_VER not run: the download or its sha256 failed"; return; }
	mkdir "$TMP/trivy-bin"
	tar -xzf "$TMP/trivy.tgz" -C "$TMP/trivy-bin" --no-same-owner trivy 2>/dev/null || { skip "trivy not run: could not unpack it"; return; }
	T="$TMP/trivy-bin/trivy"
	mkdir -p "$TMP/tmp"
	export TMPDIR="$TMP/tmp" TRIVY_CACHE_DIR="$TMP/trivy-cache" TRIVY_DISABLE_TELEMETRY=1 TRIVY_NO_PROGRESS=1
	echo "-- root filesystem (vulnerabilities, HIGH and CRITICAL; Trivy's secret scanner is off so no secret is printed)"
	out=$(bounded 900 "$T" rootfs --scanners vuln --severity HIGH,CRITICAL --quiet --skip-dirs "/proc,/sys,/dev,/run,/var/lib/docker,$TMP" / 2>&1 </dev/null); rc=$?
	[ "$rc" = 0 ] || skip "trivy rootfs exited $rc (124: timed out, 137: killed for memory): the result may be partial"
	show_capped 150 "$out"
	if have docker; then
		for img in $(docker ps --format '{{.Image}}' 2>/dev/null | sort -u); do
			printf -- '-- image %s\n' "$img"
			out=$(bounded 900 "$T" image --scanners vuln --severity HIGH,CRITICAL --quiet "$img" 2>&1 </dev/null); rc=$?
			[ "$rc" = 0 ] || skip "trivy image exited $rc: partial"
			show_capped 80 "$out"
		done
	fi
}

dockerbench() {
	section docker-bench-security
	have docker || { skip "docker not installed: not run"; return; }
	have_work || return
	docker ps -q >/dev/null 2>&1 || { skip "docker is not running: not run"; return; }
	fetch "$DB_URL" "$DB_SHA" "$TMP/db.tgz" || { skip "docker-bench-security not run: the download or its sha256 failed"; return; }
	tar -xzf "$TMP/db.tgz" -C "$TMP" --no-same-owner 2>/dev/null || { skip "docker-bench-security not run: could not unpack it"; return; }
	out=$(cd "$TMP/docker-bench-security-$DB_COMMIT" && bounded 600 sh ./docker-bench-security.sh -b -p -l "$TMP/db.log" 2>&1 </dev/null); rc=$?
	[ "$rc" = 0 ] || skip "docker-bench-security exited $rc: partial"
	printf '%s\n' "$out" | grep -E '\[WARN\]|Checks:|Score:' | head -n 120
}

cleanup_report() {
	section cleanup
	if [ -n "$TMP" ]; then
		d=$TMP
		cleanup
		if [ -e "$d" ]; then echo "temp dir $d: STILL THERE after removal"; else echo "temp dir $d: removed"; fi
	else
		echo "no temp dir was made"
	fi
	echo "installed on the host: nothing (tools ran from the temp dir)"
	echo "-- disk after (df -h /)"
	df -h / 2>/dev/null | tail -n 1
}

main() {
	meta
	workdir
	listening
	firewall
	sshd_config
	sudoers
	authorized_keys
	services
	schedules
	updates
	containers
	configs
	lynis
	trivy
	dockerbench
	cleanup_report
	section end
	echo "collector finished"
}

# main runs in the pipeline's subshell, which does not inherit traps: they are set there, so the temp dir goes on every exit.
( trap cleanup EXIT; trap 'cleanup; exit 1' HUP INT TERM; main ) 2>&1 | redact

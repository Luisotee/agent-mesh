#!/bin/sh
# collect.sh: the server-audit skill's collector. It READS a host's security-relevant state and prints it as
# sections (`== name ==`). It changes nothing and prints no secret: no key bodies (fingerprints only), no
# password hashes, no environment, no file contents beyond config lines that hold none. A final filter masks
# `password=…`-style values, `scheme://user:pass@` and PEM blocks as a second line of defence.
#
# Run it as root where it can (a non-root run skips what needs root and says "needs root"; a skipped section is
# "not checked", never "fine"):
#   ssh <host> 'sh -s' < collect.sh              # a normal key: the script travels on stdin
#   ssh -i <audit-key> <host>                    # a restricted key: its forced command runs the installed copy
# COLLECT_ROOT prefixes every file path read (the tests point it at a fixture tree); unset it on a real host.
#
# Nothing leaves the host: the one connection is `openssl s_client` to 127.0.0.1, for a certificate's expiry.
#
# POSIX sh only. Every command is guarded by `have`, so a host without it gets a "not installed" line.

LC_ALL=C
# a non-root ssh session often lacks the sbin dirs: without them sshd, ufw, nft, sysctl would read as "not installed"
[ -n "${COLLECT_ROOT:-}" ] || PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin" # not under a test root: it keeps the test PATH
export LC_ALL PATH
ROOT=${COLLECT_ROOT:-}

have() { command -v "$1" >/dev/null 2>&1; }
section() { printf '\n== %s ==\n' "$1"; }
skip() { printf '(%s)\n' "$1"; }
is_root() { [ "$(id -u 2>/dev/null)" = 0 ]; }
# bounded: a command that hangs (a stuck NFS mount under find) ends after $1 seconds when timeout exists.
bounded() { s=$1; shift; if have timeout; then timeout "$s" "$@"; else "$@"; fi; }
# capped N SECONDS cmd...: at most N lines of a command's output, and a line saying so when it was cut or timed out,
# so a partial list never looks complete.
capped() {
	n=$1; t=$2; shift 2
	out=$(bounded "$t" "$@" 2>/dev/null); rc=$?
	[ -n "$out" ] && printf '%s\n' "$out" | head -n "$n"
	[ "$(printf '%s' "$out" | grep -c '')" -gt "$n" ] && skip "truncated at $n lines"
	[ "$rc" = 124 ] && skip "timed out after ${t}s: the list is partial"
	return 0
}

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
		-e 's#NOPAS%SWD#NOPASSWD#g' | awk '
		/-----BEGIN [A-Z ]*PRIVATE KEY-----/ { print "[pem block redacted]"; if ($0 !~ /-----END/) pem = 1; next }
		pem { if ($0 ~ /-----END [A-Z ]*PRIVATE KEY-----/) pem = 0; next }
		{ print }
		END { if (pem) print "(a private-key block had no end line: the rest of the output is withheld)" }'
}

meta() {
	section meta
	date -u '+utc %Y-%m-%dT%H:%M:%SZ' 2>/dev/null
	printf 'user: uid=%s\n' "$(id -u 2>/dev/null)"
	have hostname && printf 'hostname: %s\n' "$(hostname 2>/dev/null)"
	uname -srm 2>/dev/null
	if [ -r "$ROOT/etc/os-release" ]; then grep -E '^(PRETTY_NAME|VERSION_ID)=' "$ROOT/etc/os-release"; fi
	have uptime && uptime 2>/dev/null
	if [ -e "$ROOT/var/run/reboot-required" ] || [ -e "$ROOT/run/reboot-required" ]; then
		echo "reboot-required: yes"
		cat "$ROOT/var/run/reboot-required.pkgs" 2>/dev/null
	else
		echo "reboot-required: no"
	fi
}

listening() {
	section listening-sockets
	if have ss; then
		ss -H -tulpn 2>/dev/null || ss -H -tuln 2>/dev/null || skip "ss failed (too old for -H?): listening sockets not checked"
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
		echo "-- iptables policies"
		iptables -S 2>/dev/null | grep -E '^-P' || skip "needs root"
	fi
	if have firewall-cmd; then found=1; echo "-- firewalld"; firewall-cmd --list-all 2>/dev/null || skip "firewalld not running, or needs root"; fi
	[ "$found" = 1 ] || skip "no firewall tool found"
	have fail2ban-client && { echo "-- fail2ban"; fail2ban-client status 2>/dev/null || skip "needs root or not running"; }
}

sshd_config() {
	section sshd
	if have sshd; then
		# only the settings that matter, never the host keys or banners
		sshd -T 2>/dev/null | grep -E '^(port|listenaddress|permitrootlogin|passwordauthentication|kbdinteractiveauthentication|pubkeyauthentication|permitemptypasswords|x11forwarding|allowtcpforwarding|allowagentforwarding|maxauthtries|logingracetime|clientaliveinterval|allowusers|allowgroups|denyusers|usepam|authenticationmethods|authorizedkeysfile|authorizedkeyscommand) ' \
			|| skip "needs root: sshd -T could not read the effective config"
	else
		skip "sshd not installed"
	fi
}

accounts() {
	section accounts
	if [ -r "$ROOT/etc/passwd" ]; then
		echo "-- login shells (name uid shell home)"
		awk -F: 'NF >= 7 && $7 !~ /(nologin|false|sync|shutdown|halt)$/ {print $1, $3, ($7 == "" ? "/bin/sh(default)" : $7), $6}' "$ROOT/etc/passwd"
		echo "-- uid 0 accounts"
		awk -F: '$3 == 0 {print $1}' "$ROOT/etc/passwd"
	fi
	if [ -r "$ROOT/etc/shadow" ]; then
		echo "-- accounts with an empty password (names only)"
		awk -F: '$2 == "" {print $1}' "$ROOT/etc/shadow"
		echo "-- accounts with a usable password (names only; hashes never printed)"
		awk -F: '$2 !~ /^[!*]/ && $2 != "" {print $1}' "$ROOT/etc/shadow"
	else
		skip "needs root: /etc/shadow not read"
	fi
	if [ -r "$ROOT/etc/group" ]; then
		echo "-- admin groups"
		grep -E '^(sudo|wheel|admin|docker|adm|lxd):' "$ROOT/etc/group"
	fi
	echo "-- sudoers rules without a password (NOPASSWD or !authenticate; comments left out; this audit's own line is shown too: it must be exactly the one SKILL.md installs)"
	if [ -r "$ROOT/etc/sudoers" ]; then
		out=$(grep -rHnE 'NOPASSWD|!authenticate' "$ROOT/etc/sudoers" "$ROOT/etc/sudoers.d" 2>/dev/null | grep -vE ':[0-9]+:[[:space:]]*#')
		if [ -n "$out" ]; then printf '%s\n' "$out"; else echo "(none found)"; fi
	else
		skip "needs root: /etc/sudoers is mode 0440, so its rules were not read"
	fi
}

authorized_keys() {
	section authorized-keys
	# fingerprint, type and comment only: ssh-keygen -l never prints the key body.
	have ssh-keygen || { skip "ssh-keygen not installed: key files not listed"; return; }
	for f in "$ROOT"/root/.ssh/authorized_keys "$ROOT"/root/.ssh/authorized_keys2 "$ROOT"/home/*/.ssh/authorized_keys \
		"$ROOT"/home/*/.ssh/authorized_keys2 "$ROOT"/etc/ssh/authorized_keys.d/*; do
		[ -f "$f" ] || continue
		printf -- '-- %s (mode %s)\n' "${f#"$ROOT"}" "$(stat -c %a "$f" 2>/dev/null || echo 'unknown: stat -c is GNU only')"
		ssh-keygen -l -f "$f" 2>/dev/null || skip "could not read it"
		# options per key (command=, from=, restrict): which keys are limited and which are not
		printf 'keys without options: %s\n' "$(grep -vE '^[[:space:]]*(#|$)' "$f" 2>/dev/null | grep -cE '^(ssh-|ecdsa-|sk-)')"
	done
	is_root || skip "needs root: root's and other users' authorized_keys are not readable, so they are not listed"
	skip "not covered: accounts whose home is outside /home, and any AuthorizedKeysFile or AuthorizedKeysCommand other than ~/.ssh/authorized_keys{,2} and /etc/ssh/authorized_keys.d: see the authorizedkeysfile line of the sshd section"
}

logins() {
	section logins
	have last && { echo "-- last logins"; last -n 10 -w 2>/dev/null || skip "last failed: recent logins not checked"; }
	is_root || skip "needs root (or the adm group): the journal and auth.log may be unreadable, so an empty list below is not 'no failures'"
	if have journalctl; then
		echo "-- failed ssh logins, last 7 days, by source (count source)"
		journalctl --no-pager -q --since '7 days ago' -u ssh -u sshd 2>/dev/null \
			| grep -E 'Failed password|Invalid user|authentication failure' \
			| grep -oE '([0-9]{1,3}\.){3}[0-9]{1,3}' | sort | uniq -c | sort -rn | head -n 10
	elif [ -r "$ROOT/var/log/auth.log" ]; then
		echo "-- failed ssh logins in auth.log, by source (count source)"
		grep -E 'Failed password|Invalid user' "$ROOT/var/log/auth.log" \
			| grep -oE '([0-9]{1,3}\.){3}[0-9]{1,3}' | sort | uniq -c | sort -rn | head -n 10
	fi
}

services() {
	section services
	if have systemctl; then
		echo "-- running"
		systemctl list-units --type=service --state=running --no-legend --no-pager --plain --full 2>/dev/null | awk '{print $1}'
		echo "-- failed"
		systemctl list-units --state=failed --no-legend --no-pager --plain --full 2>/dev/null | awk '{print $1}'
	else
		skip "systemctl not installed"
	fi
}

containers() {
	section containers
	if have docker; then
		docker ps --format '{{.Names}}	{{.Image}}	{{.Ports}}	{{.Status}}' 2>/dev/null || { skip "docker is installed but not readable by this user"; return; }
		echo "-- per container: privileged, network and pid mode, capabilities, devices, binds and mounts (the environment is never read)"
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

packages() {
	section packages
	if have apt-get; then
		echo "-- pending upgrades (simulated; nothing is installed; as of the last apt update, which this does not run)"
		[ -d "$ROOT/var/lib/apt/lists" ] && printf 'apt lists last changed: %s\n' "$(stat -c %y "$ROOT/var/lib/apt/lists" 2>/dev/null | cut -d. -f1)"
		if sim=$(apt-get -s -o Debug::NoLocking=1 dist-upgrade 2>/dev/null); then
			up=$(printf '%s\n' "$sim" | grep '^Inst ')
			printf 'total: %s\n' "$(printf '%s\n' "$up" | grep -c '^Inst')"
			echo "-- of them from a security pocket"
			printf '%s\n' "$up" | grep -i -- '-security' | awk '{print $2, $3, $4}'
		else
			skip "the upgrade simulation failed (broken package state or unreadable lists): pending upgrades not checked"
		fi
		if [ -r "$ROOT/etc/apt/apt.conf.d/20auto-upgrades" ]; then
			echo "-- unattended upgrades"
			cat "$ROOT/etc/apt/apt.conf.d/20auto-upgrades"
		else
			echo "unattended upgrades: no 20auto-upgrades file"
		fi
		have pro && { echo "-- ubuntu pro security status"; pro security-status 2>/dev/null | head -n 20; }
	elif have dnf; then
		echo "-- security advisories (from the cached metadata: no refresh, so as old as the last dnf check)"
		if out=$(dnf -C -q updateinfo list security 2>/dev/null); then show_capped 60 "$out"; else skip "dnf has no cached metadata for this user: advisories not checked"; fi
	elif have yum; then
		if out=$(yum -C -q updateinfo list security 2>/dev/null); then show_capped 60 "$out"; else skip "yum has no cached metadata for this user: advisories not checked"; fi
	else
		skip "no known package manager (apt, dnf, yum)"
	fi
}

tls() {
	section tls-certificates
	have openssl || { skip "openssl not installed"; return; }
	for c in "$ROOT"/etc/letsencrypt/live/*/cert.pem; do
		[ -f "$c" ] || continue
		printf '%s: ' "$(basename "$(dirname "$c")")"
		openssl x509 -noout -enddate -in "$c" 2>/dev/null || echo "unreadable"
	done
	# the certificate a local TLS port serves (a local connection: nothing leaves the host)
	for p in 443 8443; do
		if have ss && ss -H -tln 2>/dev/null | grep -qE "[:.]$p[[:space:]]"; then
			printf 'local :%s serves: ' "$p"
			echo | bounded 8 openssl s_client -connect "127.0.0.1:$p" 2>/dev/null | openssl x509 -noout -subject -enddate 2>/dev/null | tr '\n' ' '
			echo
		fi
	done
	is_root || skip "needs root: /etc/letsencrypt/live is usually unreadable, so its certificates are not listed"
}

filesystem() {
	section filesystem
	have df && { echo "-- disk"; df -hP 2>/dev/null | head -n 20; }
	if have find; then
		echo "-- setuid files in system paths"
		capped 80 60 find "$ROOT/usr" "$ROOT/bin" "$ROOT/sbin" "$ROOT/opt" -xdev -perm -4000 -type f
		echo "-- world-writable files in /etc and /usr"
		capped 40 60 find "$ROOT/etc" "$ROOT/usr" -xdev -perm -0002 -type f
		echo "-- world-readable .env files (paths only; contents are never read)"
		capped 40 60 find "$ROOT/home" "$ROOT/srv" "$ROOT/opt" "$ROOT/root" -maxdepth 5 -xdev -type f -name '.env*' -perm -004
		is_root || skip "needs root: /root and other users' private directories were not searched"
	fi
}

kernel() {
	section kernel-settings
	for k in kernel.randomize_va_space net.ipv4.ip_forward net.ipv4.conf.all.rp_filter net.ipv4.tcp_syncookies kernel.kptr_restrict; do
		have sysctl || { skip "sysctl not installed"; return; }
		printf '%s = %s\n' "$k" "$(sysctl -n "$k" 2>/dev/null || echo 'unreadable')"
	done
}

main() {
	meta
	listening
	firewall
	sshd_config
	accounts
	authorized_keys
	logins
	services
	containers
	packages
	tls
	filesystem
	kernel
	section end
	echo "collector finished"
}

main 2>&1 | redact

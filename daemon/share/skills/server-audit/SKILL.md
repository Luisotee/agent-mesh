---
name: server-audit
description: >-
  Audits one of the user's servers read-only (access, open ports, firewall, SSH, accounts and keys, services,
  containers, packages with known vulnerabilities, certificates, risky files), writes a report outside any repo and
  proposes each fix as an item the user approves one by one before anything changes. Use it as a worker when a task
  says to audit, harden or check the security of a server, and whenever the user asks for such a review. Not for
  reviewing a PR's code (that is the security review of a PR), and never run on a server nobody asked you to audit.
argument-hint: "<project or host name from `mesh knowledge`; never an address>"
---

# /server-audit

You look at a server and report what is wrong. You change nothing on it until the user approves that one change.

## Rules

- **Read-only first.** The only things you run on the server are `collect.sh` (next to this file) and the read-only commands of "Ad hoc reads". A change is an item of the report, never an action, until the user approves it.
- **The server is private.** Its address, user names, keys, ports' owners and any secret you meet stay out of every PR, issue, commit, task text, message to another agent and file inside a repo. The one exception is the fix plan below: it carries the exact commands (account names, paths, ports, `from=` addresses), to the parent only, in this run, and the parent puts it to the user in the apps or the terminal, never in a PR or an issue. Name the server by its project. The report lives in the run dir (`$(mesh dir)/reports/`), not in a repo.
- **Never print a secret.** `collect.sh` masks them. If a command you run by hand shows one, do not copy it into the report: write "a secret is readable at `<path>`" and the fix.
- **A section that did not run is "not checked", never "fine".** `collect.sh` says `(needs root: …)` or `not installed` where it could not look: carry those into the report under "Not checked".
- **Stop at the first surprise** (a changed host key, an unexpected prompt, output that does not look like the collector's) and tell the user, rather than working around it.
- No scanning from outside: you read the server over the connection you were given, and you do not probe other hosts or the internet.

## 1. Reach the server

1. `mesh knowledge` lists the user's hosts and notes: read the entry for the project. It says how to connect (the ssh name, or that a restricted audit key exists). It holds no secret. It is for a paid model only. If it has no entry or no way in, send the parent a `question` naming the project and asking for the ssh name to use, then stop; do not ask for a key to be pasted.
2. Every ssh call below carries `SSH="ssh -o StrictHostKeyChecking=yes -o BatchMode=yes"`: a changed or unknown host key stops the audit (`yes` refuses rather than asks, whatever the user's ssh config says). Never `StrictHostKeyChecking=no` or `accept-new`, never accept a key for the user.
3. If the entry names an audit key (a forced command), `$SSH -o IdentitiesOnly=yes -i <key> <host>` already runs the collector (`IdentitiesOnly`: an agent or default key the account also accepts would give an ordinary shell, not the forced command; if the output is a prompt or empty, stop): its output is what you analyse. Otherwise pipe the script: `$SSH <host> 'sh -s' < <this skill's dir>/collect.sh`. Run it as root when the entry says the login may (`sudo -n sh -s` fails closed without a password: then the "needs root" sections are "not checked").
4. Save the raw output to `$(mesh dir)/reports/server-audit-<project>-<date>.raw` (it holds no secret, but it describes the server, so it stays in the run dir) and analyse that file.

## 2. Analyse

Read each section of the output and judge it against what the host is for (the knowledge note says; ask the parent when it does not). Look at least for:

- **Exposure:** listening sockets on `0.0.0.0` or `::` that should be local (databases, admin panels, Docker's API, metrics); a firewall that is off or has a default `ACCEPT` policy; a service reachable that the firewall was meant to close.
- **SSH:** `PermitRootLogin yes`, `PasswordAuthentication yes`, `PermitEmptyPasswords yes`, no `MaxAuthTries`, agent or TCP forwarding left on without need; authorized keys that are unknown, shared, or without options where one with `from=` or a forced command would do; many failed logins from one source with no fail2ban.
- **Accounts:** uid 0 beyond root, an empty password, a usable password on a service account, unexpected members of `sudo`/`docker`/`adm`, `NOPASSWD` rules broader than one command.
- **Patching:** security upgrades pending (count and which), a pending reboot, no unattended upgrades, an end-of-life OS (`VERSION_ID`), known CVEs reported by `pro security-status` (Ubuntu) or the cached `dnf` advisories.
- **Containers:** privileged, host network, a bind mount of `/` or the Docker socket, running as root, images months old, ports published to all interfaces.
- **Files and certificates:** unexpected setuid files, world-writable files in `/etc` or `/usr`, world-readable `.env` files, certificates expiring within 30 days, a full disk.
- **Services:** failed units, services that should not run.

Give each finding a severity: **critical** (exploitable from outside now), **high**, **medium**, **low**, **info**. Severity needs impact: a missing hardening option behind a closed port is low, not high. Say what you saw (the section and line) and why it matters; do not guess at what is not in the output.

If a previous report exists (the newest `reports/server-audit-<project>-*.md` in the run dir; a worker cannot write the knowledge store, so there is no note for it), say what is new, what is fixed and what is unchanged.

## 3. Report

Write `$(mesh dir)/reports/server-audit-<project>-<date>.md`:

1. **Summary:** counts by severity, the three things to fix first, one line for what is healthy.
2. **Findings**, ordered by severity, each with: an id (`F1`…), the evidence, the risk in a sentence, and the fix item it points to.
3. **Fix items**, one per change (`C1`…), each with: *what* it does in a sentence, *why* (the finding), *the exact commands*, *the effect* (what stops working, who is locked out, what restarts), *the rollback* (the exact commands), and *the risk* (low/medium/high, and why). One change per item: a firewall rule and an SSH setting are two items.
4. **Not checked:** every section that was skipped and why.
5. **Collected at:** the UTC time from the output.

The report holds no secret and, outside the run dir, no address: the copy you quote in a message names the project only.

Send the parent `done` only after the approvals below (a report-only task, a run with no findings and a restricted-key run have none: send it after the report's `info`). For the report itself send the parent an `info` first: `mesh send parent --type info --body "server audit of <project>: <n> critical, <n> high, <n> medium, <n> low; report <path>"`.

## 4. Fixes, one by one

1. Send the fix items to the parent as a `plan` (`mesh send parent --type plan --body @<file>`), each with its id, so the root puts them to the user. Approval is per item and has one form: an `answer` to the plan that names the items, `approved: C1, C3`. **A bare `approved`, a bare yes or `mesh approve` approves no item** (PROTOCOL's "execute the plan on `approved`" does not apply to this plan): reply with a `question` asking which items. "Approve all" is the user's to say, as `approved: all`, never yours to assume. An item not named is not approved. After an item-list answer do not send the plan again (PROTOCOL's rule to resend after another answer does not apply either); items still open need a new plan once the user is asked again.
2. When an approval arrives, apply **only** the approved items, **one at a time**, in the order that keeps access: change what could lock the user out (SSH, firewall) last, keep a second session open while you do, and test a new SSH setting with `sshd -t` before reloading.
3. After each item re-run the collector the way step 3 ran it (with `sudo -n sh -s` when the login is not root, or the root sections read "needs root" and cannot show the fix; `$SSH <host> 'sudo -n sh -s' < collect.sh`) and read the matching section and check the finding is gone and nothing else broke. If the result is not what the item said, stop, run the item's rollback and tell the parent; do not try the next item.
4. Record each applied item (id, time, result) in the report under "Applied". A change the user did not approve is never applied, even a trivial one and even if you are sure.

A restricted audit key (below) cannot apply anything: the fixes then go to the user, or to an owner's session with a normal login, as the commands in the items.

## Ad hoc reads

After the collector, read more only when a finding needs it, and only with these (one command per ssh call, no pipes into a shell, no redirects to a file on the server): `cat` of a config file you have seen named in the output (never a key, `shadow`, `.env`, a credentials file or a dotfile in a home), `ls -l`, `stat`, `systemctl status <unit>`, `ss -tulpn`, `dpkg -l <pkg>`, `apt-cache policy <pkg>`, `journalctl -u <unit> --since "<time>" --no-pager`, and `docker inspect --format '<template>'` of a container the collector listed, with a template that leaves out `Config.Env` (a bare `docker inspect` prints it). A config file or a journal can still hold a password: unlike the collector, these reads are not masked, so never copy such a line into the report. Anything else (`systemctl cat`, which shows `Environment=` lines, included) is a change or a risk: ask first.

## The restricted audit key (the user installs it once, per host)

Read-only by prompt is a rule; read-only by credential is a fence. For a host you will audit more than once (and for any scheduled audit) the user can give the audit its own key that can only run the collector:

1. On the machine that runs the audits: `ssh-keygen -t ed25519 -f ~/.ssh/audit_<project> -C "server-audit key"` (no secret goes into the mesh: the knowledge note records only that the key exists and its path).
2. On the server, in `~/.ssh/authorized_keys` of the account that will run it, one line:

   ```
   command="sudo -n /usr/local/sbin/mesh-collect",restrict ssh-ed25519 AAAA… server-audit key
   ```

   `restrict` turns off forwarding, a pty and agent use; `command=` makes every login run only that command, whatever the client asks.
3. Install `collect.sh` as `/usr/local/sbin/mesh-collect` (root-owned, mode 0755, so the audit account cannot edit what it runs with sudo), and one sudoers line in `/etc/sudoers.d/mesh-audit` (check with `visudo -cf`):

   ```
   audit ALL=(root) NOPASSWD: /usr/local/sbin/mesh-collect
   ```

4. **Revoke** by deleting that `authorized_keys` line (and the sudoers file). Nothing else was installed.

Update the installed copy when this skill's `collect.sh` changes: the audit key runs the installed copy, not the one you pipe.

## Scheduling

Run it on demand first. A periodic audit (`mesh schedule add --cron "0 7 * * 1" …`, weekly) is for a host that has the restricted key and a report the user has already read once: the scheduled worker runs sections 1 to 3 and sends the report; it never starts section 4 by itself, because approval is the user's, per item. There is no "after a deploy" event yet (`TODO.md`).

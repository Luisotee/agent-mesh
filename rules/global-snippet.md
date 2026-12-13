## agent-mesh

- `📬 [mesh]` (typed or cross-session) = an **agent mesh** session (`meshd`). Read the doorbell-named protocol (else `$AGENT_MESH_SHARE/protocol/PROTOCOL.md`/`~/.config/agent-mesh/PROTOCOL.md`) once, `mesh inbox`, report by `mesh send`.
- A root's `📬 [mesh]` has no parent: after `mesh reset`/compaction: `mesh brief`, act by root card.
- Start a mesh (`mesh start-run`/`mesh spawn`/`mesh ask`) only via the `delegate`/`delegate-review`/`find-peers`/`harvest-peers` skills, when a request fits. No daemon (`systemctl --user is-active agent-mesh`)? Answer another-repo read-only questions headlessly (`cd <repo> && agy -p "<prompt>" --dangerously-skip-permissions`).
- A worker never spawns change agents (headless or not) — only read-only asker/reviewer/researcher (`mesh ask`, `mesh spawn --role asker|reviewer|researcher`).
- Show the user an agent: tell them `mesh open <agent>` (`Ctrl-]` detaches) or the app; never "no way" (`mesh protocol how-do-i`).
- Guidance arrives at session start (`mesh guidance` shows it). Record a lasting preference: `mesh guidance set --scope all --append --body "…"` (job: `topic:<name>`; project: `repo`/`group:<name>`; server: knowledge store), hedges kept — **never your CLI's own memory**. Never copy guidance/store into a message, PR, commit or prompt.
- Mesh misbehaving/lacking a command: `mesh bug search`/`report`, `mesh feature search`/`request` (opt-in, redacted; `mesh protocol bugs-in-agent-mesh`/`features-in-agent-mesh`).

# How agent-mesh compares

The projects below are the ones a visitor is most likely to weigh agent-mesh against. The other projects' columns come from **their own READMEs, read in December 2026**; we did not install or run them, so "not listed" means the README does not say, not that the feature is missing. Corrections are welcome: [open an issue](https://github.com/Luisotee/agent-mesh/issues/new/choose).

| | What it is | Agent CLIs it runs | Where it runs | Phone | Licence |
|---|---|---|---|---|---|
| **agent-mesh** | A daemon plus desktop and Android apps to run, watch and steer agents across repos and machines. You can keep working in your own Claude Code or Antigravity session and hand each repo's part to an agent running inside that repo; plan approved first, then a PR, then a review | Claude Code, Antigravity (`agy`), OpenCode; a GitHub Copilot adapter exists but stays out of the automatic picks until verified live | The daemon on Linux, macOS, Windows and WSL; desktop app for Linux, macOS and Windows; web client in a browser; remote hosts over a relay | Android app (APK from the release, not on Google Play) | Apache 2.0 |
| [**Paseo**](https://github.com/getpaseo/paseo) | A daemon with desktop, mobile, web and CLI clients; an editor, terminals, diffs, PRs and a browser in one window; agents can start other agents | Claude Code, Codex, Copilot, OpenCode, Pi, Antigravity, Muse Code, and others by its list | Desktop, mobile, web and CLI (the platforms of each: not checked) | iOS, Android | Apache 2.0 |
| [**Orca** (stablyai/orca)](https://github.com/stablyai/orca) | An Electron "agent IDE": parallel worktrees, chat or raw terminal, bots started from Slack, Linear or GitHub, an orchestration CLI, a built-in browser | Claude Code, Codex, Cursor, Copilot, OpenCode, Antigravity and about twenty more (its README's logo list) | Desktop, a remote Orca server, SSH hosts, cloud VMs | iOS, Android | MIT |
| [**Orca** (fmfsaisai/orca)](https://github.com/fmfsaisai/orca) | A tmux setup: a lead pane dispatches to worker panes; cross-model review; no daemon and no app | Any AI CLI as lead or worker (shown with Claude and Codex/GPT) | tmux, local | None | MIT |
| [**Emdash**](https://github.com/generalaction/emdash) | A desktop app for coding agents in parallel git worktrees; tickets from Linear, GitHub, Jira and more go into an agent; diffs, PRs and CI in one place | It detects Claude Code, Codex, Cursor, OpenCode, Amp, Devin, Qwen Code, Droid, GitHub Copilot and others | macOS, Windows, Linux; remote projects over SSH | Not listed | Apache 2.0 |
| [**Paradev**](https://github.com/ParadevAI/Paradev) | A desktop workspace for parallel agents (worktree, branch and terminal per task) with a CLI and MCP server agents can drive | Claude Code, Codex, OpenCode, Gemini, Cursor Agent, any CLI | macOS, Linux (experimental), Windows not yet; remote and cloud | iOS, Android, web | MIT |
| [**Vibe Kanban**](https://github.com/BloopAI/vibe-kanban) | Kanban issues become agent workspaces (branch, terminal, dev server), with diff review and a browser. **Sunsetting** per its README | 10+: Claude Code, Codex, Gemini CLI, GitHub Copilot, Amp, Cursor, OpenCode and others | Local, started with `npx vibe-kanban` | Not listed | Apache 2.0 |
| [**Gas Town**](https://github.com/gastownhall/gastown) | A workspace manager: a coordinating "Mayor", per-project "rigs", work persisted in git-backed hooks and a ledger, a merge queue | Claude Code, GitHub Copilot, Codex, Gemini and others | Local (tmux) | Not listed | MIT |

The README has the same comparison as a feature table with check marks; this page has what each project is and the detail behind it. **How the table was made (2026-12-04):** a read-only agent searched each project's clone (README, docs and code) for each row and gave a file and a quote for every yes (Paseo's agent first sent one row and the rest a minute later); we read, never ran, them. "Not found" can miss a feature that exists under another name. Notes: Orca's plan gate and quota stop come from its own agent's answer; Paradev's plan mode and review are opt-in or by hand; Gas Town's cost tiers set a model and effort per role; Paradev has a coordinator mode for the agent you already talk to (`orchestration.mdx`) and Paseo a skill and MCP for any session, as agent-mesh's `mesh adopt` does for a Claude Code, Antigravity (`agy`) or OpenCode session.

## Where agent-mesh is different

- **It starts from the session you already use.** `/delegate` hands a change to another repo from where you are; the agent that does the work runs inside that repo with that repo's own `CLAUDE.md`, skills and hooks loaded. Most of the tools above are the place you go to run agents (an app or a board) rather than a hand-off between sessions.
- **Plans come first, and a person or the root approves them** before anything is edited; the same agent then keeps its conversation through the PR and the fixes, and can be reopened in a later run.
- **Reviews by another vendor.** A PR is reviewed by an agent of a different model family than its author, and a risky one by a relay of three.
- **Messages are stored before an agent is woken**, so a report is never lost to a busy terminal ([`docs/design.md`](design.md), "Alternatives considered", has what we learned from Gas Town, Rove, Cyclops and others).
- **Found in none of the others' repos:** meeting recording interpreted by an agent, a knowledge store of your servers with secrets agents use but never read (Paradev has a vault and a host inventory, split; Paseo a host inventory whose stored credentials agents use but cannot read back), and a quota reserve that holds new work back before a window is spent. Cost tracking, per-role model tiers, agent messaging, schedules and adopting your session as the lead (for agent-mesh, a Claude Code, Antigravity or OpenCode session) each exist in one or more of them (the table says which).
- **One subscription per vendor is respected:** a quota reserve per CLI, models moved on a limit, and cheaper CLIs for the typing (see the [guide](guide.md#who-decides-autonomy-modes-and-quota)).

## Where the others are ahead

- **More agent CLIs.** Paseo, Emdash, Paradev, Vibe Kanban and Gas Town list Codex, Cursor and others that agent-mesh does not run.
- **More platforms.** Emdash and Paradev ship macOS builds; agent-mesh ships a daemon for Linux, macOS (not yet run on a Mac) and native Windows, and a desktop app for Linux and Windows; on a Mac its web client is the app.
- **Phone apps in the stores.** Orca and Paseo list iOS and Android apps; agent-mesh has an Android APK and no iOS app.
- **A fuller workbench in one window:** a built-in browser and inline diff comments (Paseo, Orca, Paradev, Vibe Kanban), an editor (Paseo's README lists one; Orca calls itself an agent IDE), and tickets from Linear, GitHub or Jira (Orca, Emdash, Paradev, Vibe Kanban). agent-mesh shows diffs and PRs but leaves the editing to your editor ("Open in editor") and has no ticket integration.
- **Licence.** Every project above is MIT or Apache 2.0, and so is agent-mesh ([Apache 2.0](../LICENSE)).

## Also considered

Claude Code's own agent teams, headless runs and MCP bridges, and raw tmux scripts are covered in [`design.md`](design.md#alternatives-considered), with why each lost.

# macOS: what to check on a real Mac

GitHub's hosted Macs (macOS 15, arm64 and Intel) proved the parts that need no screen, no sound, no download
quarantine and no signed-in account: `install.sh` under `/bin/bash` 3.2, both LaunchAgents loading, `mesh hello`,
a delegated OpenCode run on a free model, `browse` driving example.com through its dedicated headless Firefox, and
`install.sh --uninstall` undoing it all. About ten minutes on one real Mac covers the rest. Send back what fails,
with the command and its error; there is no need to work around anything.

1. **Install and logins.** Install from the release (or `brew install go git` and `./install.sh` from a checkout),
   then sign in to each CLI you have (Claude Code, Antigravity, Codex, Grok Build, OpenCode). `mesh hello` should
   list them; `launchctl print gui/$(id -u)/dev.agentmesh.meshd` should show meshd running, through a logout and
   login again.
2. **A small job on each CLI.** Start a run in one of your repos and give each CLI a trivial job (append a line to
   a file). Note any CLI that will not start, or whose doorbell arrives typed into its prompt instead of directly.
3. **Claude Code direct delivery and `mesh adopt`.** With a Claude Code session running in a terminal, `mesh adopt`
   it and send it a message: it should arrive as its own incoming message. Leave it off the checklist if it falls
   back to typing: that fallback is designed, and worth one line in your report.
4. **Quota bars.** With Claude Code signed in, look at its quota in the app/web client. On macOS its token lives in
   the Keychain, which agent-mesh never reads (a read can open an approval prompt on your screen), so the bars come
   from `~/.claude.json`'s cache and `mesh statusline`: they may lag until Claude Code has run a while.
5. **Your own browser.** In Chrome, add the browse extension (`npx @opencode/browse install --agent none`, by
   hand, since it opens your browser) and run a job that reads a page you are signed in to, with `--chrome` for
   Claude Code. `browse status` shows the pairing.
6. **The web client.** `mesh pair-browser` and open the page it names: a chat, a terminal, and sending a message
   should all work.
7. **Daemon self-update.** Once two signed macOS releases exist, run `mesh update` (or let the quiet-hour update
   happen) and confirm the daemon came back on the new version: `mesh hello`'s version moves, and
   `<state>/update/result.json` says the install succeeded. This was not tried on a hosted Mac: a checkout build
   never self-updates, and a real one needs a signed release archive.

The desktop app's own Mac checks (Gatekeeper's Open Anyway, menus, traffic lights, notifications, sounds, voice,
self-update) join this list with the macOS app build.

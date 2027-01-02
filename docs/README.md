# Docs

**Use it**

- [Installing](install.md): requirements, what the installer writes, upgrading.
- [macOS on a real Mac](macos-real-mac-checklist.md): the ten-minute check a hosted Mac runner cannot do.
- [User guide](guide.md): what to ask for (change or ask about another repo, a backlog, reviews, peer projects, super projects, skills), autonomy, modes and quota, voice and recordings, schedules, remote machines, notifications, the web, desktop and Android apps, plugins.
- [Configuration, costs and privacy](configuration.md): the mode and settings, your guidance and knowledge store, what it costs, what bug reports and feature requests send.
- [Languages](languages.md): which the interfaces carry, how a text is written so it can be translated, and what checks it.
- [Web chat apps as a pool](webapps.md): using the Gemini app's own quota through a cheap courier in your browser: opt-in, what it can reach, limits and fallbacks.
- [Local models](local-models.md): running Qwen4-35B-A3B and Muse Glimmer 1.5 on one GPU or across hardware tiers, GPU-pool swapping, router servers and served-id aliases.
- [Give disk space back to Windows](wsl-disk.md): why `C:` stays full under WSL after a cleanup, and how to compact WSL's disk file.
- [OpenCode 2](opencode-2.md): running 2.x beside 1.x, how to upgrade without breaking your 1.x sessions, and the risks.
- [Relay](relay.md): reaching a host that has no open port, the hosted relay that works out of the box, and the public open-relay mode.
- [Privacy and the hosted relay](relay-privacy.md): what the hosted relay carries and cannot read, what it keeps, and what it sees.
- [Self-hosting](self-hosting.md): running your own relay and web client, and the HTTPS a browser needs.
- [Releases](releases.md): building, signing and verifying a release.
- [Google Play](play.md): the Android listing, Play App Signing, data safety, and the console steps.
- [Privacy policy](privacy.md): what the website serves at `/privacy`, the page the Play listing links to.

**How it works and why**

- [How it compares](compare.md): Paseo, Orca, Emdash, Paradev, Vibe Kanban, Gas Town: what each is, and where each is ahead.
- [`design.md`](design.md): why the mesh works this way, and the alternatives that lost.
- [`apps.md`](apps.md): the plan and decisions for the daemon and the apps.
- [Protocol](../daemon/share/protocol/PROTOCOL.md) and [`ORCHESTRATE.md`](../daemon/share/protocol/ORCHESTRATE.md): the rules every agent follows, and the root's procedure.
- [`../daemon/README.md`](../daemon/README.md): the daemon's reference (layout, behaviour, settings).
- [Cost research](cost-research/README.md), [models and effort](model-routing.md), [Claude offload](claude-offload.md): the studies and the current routing/effort defaults. The research docs carry an `As of: YYYY-MM-DD` line; `scripts/stale-research.sh` lists any older than 30 days, and a flagged doc must be re-checked before it is relied on again.

**Contribute:** [`../CONTRIBUTING.md`](../CONTRIBUTING.md).

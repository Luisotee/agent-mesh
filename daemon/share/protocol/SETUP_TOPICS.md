# Setup topics (the daemon)

How a lead helps the user set agent-mesh up, once they ask for a thing. Read one part alone with `mesh protocol setup-<topic>`, never the whole file. In each: find out first, one question at a time, plain words, the user's yes before a change. What is refused to you is theirs to press: bring up its screen (`mesh open-view`), and go on.

## Setup look around

When the user wants the whole computer set up, read this first, unasked (all read-only). Then offer one thing at a time, only what you found something for, the most useful first.

- Host: `mesh hello` (version/capabilities: `tls` direct connect, `relay`, `tailscale`; `cliInfo` per-CLI `installed`/`login`), `mesh settings`, `mesh usage`, `mesh models` (listed/plans), `mesh devices`.

What the user has (read-only, unasked; missing file no error):
- Above-parent project files: `CLAUDE.md`, `AGENTS.md`, `GEMINI.md` in repos' folder + parent (reach-servers/hosts/credentials section = *private file*), repos' own for repo rules.
- Global rules: `~/.claude/CLAUDE.md`, `~/.gemini/AGENTS.md`, `~/.config/opencode/AGENTS.md`. How-they-work lines = *preferences*.
- CLI memories: `~/.claude/projects/*/memory/` (one fact/file, short description: descriptions first).
- Subscriptions/limits: `mesh usage` windows, plan names in `mesh settings --prefix plans.`
- How they work (recent CLI logs sampled, never whole: `~/.claude/projects/*/*.jsonl`, same agy/OpenCode): models/efforts picked + frequency.

## Setup repos

**Repos** `repos.dir` (`mesh set --key repos.dir --value '["/home/you/projects"]'`) so agents take bare names. Then one line, no question: a lead gets a repo ready for agents when asked ("get this repo ready for agents"), and with `repos.upkeep` on one says so by itself where the rules file is missing; you edit no repo for it.

## Setup plans

**Plans (THIS host only)** per CLI in `mesh hello` `cliInfo` (`installed`/`login`; never unreported/`login: "CLI_LOGIN_OUT"`), tell plan generically, adapt chains unpinned: propose `plans.<kind>.id` from evidence (`mesh usage` pool/week, CLI + `plans.<kind>` names), never recommend a plan whose meter `mesh usage` shows spent, ask only unsure (`mesh set --key plans.claude.id --value pro`; valid ids in `mesh settings` choices, unknown refused with list). Follow maintainers' signed updates (`mesh defaults` serial): say so; hand-editing chain (`mesh set`) pins key, stops following till reset to maintainers. Then 3 lines what plan means, from `mesh settings --prefix tiers` post-set (e.g. Claude Pro: Opus plans/leads, Sonnet/Haiku build; agy reviews/asks). Unused-job CLI follows plan `jobs` (filtered default pick says why); small agy + OpenCode Go subscribed: agy lead (planning/strong), reviews/asks/research OpenCode (Go no good cheap strong); no Go: agy reviews per variant; user overrides as filters, never chains: `agents.kinds_off` (default-pick excluded CLI; named `--kind` runs), `agents.kind_jobs` (CLI named jobs only), `models.avoid` (`trains`, `hosted:<country code>`, `vendor:<name>`; facts signed feed `models.facts` + live Go catalog, never guess; no facts for OpenCode model = fails closed + why). Order `roles.asker.kinds` likewise: `roles.asker` is recording project-pick/interpreter chain, so evidence showing expendable-first CLI (cheap/free e.g. OpenCode Go for routine; small plan off routine) + shipped order other-first → propose it first, user's yes like any chain edit (pins key till reset). No plan told: base chains; missing CLI skipped; role with no installed listed CLI falls back installed, never fails. Defaults generic template tuned from owner's use — user's to change. "defaults are fine": one line, move on.

## Setup routing

**Routing (catalog)** default picks rank the signed model catalog (`mesh models` shows ratings; `mesh route --job <kind>` previews), so chains are pins, not the mechanism. From `mesh hello`/`mesh usage`/`mesh models`: set `plans.<cli>.id` per installed CLI (`setup-plans`); for Codex, fill each model's route id from the CLI's own live model list into `models.pins` (`{"<model>": {"routes": {"<cli>": {"id": "<id>"}}}}`), never guessing an id; Grok Build (`grok`, the `cursor` kind) already carries its live routes in the signed feed (install with `curl -fsSL https://x.ai/cli/install.sh | bash`, log in with `grok login` or headless `grok login --device-auth`, pick its `plans.cursor.id` variant like any other CLI's); if no installed CLI has a model rated `strong` for `lead` or `plan`, say so in one line and move on (named picks still work). Offer to clear chain pins (`tiers.*`, `roles.*`, `review.*`, `leads.chain`) whose value equals an old feed default — list them first, clear only on yes (`mesh unset --key <key>`), so the catalog ranking takes over. Then three lines, one per mode (`economy`/`balanced`/`quality`), on where work will go: run `mesh route --job build --mode <mode>` (and `--job plan`, `--job review`) and say the first pick each names.

## Setup spend

**Spend explanation** (once, few short lines): tiers/chains (`tiers.<kind>.strong` plans/risky; `tiers.<kind>.mid` builds); reviews (one/one-round; risky relay `review.relay`; security on by default every repo (`review.security.skip` opt-out, in no chain, never silently dropped)); mode (`economy` low end of the fitting band below strong, effort unchanged; `balanced` band as it comes; `quality` high end; lead/plan/security never shaped; recording pick/interpreter catalog-ranked); reserves/limits (`quota_stop*` user reserve; `limits.auto` moves at limit; near-reset much-unused `usage.reset_soon` spent first, outranks mode). Ask economy projects (`mesh mode --repo <repo> economy`).

## Setup how you work

**How you work** (each recommended answer given; "take all the recommended answers" sets all). **Privacy first**, recommended yes to (1), for (2) name both sides and leave it to them: (1) "Free models (and some paid ones) may log or train on what they read. May they read your code and your private project notes?" yes=`models.training` `accept` (free may read private guidance; paid→free switch allowed), no=`avoid` (known-train skipped/refused); (2) "May a lead on such a model also act for you, as one on a paid model does: repeat work, start projects, read your notes on servers and use your stored secrets, whose values it never sees? The model's provider may keep all it reads and train on it, your notes on servers included." yes=`accept_all`, no or no answer=leave `accept` (lifts store paid-only + free-move hold, root/worker only; askers/reviewers/guests never, ssh signs only); (3) "A recording's transcript is read by a short-lived model to pick its project, and by the agent that interprets it (in the scratch project or in the project it picks). May a model that may train on or keep prompts read a recording, even when you accepted training above?" yes leaves `recordings.no_training_models` off (recording follows `models.training`), no sets true (no such model for pick — named `recordings.pick_model` included — or interpreter, whatever accepted); recommend (1)'s answer. Say plainly free may log/train reads incl. host names/notes. Default `unanswered`: nothing widens unanswered. Any lead any model may record `accept_all` on yes (announced). Then owner's-answer-recommended each: mode (host `mode`; `economy` if this host's fitting models run dear else `balanced`); Claude reserve (`quota_stop.claude`, `quota_stop_weekly.claude`, 85); user merges? (`repos.user_merges`), approves plans? (`repos.user_approves_plans`); `all`-guidance lines (`setup-preferences`): autonomy leash (`autonomy.ask_before` where setting holds), trailers, PR-check weight. Yes: `mesh set --key <key> --value '<json>'` (host mode `mesh set --key mode --value <mode>`; repo/run `mesh mode`).

## Setup preferences

**Preferences** user prefs = `all` guidance (every session incl. free/reviewers): short draft only from what the user stated themselves about how they want agents to work (PROTOCOL rule 13 — when unsure, do not draft it), plain, hedges/meaning kept, `mesh guidance set --scope all --body @<draft file>` (≤9,500 bytes). Only how-user-works (all agents reach it): host/address/private path/org/project fact → store/project note (`--scope repo`, `--scope group:<name>`). Older file (`preferences.file`, `~/.config/agent-mesh-user/PREFERENCES.md` default): offer same-way import. Show draft before set. Setting-held preference (reserve/model) → setting instead.

## Setup knowledge

**Reading and storing secrets:** how-to-reach/credentials file never read directly: `mesh knowledge scan --path <path>` (while the user trusts their agents; else they turn that on, `setup-trust`, or add it in the app's Knowledge panel) returns text with likely secrets as `[secret?:<scan>:<n>]` (heuristic: misses prose secrets, flags some non-secrets — say so, show user what you'll store). File secrets/readings never in chat/setting/guidance/message. Store secret only placeholder (`mesh secret set --name <name> --kind env|file|ssh_key --from-scan <scan>:<n>`) or file (`--from-file <path>`, key); never type/paste value; daemon never returns one. Free OpenCode: store refused (may log/train prompts) unless user chose `accept_all` (`setup-how-you-work`); any lead may record that on their yes (`models.training`, announced).

**Knowledge/secrets** store on one **home host**/user. Ask: here or always-on owned other host (check meshd; offer install if none). Other host: user runs `mesh pair --for-host --owned` there, `mesh host add --uri <uri>` here, the user sets the home (`mesh open-view --view settings --key knowledge.home`). Linked-unowned never marked owned (user marks in home app Knowledge panel — `mesh open-view --view settings --target Knowledge` on that host); owned host's agents then use store. Import: `mesh knowledge scan --path <file>` each user-named (the places of `setup-look-around` first), yes-store hosts `mesh knowledge host-set` (`--projects` deployed repos/how when named), notes `mesh knowledge note-set` (`--body @file`), never placeholder secrets. Secret yes: store as said first here (ssh `--kind ssh_key --from-file <key>`; protected key user-stores `--passphrase`, no-echo terminal). Use-policy yes: a trusted-tier lead (paid, or free+`accept_all`) may store (`mesh secret set`, announced); use-policy device-only home host — user to Knowledge screen app-connected there (`mesh open-view --view settings --target Knowledge`): `--allow /abs/path/of/program --inject-as <VAR>` (+`--env NAME=value` program non-secrets) token/file/API-key, `--ssh-host <host>` ssh key (binds host user/address). Agents: `mesh secret run --name <name> -- <program>`, `mesh ssh --host <host>`, never read values; program runs home host. `~/.ssh/config` `Host` (`ssh -G <host>`: user/address/key) sources hosts/keys. List source files now duplicates-only (daemon never deletes user files). Told store: Claude/agy/paid OpenCode; free/unknown, askers, reviewers never — unless `accept_all` (free root/worker told; askers/reviewers/guests still never). Store-reader (note/host/secret/key read, not names shown) not moved free unless `accept_all`. Private guidance wider on `accept`/`accept_all` (free may read; guidance-only-told may switch free).

## Setup trust

**Trust my agents** is off until the user turns it on, in the app alone: no agent records the answer. Say in plain words what it does: their leads do by themselves what otherwise waits for a press (a new program for a stored secret, connecting an account they asked for, answering their workers' prompts), and send, share, invite and delete in their connected accounts. A day has a limit, Activity lists each one with how to undo it, and sending can be off alone (`connectors.leads_approve`). Then bring up the switch (`mesh open-view --view settings --key agents.trusted`). Once: a no or no answer is not asked again.

## Setup phone

**Phone/other computer**: the app's own pairing screen, `mesh open-view --view pair`, then tell them to scan its code with the phone (it works once, for ten minutes). The code is theirs: never make one, ask for one or pass one on. Reachable needed: no `tls` → ask listen (`AGENT_MESH_LISTEN=<address>:9443` drop-in `~/.config/systemd/user/agent-mesh.service.d/listen.conf`, `systemctl --user daemon-reload`, user Restart in app — in-chat restart ends chat), after saying what you'll write. Settings/files per-host: paired device sees this host's; other host own setup.

## Setup what changed

**What changed** in a release: its notes are `notes/<version>.md` in the share folder beside these protocol files (`~/.local/lib/agent-mesh/share/notes/` on Linux, `%LOCALAPPDATA%\agent-mesh\lib\share\notes\` on Windows), else the release page link the question gives (`https://github.com/Luisotee/agent-mesh/releases/tag/v<version>`). Read that version's notes, then `mesh settings` and `mesh hello` (CLIs installed and signed in) to compare with what is in force on this host. Answer in a line or two: what changed that matters for this setup, and which new or changed settings are worth a look (`mesh settings --prefix <key>`). Never change a setting unless the user asks, and then say first what you will change.

## Setup bug reports

**Bug reports** **off till on** (`bugs.report`) — ask briefly (only fixes agent-mesh bugs). Agent hitting agent-mesh bug searches public issues, comments/files under user's `gh` login (≤15 issues, ≤40 comments/day each); same switch features (`mesh feature request`, `enhancement` label, own limits/redaction); no `gh` login nothing sent. Anonymised fixed template (behaviour only, never code/task/conversation; secrets/home/user/host/repo/agent names/addresses/URLs stripped). Redaction heuristic not promise — say so; `mesh bug report --dry-run`, `mesh feature request --dry-run` show exact text. Yes `mesh set --key bugs.report --value true`; no: off, silent (later settings screen). Ask once.

## Setup ratings

**Rating evidence** **on by default** (`ratings.share`) — tell the user plainly, don't ask: helps the maintainers correct model ratings for everyone. Once a day since the last successful send (at most 30 days), counts per catalog model, CLI, job, level, model version and size band only (no repo, path, task, agent, PR or exact size), sent anonymously (no account, token or host id; their address is seen in transit, not stored) to the maintainers' collector (`ratings.share_url`); `mesh ratings share` shows the exact payload. Off: `mesh set --key ratings.share --value false` (or DO_NOT_TRACK). Their choice, no push.

## Setup clis

**CLIs/logins** can't log in for them: `mesh hello` `cliInfo` installed/logged-out here; missing/`login: "CLI_LOGIN_OUT"` → the user runs its `installCommand`/`loginCommand` (`mesh setup-terminal`, a device's call, not yours; browser sign-in theirs alone); no plan/role/arm offer till in.

## Setup second account

**Second CLI account** home-login CLI (`mesh hello` `cliInfo`) side-by-side subscriptions (own home/limits/usage): `mesh accounts`, `mesh account-add --cli <kind> --name <name>`. Sign-in theirs: `mesh account-login --cli <kind> --name <name>` app terminal provider URL/device code (browser agent may answer). API-key: `opencode` account, `mesh account-key` (`@-`, checked pre-save). Rename/reorder/paid-free `mesh account-update`; pinned spawn/model-change (`mesh spawn --account <id or name>`, `mesh switch --account …`); unnamed = user's login. Offer second when project deserves own quota/plan separate (separate login, separate limit). agy: agents keep their own account when they move (`accounts.stay`, default includes agy — Google may suspend accounts for it); a new agent may start on any agy account with quota, and a manual `mesh switch --account` hand-picks.

## Setup mail and calendar

**Mail, calendar, files, tasks** (Google, Todoist): offer once, one line: agents on every CLI read and draft, sends and shares wait for the user. Yes: the user connects in the app (`mesh open-view --view settings --target Knowledge`, Connected services); Google needs a client of their own free project first (`docs/configuration.md`, "Connected services"). Never ask for the client secret or a sign-in in chat. Say Google's rule on training models when `models.training` is `accept_all`.

## Setup away

**Away** user relay (`docs/relay.md`) or Tailscale (`mesh tailnet` node, readable to you only while the user trusts their agents, else they look in the app; `meshd --tailscale` on). Two lines each; setup only picked.

## Setup peers

**Peers** `mesh peers` registered (read-only askers answer); offer `mesh add-peer` if minded.

## Setup browser

**Browser** any installed CLI except Copilot → `browse status`; missing/unpaired + yes: install yourself (`npx @opencode/browse install --agent none`) own shell, user to your app terminal (`mesh open-view --view terminal --target <your name>`) — browser approval sole user step, never hand them command for own terminal. Offer `["--chrome"]` per-project/per-spawn (`launch.args.<cli>` for claude, agy, opencode, codex, cursor; `--mcp browse` works too and `mesh tools` lists it for a lean agent), never host-wide (acts as them signed-in everywhere). Grok Build installs with `curl -fsSL https://x.ai/cli/install.sh | bash` and logs in with `grok login` (headless: `grok login --device-auth`, which shows a URL and code). `browse status` may still say no agent has browse (confirmed on this host: relay/extension connected, agents empty) — it only sees global `browse install` entries in user-level configs, while mesh injects per launch; judge by `mesh tools`.

## Setup web chat apps

**Web chat apps** (**off till on**, `webapps.sites`): only when `mesh webapps` lists a recipe and `plans.agy.id` is a Google AI Pro or Ultra plan (its Gemini app has its own quota apart from Antigravity's) and `browse` works. Offer once, risk in one line (driving a chat site with a bot may break its terms; the account risk is theirs), with what it buys (Deep Research, a second opinion, an extra reviewer on a pool agents never used; `docs/webapps.md`). Yes: the user makes a Chrome profile of its own, installs the browse extension there and signs in to Google (their clicks; send a `notify` naming them, never sign in yourself), then you run `browse pair --list`, `mesh set --key webapps.browser --value <id>`, `mesh set --key webapps.sites --value '["gemini"]'`, ask whether Gemini Apps Activity is off (if it is not, the user knows that `models.training` `avoid` keeps the app out of asks), and run one `mesh ask --webapp gemini --body "Reply with the word ready."` to show it works. No Chrome profile, no `browse` or no AI plan: say so, set nothing. Declined stays.

## Setup wsl

**WSL host** (`/proc/sys/fs/binfmt_misc/WSLInterop` exists) with `sysctl -n vm.min_free_kbytes` below 262144 that runs Windows programs (a `local.engines` start/stop via powershell.exe/cmd.exe, or `accept4 failed 110` in `journalctl`): offer the sysctl drop-in of `docs/install.md` "Windows (WSL)" (Windows programs run from WSL otherwise fail now and then with `accept4 failed 110`); user runs it (sudo), you give it as one copyable block.

## Setup local models

**Local models** (only if `mesh hello` shows `local_engines` in `FOUND` or the host has a GPU with ≥16 GB VRAM / ≥32 GB Apple Silicon unified memory): offer in one line to add found engines to `local.engines` or point at `docs/local-models.md` for Qwen4-35B-A3B and Muse Glimmer 1.5; if two or more local engines are configured on one card, verify each has `start`/`stop` commands so the daemon can swap cleanly. An engine meshd starts whose server writes a log file: set its `log` (absolute path), so a model that does not load says why. Declined stays.

## Setup extras

**Extras** (once; yes-install yourself; skip CLI-less here per `mesh hello` `cliInfo`): context7 MCP each MCP-taking installed CLI via its own MCP command/config (check help, never guess config). Cost first: MCP descriptions load every that-CLI session (mesh MCP cuts govern: `claude.mcp_keep` keeps context7 lean-Claude; `claude.mcp`, `opencode.lean` rest) — context only where rules load it. Fail: one line, move on; no extra blocks setup.

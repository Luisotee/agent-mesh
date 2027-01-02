# User guide

What you can ask agent-mesh for, and the apps. The short version is in the [README](../README.md); settings and costs are in [configuration.md](configuration.md), and the hosted relay's privacy in [relay-privacy.md](relay-privacy.md).

## Ways to use it

You don't have to type the commands: agents use these skills on their own when a request fits ("have the shop-api agent add `restockedAt`", "get Gemini's opinion on this PR").

### Change or ask about another repo, without leaving yours

| You say | What happens |
|---|---|
| `/delegate add rate limiting to the webhook route in notifications-service` | A worker in that repo plans, gets approved, codes, tests and opens a PR. |
| `/delegate how does shop-api compute restockedAt, and is it ever null?` | A read-only agent in that repo answers. Ask it again later and it still has what it read. |
| `/delegate send the review on shop-api#88 to the agent that made that PR` | That worker's conversation is reopened, with its research, and it updates the same PR. |

### Let a root direct cheaper models on your other subscriptions

A root can hand the work to any CLI you have, for example the planning and reviewing on one vendor while the typing happens on another's cheaper plan, such as agy (Gemini) billed to your Google subscription:

```
/delegate with agy: add tests for the date parser in shop-web and admin-web
```

The root picks each worker's CLI, model and effort by the task: a tier (`light`, `mid`, `strong`) says how strong (or a named profile, a tier plus its own chain, efforts, MCP servers and a when-to-use note: `mesh profiles`), and the pools differ in size (Claude is big, agy's plan small and kept for a second family or for relieving Claude; an unset tier is ranked from the signed model catalog for that CLI and level; a tier you set is a pin). Go is optional. An agy worker's `strong` tier plans on the strongest model that still has quota. The tiers are settings (`mesh settings --prefix tiers`): yours to change. The daemon reads Claude's and agy's quotas and OpenCode Go's meter, records an OpenCode limit the CLI reports, moves a worker that hits one to the next model, and by default starts nothing new on a vendor once its quota is 90% used. On OpenCode Go it may run any Go model the live catalog prices (`opencode.go_models` of `"*"`): the dearer ones share one allowance and spend it far faster, so the cost ranking takes one only when the cheaper fitting models are held, and a host that lists models in `opencode.go_models` instead refuses the others. A Claude worker's tier chain may also name a Go model: the daemon launches Claude Code against Go with the model's context window, prices the turns at Go's prices, and holds a Go model that fails a one-turn canary after a Claude Code update.

### Work through a backlog

Keep a running `TODO.md`, add to it as things come up, and when a batch has piled up hand over the whole list:

```
/delegate work through TODO.md
```

The root sorts it into a few themed groups, shows you a board (which worker takes what, in which repo, on which model) and starts. As many workers run in parallel as the host carries (`caps.working`, sized from its cores), one PR per group, each PR reviewed, and the findings go back to the worker that wrote it. You come back to a table of PRs with a suggested merge order. The root writes no code itself, so its context stays small however long the list is.

### Reviews from several vendors

```
/delegate-review 88           # PR #88 by the reviewers its size calls for
/delegate-review all 88       # by every installed CLI
```

Each reviewer works inside the repo at the PR's head and changes nothing. You get one merged list of findings, each checked against the code, with who found it. In every repo (unless you opted it out in `review.security.skip`), a PR that could let someone read, change or run something they shouldn't also gets a separate security review.

### Learn from projects like yours

`/find-peers` searches GitHub and the web for open-source projects that share your repo's core mechanisms, ranks them by overlap rather than stars, and on your yes clones and registers each one as a peer. `/harvest-peers` then asks them all at once (a fresh read-only asker each, on free models first) for ideas and bugs you may have, checks every finding in your code, and files the survivors in your tracker on your yes.

### Every skill, in one line

- **`/delegate`**: hand a change in, or a question about, another repo to an agent inside it; also works through a backlog (above).
- **`/delegate-review`**: a pull request reviewed by agents of several vendors, one round, one verdict.
- **`/find-peers`** and **`/harvest-peers`**: find open-source projects like yours, then ask them all for ideas and bugs you may have.
- **`/self-review`**: a worker reviews its own diff against the task before it reports done, and fixes what holds up.
- **`/check-plan`**, **`/make-concise`** and **`/server-audit`**: below.
- **`/interpret-recording`**: the agent a recording's transcript is sent to uses it (see Voice and recordings).
- **`/code-simplification`**, **`/diagnosing-bugs`**, **`/verification-before-completion`**, **`/codebase-design`** and **`/frontend-ui-engineering`** and **`source-driven-development`**: bundled community skills (each folder's `UPSTREAM.md` names its source, commit and licence) for simplifying a diff, diagnosing a hard bug, verifying before claiming done, designing a module's interface, and building a user interface; the worker procedure names the step for each.
- **`/frontend-design`** and **`/animate`**: bundled community skills for how a UI looks and how it moves (Apache-2.0 and MIT, each folder's `UPSTREAM.md` names its source and commit). A worker doing UI work loads `frontend-design`, which decides the look, beside `/frontend-ui-engineering` for code, states and accessibility; it loads `animate` only when the task involves animation. An existing project's design system and your guidance come before both. They are loaded for UI work only, never on every task.

#### The ones that work on their own

- **`/check-plan`** checks a plan you or your agent wrote against the code: verifies its claims, finds the strongest objection, gives a verdict and fixes the plan. Every mesh worker runs it before sending a plan.
- **`/make-concise`** rewrites a repo's `CLAUDE.md` / `AGENTS.md` in concise plain English without dropping a rule, with a validator that fails on anything lost.
- **`/server-audit`**: you say "audit <host>" and the agent does the rest. It scans the server from outside as an attacker would (nmap, ssh-audit, testssl.sh, nuclei), checks the cloud firewall, reads it from inside without installing anything (Lynis, Trivy, docker-bench-security), compares what runs with the `projects` your knowledge store lists for the host, has a model of another family review the findings, and gives you a ranked report with numbered fixes. It changes nothing without your yes per item (`approved: C1, C3`), and re-runs the tool that found a finding after each fix. It stores its own `audit-<host>` note (the history of finding IDs), and a schedule on the `deployed` event (`mesh deployed`) can start an audit after each deploy.

## How a task runs, in detail

The six steps of a delegated task, as the daemon runs them (the root's and workers' procedure is [`ORCHESTRATE.md`](../daemon/share/protocol/ORCHESTRATE.md)):

1. **A root agent writes down what it will do** (which repo, task size, model) and starts: your request is the go. To see the proposal and say go first, turn on `autonomy.propose_first`.
2. **A worker starts inside `shop-api`,** in its own git worktree and its own terminal. It loads that repo's rules, skills and hooks.
3. **It researches and sends a plan.** The root reviews it (right files, right contract, real tests) and approves it or sends it back. Nothing is edited before approval.
4. **The same agent does the work,** in the same conversation, switched to its execution model, so no research is lost in a hand-off. It runs the repo's tests, lint and build, then opens a PR.
5. **A reviewer reads the PR:** one reviewer in one round, whatever the PR's size, and a relay of reviewers from different model families only on a risky one (money, data that matters, a deploy). A PR that touches secrets, permissions, network exposure or untrusted input also gets a security review, in every repo unless you opted it out. The worker that wrote the PR asks the round, checks each finding, fixes what holds up and reports what it declined ([`daemon/README.md`](../daemon/README.md) has the rules).
6. **You get one report** with the PR link, what changed and the checks that passed. Meanwhile your session kept building the badge.

What holds it together:

- **Agents work inside the repo, not from outside it.** Each worker follows the target repo's own instructions, hooks and skills.
- **You can watch and step in.** Every agent runs in a terminal the daemon hosts; the apps attach to it, and what you type there overrides the agent that started it.
- **Plan first, then the same agent executes.** Large tasks plan on the tier the root picks and get reviewed before any code changes; approval reopens the *same conversation* on the execution tier the root names, or, when another CLI ranks first for that build, hands the plan to an executor there (`--keep-model` or `--kind` pins it). Small tasks skip the plan. A later "think about it" (research, options, a rewrite, an optimisation) sends a worker back into planning in the same conversation (`mesh send --type task --plan --tier <tier>`, or "Plan first" in the desktop's message dialog), on the tier the root names, with an optional higher effort; Claude workers plan in Claude Code's own plan mode.
- **Claude, Gemini, Copilot and OpenCode as reviewers and workers in one run** (each as far as its adapter goes), with a PR reviewed by several vendors at once.
- **Supervised, not fire-and-forget.** Every message is stored before a doorbell wakes the recipient, so a missed doorbell loses nothing. The daemon flags an agent that went silent, exited, sits at a dialog or hit a quota.

## Who decides: autonomy, modes and quota

- **It runs while you are away.** An agent waits for you only when you alone can answer: something only your hands can do, a brake you set, a public or irreversible step you didn't ask for, something you refused, or a choice with no safe answer. Its question says which, and what it does without an answer. An agent that stands still on a person is told to its lead at once. What you refuse yourself stays refused.
- **Autonomy per project** (and per run): *Autonomous* (the root approves plans, reviewers review each PR, and it merges once checks pass and findings are fixed), *I merge* (PRs wait for your merge) or *I approve plans and merge*. Set in a project's settings in the apps (the `repos.user_approves_plans` and `repos.user_merges` lists). A **Hold merge** button on a PR makes the root skip it.
- **One mode** (`economy`, `balanced`, `quality`; `mesh mode`) per run, per project or as the host default: economy takes the low end of the fitting band, balanced takes the band as it comes, and quality takes its high end, on light and mid picks. A mode changes the model, never the effort, and no mode touches a strong pick, the lead, planning or the security pass. **Pace** (`patient`, `normal` the default, `urgent`; `mesh mode --pace`; the old `frugal` reads as `normal`) is the second axis: `patient` for work with no deadline (local and free models first, waits for a busy local model or a free quota's reset rather than going paid), `normal` to prefer local and free models without ever holding the work up (same order, a busy local model or a spent free pool is skipped and the pick goes on, usually to a paid model), `urgent` for timed work (fastest reliable models first — paid, free-slot local or metered free with headroom — lifts `economy` to `balanced` models, and trims reviews to 1 fast pass while keeping security and risky checks).
- **A quota reserve** per vendor: nothing new starts on a quota window once it is 90% used, a worker that hits a limit moves to the next model of its tier, and `mesh usage` / `mesh cost` show the windows, their pace and what each run spent (the apps' sidebar and drawer carry the quota bars, one row per account of a CLI that has more than one, named). Details: [configuration.md](configuration.md).
- **You can step in at any time:** type into an agent's terminal or chat (what you type overrides), switch its model (`mesh switch`, the composer's model picker), send it back to planning in the same conversation (`mesh send --type task --plan`), interrupt a turn, or go back to before one of your messages.
- **Going back:** press ↶ on one of your messages in the desktop app, the browser or the phone (desktop and browser: also Esc twice), and pick the conversation, the files or both. The chat shows what would go and which files would change before you confirm, a file also changed by you or another agent is kept unless you include it, and **Put it back** undoes it (OpenCode 1 can't bring the conversation back). Files work with every CLI; the conversation of Grok Build and Copilot goes back only in their own terminals. Commits, sent messages, ignored files and a lead's workers stay.
- **Use your own Claude Code, Antigravity (`agy`) or OpenCode session as the root** with `mesh adopt`, instead of a root the daemon starts. Claude Code needs `"crossSessionInbound": "accept"` in your own `~/.claude/settings.json`; OpenCode takes the doorbell through the adopt plugin `./install.sh` installs (`agent-mesh-adopt`), so restart OpenCode after installing it; Antigravity (`agy`) delivers doorbells via `agy agentapi send-message` with in-memory-only credentials bound to your running session process. A lead (adopted or not) can write to an agent of another run or project on the same machine, `mesh send <run>/<name> --type question --body …`; that agent's workers can only reply.

## Change who leads a run

A lead that was stopped by mistake comes back with **Resume**, in its row's menu or under its message box, or by itself when you write to it; its run stays in the project, marked "No lead". To move the work instead, open the run's menu and choose **Hand over to…**: the lead you pick takes the run's agents and open work, and they keep running. The run then says "Led by …", and **Give back** in the same menu reverses it. In a terminal it is `mesh hand-over --run-id <run> --to <lead>`.

You can also ask a lead for it ("take over the payments run", "bring that lead back"). It does that without asking you again; a lead that is still working gets up to 10 minutes at its prompt, and 30 in all, to write its notes first. When a run's lead crashed, another lead of the same project may pick the run up by itself, and you are told. You are asked, with a card to allow or deny, when a lead wants a run whose lead you stopped yourself, or one of another project. The run's agents work on while a card waits.

## What you see while it works

Every agent shows where it is, in the apps and in `mesh overview` (a text view of the run: each agent, its stage and what it is doing): a stage word (planning, building, in review, checks, merged), the model and effort it is **actually** running (read back from the CLI, not what was asked for) and, for a CLI whose todo list the host can read, a progress bar with the step it is on and the list itself. What waits on you (a plan, a question, a permission) is marked "Needs you".

## Say it once: your preferences reach every agent

How you work, and each project's private notes, are kept by agent-mesh (`mesh guidance`) and handed to every agent by itself when its session starts, whichever CLI it is: a worker, a reviewer, a free model, and your own Claude Code sessions. State a preference once ("a question is not an order", "small fixes need no reviewer") and every agent that follows has it. When you state a lasting preference about how you want agents to work, an agent records it there (and only then — when unsure, it records nothing), not in its own CLI's memory, which only that one CLI reads.

## Repos that are ready for agents

An agent works better in a repo that tells it what it can't guess: the command that isn't obvious, the folder that is generated, the trap. Ask a lead to "get this repo ready for agents" and it writes a short `AGENTS.md` (with a `CLAUDE.md` that points to it, so every CLI finds it) and lists the ignored files a new worktree needs. The text is plain project documentation: it helps people with any tool, and never mentions agent-mesh.

It stays true as the code changes: before a worker reports, it corrects the lines of the rules files its own change made false. Where a file is missing, or many commits have landed since anyone looked, the next agent that starts there is told in one line; a quiet project costs nothing. In a repo you share with others, and before changing anything a person wrote, it asks you. Turn it down or off with [`repos.upkeep`](configuration.md#make-it-yours).

## Super projects: one agent across several repos

A super project is a named set of your repos shown together in the apps, with leads that work across all of them. In the desktop, drag a project's tile onto another, or open its menu and pick **Group with…**, then type a name or keep the one suggested. The repos stay tiles, in one frame: its name opens the leads across all of them, a repo's tile that repo's own, and it folds to a single tile. The menu of the name adds repos, renames, folds and splits it up; a repo's menu takes it out. A repo added later is there for new leads, not for those already running. Or set `projects.groups` yourself: `mesh set --key projects.groups --value '{"shop": ["~/projects/shop-api", "~/projects/shop-web"]}'` (a name and at least two repo folders on that host; the value replaces the whole object, so repeat the groups you keep). Start an agent there from a new chat in the app. From the CLI it takes a run and a name: `mesh start-run`, then `mesh spawn --run-id <run> --slug <name> --plain --group shop` (`--plain` is your own conversation in it; a lead starting a worker leaves it out and `--group` replaces the repo).

The agent runs in a folder of the daemon's own whose `AGENTS.md` and `CLAUDE.md` name each repo and its rule files, and Claude Code, Antigravity, Copilot and Codex get each repo as an extra folder (`--add-dir`): Claude Code loads every repo's rules, skills and subagents, and Antigravity each repo's `AGENTS.md` (what else it loads, and what Copilot and Codex load by themselves, is not confirmed). OpenCode and Cursor / Grok Build get the file only, which tells the agent to read each repo's rules. The folders are your own checkouts: agent-mesh never updates them, and tells a lead which ones are behind their origin. Private notes can be kept per super project too (`mesh guidance set --scope group:<name>`). Reference: [`daemon/README.md`](../daemon/README.md), "Super projects".

## Your own browser

`--chrome` in the launch options (the apps' pickers, `mesh spawn --launch`, `launch.args.<cli>`, `launch.projects`) gives the agent your real browser: your profile, logins and extensions. On Claude it is Claude's own flag; on agy, OpenCode, Codex and Grok Build the daemon adds the `browse` MCP server instead (Copilot has no browser). The extension runs commands through `chrome.debugger`, so the agent can read pages you are signed in to, click through them, and hand logins and 2FA back to you.

**Once per machine** (where the browser runs, plus the agent's host), run this yourself — it opens your browser, so it is yours to run:

```
npx @opencode/browse install --agent none
```

It installs `~/.local/bin/browse`, opens the Web Store page for the extension and pairs it (or prints a code when there is no display: enter it in the extension's Options). From WSL run it in WSL with Windows Chrome. `browse status` shows the pairing. On Debian/Ubuntu don't delete `/usr/bin/browse` if the installer suggests it: that file belongs to xdg-utils (it's a symlink to xdg-open), and the agent never uses it — the daemon looks in `~/.local/bin` first and skips anything that resolves to xdg-open. The server updates itself hourly by default; `OPENCODE_BROWSER_AUTO_UPDATE=notify` (or `off`) turns that down. On native Windows with Smart App Control enforced the unsigned `browse.exe` is blocked: the docs name that, and agy's own `/browser` is the fallback there.

Several agents share one relay: each opens its own background tabs in collapsed groups, and your tabs stay untouched unless you lend one with the toolbar button. What it means for safety:

- The agent acts as you on every site you are signed in to, and what it reads (a page, an email) may try to steer it. Turn it on per project or per spawn, not host-wide.
- The relay listens on 127.0.0.1:19988 behind a token; `browse install --remote` widens that (unencrypted: a private tunnel only).
- Read-only askers and reviewers never get the browser, even when the host's launch args ask: an untrusted PR head must not drive your logged-in browser. A researcher starts with it automatically.
- A web chat app's courier (`webapps.sites`, opt-in, [web chat apps](webapps.md)) drives a Chrome profile of its own through `browse`, on every CLI with a browser, never Claude's own `--chrome`.
- When `browse` is missing on the host, the agent starts without browser tools and says so in its chat (with the install command above).

## Memory use

Idle agents don't hold your RAM. An agent that finished is closed after five minutes idle (a reviewer or asker after 15 seconds; a researcher stays on the five-minute line for follow-ups; one waiting on you after ten minutes; `idle_retire` in settings), and its conversation stays. The next answer, task or question reopens it in the same conversation in a few seconds, and approving a plan wakes a planner that was closed while it waited. An agent stopped at a quota limit is reopened by the daemon once the window resets, and a host short of memory or at its agent cap waits rather than thrashing: an agent you start then shows as waiting, keeps your message, and starts by itself once there is room. A closed worker's checkout is removed after 72 hours (its branch and conversation stay, and resuming makes the checkout again).

## Voice and recordings

Dictate to an agent: a voice message is transcribed (Groq, OpenAI, Cloudflare Workers AI, Deepgram or any server that speaks the OpenAI transcription API, such as a self-hosted faster-whisper or whisper.cpp; `transcribe.*` settings, the key kept in your knowledge store, with an ordered fallback chain in `transcribe.fallbacks` for a service at its limit, and a `faster-whisper` model on your own machine as the last resort, `transcribe.local.*`) and the audio is dropped. The apps' **Record** button records a meeting, a call or a note to yourself (your microphone as "Me" and, where the system can share it, the system audio as "Them": Windows desktops do, the Android app records the microphone only), transcribes it as it goes, and opens an agent on the transcript: the `interpret-recording` skill summarises it, lists the decisions and tasks, and gives feedback on an interview. The agent opens in the project or super project the recording is about, picked from the transcript by the models of your `roles.asker.*` chains (catalog-ranked, so the free models that fit come first; a free model may read the transcript, and gets none of your guidance notes; `recordings.no_training_models` keeps a model that may train on prompts out of the pick and the interpreting agent altogether (scratch or picked project), whatever `models.training` accepted), on the usual `mid` model there (of the first usable CLI of that same ranked order, unless `recordings.kind` names one); when nothing fits, or the pick fails (the apps say why), it opens in General on the first model of that chain that starts, stays there, and you reopen the recording where it belongs (`recordings.scratch_model`, `recordings.pick_model`). The desktop and the Android app both record ([`daemon/README.md`](../daemon/README.md), "Voice and recordings").

## Schedules

`mesh schedule add` starts a run or a worker on a **cron** spec (with a time zone) or on an **event** of this host: a PR opened, CI failed, a run finished, or a deploy you report with `mesh deployed` (so `/server-audit` can run after every deploy). Each schedule keeps its run history, a missed slot is skipped unless you ask for a catch-up, and a fire is subject to the same reserve and caps as anything you start by hand (`daemon/README.md`, "Schedules").

You don't have to type it: tell a lead "check this every hour" and it sets the schedule up itself, for its own project. The apps list a project's schedules under **Repeated runs**, with who set each one up, a switch and Delete. What leads may repeat is bounded (15 minutes apart, 48 starts a day in a project, by default), and `schedules.leads` set to `ask` makes each wait for your yes, or to `off` keeps schedules to you. The same goes for a new project: ask a lead for it and it makes the folder, the repo and a lead there (`projects.leads_daily`, 5 a day).

## More than one machine

- **Remote workers:** `mesh pair --for-host` on one machine and `mesh host add <link>` on another link them, and a run led on the first can start a worker on the second (`mesh spawn --host`): it runs there with that machine's repos, CLIs and checks, and shows up as an agent in your run. An agent can message an agent of another open run on a paired host of yours (`mesh send <host>/<ref>`); a send to a host that is away waits and is replayed when it answers. A spawn whose answer was lost finds the run it already made, and a guest run whose leading host is gone, or that nobody touched for `hosts.guest_run_stale_hours` (72 hours; 0 off), is closed where it runs.
- **Apps:** pair a desktop or a phone with a QR code or a link (`mesh pair`); every device has its own token and can be revoked (`mesh devices`, `mesh revoke-device`). A host with no open port is reached through the hosted relay with nothing to set up ([`relay.md`](relay.md)), through your own relay or the daemon's built-in Tailscale node (`meshd --tailscale`); what the hosted relay sees, and how to run your own, is in [`relay-privacy.md`](relay-privacy.md) and [`self-hosting.md`](self-hosting.md).
- **Knowledge store:** your hosts, notes and secrets live on one home machine and the others use them over the link you mark as yours. A worker you place on a host you do not own gets a short **lease** (10 minutes, renewed while it lives, 12 hours at most, ended with the worker) that opens only the store and the secrets, never your private guidance or your ssh agent; every use is logged (`mesh lease-list`, `mesh lease-log`, `mesh lease-revoke`) and `knowledge.leases` turns it off. While a lease lives, that host's daemon can make any call the lease allows, not only its worker's.

**A way back in.** `mesh ssh` signs its login at your home server through the relay, so an agent that stops the home or breaks the relay would cut the connection it needs to undo that. `mesh break-glass add --host <host>` puts a key of this machine on that host, proves it logs in, and keeps it as a fallback used only when the home can't be reached (you get a notice when it is). Until one logs in, `mesh ssh` refuses a command that stops, restarts or masks agent-mesh on that host, or powers it off, and says how to add one. Pairing a device also survives a lost reply: if the answer to a pairing link never arrived, the same device can redeem it again, and nobody else can.

## Use a secret on the host you work on

By default `mesh secret run` runs the program on the home host that holds your secrets, in a scratch directory. When the program must run where you work (a deploy tool with its config there, for example), the agent asks once: `mesh secret request --name <secret> --program <absolute path> [--inject-as <VARIABLE>] [--dir <directory>] --why <one line>`, asked from the directory it will run in — without `--dir` the request defaults to that directory (`--dir ""`, or `"dir": ""` in `--json`, asks for the scratch directory instead). You approve it with `mesh secret approve --id <id>` on the home host, or the Approve button in the desktop app's Settings › Knowledge list, and from then on `mesh secret run <secret> -- <program> …` runs it on that host, in that directory, with the value kept out of transcripts, logs and disk. Each approval is for that exact program, host and directory (a program you allow yourself in the policy alone runs on the home only); files in the approved directory may configure the program, so approve a directory you trust. The request shows the directory in the notice and the app. An owned host's meshd approves for itself, so only mark hosts you control as owned. Take one approval back with `mesh secret-revoke --name <secret> --program <path> --host-daemon-id <id> [--dir <dir>]` (or the Revoke button in an app's Knowledge list). Delete the secret, un-own or revoke its link, or (for the broad policy list) take the host off the secret's run-on list to stop it; it takes effect at the next run. A request you don't decide expires after 24 hours.

## Mail, calendar, files and tasks

Connect Google or Todoist once in Settings › Knowledge, and agents on any CLI can read your mail, calendar, files and tasks, write drafts and keep your own lists. `mesh spawn --mcp gmail` gives a worker the service from the start; an agent that finds it needs one adds it itself. Sending, sharing, inviting and deleting wait for you, with the whole message shown. With a private and a work account you say which project uses which. [Connected services](configuration.md#connected-services) has the setup and the exact rules.

## Notifications

The host decides what is worth a ping, once, for every app: an agent **stuck** on something only you can answer (a plan, a question, a permission, a lead in error), an agent that **answered** a question you asked, and a Claude agent whose server-side **experiment** (`atis`, in its transcript) first appeared or changed — shown as `atis <value>` in `mesh agents` and in each app's agent details view (the desktop side panel, Android's details sheet) — not on the model lines, where an agent's card and the composer's model button draw only a small flask by the model (its tooltip or content description names the experiment and its value) — watch-only. The desktop shows a native notification and a tray badge; the Android app gets a push even when it is closed, through UnifiedPush (an ntfy app pointed at your own ntfy server or ntfy.sh). Which events notify is a host setting (`app.notify.events`).

**In a browser**, Settings › Notifications has "Notify this browser": your browser's own push service (Google's, Apple's or Mozilla's, whichever the browser uses) then carries each notification from your host to that browser while the page is closed. That service sees when a push is sent and how big it is, never what it says (it is encrypted for that browser). It is off until you turn it on there, one browser at a time, and "Turn off" removes it. On an iPhone it needs the app added to the Home Screen and the page served over HTTPS.

## The desktop app

Beyond the run's pipeline (the [README](../README.md) shows it): a command palette (Ctrl+Shift+P, or Ctrl+K) that finds hosts, runs, leads and agents; a project shell on the host; the composer with `/` commands and skills, pasted images and files (Claude Code, agy and OpenCode), and a queue for what you send while an agent is busy; rename a lead or hand it over, and delete a lead or a worker, from its menu; Open in editor; a Settings screen generated from the host's own settings table, and **Settings › Accounts**, which adds, renames, orders and removes a CLI's accounts, marks one paid or free, saves an API key and opens the provider's login in an attached terminal (buttons for both apps are cut: they attach a terminal, they type nothing). An account an agent runs on shows beside its model, and a CLI with more than one account adds an **Account** choice to the composer's picker. Six themes (Dracula, Alucard, Catppuccin Mocha and Latte, Tokyo Night, Nord) and rebindable shortcuts. **General** is the place for work of no project: a search, something in your browser or mail, a question about this computer. A conversation there is a lead like any other, with no repository; it hands a project's work to a worker in that project, keeps files worth keeping in `~/agent-mesh/<date> <title>/`, and helps you set agent-mesh up when you ask. Started in the wrong place? Tell the lead to carry on in General, or in a project: a new lead there goes on from its notes.

- **Stop and Resume.** While an agent works, its empty message box has Stop in place of Send (or press Esc). A stopped agent says so under its message box, with Resume there, in its menu and in its closed terminal; a message to it brings it back too.
- **Earlier runs,** in a project's menu, lists the runs that are over with their agents: open a chat, or resume an agent.
- **Plans.** A plan's card picks the model and effort that build it (**Build with**), or leaves that to the host. **Send a message** in an agent's menu sends a task, an answer or a note, and a task can be planned first.
- **Held messages.** A message the agent can't take yet says why it waits, with Open terminal where that settles it. If a draft in the terminal is in the way, Send anyway shows you the draft before it clears it.
- **Held work.** What the lead put off is in the Overview under "Held for later", with Start now and Remove.
- **Promised word.** When an agent waits on another's word, the record is in the Overview under "Promises" (who waits for whom, for what, due when, last news, overdue marked); the daemon rings the one who owes and tells the waiter of news and slips, so nobody has to remember.
- **At a usage limit,** an agent's menu has Switch to next model.
- **Archive,** in an agent's Details, removes its worktree and keeps its branch and chat; Restore makes the worktree again. It first says what is not pushed yet.
- **Small windows.** The window goes down to 940 by 600. Split view shows the chat beside its terminal; when that and a side panel don't both fit, the one you opened last stays.

## In a browser

Nothing to install: from any device open the hosted page, [agent-mesh.luisotee.com/app](https://agent-mesh.luisotee.com/app/). It offers Show a code first (a QR code plus a typed code, for a signed-in phone or desktop to approve) and Enter a code second (type the code a signed-in app shows, or paste its full link); the phone holds the camera, the browser never scans. Sign in with the code the phone's or desktop's "Sign in a browser" screen shows, or `mesh pair-browser` prints; the traffic is end-to-end encrypted through the relay the code names (the hosted relay by default), which keeps nothing. On a host with its own relay, open the link or scan the QR code that screen shows — they carry the relay — which works only if that relay has a public HTTPS certificate; otherwise move the host to the hosted relay (`mesh set --key relay.url --value ''`, `mesh set --key relay.tcp --value ''`, `mesh set --key relay.hosted --value true`). The daemon also serves the same app itself, so no app has to be installed: on the machine that runs meshd, open `http://127.0.0.1:47600` (from Windows too, when meshd runs in WSL with mirrored networking) and sign in once with the link `mesh pair --web` prints. The page is the desktop app in a browser, minus the tray, the update check, the scan for a daemon on this computer and the recording of the computer's own audio. On a phone it has the Android app's layout: the project tabs with Leads first, then the lead's chat, with a key bar over the terminal; on a tablet the project pane and the side panel open over the chat. Every project, lead, agent, diff and terminal has its own address, so Back, a new tab and a bookmark work, and a **Next waiting** button and shortcut go to what waits for you. It talks only to your daemon and stays signed in until you revoke it in Paired devices, and it installs as an app (Chrome and Edge's install button or the palette's "Install as an app"; on iPhone and iPad, Share › Add to Home Screen). A phone reaches the loopback page only where meshd's address is reachable from it, which is why the hosted page exists; for your own build behind HTTPS, see [`self-hosting.md`](self-hosting.md). See [the daemon README](../daemon/README.md#web-client).

## Plugins

A declarative plugin is a folder with a `plugin.json` that ships skills, and nothing that runs (an install refuses one that carries Claude Code hooks, MCP or LSP servers, `bin/`, agents or commands: [daemon/README.md](../daemon/README.md#plugins)) (a plugin's agent profiles are read once the daemon's profile resolver lands; until then they are not picked): `mesh plugin install --source <git URL or folder>` (pinned to a commit; list with `mesh plugin`). The skills and the protocol are themselves a plugin, `agent-mesh`, for Claude Code (`/plugin marketplace add Luisotee/agent-mesh`), `agent-mesh-root` (the four skills only a root uses, loaded for a root's launch alone) and `make-concise` are two more.

## The apps

The **desktop app** (`app/`, Windows and Linux) and the **Android app** (`android/`) are clients of the same daemon: they list the runs and agents, show an agent's terminal, answer plans and questions, and change settings, on this machine or on another one you pair. On the host, the desktop app's **Phone** button shows the codes for a phone (Android: the app, then the pairing code; iPhone: the web client, signed in), and `mesh pair --name "my phone"` prints the one-time link a device redeems; the hosted relay reaches a host that has no open port with nothing to set up, and your own relay or Tailscale works the same ([`relay.md`](relay.md), [`self-hosting.md`](self-hosting.md)).

- **The run as a pipeline:** the side panel shows each worker's road to a merged PR (Plan, Build, Review, Checks, Merged) and what it does now, with the run's mode and what it used of each subscription.
- **New project, from any app:** the rail's **New project** tile (on Android and at the browser's phone width, the last tab; also in the palette and the first start) opens the New lead page with a new folder picked. Write the idea and press Start: the host makes the folder with a Git repo and its first commit (under `repos.dir`, else the folder holding most of your projects, else `~/projects`; type a name or a path to put it elsewhere), adds it to the rail and starts the lead. **Private GitHub repo** appears when that computer's `gh` is signed in, off by default: a private repo is made and the first commit pushed to it. When the computer lacks Git or a signed-in CLI, its setup card is above the message and Start waits.
- **Chat or CLI:** every agent has both, on the same process, and a project shell next to them.

![The desktop app's chat view: a worker's conversation, with the files it changed beside it](media/desktop-chat.png)

![Knowledge: the servers and notes agents are told about, on made-up entries](media/desktop-knowledge.png)

The Android app opens on your leads, those that need you first, with a tab for each project and its agents under each lead. Prompts (a plan, a question, a permission) are cards you answer in place, an agent's in its lead's chat too, and the plan limits are rings at the top.

<p align="center">
<img src="media/android-leads.png" width="230" alt="Android: every lead, the ones that need you first, with a tab per project">
<img src="media/android-project.png" width="230" alt="Android: a project, with its lead and the lead's agents as a tree">
<img src="media/android-chat.png" width="230" alt="Android: a lead's chat, with a question from one of its agents to answer">
<img src="media/android-super.png" width="230" alt="Android: a super project, a frame round its repos' tabs with the leads across them">
</p>

<sub>Drawn from the app itself with made-up projects (`android/README.md`, "Pictures for the README"); framed versions for sharing are in [`docs/media/promo/`](media/promo/).</sub>

Each release carries both apps: a deb, an AppImage, a Windows installer and zip (not code-signed, so SmartScreen warns on the first run: More info, then Run anyway), and an Android APK signed with the app's release key (install it from the release; it is not on Google Play). An installed AppImage or Windows installer updates itself from the newest published release; the daemon updates itself from signed releases at a quiet hour, and the Android app has no updater, so install the new APK over the old one. To build them yourself, see [`app/CLAUDE.md`](../app/CLAUDE.md) and [`android/README.md`](../android/README.md); [`releases.md`](releases.md) has the runbook.


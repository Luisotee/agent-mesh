# User guide

What you can ask agent-mesh for, and the apps. The short version is in the [README](../README.md); settings, costs and privacy are in [configuration.md](configuration.md).

## Ways to use it

You don't have to type the commands: agents use these skills on their own when a request fits ("have the shop-api agent add `restockedAt`", "get Gemini's opinion on this PR").

### Change or ask about another repo, without leaving yours

| You say | What happens |
|---|---|
| `/delegate add rate limiting to the webhook route in notifications-service` | A worker in that repo plans, gets approved, codes, tests and opens a PR. |
| `/delegate how does shop-api compute restockedAt, and is it ever null?` | A read-only agent in that repo answers. Ask it again later and it still has what it read. |
| `/delegate send the review on shop-api#88 to the agent that made that PR` | That worker's conversation is reopened, with its research, and it updates the same PR. |

### Let Claude direct cheaper models on your other subscriptions

A root can hand the work to agy, so the planning and reviewing happen on Claude while the typing happens on Gemini, billed to your Google subscription:

```
/delegate with agy: add tests for the date parser in shop-web and admin-web
```

The root picks each worker's CLI, model and effort by the task: a tier (`light`, `mid`, `strong`) says how strong (or a named profile, a tier plus its own chain, efforts, MCP servers and a when-to-use note: `mesh profiles`), and the pools differ in size (Claude is big, agy's plan small and kept for a second family or for relieving Claude; OpenCode's `mid` and `strong` tiers start on DeepSeek V4.1 Flash when the host has OpenCode Go, then fall back to the free models). Go is optional: without it, the OpenCode chains start at the free models. An agy worker's `strong` tier plans on the strongest model that still has quota. The tiers are settings (`mesh settings --prefix tiers`): yours to change. The daemon reads Claude's and agy's quotas and OpenCode Go's meter, records an OpenCode limit the CLI reports, moves a worker that hits one to the next model, and by default starts nothing new on a vendor once its quota is 90% used. On OpenCode Go it runs DeepSeek V4.1 Flash or any Go model as cheap or cheaper (`opencode.go_models`): the dearer ones share one allowance and spend it far faster, so the daemon refuses them. A Claude worker's tier chain may also name a Go model: the daemon launches Claude Code against Go with the model's context window, prices the turns at Go's prices, and holds a Go model that fails a one-turn canary after a Claude Code update.

### Work through a backlog

Keep a running `TODO.md`, add to it as things come up, and when a batch has piled up hand over the whole list:

```
/delegate work through TODO.md
```

The root sorts it into a few themed groups, shows you a board (which worker takes what, in which repo, on which model) and waits for your one go. Then as many workers run in parallel as the host carries (`caps.working`, sized from its cores), one PR per group, each PR reviewed, and the findings go back to the worker that wrote it. You come back to a table of PRs with a suggested merge order. The root writes no code itself, so its context stays small however long the list is.

### Reviews from several vendors

```
/delegate-review 88           # PR #88 by the reviewers its size calls for
/delegate-review all 88       # by every installed CLI
```

Each reviewer works inside the repo at the PR's head and changes nothing. You get one merged list of findings, each checked against the code, with who found it. In a repo you opted in (`review.security.repos`), a PR that could let someone read, change or run something they shouldn't also gets a separate security review.

### Learn from projects like yours

`/find-peers` searches GitHub and the web for open-source projects that share your repo's core mechanisms, ranks them by overlap rather than stars, and on your yes clones and registers each one as a peer. `/harvest-peers` then asks them all at once (a fresh read-only asker each, on free models first) for ideas and bugs you may have, checks every finding in your code, and files the survivors in your tracker on your yes.

### Skills that work on their own

- **`/check-plan`** checks a plan you or your agent wrote against the code: verifies its claims, finds the strongest objection, gives a verdict and fixes the plan. Every mesh worker runs it before sending a plan.
- **`/make-concise`** rewrites a repo's `CLAUDE.md` / `AGENTS.md` in concise plain English without dropping a rule, with a validator that fails on anything lost.
- **`/server-audit`**: you say "audit <host>" and the agent does the rest. It scans the server from outside as an attacker would (nmap, ssh-audit, testssl.sh, nuclei), checks the cloud firewall, reads it from inside without installing anything (Lynis, Trivy, docker-bench-security), compares what runs with the `projects` your knowledge store lists for the host, has a model of another family review the findings, and gives you a ranked report with numbered fixes. It changes nothing without your yes per item (`approved: C1, C3`), and re-runs the tool that found a finding after each fix. It stores its own `audit-<host>` note (the history of finding IDs), and a schedule on the `deployed` event (`mesh deployed`) can start an audit after each deploy.

## How a task runs, in detail

- **Agents work inside the repo, not from outside it.** Each worker follows the target repo's own instructions, hooks and skills.
- **You can watch and step in.** Every agent runs in a terminal the daemon hosts; the apps attach to it, and what you type there overrides the agent that started it.
- **Plan first, then the same agent executes.** Large tasks plan on the tier the root picks and get reviewed before any code changes; approval reopens the *same conversation* on the execution tier the root names. Small tasks skip the plan. A later "think about it" (research, options, a rewrite, an optimisation) sends a worker back into planning in the same conversation (`mesh send --type task --plan --tier <tier>`, or "Plan first" in the desktop's message dialog), on the tier the root names, with an optional higher effort; Claude workers plan in Claude Code's own plan mode.
- **Claude, Gemini, Copilot and OpenCode as reviewers and workers in one run** (each as far as its adapter goes), with a PR reviewed by several vendors at once.
- **Supervised, not fire-and-forget.** Every message is stored before a doorbell wakes the recipient, so a missed doorbell loses nothing. The daemon flags an agent that went silent, exited, sits at a dialog or hit a quota.

## The apps

The **desktop app** (`desktop/`, Electron) and the **Android app** (`android/`) are clients of the same daemon: they list the runs and agents, show an agent's terminal, answer plans and questions, and change settings, on this machine or on another one you pair. On the host, `mesh pair --name "my phone"` prints the one-time link a device redeems; a self-hosted relay (`docs/relay.md`) reaches a host that has no open port.

- **The run as a pipeline:** the side panel shows each worker's road to a merged PR (Plan, Build, Review, Checks, Merged) and what it does now, with the run's mode and what it used of each subscription.
- **The live dock:** a card per working agent, tinted by its stage, the most urgent first; what waits on you (a plan, a question, a permission) carries a "Needs you" pill.
- **Knowledge:** Settings › Knowledge lists your hosts, notes and secrets (a secret's value is typed into a password field and never shown again).
- **Chat or CLI:** every agent has both, on the same process, and a project shell next to them.

![The desktop app's chat view: a worker's conversation, with the live dock and the run's pipeline beside it](media/desktop-chat.png)

![Settings, Knowledge: the hosts, notes and secrets agents are told about, on made-up entries](media/desktop-knowledge.png)

The Android app shows the same run: what waits on you, the plan to approve, the chat and the drawer with the quota footer.

<p align="center">
<img src="media/android-live.png" width="230" alt="Android: the live runs, with a plan waiting on you">
<img src="media/android-plan.png" width="230" alt="Android: a worker's plan with the Approve button">
<img src="media/android-chat.png" width="230" alt="Android: a worker's chat, with the model picker and the mic at the composer">
<img src="media/android-drawer.png" width="230" alt="Android: the drawer, with the projects, the agents and the quota bars of Claude and agy">
</p>

<sub>Taken on a phone against a throwaway daemon with a made-up run (`pnpm shots`, `android/README.md` "Pictures for the README"); framed versions for sharing are in [`docs/media/promo/`](media/promo/).</sub>

Both apps are built from their folders (`desktop/README.md`, `android/README.md`): a deb, an AppImage, a Windows installer and zip (unsigned, so SmartScreen warns on the first run), and an Android APK. [`docs/releases.md`](releases.md) has the runbook.


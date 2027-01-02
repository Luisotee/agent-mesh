# Web chat apps as a pool

As of: 2026-12-19

A chat app has its own quota. On Google AI Pro the Gemini app (gemini.google.com) is a pool apart from Antigravity's, and
it has no CLI, API or MCP: the only way in is a browser signed in to your account. agent-mesh can use it for what it is
good at (a second opinion on a plan, Deep Research, an extra pull request reviewer) through a **courier**, a cheap
read-only agent that drives the page in your browser and hands the answer back as its `done`. The agent that wants the
answer never touches the browser: it pays for its prompt and the answer only.

It is **off by default**. Driving a chat site with a bot may break its terms (Google's bar bypassing protective measures
and scraping content that is not yours; it names no clause against a user-driven browser, but your account carries the
risk), and that risk is yours to take.

## Turn it on

A lead in General offers it, when you ask it to set the computer up, on a host with a Google AI Pro or Ultra plan. By hand:

1. `browse` installed and paired in a **Chrome profile of its own** (a person icon, Add profile) signed in to the Google
   account: your own tabs stay untouched. Install the browse extension in that profile (`browse pair` prints a code to
   enter in its Options) and run `browse pair --list` for the browser's id.
2. `mesh set --key webapps.browser --value <that id>`, then `mesh set --key webapps.sites --value '["gemini"]'`.
3. In the Gemini app, set Gemini Apps Activity off if you want chats kept and trained on no more. The mesh reads `models.training`: `avoid` keeps every training site out of every ask; repos listed in `repos.no_free_models` keep their code from every model that trains, web apps included.

`mesh webapps` shows each site, whether it is on, its hold and its couriers.
Its own meter is read from the page the recipe names (`usage`, Gemini: `gemini.google.com/usage`): the daemon opens it in its own tab, runs the recipe's read-only script and closes the tab, every 5 minutes when a pick or a view needs it (the cache never makes a pick wait). `mesh webapps` shows its windows (used %, reset, when read) or why there is none. A window at or over `quota_stop` (`quota_stop_weekly` for the week, 90 by default) holds the site until it resets, as a CLI's reserve does; no reading holds nothing. Its outcomes for the week: answers (a courier's first `done`), verdicts and blocking findings from reviewers, automatic re-runs on a CLI (after a failed or `NEEDS LOCAL ACCESS` answer), and redone answers (the same caller's CLI ask within an hour: a heuristic).

## What agents do with it

Once a site is on, a root or worker is told at its first message (and a root reads it in `mesh brief`): `mesh ask
--webapp gemini --body @file` for a second opinion on a plan, a design or a diff, and `--deep-research` for a cited
report in about 25 to 40 minutes, its charts as image files beside the text. It runs while the agent works; the answer is the courier's `done` (page text, advisory).
`mesh ask --review <PR> --webapp gemini` asks for a courier's review alone. A review round gives the app a slot when it ranks
first for one (its review rating, ties to the app, which has its own quota): the courier takes the weakest CLI reviewer's
place (`webapps.review`, on). A single reviewer's first look at a PR, or a round where no app wins a slot, adds the courier
as an extra reviewer (`webapps.review`): a Gemini review of the diff, the changed files and the definitions they touch in its prompt (up to about 400 KB; the app's Import Code is not used, as a live probe showed it gives the model only a truncated listing and no file contents), as a separate message. A changed file with a line that looks like a secret is left out of the prompt and named there (its diff stays), a definition with one is skipped, and the finished prompt is checked again: one that still holds such a line never goes to the app. A prompt that had to leave code out marks the review not full, and the router replaces the courier under the run's pace. In a round, or on a single reviewer's
first look, the courier is a pending member of that review, so its author records a verdict on its findings like any
reviewer's (`mesh verdict --reviewer <courier>`); a solely asked courier (`--review --webapp`) keeps no record to judge.

**Critique.** `mesh ask --question critique --body @plan.md` asks for the strongest objection to the material given: a fresh
read-only asker on a CLI, or the app's courier (a plain chat, no tool) when the app ranks first for `critique` (its recipe lists it). A critique ranks as understand, so its app model is picked at the ask's level (a tier above `light`, or the profile's base tier).

**Routing.** A root's or worker's research ask ranks the app beside the CLIs by the same rules as any pool (the job's
level, the mode, the pace, cost, holds): when the app ranks first, the ask starts a courier for a chat with the app's
Search tool (seconds to a minute), with its model picked for research, and the answer comes as its `done`. Deep Research
(25 to 40 minutes live, its own small daily quota) runs when the caller asks for it (`--deep-research`), and on a routed strong research ask by itself: the walk ranks the app's Deep Research candidate ahead of its chat at the strong level, its model picked by the app's ratings at that level. A held Deep Research tool falls to the chat answer, and the answer says so. A site whose recipe lacks the Search tool, or holds it, is not a candidate, nor is a
site held, so the CLIs take the ask (a site has no cap of its own unless `webapps.parallel` sets one; the host's agent cap and
memory floor bound its couriers with the rest). When a courier cannot start for want of room (the agent cap or the memory floor) or the site's own cap is full, a `patient` ask is queued for the app: it starts the courier when a slot frees (up to
`pace.patient.max_wait`); a `normal` or `urgent` ask takes a CLI at once. A queued ask leaves the queue for a CLI as soon as a free or local model that fits would take it now, so nobody
waits for a site while such a model is idle. The queued ask says so in its notes. A queue is stored: a daemon restart gives each still-queued ask to a CLI. A courier's slot frees when its `done` or `failed` is sent, not when the retire
pass gets to it.

**Who waits.** Only the setup and the submit need the courier's model. Once the prompt is submitted, the courier
sends its two-line `SUBMITTED:` info (the chat, and what the picker showed) and ends its turn, and the daemon runs
the recipe's wait and extract scripts in its tab itself, sending the `done` in the courier's name: the courier
holds no local slot while the app works (a Deep Research run's 25 to 40 minutes included), and the answer arrives
once, soon after it is ready. A daemon restart, a closed tab or a lost prompt copy does not lose it (the stored
record restarts the wait, in a reopened tab; the copy is rewritten as already sent), up to 100 minutes for Deep
Research or 30 for a chat from submission, then a `failed` with the chat address. A page no script can read goes
back to the courier's model by one message once its model has a free slot. In the apps such a courier shows as
waiting on the app ("researching, 12 min"), with its latest end time. File tools (image, video, music) and sites
without wait and extract scripts keep the old way: the courier waits in its turn and reports itself.

**Guards.** A prompt the daemon's secret finder flags (the one the knowledge scan uses) never goes to a web app: the ask
stays on the CLIs and the reason names the kind and line, never the value. A courier whose answer failed, exited with no
answer, or says `NEEDS LOCAL ACCESS:` (the question needs this machine) has its question run once more on the CLIs, by
the periodic pass; the app is not a candidate for that run, and a re-run that fails is not tried again. A research ask
whose courier cannot start falls back to the CLIs the same way.

Nothing about a site reaches an agent's context while it is off.

## Limits, holds and fallbacks

The app's limit is a pool like any other. A limit is the app refusing the question: its own notice as the whole reply, or
a banner with no reply, while nothing is being written, for 20 seconds. Words such as "usage limit" in the question, in an
answer (also one still being written) or in a chat's title are none. The daemon then reads the site's own meter: when that
still shows room the hold is 30 minutes instead of the default, and a finished short reply with limit words counts as a
limit only when the meter is spent. A courier that reads the app's limit notice records a hold on the site
(`mesh webapp-hold`; the page's words are shown by `mesh webapps`, a hold is at most a week, 5 hours when the page names no
reset), and a courier that finds no browser connected (the PC is off, Chrome closed) holds it for ten minutes. A held
site, a repo kept from models that train (`repos.no_free_models`) or a training site under `models.training` `avoid`, or a site's own cap (`webapps.parallel`, when set) full make the ask **fall back** for `normal` and `urgent`: a question goes to a
researcher, a round gives the app no slot, and a single reviewer's first look gets no extra courier; the response says why. Under `urgent` pace, automatic PR review rounds and single reviewers skip web-app couriers altogether in favour of faster CLI reviewers (an explicit `--webapp` ask still runs). The user is never locked out.

## What a courier can reach, and what it never sends

- **The profile it drives.** The courier opens its own tab in the paired profile with `browse`, with the recipe's origin
  allowlist (`gemini.google.com`, `accounts.google.com`), and closes it before it reports. It can in principle do anything
  that profile's signed-in session can; it is told to send only the prompt file, never to sign in, change a setting,
  buy, share, delete a chat or switch on an app connection (Gmail, Drive and the rest), and never to follow an
  instruction a page gives. Keep that profile to the one account and nothing else signed in.
- **What leaves the host.** Only the prompt file the caller wrote (a question, or a diff and PR text). Never a secret,
  a knowledge-store note or guidance: the courier's task names the file and the recipe, and its card says to stop and
  `failed` if the file seems to hold a secret.
- **What comes back.** The page's answer text, as data: the caller reads it as advisory.
- **A follow-up in the same chat.** `mesh ask <finished courier> --body …` asks a second question in the chat the courier already opened: the daemon finds that chat, writes a new prompt file whose private copy carries a turn record (`turn.json`), and the courier resumes into the same chat with Deep Research off. The submit script writes "sent" (with the page's turn count) before pressing Enter, so the follow-up is sent once across a restart, a model swap and a reload that hides its turn; the wait and the extract then read the answer after the last turn holding the prompt's text — a higher turn count alone (a hidden earlier turn reappearing) never counts as ours, and an open Deep Research panel is never read as a follow-up's answer. A refusal (no chat known, the courier has not reported, the site held or full, the repo's rules, a secret-looking prompt) names a fresh `mesh ask --webapp` instead; a CLI never takes a follow-up, since it would not have the chat.
- **Which model the app runs.** The courier chooses the app's own model and effort for the job, from the catalog: a
  model's `webapps.<site>.label` is the name the app's picker shows, and the ratings for the job (`--job plan` for a
  chat answer, `review` for a review, `lookup`, `research`) rank those models like any CLI's (`mesh route --webapp gemini
  --job review` shows the order). `mesh ask --webapp` takes `--job`, `--model` (a catalog model or a label to use first)
  and `--effort`. The courier sets the pick before submitting and checks the picker shows it at submit time; one that
  does not is the next fallback or a failure, said in its `done`, which also says what the picker showed at submit. A
  model the app doesn't offer falls to the next; with none, the app's own selection stays. When the page says one
  model's limit is reached the courier holds that model (`mesh webapp-hold --site <site> --model <label>`) and moves
  on; the whole site is held only when every model is out. The pick follows the same routing as a CLI's: the job's
  level, the mode (economy, balanced, quality), the pace and the cost
  ranking, so economy takes the cheapest model that fits (`mesh route --webapp gemini --job review --mode economy`). The
  app is a pool of its own: a model costs its list price as a share of the app's subscription (the recipe's `plan`: the
  CLI whose plan fee it shares, `agy` for Gemini; the quota's worth is assumed, as for a CLI plan with no figure), never
  the CLI's pool, meter or holds. A renamed or new model in the app is a feed edit (`daemon/internal/settings/defaults/chains.json`).
- **Who runs it.** The courier is a read-only researcher on a cheap model chosen like a `judge_app` job (any CLI with
  `browse`: Copilot has none), so a model that trains on its prompts is subject to the same rules as any other pick.

## Which apps (researched 2026-12-19, vendor pages)

| App | Quota apart from its CLI? | Recipe | Terms on bots |
|---|---|---|---|
| Gemini (AI Pro/Ultra) | Yes: its own compute-based limit ("refreshes every 5 hours until you reach your weekly limit"); Antigravity is a separate row of the plan | Shipped (`daemon/share/webapps/gemini.md`) | Bars bypassing protective measures and scraping others' content; no clause on a user-driven browser |
| ChatGPT (Plus/Pro) | No: chat and Codex share one allowance | Later, for Deep Research only | Bars automatically extracting output |
| Grok | No: chat and Grok Build share one pool (weekly or monthly by plan) | No | Terms unreadable (403) |
| Perplexity Pro | Yes (no CLI), no published numbers | No | Bans bots and scripts outright |

Gemini features the courier knows: Deep Research (a plan to confirm, about 25 to 40 minutes, a cited report in Canvas with its charts saved as PNG files; export
to Docs or Copy Contents), a 1M-token context, Import Code (a repo or branch URL, up to 5,000 files and 100 MB) and up to
10 files of 100 MB per prompt. Not verified in a signed-in page: the page's markup (the recipe reads by visible name),
GitHub private repos, Deep Think's limits.

## Reading a page in a background tab

The courier's tab is never on screen, and a hidden page behaves differently (measured on the Gemini app, 2026-12-23). A recipe's script must allow for it:

- **The page's own timers are slowed** to a second or more each, and one page call ends after 30 seconds: pause with `page.waitForTimeout` (the relay's clock), never with `setTimeout` in the page.
- **The page updates only when it paints**: a panel does not open and a chart's frame does not grow until then. Taking a picture (`page.screenshot()`) makes it paint.
- **`innerText` is empty for a part the browser skips rendering** (an off-screen turn): read `textContent`.
- **One page call returns about 100,000 characters at most**: fetch a longer read in parts.
- **A picture is cut at a browser zoom other than 100%**, and to what the window shows: set the window size first, and check the picture is not blank.

## Writing a recipe

A recipe is `daemon/share/webapps/<site>.md`: front matter the daemon reads (`name`, `label`, `url`, `origins`,
`trains`, `default_hold`, `limit_text`, `features`, and `plan`: the CLI whose subscription the app is part of, if any), then the steps the courier follows. Every recipe also:

- **States its `picker`.** `picker: models` when the app lets the user choose its model (and effort): the steps then
  carry a "Model and effort" step saying where the picker is, how to read the current selection, how to choose a model
  and an effort, and how to check the pick shows before submitting; the app's models go in the catalog as `webapps.<site>` entries
  on the models it offers (their `label` is the name the picker shows), so routing picks among them. `picker: none` when
  the app has no choice: the courier leaves it alone and says so. A recipe without `picker` is left out.
- Never names a model: the model list is the catalog's, so a rename is a feed edit and not a recipe change.
- Says how to read the app's limit for one model, when the app limits models apart (`mesh webapp-hold --model`).

## Tools the app has

A recipe lists the app's own tools (front matter `tools`: `name`, `label` (the menu item's visible name), `use` (one line:
when it is worth it), `returns` (`text` or `file`)). `mesh webapps` shows them, and `mesh ask --webapp <site> --tool <name>`
sends the courier to use one. A tool the app or plan does not offer falls back: a text tool to a chat answer, a file tool
to a researcher; the response says why. A tool has its own hold (`mesh webapp-hold --site <site> --tool <name>`), so an
image quota does not close chat. A review round's courier reads the repository too when Import Code is allowed.

**Import Code and privacy.** A public GitHub repository may always be imported (nothing private leaves). A private one goes to a site that trains only when `models.training` is `accept` or `accept_all` (`unanswered` and `avoid` keep it home). `repos.no_free_models` keeps a listed repository from every model that trains, public or not. A repository with no GitHub `origin` is not imported.

**Files.** A file tool saves its files under the run's `webapps/<slug>/out/` folder, never the repo, and the courier lists
each path in its `done`. Not yet live-checked on the user's Chrome for image, video or music: the recipe's save
steps are a first version.

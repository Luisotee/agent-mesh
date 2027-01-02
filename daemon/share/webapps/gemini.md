---
name: gemini
label: Gemini app
url: https://gemini.google.com/app
origins:
  - gemini.google.com
  - accounts.google.com
trains: true
default_hold: 5h
usage: https://gemini.google.com/usage
usage_script: gemini-usage.js
picker: models
plan: agy
jobs:
  - research
  - critique
limit_text:
  - reached your limit
  - limit for chats
  - come back later
  - try again tomorrow
  - usage limit
tools:
  - name: import-code
    label: Import Code
    use: a question about a whole codebase (a review, a second opinion on a design that the repo already shows, an explanation); the diff alone is not enough
    returns: text
  - name: search
    label: Search Google
    use: a question whose answer needs current web facts, with sources; the app grounds it on its own
    returns: text
  - name: canvas
    label: Canvas
    use: a document or a small runnable web or code preview the caller will reuse; its text comes back, not the file
    returns: text
  - name: image
    label: Create image
    use: an image for the user's material (promo, a diagram of a concept); a file, from the app's own image quota
    returns: file
  - name: video
    label: Create video
    use: a short video from a prompt; a file, from the app's own video quota (daily limits)
    returns: file
  - name: music
    label: Create music
    use: a short track with lyrics; a file, from the app's own music quota
    returns: file
  - name: deep-research
    label: Deep Research
    use: a cited report on a question, about 25 to 40 minutes (the same as --deep-research); its charts come back as image files beside the text
    returns: text
features:
  - "Deep Research (`--deep-research`, and by itself for a strong research ask): a cited report on a question, about 25 to 40 minutes, on the Gemini app's own quota; its charts come back as image files beside the text. Best for surveys of a library, an API, a market or prior art."
  - "A second opinion on a plan, a design or a diff: a different model family with a 1M-token context (a whole spec or a large diff fits)."
  - "Import Code: a GitHub repo or branch URL (or a folder), up to 5,000 files and 100 MB, so a public repo can be read whole; up to 10 files of 100 MB per prompt."
---
# Gemini app recipe

Quota: Google AI Pro/Ultra. The app's limit is compute-based, refreshes every 5 hours up to a weekly cap, and has no
count to read; the page tells you when it is out. It is a pool apart from Antigravity's and from the Gemini CLI's.

The page changes without notice: find controls by their visible name in `browse snapshot`, never by a remembered
selector, and trust the snapshot over these notes. Words below in quotes are what the page showed when this was
written (December 2026).

1. **Open.** `browse navigate https://gemini.google.com/app --browser <browser> --group "<your tab group, named in your task>"
   --keepOpen --allowedOrigins '["gemini.google.com","accounts.google.com"]'`; keep the `tab` id it prints. A follow-up
   task names an existing chat instead: open that chat's address (its `/app/<id>`), never the bare landing page. A fresh chat has a
   prompt box with a "+"/tools menu. Signed out (a "Sign in" button or an accounts.google.com page): sign in is the
   user's alone. Hold the site for an hour (`mesh webapp-hold`), tell the user with `mesh send user --type notify`
   ("the Gemini courier's Chrome profile is signed out"), then `failed`.
2. **Limit.** If the app itself says the limit is reached (its own notice, with words like this recipe's `limit_text`),
   do not retry: hold the site until the time the page names (else the default hold) and `failed`. Those words in a
   question, an answer (also one still being written) or a chat's title are no limit, nor is "almost at your limit".
3. **Model and effort.** Your task's "Model and effort" section says which model and thinking level to use; follow it.
   The picker is the button named "Open mode picker, currently <model> <level>" (to the right of the prompt box). Its
   menu lists the models as radio items (written December 2026:
   "Auto", "Helium", "Neon", "Carbon"; the label to match is the model name inside the item's text) and a "Thinking
   level" item that opens "Low", "Medium" and "High". Click the wanted model, then open "Thinking level" and click the
   level (the nearest one if the task names an effort the picker lacks: `low`→Low, `medium`→Medium,
   `high`/`xhigh`/`max`→High). A model the menu lacks or shows disabled: the task's next fallback. If the page says
   one model's limit is reached, run `mesh webapp-hold --site gemini --model <label> --until <time the page names> --why
   "<its words>"` and take the next; hold the site (step 2) only when every entry is out. The same pick applies to a
   Deep Research run (step 5). Before you submit, read the picker's name again: it must show the model and level you
   chose; one that does not is a fallback (the next in the task's order) or a failure, said in your `done`, which says
   what the picker showed when you submitted. Never open the "Settings" or "Task" controls.
Tools. Only when the task names one (its "Tool" section); the menu is the "Upload and tools" button left of the
prompt box, its items are the menu's checkboxes (checked = on for this chat), "More uploads" (Import Code is there) and, on some
loads, "More tools": a tool the menu does not list (Deep Research, Canvas, music) is in there. Click it, again if nothing opened.
A follow-up in an existing chat is a chat answer: switch Deep Research **off** and check it is off in that menu
before you submit — a Deep Research chat still has it switched on in its box, and a follow-up must not start a
second research run.
Turn a tool on by its visible label, read the snapshot, and check it is checked before you submit. Every named tool is
turned on here, in step 3 — a Deep Research run's tool included, before the submit in step 4 (step 5 only waits). A
review's task names no Import Code: do not turn it on for a review, its prompt already carries the diff and the changed
files. Import Code, live
checked December 2026: open "Upload and tools", click "More uploads" (its submenu opens on the click; click again if
"Import code" is not listed), choose "Import code" (lowercase in the menu). The dialog has a textbox "GitHub repository or
branch URL": `browse fill` it with the address the task gives, and check the snapshot shows "Repository: <owner/name>".
Then click the dialog's "Import" button: Enter does not import. On success the dialog closes by itself and a repo card shows above the
prompt box ("Ask Gemini" sits under it): its visible text is the repository name in lowercase (e.g. "luisotee/agent-mesh"),
and the snapshot names its button "close <owner/name>". A large repository may take a minute: poll with
`browse wait_for --text "<owner/name>" --tab <tab> --timeout 60000` up to three times, then a snapshot that must show
`button "close <owner/name>"`. The dialog closing is NOT the failure signal. The import failed only when the chip never shows after
those three waits, or the dialog stays open with an error: then, if the dialog is still open, press "Cancel code
import", and go on without the repository: a text tool's answer goes out as a chat without it, and the
`done` says the import failed and why (a pull request's review then reads its diff alone). Never end `failed` for a
failed import. The file tools
(image, video, music): once the file is ready, save it (a `browse screenshot` of the element, or an `eval`
that reads the media's address), under the out folder the task names; if a save fails, leave the file in the app and
give its chat address. Canvas is text: its document (Share & export, Copy Contents) is the answer. Not yet live-checked on the user's Chrome: a save method that fails is a recipe fix, not a
reason to guess.

4. **Prompt.** Submit only the prompt file, deterministically, so nothing but its text can be sent — also after a swap
   or restart mid-run, when a fresh model must not guess at the page. The task's opening names the private copy of the
   prompt file that the app's file sandbox reads (the daemon made the folder, 0700 under /tmp, and removes it when you
   end; the run folder itself is not a root it can read). Point the submit script at it and run it:
   `browse execute --code "state.promptFile = '<that copy>'" --tab <tab>`, then
   `browse execute --file "$AGENT_MESH_SHARE/webapps/gemini-submit.js" --tab <tab> --timeoutMs 270000` (a long prompt goes in in parts: 200 KB takes about 25 seconds).
   When the shell `browse` command is denied in this session, run the same script through the MCP browse `execute` tool if
   the session lists one; with no `execute` tool, send nothing and `failed` with the reason (never fill the box by hand).
   It fills only the one editable prompt box from that file, verifies the box text against the file, and only then
   submits. Beside the prompt file sits its turn record (`turn.json`: the chat it belongs to and whether it was
   already sent, which the script keeps current, writing "sent" with the page's turn count just before it presses
   Enter). On `status=submitted` (for a follow-up: one more turn than before and an emptied box), send the two-line
   `SUBMITTED: <url> <chat|Deep Research>` info at once (its second line: `Picker showed: <model> (<level>)`, plus
   any fallback), then end your turn: the daemon waits, extracts and reports from there (COURIER.md). Only a file
   tool (image, video, music) is collected by you: then step 5 or 6 and step 7 are yours.
   On `status=already_submitted` that prompt was already sent (the turn record says so, or a new chat already has
   a turn): submit nothing more, send that two-line info for the chat it was sent in, and end your turn for the
   daemon to collect (a file tool: collect it yourself by step 5 or 6).
   On `status=submitted_no_chat_url` the prompt was sent on a new chat but Gemini gave it no `/app/<id>` address
   within the script's 60-second wait, and the turn record holds none: leave the tab open (never close it now),
   re-check its address once (a snapshot's URL, or an eval of `location.href`). If the chat's address now
   shows, send the two-line `SUBMITTED:` info with it and end your turn for the daemon to collect. If it still
   shows the bare landing page, send nothing more and `failed` naming the status: the daemon fails the
   collection at once from there, and a review round's slot goes to another reviewer -- one re-check, then it
   ends either way, never a wait on a chat with no address.
   On `status=draft_cleared` a long unsent draft of an earlier run was in the box; it was dropped and the page
   reloaded, and nothing was sent: do step 3 again (model, effort, tools), then run the submit script once more.
   On `status=draft_stuck`, `status=wrong_chat` or `status=chat_not_loaded` (a follow-up whose chat is not showing, or whose earlier
   turns never loaded), `status=no_turn_record`, `status=mismatch`,
   `no_prompt_box`, `not_submitted` or `no_prompt_file`: send nothing more and `failed` naming the status — never guess,
   never retry blind. A reload that hides the just-sent turn changes none of this: the record already says sent,
   so a rerun answers `already_submitted` and collects (step 6), never sends again. Never click a suggestion chip or starter prompt ("Design a poster based on my taste..." and the
   like): a chip fills and sends its own text at once, and the courier sends the prompt file and nothing else. A prompt
   file over about 30 KB: attach the file instead ("+" menu, upload files; `browse upload --tab <tab> <file input> <file>`)
   and type "Answer the request in the attached file." Except a pull request review (its task names one): paste the whole
   prompt, diff included, as the box's text (through the submit script above), and attach nothing (the #747 review read most of an attached diff's text only, per the lead's report). Never open Gemini's app connections (Google Workspace, Gmail, Drive,
   Maps and the rest) and never write an `@` mention.
5. **Deep Research.** A text Deep Research run is collected by the daemon after step 4's `SUBMITTED:` line, so this
   step is only for collecting it yourself (a file tool), where you wait in this turn (COURIER.md).
   The prompt was submitted in step 4 with Deep Research already on (step 3). Then wait in this turn with the wait script in the share folder (`$AGENT_MESH_SHARE/webapps/`):
   `browse execute --file "$AGENT_MESH_SHARE/webapps/gemini-deep-research.js" --tab <tab> --timeoutMs 270000`.
   It waits up to four minutes and returns one line, `phase=<...> minutes=<n> signal=<...>`. It clicks "Start research"
   itself, once, on the plan as the app wrote it (edit nothing unless the task asks). Run it again while the phase is
   `planning` or `researching`, and send your parent one `info` each time the phase changes (plan ready, research
   started). The phases that end it:
   - `done`: the report is ready. Go to step 7.
   - `limit`: the app refused with its own limit notice (the signal quotes it). Hold Deep Research (`mesh webapp-hold --site gemini --tool deep-research --until
     <the time the page names, RFC 3339> --why "<its words>"`) and send `failed`, as COURIER.md says, unless the task
     takes a chat answer instead.
   - `stalled` (the research never started: the plan's "Start research" button did not come within 8 minutes, reloads included, or
     pressing it three times did nothing; the signal says which): send `failed` with the signal and the chat's address. There is no report to extract.
   - `timeout` (research still running 60 minutes after Start, or 90 minutes in
     all): go to step 7 and send what the page has as `PARTIAL`.
   A relay error ("not an HTTP response", "paired-offline") is not the app failing: `sleep 30`, then run the script again.
   Give the shell call at least five minutes; a call your shell stops sooner is run again. A run takes about 25 to 40
   minutes in all: the plan a couple of minutes, the research 20 to 30.
6. **Chat answer.** A text chat answer is collected by the daemon after step 4's `SUBMITTED:` line, so this step
   is only for collecting it yourself (a file tool). The prompt was submitted in step 4. Wait with the chat-wait
   script in the share folder, in this turn: `browse execute --file "$AGENT_MESH_SHARE/webapps/gemini-chat-wait.js" --tab <tab>
   --timeoutMs 270000`, and run it again while its phase is `waiting`. It waits up to four minutes a call and
   25 minutes in all (a slow model's answer can take 3 to 10), and returns `phase=waiting|done|limit|timeout`.
   Done needs our turn on the page — the last user turn holding the prompt file's text — with a finished answer
   (its own actions) after it; a higher turn count alone is never our turn (a hidden earlier turn can reappear
   by itself), and in a chat with earlier turns an old answer already has actions, so never wait for any
   `message-actions` on the page. The script reloads a page unchanged for 2 minutes (Chrome slows a tab that is
   not on screen; a reload can also show the chat without our newest turn and its answer, which come back later
   on their own) — while our turn is hidden it stays `waiting`. It never sends: a reload that hides our turn is
   never a reason to submit again (step 4's record already says sent). On `limit`, hold as in step 2 and `failed`;
   on `timeout`, go to step 7 and send what the page has as `PARTIAL`.
7. **Extract.** One extract for a chat answer and a Deep Research report alike. Use the same private folder as the submit copy (it is a file root the sandbox may write), point the script at it, and run it:
   `browse execute --code "state.out = '<that folder>'" --tab <tab>`,
   then `browse execute --file "$AGENT_MESH_SHARE/webapps/gemini-extract.js" --tab <tab> --timeoutMs 240000`.
   It writes `<that folder>/report.md` (the text, each chart marked where it sits as `[Chart N: <png>]` with the chart's own
   text, its `[n]` citations, the links and the numbered sources it used), one `<that folder>/chart-N.png` per chart and
   `<that folder>/sources-browsed.md` (what the app browsed but did not use), and prints those paths. A report with charts takes about a minute. Check the first two lines of
   `report.md`: the Mode line says Deep Research report or chat answer, the Verdict line says COMPLETE or PARTIAL (the
   result line's `verdict=` is the same). For a follow-up the extract reads the answer after our turn (the last
   user turn holding the prompt file's text) and ignores any Deep Research panel: the old report is never the
   follow-up's answer. If it is PARTIAL, wait about 30 seconds (a chat answer: the wait script of step 6 reloads
   a stale page itself) and run the extract again (the page may still have been rendering), up to twice in
   all; keep the last read. A PARTIAL saying our turn is not on the page means the turn is hidden (a reload can
   hide the newest turn): go back to step 6's wait and extract again — never read the old answer from a snapshot
   as ours. If the script returns an error, or `phase=none`,
   or the report is your own prompt or empty, read the answer from `browse snapshot` and write it into the report
   yourself (that costs its tokens once) — except that hidden-turn PARTIAL, where the snapshot shows the old
   answer, not ours.
   The task names an out folder for files, in a session that may edit: move the charts there
   (`mkdir -p <out> && mv <that folder>/chart-*.png <out>/`, and `sources-browsed.md` when there is one: name its path in the `done`, never paste it) and point `report.md` at them
   (`sed -i "s#<that folder>#<out>#g" <that folder>/report.md`). Then send the report, its header first:
   `{ printf 'Gemini app, %s\n%s\n' "<chat answer or Deep Research>" "<COMPLETE or PARTIAL>"; cat <that folder>/report.md; } | mesh send parent --type done --re <task id from your inbox header> --body @-`
   The header takes the extract's verdict: `COMPLETE` only when the verdict is COMPLETE and the phase was `done`;
   `PARTIAL` when the verdict is PARTIAL or the phase was `timeout`. A PARTIAL `done` says what is missing. Every chart path goes in the `done`, as
   COURIER.md says.
8. **Close** your tab (`browse tabs close --tab <tab>`) before the `done`.

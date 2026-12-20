---
name: gemini
label: Gemini app
url: https://gemini.google.com/app
origins:
  - gemini.google.com
  - accounts.google.com
trains: true
default_hold: 5h
picker: models
plan: agy
jobs:
  - research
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
    use: a cited report on a question, 5 to 10 minutes (the same as --deep-research)
    returns: text
features:
  - "Deep Research (`--deep-research`): a cited report on a question, 5 to 10 minutes, on the Gemini app's own quota. Best for surveys of a library, an API, a market or prior art."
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
   --keepOpen --allowedOrigins '["gemini.google.com","accounts.google.com"]'`; keep the `tab` id it prints. A fresh chat has a
   prompt box with a "+"/tools menu. Signed out (a "Sign in" button or an accounts.google.com page): sign in is the
   user's alone. Hold the site for an hour (`mesh webapp-hold`), tell the user with `mesh send user --type notify`
   ("the Gemini courier's Chrome profile is signed out"), then `failed`.
2. **Limit.** If the page shows any of this recipe's `limit_text` (or says the limit is reached), do not retry: hold the
   site until the time the page names (else the default hold) and `failed`.
3. **Model and effort.** Your task's "Model and effort" section says which model and thinking level to use; follow it.
   The picker is the button named "Open mode picker, currently <model> <level>" (to the right of the prompt box). Read
   that name first: it is the user's selection, and you put it back afterwards (the app may keep the last choice for
   new chats, so restoring is not optional). Its menu lists the models as radio items (written December 2026:
   "Auto", "Helium", "Neon", "Carbon"; the label to match is the model name inside the item's text) and a "Thinking
   level" item that opens "Low", "Medium" and "High". Click the wanted model, then open "Thinking level" and click the
   level (the nearest one if the task names an effort the picker lacks: `low`→Low, `medium`→Medium,
   `high`/`xhigh`/`max`→High). A model the menu lacks or shows disabled: the task's next fallback. If the page says
   one model's limit is reached, run `mesh webapp-hold --site gemini --model <label> --until <time the page names> --why
   "<its words>"` and take the next; hold the site (step 2) only when every entry is out. Deep Research (step 5) keeps
   the app's own selection. When the answer is extracted, reopen the picker and restore the model and level you
   noted, then say in your `done` what ran. Never open the "Settings" or "Task" controls.
Tools. Only when the task names one (its "Tool" section); the menu is the "Upload and tools" button left of the
prompt box, its items are the menu's checkboxes (checked = on for this chat) and "More uploads" (Import Code is there).
Turn a tool on by its visible label, read the snapshot, and check it is checked before you submit. Import Code, live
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

4. **Prompt.** Put the prompt file's text in the prompt box with the shell CLI so it never enters your context:
   `browse fill <ref of the prompt box> "$(cat <prompt file>)" --tab <tab>`. A prompt file over about 30 KB, or a
   diff: attach the file instead ("+" menu, upload files; `browse upload --tab <tab> <file input> <file>`) and type
   "Answer the request in the attached file." Except a pull request review (its task names one): paste the whole
   prompt, diff included, as the box's text, and attach nothing (the #747 review read most of an attached diff's text only, per the lead's report). Never open Gemini's app connections (Google Workspace, Gmail, Drive,
   Maps and the rest) and never write an `@` mention: the courier sends the prompt file and nothing else.
5. **Deep Research.** From the "+"/tools menu choose "Deep Research", submit, then wait for the research plan and click
   "Start research" without editing the plan (unless the task asks for it). It runs 5 to 10 minutes: poll in
   this turn, never by ending it (COURIER.md, "Wait in your own turn"): `browse wait_for --text "Open" --tab <tab>
   --timeout 240000`, repeated until the report is there or 45 minutes have passed. The finished report opens in a
   Canvas panel ("Open" on the chat's message).
6. **Chat answer.** Submit with `browse press Enter --tab <tab>` and wait until the stop control is gone and the
   response has its copy and share actions (`browse wait_for --tab <tab> --text "Copy" --timeout 120000`, then a
   snapshot to confirm the answer ended).
7. **Extract.** Print the answer text from the page and pipe it into your report (COURIER.md). First choice, the last
   response: `browse eval --tab <tab> --expression "(() => { const r = [...document.querySelectorAll('model-response, message-content')].pop(); if (!r) return null; const links = [...r.querySelectorAll('a[href]')].map(a => a.textContent.trim() + ' <' + a.href + '>'); return r.innerText + (links.length ? '\n\nLinks:\n' + [...new Set(links)].join('\n') : '') })()"`.
   For Deep Research the report is in the Canvas panel: the same call on that panel's text, else its "Copy Contents"
   (Share & export menu). Check the text is the answer and not your own prompt or an empty page; if the call gives
   nothing, read the answer from `browse snapshot` and write it into the report yourself (that costs its tokens once).
8. **Close** your tab (`browse tabs close --tab <tab>`) before the `done`.

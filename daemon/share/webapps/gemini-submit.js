// Gemini submit (the Gemini recipe's step 4), deterministic: the prompt file goes into the prompt box and is verified
// there before anything is sent. Set the prompt file once, from a private copy in a folder the courier made with
// mktemp -d under /tmp (the browse file roots refuse a shared one):
//   browse execute --code "state.promptFile = '<folder>/prompt.md'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab> --timeoutMs 270000
// Beside prompt.md the daemon wrote turn.json ({chat, sent, turns, url}): which chat this prompt belongs to ("" for
// a new chat) and whether it was already sent. This script reads it first and keeps it current:
//   - no readable turn record: send nothing (status=no_turn_record).
//   - sent: true: status=already_submitted, whatever the page shows — a restarted or swapped courier, or one whose
//     page reload hid its turn, never sends the same prompt twice.
//   - with a chat: the page must be that chat (status=wrong_chat) with its earlier turns loaded and stable
//     (status=chat_not_loaded), or nothing is sent.
//   - without a chat (a new chat): today's guard stays — any turn already on the page is status=already_submitted.
// Just before pressing Enter it writes sent: true with the page's turn count at that moment, and adds the chat
// address after the send lands. A crash between that write and Enter therefore reports "already sent" on a rerun
// and costs that question — never a second send.
// It returns one line:
//   status=submitted url=<chat URL> chars=<prompt characters>
//   status=submitted_no_chat_url url=<page URL>  (sent on a new chat, but no /app/<id> appeared within
//                                                  60 s: the turn record holds no address; re-check the
//                                                  tab once, then fail the task -- never send SUBMITTED
//                                                  with the landing page)
//   status=already_submitted url=<chat URL>   (the turn record, or the page, says this prompt was already sent)
//   status=wrong_chat url=<page URL>          (a follow-up's chat is not the page showing: send nothing)
//   status=chat_not_loaded url=<page URL>     (the follow-up chat's earlier turns never loaded: send nothing)
//   status=draft_cleared url=<page URL>       (a long unsent draft was in the box: dropped and the page reloaded. Set the
//                                              model and tools again, then run this again)
//   status=draft_stuck url=<page URL>         (that draft is not this script's, or could not be dropped: send nothing)
//   status=no_prompt_box                      (no single editable prompt box: send nothing)
//   status=mismatch                           (the box text did not verify against the file: send nothing, box cleared)
//   status=not_submitted url=<page URL>       (text verified but no new turn appeared: send nothing more, do not retry blind)
//   status=no_prompt_file <why>               (state.promptFile unset or unreadable)
//   status=no_turn_record <why>               (turn.json unreadable: send nothing)
// It never clicks a button. Gemini's landing page offers clickable suggestion chips ("Design a poster based on my
// taste...", and the like) that fill and send their own text when clicked — a chip is not the prompt box, and this
// script only ever touches the one editable box, so a chip can never be submitted in place of the prompt file.

const norm = (s) =>
  String(s == null ? '' : s)
    .replace(/\r\n?/g, '\n')
    .split('\n')
    .map((l) => l.trimEnd())
    .join('\n')
    .trim();

const file = state.promptFile;
if (!file) return 'status=no_prompt_file state.promptFile is not set (the prompt file to send)';

let raw;
try {
  raw = await files.read(file, 'utf8');
} catch (e) {
  return `status=no_prompt_file ${String((e && e.message) || e).slice(0, 160)}`;
}
let promptText = '';
if (typeof raw === 'string') promptText = raw;
else if (raw && typeof raw === 'object') promptText = String(raw.content ?? raw.data ?? raw.text ?? '');
if (!norm(promptText)) return 'status=no_prompt_file prompt file is empty or unreadable';

// The turn record beside the prompt file. Unreadable: send nothing.
const turnPath = file.includes('/') ? file.slice(0, file.lastIndexOf('/') + 1) + 'turn.json' : 'turn.json';
let turn = null;
try {
  const t = await files.read(turnPath, 'utf8');
  turn = typeof t === 'string' ? JSON.parse(t) : t;
} catch (e) {
  return `status=no_turn_record ${String((e && e.message) || e).slice(0, 160)}`;
}
if (!turn || typeof turn !== 'object') return 'status=no_turn_record turn.json did not hold a record';

// Already sent (by this courier, a restarted or swapped one, or a predecessor collecting in this chat): never again.
if (turn.sent) return `status=already_submitted url=${page.url()}`;

const turnCount = () => page.evaluate(() => document.querySelectorAll('user-query').length);
const sameChat = (a, b) => {
  const clean = (u) => {
    try {
      const x = new URL(u);
      return x.origin + x.pathname.replace(/\/$/, '');
    } catch (e) {
      return String(u || '').split(/[?#]/)[0].replace(/\/$/, '');
    }
  };
  return clean(a) === clean(b);
};

let before = 0;
if (turn.chat) {
  // A follow-up: only its own chat, with its earlier turns loaded and stable, may be sent in.
  const here = await page.evaluate(() => location.href);
  if (!sameChat(here, turn.chat)) return `status=wrong_chat url=${here}`;
  let last = -1;
  let stable = 0;
  for (let i = 0; i < 12; i++) {
    const n = await turnCount();
    if (n === last && n > 0) stable++;
    else stable = 0;
    last = n;
    if (stable >= 1) break;
    await page.waitForTimeout(1000);
  }
  if (!(last > 0)) return `status=chat_not_loaded url=${page.url()}`;
  before = last;
} else {
  // A new chat: a page that already has a submitted turn is never filled or submitted again.
  const already = await page.evaluate(() => ({
    url: location.href,
    turns: document.querySelectorAll('user-query').length,
    responses: document.querySelectorAll('model-response').length,
  }));
  if (already.turns > 0 || already.responses > 0) return `status=already_submitted url=${already.url}`;
  before = already.turns;
}

// The one editable prompt box: a rich-textarea's contenteditable, a named textbox, or a textarea — never a button,
// a chip or any other clickable. Visible only; ambiguous editables fail closed rather than guess. The editor (Quill)
// keeps a second, off-screen contenteditable beside it for pastes (`ql-clipboard`): never the prompt box.
const boxInfo = await page.evaluate(() => {
  const visible = (e) => {
    const r = e.getBoundingClientRect();
    return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== 'hidden';
  };
  const boxes = [...document.querySelectorAll('rich-textarea [contenteditable="true"]:not(.ql-clipboard), div[role="textbox"][contenteditable="true"], textarea')].filter(visible);
  return {
    count: boxes.length,
    url: location.href,
    boxes: boxes.map((e) => ({
      tag: e.tagName.toLowerCase(),
      inRich: !!e.closest('rich-textarea'),
    })),
  };
});
if (boxInfo.count !== 1) return 'status=no_prompt_box';
const box = boxInfo.boxes[0];
const selector = box.inRich
  ? 'rich-textarea [contenteditable="true"]:not(.ql-clipboard)'
  : box.tag === 'textarea'
    ? 'textarea'
    : 'div[role="textbox"][contenteditable="true"]';
const loc = page.locator(selector);
if ((await loc.count()) !== 1) return 'status=no_prompt_box';

// holds is whether the box's text is the prompt, insensitive to whitespace runs: a rich-textarea's innerText can put a
// blank line between paragraphs (or wrap one), which is not a different prompt. Compared in the page: a long prompt is
// too much for one synchronous stretch of this script's own engine.
const holds = () =>
  page.evaluate(({ sel, t }) => {
    const e = document.querySelector(sel);
    const bare = (s) => String(s == null ? '' : s).replace(/\s+/g, ' ').trim();
    return !!e && bare(e.innerText || e.value || e.textContent) === bare(t);
  }, { sel: selector, t: promptText });

const clearBox = () =>
  page.evaluate((sel) => {
    const e = document.querySelector(sel);
    if (!e) return;
    e.focus();
    document.execCommand('selectAll', false, null);
    document.execCommand('delete', false, null);
  }, selector);

// The text goes in in parts, each its own page call: the editor takes 200 KB this way in about 25 seconds, while one
// insert of it (`fill` is one) froze the page, and one of 20 KB lost text (tried 2026-12-23). A part never ends inside
// a surrogate pair.
const PART = 4000;
const insertParts = async () => {
  const text = promptText.replace(/\r\n?/g, '\n');
  for (let i = 0; i < text.length; ) {
    let end = Math.min(i + PART, text.length);
    if (end < text.length && /[\uD800-\uDBFF]/.test(text[end - 1])) end++;
    await page.evaluate(({ sel, t }) => {
      const e = document.querySelector(sel);
      if (!e) return;
      e.focus();
      if (e.isContentEditable) {
        const s = getSelection();
        s.selectAllChildren(e);
        s.collapseToEnd();
      }
      document.execCommand('insertText', false, t);
    }, { sel: selector, t: text.slice(i, end) });
    i = end;
  }
};

// The app keeps a box's unsent text as a draft and puts it back when the chat is opened again; clearing a long one (an
// earlier courier's prompt that never went out) hangs the page. So its draft is dropped from a page of the site that does
// not run the app, and the chat opened again. The reload may reset the model and the tools, so nothing is sent this time.
// Only a draft this script left: it notes how its text begins before it types, and any other long draft is the user's.
const LONG_DRAFT = 20000;
const MARK = 'agent_mesh_draft';
const start = promptText.replace(/\s+/g, '').slice(0, 200);
const draftLength = await page.evaluate((sel) => (document.querySelector(sel).textContent || '').length, selector);
if (draftLength > LONG_DRAFT) {
  const at = await page.evaluate(() => ({ url: location.href, origin: location.origin }));
  const id = (at.url.match(/\/app\/([^/?#]+)/) || [])[1];
  await page.goto(at.origin + '/robots.txt');
  const dropped = await page.evaluate(({ chat, starts, mark }) => {
    let n = 0;
    const ours = [starts, localStorage[mark]].filter((o) => o && o.length === 200);
    for (const k of Object.keys(localStorage).filter((x) => x.startsWith('gemini_chat_drafts'))) {
      try {
        const drafts = JSON.parse(localStorage[k]);
        if (!drafts || !drafts[chat]) continue;
        const text = String(drafts[chat].textQuery || '').replace(/\s+/g, '');
        if (!ours.some((o) => text.startsWith(o))) continue;
        delete drafts[chat];
        localStorage[k] = JSON.stringify(drafts);
        n++;
      } catch (e) {
        // Not the shape known here: left alone.
      }
    }
    return n;
  }, { chat: id ? 'c_' + id : '__new_chat__', starts: start, mark: MARK });
  await page.goto(at.url);
  await page.waitForTimeout(3000);
  return `status=${dropped ? 'draft_cleared' : 'draft_stuck'} url=${page.url()} chars=${draftLength}`;
}

await page.evaluate(({ mark, start }) => {
  localStorage[mark] = start;
}, { mark: MARK, start });
// No click first: a real one hangs while the courier's tab is behind another (the box takes the text with the page's focus).
await clearBox();
await insertParts();
if (!(await holds())) {
  await clearBox();
  return 'status=mismatch';
}

// The box holds exactly the prompt file. From here a send may happen, so the turn record goes first: sent: true with
// the turn count on the page just before Enter. A crash after this write loses the question, never duplicates it.
before = await turnCount();
turn = { chat: turn.chat || '', sent: true, turns: before };
try {
  await files.write(turnPath, JSON.stringify(turn));
} catch (e) {
  return `status=no_turn_record ${String((e && e.message) || e).slice(0, 160)}`;
}

// Enter is sent as the page's own key event first: Chrome gives a real key press only to a tab that is on
// screen, and a courier's tab is often behind another tab or window. A real key press is the second try. It is made only while the box still holds the whole prompt: a sent prompt leaves the box, so this never sends it twice.
const pageEnter = () =>
  page.evaluate((sel) => {
    const e = document.querySelector(sel);
    if (!e) return;
    e.focus();
    e.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true, cancelable: true }));
  }, selector);
// A tab in the background paints no frame, and the page takes a long prompt (its send button, then the key) only on one: a
// screenshot makes it paint. Without it the key waited, and the prompt went out at the next frame, after this script had given up.
const paint = async () => {
  try {
    await page.screenshot();
  } catch (e) {
    // The page decides below.
  }
};
for (const enter of [pageEnter, () => loc.press('Enter')]) {
  await paint();
  if ((await turnCount()) > before || !(await holds())) break; // sent, late: never a second time
  try {
    await enter();
  } catch (e) {
    // A real key press can hang in a tab that is not on screen, and a slow page can answer late: the page decides below.
  }
  for (let i = 0; i < 20; i++) {
    await page.waitForTimeout(500);
    if (i % 4 === 1) await paint();
    const turns = await turnCount();
    // Success: a new turn appeared (one more than before for a follow-up) and the box no longer holds the prompt.
    if (turns > before && !(await holds())) {
      // A new chat gets its address a moment after its first turn, and on a long prompt that can take a
      // minute: wait up to 60 seconds for it (120 x 500 ms, with no screenshot paint -- reading the
      // address needs no painted frame, and the paints would eat the call's 270-second timeout together
      // with the typing above). A follow-up needs its own chat's address, not the landing page's.
      let url = page.url();
      for (let j = 0; j < 120 && !turn.chat && !/\/app\/[^/?#]+/.test(url); j++) {
        await page.waitForTimeout(500);
        url = await page.evaluate(() => location.href);
      }
      try {
        if (!turn.chat && !/\/app\/[^/?#]+/.test(url)) {
          // Sent, but the page never gave the chat an address: record none, never the landing page as
          // if it were the chat (the daemon cannot collect from a bare /app, and pretended otherwise
          // for 30 minutes in review #970). The courier re-checks the tab once, then fails the task.
          turn.url = '';
          turn.chat = '';
          await files.write(turnPath, JSON.stringify(turn));
          return `status=submitted_no_chat_url url=${url} chars=${promptText.length}`;
        }
        turn.url = url;
        if (!turn.chat) turn.chat = url;
        await files.write(turnPath, JSON.stringify(turn));
      } catch (e) {
        // The prompt is sent; a failed record update never triggers a resend.
      }
      return `status=submitted url=${url} chars=${promptText.length}`;
    }
  }
}
return `status=not_submitted url=${page.url()}`;

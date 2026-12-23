// Gemini submit (the Gemini recipe's step 4), deterministic: the prompt file goes into the prompt box and is verified
// there before anything is sent. Set the prompt file once, from a private copy in a folder the courier made with
// mktemp -d under /tmp (the browse file roots refuse a shared one):
//   browse execute --code "state.promptFile = '<folder>/prompt.md'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab> --timeoutMs 120000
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
//   status=already_submitted url=<chat URL>   (the turn record, or the page, says this prompt was already sent)
//   status=wrong_chat url=<page URL>          (a follow-up's chat is not the page showing: send nothing)
//   status=chat_not_loaded url=<page URL>     (the follow-up chat's earlier turns never loaded: send nothing)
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

// sameText compares what the box holds with the file, insensitive to whitespace runs: a rich-textarea's innerText can
// put a blank line between paragraphs (or wrap one), which is not a different prompt.
const sameText = (a, b) =>
  String(a == null ? '' : a).replace(/\s+/g, ' ').trim() === String(b == null ? '' : b).replace(/\s+/g, ' ').trim();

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

const readBox = () =>
  page.evaluate((sel) => {
    const e = document.querySelector(sel);
    return e ? e.innerText || e.value || e.textContent || '' : '';
  }, selector);

const clearBox = () =>
  page.evaluate((sel) => {
    const e = document.querySelector(sel);
    if (!e) return;
    e.focus();
    document.execCommand('selectAll', false, null);
    document.execCommand('delete', false, null);
  }, selector);

await loc.click({ timeout: 10000 });
// The fallback for a contenteditable that refuses fill: select all and insert the file's text in the one box this
// script verified, so the page's own input handling still sees it (the verify below still decides whether anything
// is sent).
const insertVerified = () =>
  page.evaluate(({ sel, t }) => {
    const e = document.querySelector(sel);
    if (!e) return;
    e.focus();
    document.execCommand('selectAll', false, null);
    document.execCommand('delete', false, null);
    document.execCommand('insertText', false, t);
  }, { sel: selector, t: promptText });
try {
  await loc.fill(promptText);
} catch (e) {
  await insertVerified();
}
if (!sameText(await readBox(), promptText)) {
  await insertVerified();
}
if (!sameText(await readBox(), promptText)) {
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
for (const enter of [pageEnter, () => loc.press('Enter')]) {
  if (!sameText(await readBox(), promptText)) break;
  await enter();
  for (let i = 0; i < 10; i++) {
    await page.waitForTimeout(500);
    const turns = await turnCount();
    const boxNow = await readBox();
    // Success: a new turn appeared (one more than before for a follow-up) and the box no longer holds the prompt.
    if (turns > before && !sameText(boxNow, promptText)) {
      turn.url = page.url();
      if (!turn.chat) turn.chat = page.url();
      try {
        await files.write(turnPath, JSON.stringify(turn));
      } catch (e) {
        // The prompt is sent; a failed record update never triggers a resend.
      }
      return `status=submitted url=${page.url()} chars=${promptText.length}`;
    }
  }
}
return `status=not_submitted url=${page.url()}`;

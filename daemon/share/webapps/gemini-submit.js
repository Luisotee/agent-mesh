// Gemini submit (the Gemini recipe's step 4), deterministic: the prompt file goes into the prompt box and is verified
// there before anything is sent. Set the prompt file once, from a private copy in a folder the courier made with
// mktemp -d under /tmp (the browse file roots refuse a shared one):
//   browse execute --code "state.promptFile = '<folder>/prompt.md'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab> --timeoutMs 120000
// It returns one line:
//   status=submitted url=<chat URL> chars=<prompt characters>
//   status=already_submitted url=<chat URL>   (the page already has a submitted turn: send nothing)
//   status=no_prompt_box                      (no single editable prompt box: send nothing)
//   status=mismatch                           (the box text did not verify against the file: send nothing, box cleared)
//   status=not_submitted url=<page URL>       (text verified but no turn appeared: send nothing more, do not retry blind)
//   status=no_prompt_file <why>               (state.promptFile unset or unreadable)
// It never clicks a button. Gemini's landing page offers clickable suggestion chips ("Design a poster based on my
// taste...", and the like) that fill and send their own text when clicked — a chip is not the prompt box, and this
// script only ever touches the one editable box, so a chip can never be submitted in place of the prompt file. A
// swapped or restarted courier runs this too: on a chat that already has a turn it answers already_submitted and
// sends nothing, so the courier collects that chat's answer instead of submitting a second (or a chip's) prompt.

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

// A page that already has a submitted turn is never filled or submitted again.
const already = await page.evaluate(() => ({
  url: location.href,
  turns: document.querySelectorAll('user-query').length,
  responses: document.querySelectorAll('model-response').length,
}));
if (already.turns > 0 || already.responses > 0) return `status=already_submitted url=${already.url}`;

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

// Enter is sent as the page's own key event first: Chrome gives a real key press only to a tab that is on
// screen, and a courier's tab is often behind another tab or window. A real key press is the second try. It is made only while there is no turn
// and the box still holds the whole prompt: a sent prompt leaves the box, so this never sends it twice.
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
    const turns = await page.evaluate(() => document.querySelectorAll('user-query').length);
    if (turns > 0) return `status=submitted url=${page.url()} chars=${promptText.length}`;
  }
}
return `status=not_submitted url=${page.url()}`;

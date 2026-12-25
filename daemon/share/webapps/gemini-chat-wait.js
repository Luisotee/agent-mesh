// Gemini chat wait (the Gemini recipe's step 6), one wait call. Run it in the courier's tab:
//   browse execute --code "state.promptFile = '<folder>/prompt.md'" --tab <tab>   (once, as for the submit step)
//   browse execute --file <this file> --tab <tab> --timeoutMs 270000
// It waits up to 4 minutes and returns one line:
//   phase=waiting|done|limit|timeout minutes=<n> signal=<what it saw>
// Run it again while phase=waiting. Done, limit and timeout end it. The cap is 25 minutes in all (state in the
// tab, kept across calls), past a chat answer's 3-to-10 minutes on a slow model.
//
// This replaces waiting for any `model-response message-actions`: in a chat with earlier turns that selector
// already matches the old answer. Done needs OUR turn on the page — the last user turn holding this prompt's
// text at or after the turn count the submit script recorded just before sending (the count alone never
// counts: a hidden earlier turn can reappear by itself and raise it without ours) — and a finished answer
// (its own message-actions) after that turn. The same text asked twice in one chat is legitimate: the last
// matching turn is ours. While our turn is hidden (a reload can show the chat without the newest turn and
// its answer; both come back later on their own) the phase stays waiting, a page unchanged for 2 minutes is
// reloaded, and nothing is ever sent from here — so a hidden turn is never taken for an unsent one.
// The turn record (turn.json beside prompt.md) and the prompt file are read through the browse file roots;
// unreadable, the phase is waiting with that said, never done.

const WINDOW_MS = 240000; // one call's wait
const CAP_MIN = 25; // everything together: timeout
const QUIET_MS = 120000; // a page unchanged this long: reload once, then keep waiting
const LIMIT_MS = 20000; // the app's limit notice, with nothing being written, stands this long: limit

const clock = () => page.evaluate(() => Date.now());
const readFile = async (p) => {
  const r = await files.read(p, 'utf8');
  if (typeof r === 'string') return r;
  if (r && typeof r === 'object') return String(r.content ?? r.data ?? r.text ?? '');
  return '';
};

const file = state.promptFile;
if (!file) return 'phase=waiting minutes=0 signal=no state.promptFile (the prompt file whose answer this waits for)';
const dir = file.includes('/') ? file.slice(0, file.lastIndexOf('/') + 1) : '';
let promptText = '';
let turn = null;
try {
  promptText = await readFile(file);
  turn = JSON.parse(await readFile(dir + 'turn.json'));
} catch (e) {
  return `phase=waiting minutes=0 signal=turn record or prompt unreadable: ${String((e && e.message) || e).slice(0, 120)}`;
}
if (!String(promptText || '').trim()) return 'phase=waiting minutes=0 signal=prompt file is empty';
// The turn count just before our send, when the submit script recorded it (a replacement collecting a
// predecessor's prompt has none: then the text match alone decides, still never the count).
const before = turn && Number.isInteger(turn.turns) ? turn.turns : null;
const key = file + '|' + (turn.chat || '') + '|' + (turn.sent ? '1' : '0');

let t = await clock();
if (!state.chatWait || state.chatWait.key !== key) {
  state.chatWait = { key, t0: t, sig: '', changed: t, refusal: '', refusedAt: t };
}
const W = state.chatWait;

// The prompt is compared in the page: a long turn (a review's is 200 KB and more) is over what one page call may return.
const probe = () =>
  page.evaluate((prompt) => {
    const bare = (s) => String(s == null ? '' : s).replace(/\s+/g, '');
    const want = bare(prompt);
    // The app's own limit notice: a short text that opens by telling the reader so. Words like "usage limit" anywhere
    // else (our question, an answer about limits, a chat's title) are no limit. "Almost at your limit" is none either.
    const NOTICE = /^(?:(?:i['’]m )?sorry[,.!]?\s+(?:but\s+)?)?(?:you(?:['’]ve| have)\s+(?:already\s+)?(?:reached|hit|exceeded|used up|run out of)\b(?:[^.!?]|\.\d){0,80}\b(?:limit|quota)|you(?:['’]re| are)\s+(?:at|over|out of)\b(?:[^.!?]|\.\d){0,60}\b(?:limit|quota)|(?:(?:your|the|ai|usage|daily|weekly|chat)\s+)*(?:limit|quota)\s+(?:has been\s+|was\s+)?(?:reached|exceeded)|you can(?:['’]t|not)\b[^!?]{0,160}\b(?:come back|try again) (?:later|tomorrow))/i;
    const notice = (s) => {
      const line = s.replace(/\s+/g, ' ').trim();
      return line.length < 400 && NOTICE.test(line) ? line.slice(0, 200) : '';
    };
    // Outside the conversation, the chat list and the prompt box: a banner or a dialog, its words often split over
    // several elements (a bold name, a link). The innermost element that holds the whole notice counts.
    const SKIP = 'script, style, user-query, model-response, deep-research-immersive-panel, rich-textarea, nav, [role="navigation"], conversations-list';
    const banner = () => {
      let found = '';
      const read = (e) => {
        if (e.matches(SKIP)) return null; // whatever holds one of these is no banner
        let text = '';
        for (const n of e.childNodes) {
          const part = n.nodeType === 3 ? n.textContent : n.nodeType === 1 ? read(n) : '';
          if (found) return null;
          text = part === null || text === null || text.length > 2000 ? null : text + part;
        }
        const said = text === null ? '' : notice(text);
        if (said && e.getClientRects().length && !document.title.includes(said)) found = said; // the title is the chat's name
        return text;
      };
      read(document.body);
      return found;
    };
    // A user turn's own text is its lines: around them the page adds a "You said <shortened prompt>" heading. Read by
    // textContent, as innerText is empty for a turn the browser skips rendering (a background tab, an off-screen turn).
    const users = [...document.querySelectorAll('user-query')].map((e) => {
      const own = [...e.querySelectorAll('.query-text-line')];
      const text = bare(own.length ? own.map((l) => l.textContent).join('\n') : e.innerText);
      return { mine: text === want, len: text.length };
    });
    const responses = [...document.querySelectorAll('model-response')].map((e) => {
      // Without the actions, which repeat the prompt in a hidden label.
      const copy = e.cloneNode(true);
      copy.querySelectorAll('message-actions').forEach((n) => n.remove());
      const text = copy.textContent.trim();
      copy.querySelectorAll('thinking-overlay').forEach((n) => n.remove());
      const said = copy.textContent.trim().replace(/^Gemini said\s*/, '');
      return { len: text.length, empty: !said, notice: notice(said), ended: !!e.querySelector('message-actions') };
    });
    return {
      url: location.href,
      users,
      responses,
      writing: [...document.querySelectorAll('button')].some((b) => [b.textContent, b.getAttribute('aria-label')].some((l) => /^Stop response$/.test((l || '').trim()))),
      banner: banner(),
      sig: users.map((u) => u.len + ':' + (u.mine ? 1 : 0)).join(',') + '|' + responses.map((r) => r.len + ':' + (r.ended ? 1 : 0)).join(','),
    };
  }, promptText);

const minutes = (ms) => Math.round((ms / 60000) * 10) / 10;
const callEnd = t + WINDOW_MS;
let phase = 'waiting';
let signal = '';

while (true) {
  // A background tab updates parts of the page only when it paints, which taking a picture makes it do.
  await page.screenshot().catch(() => null);
  const p = await probe();
  t = await clock();
  signal = '';

  if (!turn.sent) {
    phase = 'waiting';
    signal = 'turn record says the prompt was not sent yet: run the submit step first';
    break;
  }

  // Our turn: the last user turn holding this prompt's text, at or after the recorded count. A higher
  // count alone is not ours (a hidden earlier turn can reappear by itself), and an earlier identical
  // question is not ours either when a count was recorded.
  let ours = -1;
  for (let i = 0; i < p.users.length; i++) {
    if (p.users[i].mine && (before === null || i >= before)) ours = i;
  }
  // A first prompt over the recipe's attach size goes up as a file with a stub sentence, so no turn holds
  // its text: in a fresh chat (before 0) the only user turn is ours. A follow-up (before > 0) never guesses.
  if (ours < 0 && before === 0 && promptText.length > 30000 && p.users.length > 0) ours = p.users.length - 1;
  const answer = ours >= 0 ? p.responses[ours] : null;

  // A limit is the app refusing our question: nothing is being written, and the whole reply is the app's own notice
  // (or there is no reply and a banner says it), unchanged for LIMIT_MS. An answer in progress is never one: its
  // first lines about "usage limits" once passed for a limit (2026-12-25). With our turn hidden, only a new
  // chat's reply is looked at: in a follow-up it can be an earlier question's.
  const reply = answer || (ours < 0 && before === 0 && p.responses.length > 0 ? p.responses[p.responses.length - 1] : null);
  const refusal = p.writing ? '' : reply && !reply.empty ? reply.notice : p.banner;
  if (refusal !== W.refusal) {
    W.refusal = refusal;
    W.refusedAt = t;
  }
  if (refusal && t - W.refusedAt >= LIMIT_MS) {
    phase = 'limit';
    signal = `the app says: ${refusal}`;
    break;
  }
  if (answer && answer.ended && !refusal) {
    phase = 'done';
    signal = 'our turn is on the page and its answer has finished';
    break;
  }

  // Progress: something on the page changed. A page unchanged for QUIET_MS is reloaded (it may be hiding
  // our turn); reloading never sends, and a hidden turn simply keeps the phase at waiting.
  if (p.sig !== W.sig) {
    W.sig = p.sig;
    W.changed = t;
  } else if (t - W.changed >= QUIET_MS) {
    await page.reload({ waitUntil: 'load' });
    await page.waitForTimeout(6000);
    W.changed = await clock();
    W.sig = '';
    signal = 'reloaded a page unchanged for 2 minutes';
  }

  if ((t - W.t0) / 60000 >= CAP_MIN) {
    phase = 'timeout';
    signal = signal || (ours < 0 ? 'our turn never appeared' : 'our answer never finished');
    break;
  }
  signal =
    signal ||
    (ours < 0
      ? `waiting for our turn (${p.users.length} user turns on the page)`
      : 'our turn is there, its answer is still being written');
  if (t >= callEnd) break;
  await page.waitForTimeout(5000);
}

return `phase=${phase} minutes=${minutes(Math.max(0, t - W.t0))} signal=${signal}`;

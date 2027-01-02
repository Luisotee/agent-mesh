// Gemini answer extract (the Gemini recipe's step 7), for a chat answer or a finished Deep Research report. Run it in the
// courier's tab once the answer is there. First set the folder once (a private one the courier made with mktemp -d
// under /tmp, mode 700; the browse file roots refuse a shared one):
//   browse execute --code "state.out = '<folder>'; return 'ok'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab> --timeoutMs 240000
// It writes report.md (the text with its [n] citations, a line per chart where the chart sits, the links and the sources
// the report used, numbered as cited), chart-<n>.png for each chart, and sources-browsed.md (what the app browsed but did
// not use) into that folder, and returns lines: report=, verdict=, charts=, sources=, one chart=<png> per chart.
// verdict=COMPLETE, or verdict=PARTIAL: <reason> when the read is not the whole report (a Deep Research report the page
// is still writing, a part not read, a section number skipped, a chart not captured whole; a chat answer the page has not
// finished). The courier sends `done` with COMPLETE or PARTIAL from this verdict; a PARTIAL read is re-run (see the
// Gemini recipe, step 7).
//
// The courier's tab is in the background, which shapes this script: Chrome slows a hidden page's own timers to a second
// and more each, and a page call ends after 30 seconds, so every pause is page.waitForTimeout (the relay's clock), never a
// setTimeout in the page; and `innerText` is empty for a turn the page skips rendering, so turns are read by textContent.
// The courier sends report.md as its `done` (`--body @<file>`) and moves the charts to the out folder the task names: the
// report never passes through the courier's context.

// The report is written inside the call's 240 s: the scroll ends by the first time, no chart is begun after the second.
const SCROLL_BY = Date.now() + 90000;
const CHARTS_BY = SCROLL_BY + 70000;
const CHART_ENDS_BY = CHARTS_BY + 30000; // a chart begun just before that gives up here
const OUT = state.out;
if (!OUT) return 'error: state.out is not set (the folder for report.md and the charts)';

// The turn record beside the prompt (the submit step's folder is the out folder here): for a prompt sent into
// a chat that already had turns (a follow-up, or a first chat answer recorded with its before-count), the
// answer read must be the one after OUR turn — the last user turn holding this prompt's text at or after the
// recorded count. A higher turn count alone never counts as ours (a hidden earlier turn can reappear by
// itself), and the same text asked twice takes the last matching turn. With no record in the folder (a courier
// collecting a predecessor's prompt), the old read stands: the Deep Research panel when open, else the last
// message; a record that is there but can't be read fails closed. A follow-up ignores the report panel entirely, so the old report is never its answer.
const readText = async (p) => {
  const r = await files.read(p, 'utf8');
  if (typeof r === 'string') return r;
  if (r && typeof r === 'object') return String(r.content ?? r.data ?? r.text ?? '');
  return '';
};
let turn = null;
let promptText = '';
let noTurn = ''; // why the record that is there can't be used
try {
  turn = JSON.parse(await readText(`${OUT}/turn.json`));
  if (!turn || typeof turn !== 'object') noTurn = 'it holds no record';
} catch (e) {
  const why = String((e && e.message) || e);
  if (!/does not exist|no such file|ENOENT/i.test(why)) noTurn = why.replace(/\s+/g, ' ').slice(0, 120) || 'unknown error';
}
try {
  promptText = await readText(`${OUT}/prompt.md`);
} catch (e) {
  promptText = '';
}
// A turn record that can't be read, or one with a recorded turn count but no readable prompt text: fail closed (PARTIAL,
// nothing read), never the legacy panel/last-message read — for a follow-up that could be the old answer.
if (noTurn || (turn && Number.isInteger(turn.turns) && !promptText.trim())) {
  const verdict = noTurn
    ? `PARTIAL: the turn record (turn.json) can't be read (${noTurn}): nothing was read as ours`
    : 'PARTIAL: prompt text missing for the recorded turn (prompt.md unreadable): nothing was read as ours';
  const lines = ['Mode: chat answer', `Verdict: ${verdict}`, `Chat: ${page.url()}`, '', ''];
  await files.write(`${OUT}/report.md`, lines.join('\n') + '\n');
  return [`report=${OUT}/report.md`, `verdict=${verdict}`, 'charts=0 chart_text=0 chart_errors=0', 'sources=0 links=0 mode=chat answer'].join('\n');
}
const before = turn && Number.isInteger(turn.turns) ? turn.turns : null;
const oursRequired = before !== null && promptText.trim().length > 0 && before > 0;
// A first prompt over the recipe's attach size was sent as a file with a stub sentence, so no turn holds
// its text: the legacy last-message read stands for it (never for a follow-up, oursRequired above).
const firstRequired = before === 0 && promptText.trim().length > 0 && promptText.length <= 30000;

// A page still loading shows no answer yet: give it up to 30 seconds.
for (let i = 0; i < 20; i++) {
  if (await page.evaluate(() => !!document.querySelector('message-content'))) break;
  await page.waitForTimeout(1500);
}

// The report: the Deep Research panel's text when it is open, else the last message's text on the page. A
// follow-up (oursRequired) never reads the panel.
let deep = await page.evaluate(() => !!document.querySelector('deep-research-immersive-panel'));
if (oursRequired) deep = false;

const problems = [];

// A finished report whose panel is closed leaves only a card in the chat: open it, or the card's one line would pass for
// the answer.
if (!deep && !oursRequired) {
  const card = page.locator('model-response').last().locator('immersive-entry-chip');
  if (await card.count()) {
    try {
      await card.last().click({ timeout: 10000 });
      // A background tab opens the panel only when it paints, which taking a picture makes it do.
      for (let i = 0; i < 3; i++) {
        await page.screenshot();
        await page.waitForTimeout(1500);
      }
    } catch (e) {
      // The check below says it.
    }
    deep = await page.evaluate(() => !!document.querySelector('deep-research-immersive-panel'));
    if (!deep) problems.push('the report panel is closed and did not open');
  }
}

// A Deep Research panel may mount its sections as the reader scrolls, so walk its scroll container to the bottom first, one
// short page call a step, until the bottom holds and the report's length no longer changes.
const step = (top) =>
  page.evaluate((top) => {
    const panel = document.querySelector('deep-research-immersive-panel');
    if (!panel) return { bottom: false, chars: 0 };
    // The report's own scroller is the longest one (a table or a menu can scroll too).
    const scroller = [panel, ...panel.querySelectorAll('*')]
      .filter((e) => e.scrollHeight > e.clientHeight + 50 && /(auto|scroll)/.test(getComputedStyle(e).overflowY))
      .reduce((a, b) => (b.scrollHeight > a.scrollHeight ? b : a), panel);
    scroller.scrollTo({ top: top ? 0 : scroller.scrollTop + scroller.clientHeight, behavior: 'instant' });
    const body = [...panel.querySelectorAll('message-content')].pop();
    return {
      bottom: scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 2,
      chars: body ? body.textContent.length : 0,
    };
  }, top);
if (deep) {
  let last = await step(true);
  let steady = 0;
  while (steady < 4 && Date.now() < SCROLL_BY) {
    await page.waitForTimeout(250);
    // At the bottom, paint before each look: a background tab mounts what is left only when it paints.
    if (last.bottom) await page.screenshot();
    const now = await step(false);
    steady = now.bottom && now.chars === last.chars ? steady + 1 : 0;
    last = now;
  }
  if (steady < 4) problems.push('the end of the report was not reached, or it is still growing');
}

// Everything is read from one root element, and each chart is addressed by its index among the page's web-previews
// (the same index the page locators use), so chart i always gets its own text and PNG.
const readPage = (arg) => {
  const { deep, prompt, before, requireOurs } = arg;
  const bare = (s) => String(s == null ? '' : s).replace(/\s+/g, '');
  // A user turn's own text is its lines: around them the page adds a "You said <shortened prompt>" heading.
  const turnText = (u) => {
    const own = [...u.querySelectorAll('.query-text-line')];
    return own.length ? own.map((l) => l.textContent).join('\n') : u.innerText || '';
  };
  const users = [...document.querySelectorAll('user-query')];
  const responses = [...document.querySelectorAll('model-response')];
  // Our turn: the last user turn holding the prompt's text, at or after the recorded before-count. The
  // count going up is not enough (a hidden earlier turn can reappear by itself), and an earlier identical
  // question is not ours. No such turn: hidden, never the old answer.
  let ours = -1;
  if (requireOurs) {
    for (let i = 0; i < users.length; i++) {
      if (bare(turnText(users[i])) === bare(prompt) && i >= before) ours = i;
    }
    if (ours < 0) return { hidden: true, users: users.length, deep };
  }
  const panel = document.querySelector('deep-research-immersive-panel');
  const within = deep ? panel : document;
  let root = null;
  let answerEl = null;
  if (requireOurs) {
    answerEl = responses[ours] || null;
    if (!answerEl) return { hidden: true, users: users.length, deep };
    const hostsIn = [...answerEl.querySelectorAll('message-content')];
    root = hostsIn[hostsIn.length - 1];
  } else {
    const hosts = [...within.querySelectorAll('message-content')];
    root = hosts[hosts.length - 1];
  }
  if (!root) return requireOurs ? { hidden: true, users: users.length, deep } : null;
  const allPreviews = [...document.querySelectorAll('web-preview')];
  const chartIdx = [...root.querySelectorAll('web-preview')].map((w) => allPreviews.indexOf(w));
  const clone = root.cloneNode(true);
  // The source list is read once, from its own node below: drop any copy inside the report text.
  [...clone.querySelectorAll('deep-research-source-lists')].forEach((n) => n.remove());
  [...clone.querySelectorAll('web-preview')].forEach((w, i) => w.replaceWith(document.createTextNode(`\n[[CHART ${i + 1}]]\n`)));
  if (deep) {
    // A citation is an empty element holding its source's number in the "used" list. The carousels repeat those sources.
    [...clone.querySelectorAll('sources-carousel-inline')].forEach((n) => n.remove());
    [...clone.querySelectorAll('source-footnote')].forEach((n) => {
      const mark = n.querySelector('[data-turn-source-index]');
      if (mark) n.replaceWith(document.createTextNode(`[${mark.dataset.turnSourceIndex}]`));
    });
  }
  const wrap = document.createElement('div');
  wrap.style.cssText = 'position:fixed;left:-99999px;top:0;white-space:normal';
  wrap.appendChild(clone);
  document.body.appendChild(wrap);
  const text = clone.innerText;
  // Every block with text must have come out with text: the browser gives none for what it does not render.
  const unread = [...clone.querySelectorAll('h1, h2, h3, h4, h5, h6, p, li, td, th, pre')].filter(
    (e) => e.textContent.trim() && !e.innerText.trim(),
  ).length;
  wrap.remove();
  const linkList = (node) => [...new Set([...node.querySelectorAll('a[href]')]
    .map((a) => (a.textContent.trim() || a.href) + ' <' + a.href + '>'))];
  // For our own answer (a follow-up), the source lists counted are only that answer's: the page's Deep
  // Research source lists belong to the old report and never attach to ours.
  const sourceNodes = requireOurs
    ? [...answerEl.querySelectorAll('deep-research-source-lists')]
    : [...document.querySelectorAll('deep-research-source-lists')];
  // The app puts an answer's actions (rate, redo, copy) under it only once the answer ended. A report's answer is the one
  // with its card.
  const answer = deep
    ? responses.filter((r) => r.querySelector('immersive-entry-chip')).pop() || responses[responses.length - 1]
    : answerEl || root.closest('model-response');
  const numbers = (nodes) => [
    ...new Set([...nodes].map((n) => /^\s*\(?(\d{1,2})[.)]\s/.exec(n.textContent)).filter(Boolean).map((m) => Number(m[1]))),
  ];
  // One line per source, in the list's order (a citation's number is its place in it, so nothing is dropped).
  const sourceLines = (node) =>
    [...node.querySelectorAll('a[href]')].map((a) => {
      const parts = (a.innerText || a.textContent).split('\n').map((x) => x.trim());
      return parts.filter((x) => x && x !== 'Opens in a new window').join(' - ') + ' <' + a.href + '>';
    });
  const list = sourceNodes[0];
  const used = list && list.querySelector('.used-sources');
  const unused = list && list.querySelector('.unused-sources');
  return {
    text,
    chartIdx,
    deep,
    ended: !!(answer && answer.querySelector('message-actions')),
    busy: !!root.querySelector('[aria-busy="true"]'),
    unread,
    chars: root.textContent.length,
    planned: numbers(document.querySelectorAll('.research-step-description')),
    headingCount: root.querySelectorAll('h1, h2, h3, h4, h5, h6').length,
    headings: numbers(root.querySelectorAll('h1, h2, h3, h4, h5, h6')),
    cited: [...root.querySelectorAll('[data-turn-source-index]')].map((n) => Number(n.dataset.turnSourceIndex)),
    sourceNodes: sourceNodes.length,
    sources: used ? sourceLines(used) : list ? linkList(list) : [],
    browsed: unused ? sourceLines(unused) : [],
    links: linkList(deep ? root : (answer || root.closest('response-element, model-response') || root)),
  };
};

// One page call returns at most 100,000 characters or so, less than a long report with its sources: the read is kept in
// the page and fetched in parts.
const readArg = {
  deep,
  prompt: promptText,
  before: before === null ? 0 : before,
  requireOurs: oursRequired || (firstRequired && !deep),
};
const PART = 50000;
const readSize = await page.evaluate(
  `(window.__meshRead = JSON.stringify((${readPage})(${JSON.stringify(readArg)}))).length`,
);
let readJson = '';
while (readJson.length < readSize) {
  const part = await page.evaluate(([from, n]) => (window.__meshRead || '').slice(from, from + n), [readJson.length, PART]);
  if (!part) return 'error: the page lost the read halfway (it was reloaded?): run the extract again';
  readJson += part;
}
await page.evaluate(() => {
  delete window.__meshRead;
});
const pick = JSON.parse(readJson);

if (pick && pick.hidden) {
  // Our turn (or its answer) is not on the page: a reload can hide the newest turn, and both come back
  // later on their own. Never the old answer: PARTIAL with nothing read, retried after the wait script.
  const verdict = `PARTIAL: our turn is not on the page (${pick.users} user turns showing): it may be hidden after a reload; wait (recipe step 6) and extract again, never read the old answer as ours`;
  const lines = ['Mode: chat answer', `Verdict: ${verdict}`, `Chat: ${page.url()}`, '', ''];
  await files.write(`${OUT}/report.md`, lines.join('\n') + '\n');
  return [`report=${OUT}/report.md`, `verdict=${verdict}`, 'charts=0 chart_text=0 chart_errors=0', 'sources=0 links=0 mode=chat answer'].join('\n');
}

if (!pick) return 'phase=none: no answer on the page to extract';

const chartBlocks = [];
const chartErrors = [];
let chartTexts = 0;
const windowSize = () => page.evaluate(() => ({ width: innerWidth, height: innerHeight }));
const firstSize = await windowSize();

// Puts chart g at the top of the view and measures it: its height, whether all of it shows (inside the window and every
// clipping ancestor), and how tall a window it needs.
const place = (g) =>
  page.evaluate((g) => {
    const el = document.querySelectorAll('web-preview')[g];
    if (!el) return null;
    el.scrollIntoView({ block: 'start', behavior: 'instant' });
    const box = el.getBoundingClientRect();
    let top = 0;
    let bottom = innerHeight;
    for (let e = el.parentElement; e && e !== document.body; e = e.parentElement) {
      if (getComputedStyle(e).overflowY === 'visible') continue;
      const r = e.getBoundingClientRect();
      top = Math.max(top, r.top);
      bottom = Math.min(bottom, r.bottom);
    }
    return {
      height: Math.round(box.height),
      whole: box.top >= top - 1 && box.bottom <= bottom + 1,
      need: Math.ceil(box.height + top + 150),
    };
  }, g);

// The chart's frame loads when it comes near the view and then grows to its content: ready once it has content, its
// height holds all of it, and nothing moved since the last look (`png` only takes the paint shots). Returns why it is not ready, or ''.
const settle = async (g, body, png) => {
  let before = null;
  let why = '';
  for (let i = 0; i < 25 && Date.now() < CHART_ENDS_BY; i++) {
    const at = await place(g);
    if (!at) return 'gone from the page';
    const size = await windowSize();
    if (at.need > size.height && at.need <= 8000) {
      await page.setViewportSize({ width: size.width, height: at.need });
      before = null;
    } else {
      const inner = await body
        .evaluate((b) => ({
          filled: !!(b.innerText.trim() || b.querySelector('svg, canvas, img')),
          fits: document.documentElement.scrollHeight <= innerHeight + 2,
        }), undefined, { timeout: 5000 })
        .catch(() => null);
      if (!inner || !inner.filled) why = 'its frame did not load';
      else if (!inner.fits) why = 'its frame did not grow to its content';
      else if (!at.whole) why = 'not all of it fits the view';
      else if (before !== at.height) why = 'its size kept changing';
      else return '';
      before = at.height;
    }
    // A background tab paints only when a picture is taken, and the frame grows only when it paints.
    await browse.screenshot({ selector: `web-preview >> nth=${g}`, path: png }).catch(() => null);
    await page.waitForTimeout(500);
  }
  return why || 'its size kept changing';
};

// A background tab paints a frame late, so the first pictures can be blank: take it until two in a row have the same size
// and hold more than a flat colour does (about 0.007 bytes a pixel, a chart 0.2 and more). Returns why not, or ''.
const capture = async (g, png) => {
  let before = 0;
  let blank = true;
  for (let i = 0; i < 8 && Date.now() < CHART_ENDS_BY; i++) {
    await page.waitForTimeout(700);
    const shot = await browse.screenshot({ selector: `web-preview >> nth=${g}`, path: png });
    const size = shot.bytes || Math.round((await files.read(png, 'base64')).length * 0.75);
    blank = size < shot.width * shot.height * 0.015;
    if (!blank && size === before) return '';
    before = size;
  }
  return blank ? 'its picture is blank' : 'its picture kept changing';
};

try {
  // A set size also makes the capture's scale 1: at the browser's own zoom (60% seen) the picture is cut to that share of
  // the chart. Tall enough for most charts, so the page is not laid out again halfway through one.
  if (pick.chartIdx.length) {
    await page.setViewportSize({ width: firstSize.width, height: Math.max(firstSize.height, 1600) });
    await page.waitForTimeout(1500);
  }
  for (let k = 0; k < pick.chartIdx.length; k++) {
    const i = k + 1;
    const g = pick.chartIdx[k];
    const png = `${OUT}/chart-${i}.png`;
    const frame = page.locator('web-preview').nth(g).frameLocator('iframe[title="Preview"]').locator('body');
    let why = '';
    let body;
    if (Date.now() > CHARTS_BY) {
      chartErrors.push(`${i} (no time left in this call)`);
      chartBlocks.push({ i, png: 'not saved', body: '(chart not read: no time left in this call)' });
      continue;
    }
    try {
      why = await settle(g, frame, png);
    } catch (e) {
      why = String(e.message || e).slice(0, 120);
    }
    try {
      body = await frame.innerText({ timeout: 10000 });
      chartTexts++;
    } catch (e) {
      body = `(chart text not read: ${String(e.message || e).slice(0, 120)})`;
      why = why || 'its text was not read';
    }
    try {
      const bad = await capture(g, png);
      why = why || bad;
    } catch (e) {
      why = 'no picture';
    }
    if (why) chartErrors.push(`${i} (${why})`);
    chartBlocks.push({ i, png, body });
  }
} finally {
  const lastSize = await windowSize();
  if (lastSize.height !== firstSize.height) await page.setViewportSize(firstSize);
}

// A replacer function, so a chart's text is inserted as it is ($ sequences in it are not patterns).
let text = pick.text;
for (const c of chartBlocks) {
  const block = `[Chart ${c.i}: ${c.png}]\n${c.body}`;
  text = text.replace(`[[CHART ${c.i}]]`, () => block);
}

// An answer that is short and consists ONLY of Gemini's own error reply (not a real answer quoting one) is not COMPLETE.
const appErrorReply = (s) => {
  const t = String(s || '').trim().replace(/\s+/g, ' ');
  if (!t || t.length >= 200) return '';
  if (/^(?:i seem to be encountering an error\.?(?: can i try something else for you\??)?|something went wrong\.?(?: please try again(?: later)?\.?)?|an error occurred\.?(?: please try again(?: later)?\.?)?|there was an error\.?(?: please try again(?: later)?\.?)?|there was a problem generating your response\.?(?: please try again(?: later)?\.?)?|unable to process your request\.?(?: please try again(?: later)?\.?)?|(?:sorry, )?i encountered an error(?: doing what you asked)?\.?(?: (?:please|can i|could you) try again(?: later)?\??)?\.?)$/i.test(t)) {
    return t;
  }
  return '';
};
if (!pick.deep && pick.chartIdx.length === 0) {
  const errMsg = appErrorReply(text);
  if (errMsg) return `error: the app returned its own error instead of an answer: ${errMsg}`;
}

// The verdict: is this the whole report? Judged by the page's own signs that it ended and by what was read, never by the
// research plan: its steps are tasks, not the report's sections, so a difference there is only a note.
let note = '';
if (pick.deep) {
  const grown = await step(false);
  if (grown.chars !== pick.chars) problems.push('the report changed while it was read');
  if (!pick.ended) problems.push('the page does not show the research as finished');
  if (pick.busy) problems.push('the report is still being written');
  // Its numbers are the app's style, not a rule, but a report always has headings and some length.
  if (!pick.headingCount || pick.chars < 1000) problems.push('the report has no headings or almost no text');
  if (!pick.sources.length) problems.push('no source list yet');
  if (pick.sourceNodes > 1) problems.push(`${pick.sourceNodes} source lists`);
  const orphans = pick.cited.filter((n) => !(n >= 1 && n <= pick.sources.length)).length;
  if (pick.sources.length && orphans) problems.push(`${orphans} citations point to no source in the list`);
  const missingOf = (all) => Array.from({ length: Math.max(0, ...all) }, (_, n) => n + 1).filter((n) => !pick.headings.includes(n));
  const gaps = missingOf(pick.headings);
  if (gaps.length) problems.push(`sections missing: ${gaps.join(', ')} of ${Math.max(...pick.headings)}`);
  const steps = missingOf(pick.planned);
  if (pick.headings.length && steps.length) note = `the plan's steps ${steps.join(', ')} have no section of the same number`;
} else if (!pick.ended) {
  // Still being written, or the page stopped updating midway (seen December 2026: half the answer, no stop control,
  // and the whole answer after a reload).
  problems.push('the answer has no actions under it yet: still being written, or the page stopped updating (reload it)');
}
if (pick.unread) problems.push(`${pick.unread} blocks of the text came out empty`);
if (chartErrors.length) problems.push(`chart errors: ${chartErrors.join(', ')}`);
const verdict = problems.length ? `PARTIAL: ${problems.join('; ')}` : 'COMPLETE';

const mode = pick.deep ? 'Deep Research report' : 'chat answer';
const lines = [
  `Mode: ${mode}`,
  `Verdict: ${verdict}`,
  `Chat: ${page.url()}`,
  ...(note ? [`Note: ${note}`] : []),
  '',
  text.trim(),
];
if (pick.sources.length) {
  lines.push('', 'Sources used in the report:', ...pick.sources.map((s, i) => (pick.deep ? `[${i + 1}] ${s}` : s)));
}
if (pick.links.length) lines.push('', 'Links:', ...pick.links);

const reportPath = `${OUT}/report.md`;
await files.write(reportPath, lines.join('\n') + '\n');
const browsedPath = `${OUT}/sources-browsed.md`;
if (pick.browsed.length) {
  await files.write(browsedPath, ['Sources browsed but not used in the report:', ...pick.browsed].join('\n') + '\n');
}
return [
  `report=${reportPath}`,
  `verdict=${verdict}`,
  `charts=${pick.chartIdx.length} chart_text=${chartTexts} chart_errors=${chartErrors.length}`,
  `sources=${pick.sources.length} links=${pick.links.length} mode=${mode}`,
  ...(pick.browsed.length ? [`browsed=${browsedPath} (${pick.browsed.length})`] : []),
  ...chartBlocks.map((c) => `chart ${c.i}=${c.png}`),
].join('\n');

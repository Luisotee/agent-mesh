// Gemini answer extract (the Gemini recipe's step 7), for a chat answer or a finished Deep Research report. Run it in the
// courier's tab once the answer is there. First set the folder once (a private one the courier made with mktemp -d
// under /tmp, mode 700; the browse file roots refuse a shared one):
//   browse execute --code "state.out = '<folder>'; return 'ok'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab> --timeoutMs 240000
// It writes report.md (the text, a line per chart where the chart sits, the links and the sources) and chart-<n>.png
// for each chart into that folder, and returns lines: report=, verdict=, charts=, sources=, one chart=<png> per chart.
// verdict=COMPLETE, or verdict=PARTIAL: <reason> when the read is not the whole report (a Deep Research report the page
// is still rendering, a section missing, sources repeated, a chart failed; a chat answer the page has not finished). The courier sends `done` with COMPLETE or
// PARTIAL from this verdict; a PARTIAL read is re-run (see the Gemini recipe, step 7).
// The courier sends report.md as its `done` (`--body @<file>`) and moves the charts to the out folder the task names: the
// report never passes through the courier's context.

const OUT = state.out;
if (!OUT) return 'error: state.out is not set (the folder for report.md and the charts)';

// The turn record beside the prompt (the submit step's folder is the out folder here): for a prompt sent into
// a chat that already had turns (a follow-up, or a first chat answer recorded with its before-count), the
// answer read must be the one after OUR turn — the last user turn holding this prompt's text at or after the
// recorded count. A higher turn count alone never counts as ours (a hidden earlier turn can reappear by
// itself), and the same text asked twice takes the last matching turn. With no readable record (a courier
// collecting a predecessor's prompt), the old read stands: the Deep Research panel when open, else the last
// message. A follow-up ignores the report panel entirely, so the old report is never its answer.
const readText = async (p) => {
  const r = await files.read(p, 'utf8');
  if (typeof r === 'string') return r;
  if (r && typeof r === 'object') return String(r.content ?? r.data ?? r.text ?? '');
  return '';
};
let turn = null;
let promptText = '';
try {
  turn = JSON.parse(await readText(`${OUT}/turn.json`));
} catch (e) {
  turn = null;
}
try {
  promptText = await readText(`${OUT}/prompt.md`);
} catch (e) {
  promptText = '';
}
// A parsed turn record with a recorded turn count but no readable prompt text: fail closed (PARTIAL,
// nothing read), never the legacy panel/last-message read — for a follow-up that could be the old answer.
if (turn && Number.isInteger(turn.turns) && !promptText.trim()) {
  const verdict = 'PARTIAL: prompt text missing for the recorded turn (prompt.md unreadable): nothing was read as ours';
  const lines = ['Mode: chat answer', `Verdict: ${verdict}`, `Chat: ${page.url()}`, '', ''];
  await files.write(`${OUT}/report.md`, lines.join('\n') + '\n');
  return [`report=${OUT}/report.md`, `verdict=${verdict}`, 'charts=0 chart_text=0 chart_errors=0', 'sources=0 links=0 mode=chat answer'].join('\n');
}
const before = turn && Number.isInteger(turn.turns) ? turn.turns : null;
const oursRequired = before !== null && promptText.trim().length > 0 && before > 0;
// A first prompt over the recipe's attach size was sent as a file with a stub sentence, so no turn holds
// its text: the legacy last-message read stands for it (never for a follow-up, oursRequired above).
const firstRequired = before === 0 && promptText.trim().length > 0 && promptText.length <= 30000;

// The report: the Deep Research panel's text when it is open, else the last message's text on the page. A
// follow-up (oursRequired) never reads the panel.
let deep = await page.evaluate(() => !!document.querySelector('deep-research-immersive-panel'));
if (oursRequired) deep = false;

// A Deep Research panel mounts its sections as the reader scrolls, so walk the panel's scroll container to the bottom
// first: then every section is in the DOM and the read below sees all of them.
if (deep) {
  await page.evaluate(async () => {
    const panel = document.querySelector('deep-research-immersive-panel');
    const scrollers = [panel, ...panel.querySelectorAll('*')].filter((e) => e.scrollHeight > e.clientHeight + 50);
    const scroller = scrollers.find((e) => /(auto|scroll)/.test(getComputedStyle(e).overflowY)) || panel;
    const pause = () => new Promise((r) => setTimeout(r, 250));
    scroller.scrollTop = 0;
    await pause();
    for (let i = 0; i < 200; i++) {
      if (scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 2) break;
      scroller.scrollTop += scroller.clientHeight;
      await pause();
    }
    await new Promise((r) => setTimeout(r, 1000));
  });
}

// Everything is read from one root element, and each chart is addressed by its index among the page's web-previews
// (the same index the page locators use), so chart i always gets its own text and PNG.
const pick = await page.evaluate((arg) => {
  const { deep, prompt, before, requireOurs } = arg;
  const same = (a, b) =>
    String(a == null ? '' : a).replace(/\s+/g, ' ').trim() === String(b == null ? '' : b).replace(/\s+/g, ' ').trim();
  const users = [...document.querySelectorAll('user-query')];
  const responses = [...document.querySelectorAll('model-response')];
  // Our turn: the last user turn holding the prompt's text, at or after the recorded before-count. The
  // count going up is not enough (a hidden earlier turn can reappear by itself), and an earlier identical
  // question is not ours. No such turn: hidden, never the old answer.
  let ours = -1;
  if (requireOurs) {
    for (let i = 0; i < users.length; i++) {
      if (same(users[i].innerText || '', prompt) && i >= before) ours = i;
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
  const wrap = document.createElement('div');
  wrap.style.cssText = 'position:fixed;left:-99999px;top:0;white-space:normal';
  wrap.appendChild(clone);
  document.body.appendChild(wrap);
  const text = clone.innerText;
  wrap.remove();
  const linkList = (node) => [...new Set([...node.querySelectorAll('a[href]')]
    .map((a) => (a.textContent.trim() || a.href) + ' <' + a.href + '>'))];
  // For our own answer (a follow-up), the source lists counted are only that answer's: the page's Deep
  // Research source lists belong to the old report and never attach to ours.
  const sourceNodes = requireOurs
    ? [...answerEl.querySelectorAll('deep-research-source-lists')]
    : [...document.querySelectorAll('deep-research-source-lists')];
  // The plan the app wrote before the report: its numbered items, read from the last answer before this one.
  // The app puts an answer's actions (rate, redo, copy) under it only once the answer ended.
  const answer = answerEl || root.closest('model-response');
  const planText = responses.length > 1 ? responses[responses.length - 2].innerText : '';
  const numbers = (s) => [...s.matchAll(/^\s*(\d{1,2})[.)]\s+\S/gm)].map((m) => Number(m[1]));
  return {
    text,
    chartIdx,
    deep,
    ended: !!(answer && answer.querySelector('message-actions')),
    planned: [...new Set(numbers(planText))],
    headings: [...new Set(numbers(text))],
    sourceNodes: sourceNodes.length,
    sources: sourceNodes.length ? linkList(sourceNodes[0]) : [],
    links: linkList(deep ? within : (answer || root.closest('response-element, model-response') || root)),
  };
}, { deep, prompt: promptText, before: before === null ? 0 : before, requireOurs: oursRequired || (firstRequired && !deep) });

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
const chartText = [];
const chartErrors = [];
for (let k = 0; k < pick.chartIdx.length; k++) {
  const i = k + 1;
  const g = pick.chartIdx[k];
  const png = `${OUT}/chart-${i}.png`;
  const preview = page.locator('web-preview').nth(g);
  let body;
  try {
    // Scroll the chart into view and read its text first: the frame paints once it is on screen.
    await preview.scrollIntoViewIfNeeded({ timeout: 10000 });
    body = await preview.frameLocator('iframe[title="Preview"]').locator('body').innerText({ timeout: 10000 });
    chartText.push(i);
  } catch (e) {
    body = `(chart text not read: ${String(e.message || e).slice(0, 120)})`;
    chartErrors.push(i);
  }
  try {
    await page.waitForTimeout(1500);
    await browse.screenshot({ selector: `web-preview >> nth=${g}`, path: png });
  } catch (e) {
    chartErrors.push(i);
  }
  chartBlocks.push({ i, png, body });
}

// A replacer function, so a chart's text is inserted as it is ($ sequences in it are not patterns).
let text = pick.text;
for (const c of chartBlocks) {
  const block = `[Chart ${c.i}: ${c.png}]\n${c.body}`;
  text = text.replace(`[[CHART ${c.i}]]`, () => block);
}

// The verdict: is this the whole report? Loose on wording (only the numbers of the headings count); a Deep Research
// report is never COMPLETE while the page still shows it rendering (no sources list yet, or no sections).
const problems = [];
if (pick.deep) {
  if (!pick.sources.length) problems.push('no source list yet');
  if (pick.sourceNodes > 1) problems.push(`${pick.sourceNodes} source lists`);
  const want = pick.planned.length ? Math.max(...pick.planned) : 0;
  const have = new Set(pick.headings);
  const missing = [];
  for (let n = 1; n <= want; n++) if (!have.has(n)) missing.push(n);
  if (want && missing.length) problems.push(`sections missing: ${missing.join(', ')} of ${want}`);
  // No plan read: the sections cannot be checked, so the read fails closed (PARTIAL), never COMPLETE on a guess.
  if (!want) problems.push('plan not read: sections not checked');
  if (!have.size) problems.push('no numbered sections found');
} else if (!pick.ended) {
  // Still being written, or the page stopped updating midway (seen December 2026: half the answer, no stop control,
  // and the whole answer after a reload).
  problems.push('the answer has no actions under it yet: still being written, or the page stopped updating (reload it)');
}
if (chartErrors.length) problems.push(`chart errors: ${chartErrors.join(', ')}`);
const verdict = problems.length ? `PARTIAL: ${problems.join('; ')}` : 'COMPLETE';

const mode = pick.deep ? 'Deep Research report' : 'chat answer';
const lines = [
  `Mode: ${mode}`,
  `Verdict: ${verdict}`,
  `Chat: ${page.url()}`,
  '',
  text.trim(),
];
if (pick.sources.length) lines.push('', 'Sources used in the report:', ...pick.sources);
if (pick.links.length) lines.push('', 'Links:', ...pick.links);

const reportPath = `${OUT}/report.md`;
await files.write(reportPath, lines.join('\n') + '\n');
return [
  `report=${reportPath}`,
  `verdict=${verdict}`,
  `charts=${pick.chartIdx.length} chart_text=${chartText.length} chart_errors=${chartErrors.length}`,
  `sources=${pick.sources.length} links=${pick.links.length} mode=${mode}`,
  ...chartBlocks.map((c) => `chart ${c.i}=${c.png}`),
].join('\n');

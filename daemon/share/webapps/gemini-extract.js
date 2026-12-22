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

// The report: the Deep Research panel's text when it is open, else the last message's text on the page.
const deep = await page.evaluate(() => !!document.querySelector('deep-research-immersive-panel'));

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
const pick = await page.evaluate((deep) => {
  const panel = document.querySelector('deep-research-immersive-panel');
  const within = panel || document;
  const hosts = [...within.querySelectorAll('message-content')];
  const root = hosts[hosts.length - 1];
  if (!root) return null;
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
  const sourceNodes = [...document.querySelectorAll('deep-research-source-lists')];
  // The plan the app wrote before the report: its numbered items, read from the last answer before this one.
  const responses = [...document.querySelectorAll('model-response')];
  // The app puts an answer's actions (rate, redo, copy) under it only once the answer ended.
  const answer = root.closest('model-response');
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
    links: linkList(deep ? within : (root.closest('response-element, model-response') || root)),
  };
}, deep);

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

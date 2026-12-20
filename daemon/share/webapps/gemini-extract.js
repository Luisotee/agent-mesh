// Gemini answer extract (the Gemini recipe's step 7), for a chat answer or a finished Deep Research report. Run it in the
// courier's tab once the answer is there. First set the folder once (a private one the courier made with mktemp -d
// under /tmp, mode 700; the browse file roots refuse a shared one):
//   browse execute --code "state.out = '<folder>'; return 'ok'" --tab <tab>
// then run this file:
//   browse execute --file <this file> --tab <tab>
// It writes report.md (the text, a line per chart where the chart sits, the links and the sources) and chart-<n>.png
// for each chart into that folder, and returns one line with their absolute paths. The courier sends report.md as its
// `done` (`--body @<file>`) and moves the charts to the out folder the task names: the report never passes through the
// courier's context.

const OUT = state.out;
if (!OUT) return 'error: state.out is not set (the folder for report.md and the charts)';

// The report: the Deep Research panel's text when it is open, else the last message's text on the page.
const deep = await page.evaluate(() => !!document.querySelector('deep-research-immersive-panel'));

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
  [...clone.querySelectorAll('web-preview')].forEach((w, i) => w.replaceWith(document.createTextNode(`\n[[CHART ${i + 1}]]\n`)));
  const wrap = document.createElement('div');
  wrap.style.cssText = 'position:fixed;left:-99999px;top:0;white-space:normal';
  wrap.appendChild(clone);
  document.body.appendChild(wrap);
  const text = clone.innerText;
  wrap.remove();
  const linkList = (node) => [...new Set([...node.querySelectorAll('a[href]')]
    .map((a) => (a.textContent.trim() || a.href) + ' <' + a.href + '>'))];
  const sourceNode = document.querySelector('deep-research-source-lists');
  return {
    text,
    chartIdx,
    links: linkList(deep ? within : (root.closest('response-element, model-response') || root)),
    sources: sourceNode ? linkList(sourceNode) : [],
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

const mode = deep ? 'Deep Research report' : 'chat answer';
const lines = [
  `Mode: ${mode}`,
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
  `charts=${pick.chartIdx.length} chart_text=${chartText.length} chart_errors=${chartErrors.length}`,
  `sources=${pick.sources.length} links=${pick.links.length} mode=${mode}`,
  ...chartBlocks.map((c) => `chart ${c.i}=${c.png}`),
].join('\n');

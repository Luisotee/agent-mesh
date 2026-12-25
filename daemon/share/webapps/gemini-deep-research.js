// Gemini Deep Research, one wait call (the Gemini recipe's step 5). Run it in the courier's tab:
//   browse execute --file <this file> --tab <tab> --timeoutMs 270000
// It waits up to 4 minutes, clicks "Start research" once the plan is ready (unedited), and returns one line:
//   phase=planning|researching|done|limit|stalled|timeout minutes=<n> signal=<what it saw>
// Run it again while the phase is planning or researching. Done, limit, stalled and timeout are the end.
// Its state lives in the tab's `state`, so a re-run (or a relay restart) loses nothing. A tab that shows a different
// chat from the one its state was made for starts afresh.
// Done is the page's "completed your research" text, or a report with text and no Stop control whose text has been
// unchanged for SETTLE_SEC (not the first look at a panel that is still rendering).
// Whether the research started is read from the page too, not only from this script's own click: a click can land and
// still throw (seen: it started the research, then its lookup no longer found the button), and a person or the courier
// can press the button. The page is read by textContent: innerText is empty for a turn the browser skips rendering, as it
// does in a background tab.
// The phases are read from the page's own elements and text, which the page can change without notice: a plan that
// never starts is reported as stalled within minutes, with what became of its Start research button, never a silent hang.
// A tab in the background can miss the plan altogether: the page kept an empty answer for half an hour while a fresh load
// showed the plan and its button (seen twice, 2026-12-24). So a page with no button is reloaded while it waits for one.

const WINDOW_MS = 240000; // one call's wait
const PLAN_CAP_MIN = 8; // no Start research button after this long, reloads included, and nothing being written: stalled
const PLAN_BUSY_CAP_MIN = 30; // the same while the page shows it is still writing (its Stop control)
const PLAN_QUIET_MS = 90000; // no button and the page unchanged this long: reload it, again after each such wait
const RESEARCH_CAP_MIN = 60; // research still running this long after Start: timeout
const TOTAL_CAP_MIN = 90; // everything together: timeout
const QUIET_MIN = 15; // the panel unchanged this long while researching: reload once
const CLICKS = 3; // presses of Start research at most, each only while the page still offers it
const CLICK_WAIT_MS = 60000; // the page's time to show a press before the next one
const LIMIT_SEC = 20; // the app's limit notice, with nothing being written, stands this long: limit
const SETTLE_SEC = 30; // a finished panel's text unchanged this long: done (the page can still be rendering before)

const clock = () => page.evaluate(() => Date.now());

const probe = () =>
  page.evaluate(() => {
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
    const label = (b) => (b.textContent.trim() || b.getAttribute('aria-label') || '').trim();
    const named = (re) => [...document.querySelectorAll('button')].filter((b) => re.test(label(b))).pop();
    const start = named(/^Start research$/);
    const responses = [...document.querySelectorAll('model-response')];
    const last = responses[responses.length - 1];
    let lastText = '';
    let said = '';
    if (last) {
      // Without the actions, which repeat the prompt in a hidden label.
      const copy = last.cloneNode(true);
      copy.querySelectorAll('message-actions').forEach((n) => n.remove());
      lastText = copy.textContent.trim();
      copy.querySelectorAll('thinking-overlay').forEach((n) => n.remove());
      said = copy.textContent.trim().replace(/^Gemini said\s*/, '');
    }
    // Pressing the button sends "Start research" as a turn: the newest one, so an older research's never counts.
    const turn = [...document.querySelectorAll('user-query')].pop();
    const own = turn ? [...turn.querySelectorAll('.query-text-line')] : [];
    const turnText = own.map((l) => l.textContent).join(' ').trim();
    const panel = document.querySelector('deep-research-immersive-panel');
    const panelText = panel ? panel.textContent : '';
    const report = panel ? [...panel.querySelectorAll('message-content')].pop() : null;
    const watched = panelText || lastText;
    return {
      url: location.href,
      stop: [...document.querySelectorAll('button')].some((b) => [b.textContent, b.getAttribute('aria-label')].some((l) => /^Stop response$/.test((l || '').trim()))),
      startReady: !!start && !start.disabled,
      startShown: !!start,
      startedOnPage: turnText === 'Start research',
      completed: /completed your research/i.test(lastText),
      reportChars: report && !report.querySelector('[aria-busy="true"]') ? report.textContent.length : 0,
      // The app refused: the whole reply is its limit notice, or there is no reply and a banner says it.
      refusal: said ? notice(said) : banner(),
      sig: watched.length + ':' + watched.slice(-200),
    };
  });

const clickStart = () => page.getByRole('button', { name: 'Start research' }).last().click({ timeout: 10000 });

const minutes = (ms) => Math.round((ms / 60000) * 10) / 10;

let t = await clock();
let p = await probe();
// A tab that now shows another chat than its state was made for starts afresh (a courier's tab is reused only for its own chat).
if (state.url !== undefined && state.url !== p.url) {
  for (const k of Object.keys(state)) delete state[k];
}
if (state.t0 === undefined) {
  state.url = p.url;
  state.t0 = t;
  state.planStart = t;
  state.started = null;
  state.clicks = 0;
  state.clickAt = 0;
  state.sig = '';
  state.changed = t;
  state.reloaded = false;
  state.refusal = '';
  state.refusedAt = t;
}

const callEnd = t + WINDOW_MS;
let phase = 'planning';
let signal = '';

while (true) {
  // A background tab updates parts of the page only when it paints, which taking a picture makes it do.
  await page.screenshot().catch(() => null);
  p = await probe();
  t = await clock();
  signal = '';

  // Progress: the report's text changed. A quiet research page is reloaded once (a stale view, not a dead run).
  if (p.sig !== state.sig) {
    state.sig = p.sig;
    state.changed = t;
  } else if (state.started === null && state.clicks === 0 && !p.startReady && t - state.changed > PLAN_QUIET_MS) {
    await page.reload({ waitUntil: 'load' }).catch(() => null);
    await page.waitForTimeout(6000);
    state.changed = await clock();
    state.sig = '';
    state.reloads = (state.reloads || 0) + 1;
    p = await probe();
    t = await clock();
    signal = 'reloaded a page with no plan';
  } else if (state.started !== null && !state.reloaded && t - state.changed > QUIET_MIN * 60000) {
    state.reloaded = true;
    await page.reload({ waitUntil: 'load' });
    await page.waitForTimeout(6000);
    state.changed = await clock();
    signal = 'reloaded a quiet page';
  }

  // A limit counts only with nothing being written, no plan and no report, once the notice stood for LIMIT_SEC: a plan
  // or a report about usage limits is no limit.
  const refusal = p.stop || p.startShown || p.reportChars > 0 ? '' : p.refusal;
  if (refusal !== state.refusal) {
    state.refusal = refusal;
    state.refusedAt = t;
  }
  if (refusal && t - state.refusedAt >= LIMIT_SEC * 1000) {
    phase = 'limit';
    signal = `the app says: ${refusal}`;
    break;
  }
  // The page says whether the research started, never the click: one can throw and have landed, or return and not have.
  if (state.started === null && (p.startedOnPage || (state.clicks > 0 && !p.startReady))) {
    state.started = t;
    signal = 'the page shows the research started';
  } else if (state.started === null && p.startReady && state.clicks < CLICKS && t - state.clickAt > CLICK_WAIT_MS) {
    state.clicks++;
    state.clickAt = t;
    signal = 'clicked Start research';
    await clickStart().catch(() => {
      signal = 'clicked Start research, not confirmed';
    });
  }
  // Done: the page says the research is completed, or the report has text and no Stop control, and the panel has
  // not changed for SETTLE_SEC (one still rendering keeps changing; the thinking log alone is no report).
  const settled = p.reportChars > 2000 && !p.stop && t - state.changed >= SETTLE_SEC * 1000;
  if (p.completed || settled) {
    phase = 'done';
    signal = p.completed ? 'completed your research' : 'report settled';
    break;
  }
  if (state.started === null) {
    const waited = (t - state.planStart) / 60000;
    const after = ` after ${minutes(t - state.planStart)} min and ${state.reloads || 0} reloads`;
    if (state.clicks >= CLICKS && t - state.clickAt > CLICK_WAIT_MS) {
      phase = 'stalled';
      signal = `the "Start research" button was pressed ${state.clicks} times and the research did not start`;
      break;
    }
    if (state.clicks === 0 && waited >= (p.stop ? PLAN_BUSY_CAP_MIN : PLAN_CAP_MIN)) {
      phase = 'stalled';
      signal = (p.startShown ? 'the "Start research" button is there but disabled' : 'no plan and no "Start research" button on the page') + after;
      break;
    }
  }
  if (state.started !== null && (t - state.started) / 60000 >= RESEARCH_CAP_MIN) {
    phase = 'timeout';
    signal = 'research ran ' + RESEARCH_CAP_MIN + ' min after Start';
    break;
  }
  if ((t - state.t0) / 60000 >= TOTAL_CAP_MIN) {
    phase = 'timeout';
    signal = 'all together ran ' + TOTAL_CAP_MIN + ' min';
    break;
  }
  phase = state.started === null ? 'planning' : 'researching';
  signal = signal || (p.stop ? 'stop control shown' : 'waiting');
  if (t >= callEnd) break;
  await page.waitForTimeout(5000);
}

return `phase=${phase} minutes=${minutes(t - state.t0)} signal=${signal}`;

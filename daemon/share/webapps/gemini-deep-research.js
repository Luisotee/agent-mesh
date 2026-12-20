// Gemini Deep Research, one wait call (the Gemini recipe's step 5). Run it in the courier's tab:
//   browse execute --file <this file> --tab <tab> --timeoutMs 270000
// It waits up to 4 minutes, clicks "Start research" once the plan is ready (unedited), and returns one line:
//   phase=planning|researching|done|limit|stalled|timeout minutes=<n> signal=<what it saw>
// Run it again while the phase is planning or researching. Done, limit, stalled and timeout are the end.
// Its state lives in the tab's `state`, so a re-run (or a relay restart) loses nothing. A tab that shows a different
// chat from the one its state was made for starts afresh.
// Done is the page's "completed your research" text, or a panel with text and no Stop control whose text has been
// unchanged for SETTLE_SEC (not the first look at a panel that is still rendering).
// The phases are read from the page's own elements and text, which the page can change without notice: a plan that
// never starts is reported as stalled after PLAN_CAP_MIN, whatever its wording, never a silent hang.

const WINDOW_MS = 240000; // one call's wait
const PLAN_CAP_MIN = 30; // no research started after this long: stalled
const RESEARCH_CAP_MIN = 60; // research still running this long after Start: timeout
const TOTAL_CAP_MIN = 90; // everything together: timeout
const QUIET_MIN = 15; // the report unchanged this long while researching: reload once
const SETTLE_SEC = 30; // a finished panel's text unchanged this long: done (the page can still be rendering before)

const clock = () => page.evaluate(() => Date.now());

const probe = () =>
  page.evaluate(() => {
    const LIMIT = /reached your limit|limit for chats|come back later|try again tomorrow|usage limit/i;
    const buttons = [...document.querySelectorAll('button')];
    const named = (re) => buttons.find((b) => re.test((b.innerText || b.getAttribute('aria-label') || '').trim()));
    const start = named(/^Start research$/);
    const last = [...document.querySelectorAll('model-response')].pop();
    const lastText = last ? last.innerText : '';
    const panel = document.querySelector('deep-research-immersive-panel');
    const panelText = panel ? panel.innerText : '';
    const watched = panelText || lastText;
    return {
      url: location.href,
      stop: !!named(/^Stop response$/),
      startReady: !!start && !start.disabled,
      planning: /Generating research plan/.test(lastText),
      completed: /completed your research/i.test(lastText),
      panelChars: panelText.length,
      limit: lastText.length < 600 && LIMIT.test(lastText),
      sig: watched.length + ':' + watched.slice(-200),
    };
  });

const clickStart = () => page.getByRole('button', { name: 'Start research' }).click({ timeout: 10000 });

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
  state.sig = '';
  state.changed = t;
  state.reloaded = false;
}

const callEnd = t + WINDOW_MS;
let phase = 'planning';
let signal = '';

while (true) {
  p = await probe();
  t = await clock();
  signal = '';

  // Progress: the report's text changed. A quiet research page is reloaded once (a stale view, not a dead run).
  if (p.sig !== state.sig) {
    state.sig = p.sig;
    state.changed = t;
  } else if (state.started !== null && !state.reloaded && t - state.changed > QUIET_MIN * 60000) {
    state.reloaded = true;
    await page.reload({ waitUntil: 'load' });
    await page.waitForTimeout(6000);
    state.changed = await clock();
    signal = 'reloaded a quiet page';
  }

  if (p.limit) {
    phase = 'limit';
    signal = 'the page shows a limit';
    break;
  }
  if (state.started === null && p.startReady) {
    await clickStart();
    state.started = t;
    signal = 'clicked Start research';
  }
  // Done: the page says the research is completed, or the panel has text and no Stop control, and its text has not
  // changed for SETTLE_SEC (a panel still rendering keeps changing).
  const settled = p.panelChars > 2000 && !p.stop && t - state.changed >= SETTLE_SEC * 1000;
  if (p.completed || settled) {
    phase = 'done';
    signal = p.completed ? 'completed your research' : 'report panel settled';
    break;
  }
  if (state.started === null && (t - state.planStart) / 60000 >= PLAN_CAP_MIN) {
    phase = 'stalled';
    signal = 'no research started after ' + PLAN_CAP_MIN + ' min';
    break;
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

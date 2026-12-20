// Gemini Deep Research, one wait call (the Gemini recipe's step 5). Run it in the courier's tab:
//   browse execute --file <this file> --tab <tab> --timeoutMs 270000
// It waits up to 4 minutes, clicks "Start research" once the plan is ready (unedited), and returns one line:
//   phase=planning|researching|done|limit|stalled|timeout minutes=<n> signal=<what it saw>
// Run it again while the phase is planning or researching. Done, limit, stalled and timeout are the end.
// Its state lives in the tab's `state`, so a re-run (or a relay restart) loses nothing.
// The phases are read from the page's own elements and text, which the page can change without notice: a phase the
// script cannot read shows as planning, and a stalled plan is then reported after PLAN_CAP_MIN, never a silent hang.

const WINDOW_MS = 240000; // one call's wait
const PLAN_CAP_MIN = 30; // still no plan after this long: stalled
const RESEARCH_CAP_MIN = 60; // research still running this long after Start: timeout
const TOTAL_CAP_MIN = 90; // everything together: timeout
const QUIET_MIN = 15; // the page unchanged this long while researching: reload once
// The app's limit words (the recipe's limit_text), matched only in a short last response: a report may say them.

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
    const body = document.body.innerText;
    return {
      stop: !!named(/^Stop response$/),
      startReady: !!start && !start.disabled,
      planning: /Generating research plan/.test(lastText),
      completed: /completed your research/i.test(lastText),
      panelChars: panel ? panel.innerText.length : 0,
      limit: lastText.length < 600 && LIMIT.test(lastText),
      sig: body.length + ':' + body.slice(-200),
    };
  });

const clickStart = () => page.getByRole('button', { name: 'Start research' }).click({ timeout: 10000 });

const minutes = (ms) => Math.round((ms / 60000) * 10) / 10;

let t = await clock();
if (state.t0 === undefined) {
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
  const p = await probe();
  t = await clock();

  // Progress: the page's text changed. A quiet research page is reloaded once (a stale view, not a dead run).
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
  if (p.completed || (p.panelChars > 2000 && !p.stop)) {
    phase = 'done';
    signal = p.completed ? 'completed your research' : 'report panel open';
    break;
  }
  if (state.started === null && p.planning && (t - state.planStart) / 60000 >= PLAN_CAP_MIN) {
    phase = 'stalled';
    signal = 'no plan after ' + PLAN_CAP_MIN + ' min';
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

const total = minutes(t - state.t0);
return `phase=${phase} minutes=${total} signal=${signal}`;

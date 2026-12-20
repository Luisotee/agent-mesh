// Gemini app's own usage meter (the recipe's `usage` page), read in a tab the daemon opened: read only. It clicks
// nothing and sends nothing. It returns one JSON line: {"windows":[{"name":"rolling","used":11,"resets":"Resets at 23:07"},
// {"name":"weekly","used":16,"resets":"Resets on 22 Dec at 18:07"}]}, or {"none":"<why>"} when the page does not show
// the meter (not signed in, or the wording changed). The page lists each window as a label, then its reset and its
// percentage in either order, with a small "info" token between. It never guesses a number.
const text = await page.evaluate(() => (document.body ? document.body.innerText : ''));
const lines = text.split('\n').map((l) => l.trim()).filter((l) => l.length > 0);
const windows = [];
function window_(label, name) {
  const at = lines.findIndex((l) => l.toLowerCase() === label);
  if (at < 0) return;
  let used = null;
  let resets = null;
  for (const l of lines.slice(at + 1, at + 6)) {
    const pct = l.match(/^(\d{1,3})%\s+used$/i);
    if (pct && used === null) used = Number(pct[1]);
    const rs = l.match(/^(Resets (?:at \d{1,2}:\d{2}|on \d{1,2} \w{3,9} at \d{1,2}:\d{2}))$/i);
    if (rs && resets === null) resets = rs[1];
  }
  if (used !== null && resets !== null) windows.push({ name, used, resets });
}
window_('current usage', 'rolling');
window_('weekly limit', 'weekly');
if (windows.length === 0) return JSON.stringify({ none: 'the usage page shows no Current usage or Weekly limit window' });
return JSON.stringify({ windows });

// Gemini app's own usage meter (the recipe's `usage` page), read in a tab the daemon opened: read only. It clicks
// nothing and sends nothing. It returns one JSON line: {"windows":[{"name":"rolling","used":30,"resets":"Resets at 18:07"},
// {"name":"weekly","used":15,"resets":"Resets on 22 Dec at 18:07"}]}, or {"none":"<why>"} when the page does not show
// the meter (not signed in, or the wording changed). It never guesses a number.
const text = document.body ? document.body.innerText : '';
const windows = [];
const rolling = text.match(/Current usage\s+(\d{1,3})%\s+used[\s\S]{0,80}?(Resets at \d{1,2}:\d{2})/i);
const weekly = text.match(/Weekly limit\s+(\d{1,3})%\s+used[\s\S]{0,80}?(Resets on \d{1,2} \w{3,9} at \d{1,2}:\d{2})/i);
if (rolling) windows.push({ name: 'rolling', used: Number(rolling[1]), resets: rolling[2] });
if (weekly) windows.push({ name: 'weekly', used: Number(weekly[1]), resets: weekly[2] });
if (windows.length === 0) return JSON.stringify({ none: 'the usage page shows no Current usage or Weekly limit line' });
return JSON.stringify({ windows });

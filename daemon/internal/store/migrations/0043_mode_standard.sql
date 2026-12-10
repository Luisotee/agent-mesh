-- `mode` lost `balanced` and `quality`: both are `standard` now. A stored `mode` of either becomes
-- `standard`; a `mode.projects` entry of either becomes `standard` too. Anything else unknown is left for the
-- daemon, which reads it as `standard` with a log line. User-set notes, strengths and reviewer slots are untouched.

UPDATE settings SET value = '"standard"' WHERE key = 'mode' AND (value = '"balanced"' OR value = '"quality"');

UPDATE settings SET value = REPLACE(REPLACE(value, '"balanced"', '"standard"'), '"quality"', '"standard"') WHERE key = 'mode.projects';

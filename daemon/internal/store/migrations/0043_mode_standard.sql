-- `mode` lost `balanced` and `quality`: both are `standard` now. A stored `mode` of either becomes
-- `standard`; a `mode.projects` entry of either becomes `standard` too. Anything else unknown is left for the
-- daemon, which reads it as `standard` with a log line. User-set notes, strengths and reviewer slots are untouched.

UPDATE settings SET value = '"standard"' WHERE key = 'mode' AND (value = '"balanced"' OR value = '"quality"');

UPDATE settings SET value = (
  SELECT json_group_object(key, CASE value WHEN 'balanced' THEN 'standard' WHEN 'quality' THEN 'standard' ELSE value END)
  FROM json_each(settings.value)
) WHERE key = 'mode.projects' AND json_valid(value) AND json_type(value) = 'object'
  AND EXISTS (SELECT 1 FROM json_each(settings.value) WHERE value IN ('balanced', 'quality'));

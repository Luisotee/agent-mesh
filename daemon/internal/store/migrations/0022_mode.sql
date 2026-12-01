-- `tier_lean` (quality, balanced, thrifty) became `mode` (budget, balanced, quality): a stored `tier_lean` is copied
-- to `mode` (thrifty is budget) unless `mode` is already set, and the old row goes.

INSERT INTO settings (key, value, updated_at, updated_by)
SELECT 'mode', CASE value WHEN '"thrifty"' THEN '"budget"' ELSE value END, updated_at, updated_by
FROM settings WHERE key = 'tier_lean' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'mode');

DELETE FROM settings WHERE key = 'tier_lean';

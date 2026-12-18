-- agy agents keep their own account when they move (2026-12-18): `accounts.stay` replaces the per-CLI
-- `accounts.rotate.agy` switch, and its empty `[]` is the old rotate-on value. A host that had agy rotation on
-- (true) gets an empty stay list, so moves may rotate as before; any other stored value goes, so the new default
-- (agy stays) applies and only new agents use another account.
INSERT OR REPLACE INTO settings (key, value, updated_at, updated_by)
SELECT 'accounts.stay', '[]', updated_at, updated_by
FROM settings WHERE key = 'accounts.rotate.agy' AND value = 'true';
DELETE FROM settings WHERE key = 'accounts.rotate.agy';

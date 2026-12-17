-- A lead compacts as its CLI does (2026-12-17): the mesh no longer resets an idle big root by itself or hints at it, so a
-- stored override of the two keys of that would stay in the table unread and goes.
DELETE FROM settings WHERE key IN ('root_reset.auto', 'root_reset.at');

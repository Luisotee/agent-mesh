-- The compaction study (docs/cost-research/compaction.md, 2026-12-08) retired these settings: a stored override of
-- one would stay in the table unread, so it goes.
DELETE FROM settings WHERE key IN ('compact.claude', 'compact.approve', 'compact.followup', 'compact.followup_cold');

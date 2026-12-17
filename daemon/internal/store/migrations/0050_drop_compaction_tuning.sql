-- Compaction follows each CLI's own point (2026-12-17): the mesh's own thresholds and the compaction trials are
-- retired, so a stored override of their keys would stay in the table unread and goes, as does the trial log.
DELETE FROM settings WHERE key IN ('compact.claude_cold', 'compact.claude_window', 'compact.claude_window_trial',
  'compact.claude_idle_trial', 'compact.agy', 'compact.approve_switch', 'opencode.compact_at', 'opencode.free_compact_trial');
DROP TABLE trial_log;

-- The trial log (`mesh trials`, docs/cost-research/compaction.md): one record per row, an agentmesh.v1.TrialEntry.
-- Deleting a run leaves it, since a trial is read weeks after its runs ended; rows go after 180 days.
CREATE TABLE trial_log (
  seq      INTEGER PRIMARY KEY AUTOINCREMENT,
  at       INTEGER NOT NULL,
  agent_id TEXT NOT NULL,
  -- An assignment's trial and stratum (empty for any other record): what keeps the arms balanced.
  trial    TEXT NOT NULL DEFAULT '',
  stratum  TEXT NOT NULL DEFAULT '',
  entry    BLOB NOT NULL
);
CREATE INDEX trial_log_at ON trial_log (at);
CREATE INDEX trial_log_arm ON trial_log (trial, stratum) WHERE trial != '';

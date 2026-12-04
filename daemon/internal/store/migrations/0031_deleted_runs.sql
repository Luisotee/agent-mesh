-- What a deleted run cost (`DeleteRun`, and the pass that deletes runs over for `housekeeping.prune_ended_runs_days`):
-- the run's totals, measured just before its rows went, so `mesh cost` keeps one row per deleted run.

CREATE TABLE deleted_runs (
  run_id      TEXT PRIMARY KEY,
  deleted_at  INTEGER NOT NULL,
  data        BLOB NOT NULL         -- the DeletedRunCost
);

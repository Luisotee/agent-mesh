-- One guest run per local run on a host: two guest runs for one local run split its mirrors over two bridge
-- tokens, and later sends and stops reach the wrong one. Older development builds could create duplicates when
-- two spawns raced or a dial failed; keep the newest row per pair and refuse a new one at the database too.

DELETE FROM remote_runs WHERE rowid NOT IN (
  SELECT MAX(rowid) FROM remote_runs GROUP BY host_id, local_run_id
);
DROP INDEX IF EXISTS remote_runs_local;
CREATE UNIQUE INDEX remote_runs_local ON remote_runs (host_id, local_run_id);

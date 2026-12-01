-- The local run a remote guest run serves, so a spawn from an existing run finds the guest run it already made on
-- that host. Times stay in the proto blob; this column is the lookup key only.

ALTER TABLE remote_runs ADD COLUMN local_run_id TEXT NOT NULL DEFAULT '';
CREATE INDEX remote_runs_local ON remote_runs (host_id, local_run_id);

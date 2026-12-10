-- The guest runs this host made for a run of a paired host (`CreateGuestRun`), keyed by the caller's own run id,
-- so a create whose answer was lost finds the run it already made instead of starting a second one. `host_id` is
-- the HOST caller's id here (its token's subject), `bridge_agent_id` the bridge root it leads the run through. The
-- reaper (`reapGuestRuns`) walks this table: a run whose creator token is revoked, or that only its bridge root
-- holds and whose events stopped, is closed on this host.
CREATE TABLE guest_runs (
  host_id         TEXT NOT NULL,
  local_run_id    TEXT NOT NULL,
  run_id          TEXT NOT NULL,
  bridge_agent_id TEXT NOT NULL,
  created_at      INTEGER NOT NULL,
  PRIMARY KEY (host_id, local_run_id)
);
CREATE INDEX guest_runs_run ON guest_runs (run_id);

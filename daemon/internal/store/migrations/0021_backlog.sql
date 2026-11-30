-- Work the run's lead holds for later (`mesh hold` / `mesh backlog`; ORCHESTRATE "Holding work for a group"): a task's
-- text with the repo and area it belongs to, kept so a restart, the brief and the apps still have it. Records are
-- protobuf blobs (BacklogItem).

CREATE TABLE backlog (
  id         TEXT NOT NULL PRIMARY KEY,
  run_id     TEXT NOT NULL,
  repo       TEXT NOT NULL,
  area       TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);

CREATE INDEX backlog_run ON backlog (run_id, repo, area);

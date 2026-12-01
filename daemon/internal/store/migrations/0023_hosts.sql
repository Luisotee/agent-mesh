-- Host links (`mesh host add`): the hosts paired to this one. The row holds the other daemon's identity and its
-- route so it can be listed; the bootstrap token and route are kept beside the state dir, never here. Records are
-- protobuf blobs. Times are Unix nanoseconds.

CREATE TABLE hosts (
  id           TEXT PRIMARY KEY,
  host_id      TEXT NOT NULL UNIQUE,
  name         TEXT NOT NULL,
  added_at     INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL DEFAULT 0,
  unreachable  INTEGER NOT NULL DEFAULT 0,
  data         BLOB NOT NULL
);
CREATE INDEX hosts_name ON hosts (name);

-- A run on a paired host that this one leads: the bridge root there and the run id it gave us. The token for the
-- bridge root lives beside the state dir with the host's link.
CREATE TABLE remote_runs (
  id         TEXT PRIMARY KEY,
  host_id    TEXT NOT NULL,
  run_id     TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  data       BLOB NOT NULL,
  UNIQUE (host_id, run_id)
);
CREATE INDEX remote_runs_host ON remote_runs (host_id, created_at DESC);

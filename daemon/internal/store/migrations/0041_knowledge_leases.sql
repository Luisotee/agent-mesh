-- Knowledge leases (lease.proto, daemon/README.md "Knowledge leases").
-- On the home: one row per lease, an agentmesh.v1.Lease (its token is a `tokens` row of class LEASE, subject = id),
-- and the record of what happened to each lease and every use of one.
CREATE TABLE knowledge_leases (
  id         TEXT PRIMARY KEY,
  minted_by  TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  ended      INTEGER NOT NULL DEFAULT 0,
  data       BLOB NOT NULL
);
CREATE INDEX knowledge_leases_live ON knowledge_leases (ended, created_at);

CREATE TABLE lease_log (
  seq      INTEGER PRIMARY KEY AUTOINCREMENT,
  at       INTEGER NOT NULL,
  lease_id TEXT NOT NULL,
  action   TEXT NOT NULL,
  detail   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX lease_log_lease ON lease_log (lease_id, seq);

-- On the host that placed a worker on a host it does not own: the leases it renews, by the mirror agent (no token).
CREATE TABLE remote_leases (
  lease_id        TEXT PRIMARY KEY,
  mirror_agent_id TEXT NOT NULL,
  host_id         TEXT NOT NULL,
  -- The home that minted it: '' when it is this host.
  home            TEXT NOT NULL DEFAULT '',
  remote_agent_id TEXT NOT NULL,
  remote_run_id   TEXT NOT NULL,
  cap_at          INTEGER NOT NULL,
  created_at      INTEGER NOT NULL
);

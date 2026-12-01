-- The user's knowledge store (hosts and notes, nothing secret), kept on the user's home host, and the flag that
-- says a paired host's link is one the user owns and so may use it.

CREATE TABLE knowledge_hosts (
  name       TEXT PRIMARY KEY,
  updated_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);

CREATE TABLE knowledge_notes (
  name       TEXT PRIMARY KEY,
  updated_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);

-- A paired host's link is a token of class HOST; owned says the user owns that host. It is read at every call, so
-- turning it off cuts the host off at once. A pairing made with `--owned` gives the flag to the token it mints.
ALTER TABLE tokens ADD COLUMN owned INTEGER NOT NULL DEFAULT 0;
ALTER TABLE pairings ADD COLUMN owned INTEGER NOT NULL DEFAULT 0;

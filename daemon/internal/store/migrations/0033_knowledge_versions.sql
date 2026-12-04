-- Every change of a host or note of the knowledge store as a version (who, when, the entry as it was after the change,
-- or as it was when deleted), so an agent's change can be seen and undone (`mesh knowledge log`, `revert`).

CREATE TABLE knowledge_versions (
  entry      TEXT NOT NULL,
  name       TEXT NOT NULL,
  version    INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  deleted    INTEGER NOT NULL DEFAULT 0,
  agent      INTEGER NOT NULL DEFAULT 0, -- written by an agent (not the user): the caps never prune an entry's newest version that is not
  data       BLOB NOT NULL,
  PRIMARY KEY (entry, name, version)
);

CREATE INDEX knowledge_versions_at ON knowledge_versions (created_at);

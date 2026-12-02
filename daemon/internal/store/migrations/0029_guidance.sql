-- The user's guidance (guidance.proto): one text per scope (`all`, `group:<name>`, `repo:<key>`), kept on the home host
-- of the knowledge store, and every change of it as a version (who, when, the whole text), so a change can be undone.

CREATE TABLE guidance (
  scope      TEXT PRIMARY KEY,
  updated_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);

CREATE TABLE guidance_versions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  scope      TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);

CREATE INDEX guidance_versions_scope ON guidance_versions (scope, id);

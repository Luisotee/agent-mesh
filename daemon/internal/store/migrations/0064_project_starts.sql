-- Projects being cloned, created or added with a lead to start in them (project_start.go). `data` is a ProjectStart, with
-- the lead's message until it runs, so that a failed one can give it back.
CREATE TABLE project_starts (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  data BLOB NOT NULL
);

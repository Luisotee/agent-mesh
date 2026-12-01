-- What this host's agents reported to agent-mesh's tracker (a filed issue, a comment): the dedupe by signature, the
-- per-host daily limits and the user's trail. The text is the redacted text that was posted.

CREATE TABLE bug_reports (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  signature  TEXT NOT NULL,
  action     TEXT NOT NULL,
  issue      INTEGER NOT NULL,
  url        TEXT NOT NULL,
  agent_id   TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE INDEX bug_reports_signature ON bug_reports (signature, created_at);
CREATE INDEX bug_reports_created ON bug_reports (created_at);

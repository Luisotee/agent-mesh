-- What this host's agents asked agent-mesh to add (a filed issue, a comment): the dedupe by signature, the per-host
-- daily limits and the user's trail. Kept apart from `bug_reports` so a feature request is never answered with a bug's
-- issue (the two can share a signature: same part, command and first line). The text is the redacted text posted.

CREATE TABLE feature_requests (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  signature  TEXT NOT NULL,
  action     TEXT NOT NULL,
  issue      INTEGER NOT NULL,
  url        TEXT NOT NULL,
  agent_id   TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE INDEX feature_requests_signature ON feature_requests (signature, created_at);
CREATE INDEX feature_requests_created ON feature_requests (created_at);

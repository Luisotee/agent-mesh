-- The notices the user has not read or cleared yet (docs/apps.md, "Notifications"). It starts empty, so an update marks
-- nothing as new.
CREATE TABLE unread_notices (
  seq      INTEGER PRIMARY KEY, -- the notice's event
  run_id   TEXT NOT NULL,       -- the run of the agent it is about, '' when it is about no agent
  agent_id TEXT NOT NULL,
  tag      TEXT NOT NULL,
  data     BLOB NOT NULL        -- the event, so it outlives a run it was only logged under
);
CREATE INDEX unread_notices_tag ON unread_notices (tag);

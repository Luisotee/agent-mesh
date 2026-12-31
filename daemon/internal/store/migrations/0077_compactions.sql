-- An agent's last compaction (reminder.go): the conversation it was in, whether the agent is still to be told what it
-- lost, and, for a CLI whose own record is read for it (agy), the last compaction step seen there.
CREATE TABLE compactions (
  agent_id TEXT NOT NULL PRIMARY KEY,
  session  TEXT NOT NULL,
  due      INTEGER NOT NULL,
  step     INTEGER NOT NULL DEFAULT 0
);

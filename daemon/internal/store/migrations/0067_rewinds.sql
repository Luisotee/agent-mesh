-- The times an agent was taken back (rewind.go). `data` is a Rewind. For putting it back: `old_session` is the
-- conversation it left, `saved` and `restored` the snapshots of its files just before and just after. `note` is what
-- the agent is still to be told, at its next turn.
CREATE TABLE rewinds (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  time INTEGER NOT NULL,
  old_session TEXT NOT NULL,
  saved TEXT NOT NULL,
  restored TEXT NOT NULL,
  note TEXT NOT NULL,
  data BLOB NOT NULL
);
CREATE INDEX rewinds_agent ON rewinds (agent_id, time);

-- Turns on the things of `shared.things` (daemon/internal/daemon/shared.go): one row while somebody has one.
-- phase: offered, held, ending (its turn is over, a command of it or `done` still runs) or user (agent_id '').
-- command_at is the holder's last command that reached the thing, used_at the last time one was seen running.
CREATE TABLE shared_turns (
  thing TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL DEFAULT '',
  phase TEXT NOT NULL,
  since INTEGER NOT NULL,
  command_at INTEGER NOT NULL DEFAULT 0,
  used_at INTEGER NOT NULL DEFAULT 0,
  keep_until INTEGER NOT NULL DEFAULT 0,
  ending_at INTEGER NOT NULL DEFAULT 0
);

-- Who waits for one. ahead is 1 for the agent the user took it from: it goes on first.
CREATE TABLE shared_waiters (
  thing TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  since INTEGER NOT NULL,
  ahead INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (thing, agent_id)
);
CREATE INDEX shared_waiters_agent ON shared_waiters (agent_id);

-- One-shot LLM calls (`mesh llm`): one row per call, for `mesh usage` (what calls spent, which no CLI transcript
-- records: a headless turn keeps no session). Pruned after 30 days.
CREATE TABLE llm_calls (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at INTEGER NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  repo TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  backend TEXT NOT NULL DEFAULT '',
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  ok INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX llm_calls_at ON llm_calls (at);

-- GPU holds on a local engine (`mesh local-hold`): while one is active (ended_at 0) the engine is kept stopped. A
-- hold is bound to a process on the daemon's host (pid and its start time) and ends when it exits, when its agent
-- stops, or at `until`.
CREATE TABLE local_holds (
  id TEXT PRIMARY KEY,
  engine TEXT NOT NULL,
  why TEXT NOT NULL DEFAULT '',
  actor_id TEXT NOT NULL DEFAULT '',
  agent_id TEXT NOT NULL DEFAULT '',
  holder TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  pid INTEGER NOT NULL DEFAULT 0,
  pid_start INTEGER NOT NULL DEFAULT 0,
  command TEXT NOT NULL DEFAULT '',
  since INTEGER NOT NULL,
  until INTEGER NOT NULL,
  ended_at INTEGER NOT NULL DEFAULT 0,
  end_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX local_holds_active ON local_holds (ended_at, engine);

-- Who waits for a held engine (an agent that asked to be told, or whose hold request found it held): told once
-- when the engine is free, then dropped.
CREATE TABLE local_hold_waiters (
  engine TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  since INTEGER NOT NULL,
  PRIMARY KEY (engine, agent_id)
);

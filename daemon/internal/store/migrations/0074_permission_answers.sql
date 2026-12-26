-- How held permission prompts were answered (`PermissionAnswer`), for the apps' chats. They go with their run or agent.
CREATE TABLE permission_answers (
  id         TEXT    NOT NULL PRIMARY KEY,
  run_id     TEXT    NOT NULL,
  agent_id   TEXT    NOT NULL,
  created_at INTEGER NOT NULL,
  data       BLOB    NOT NULL
);
CREATE INDEX permission_answers_run ON permission_answers (run_id, created_at);

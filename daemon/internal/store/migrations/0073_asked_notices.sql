-- The notice that last told the user of something an agent waits on them for, one an agent: an app opened after it came
-- marks it seen by this number (`Waiting.notice_seq`).
CREATE TABLE asked_notices (
  agent_id TEXT PRIMARY KEY,
  seq      INTEGER NOT NULL
);

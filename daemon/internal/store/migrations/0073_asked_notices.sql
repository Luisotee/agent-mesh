-- The notice that last told the user of something an agent waits on them for: an app opened after it came marks it seen
-- by this number (`Waiting.notice_seq`). A pull request's is kept apart (`ready`): it must not take a question's place.
CREATE TABLE asked_notices (
  agent_id TEXT    NOT NULL,
  ready    INTEGER NOT NULL,
  seq      INTEGER NOT NULL,
  PRIMARY KEY (agent_id, ready)
);

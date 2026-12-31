-- Promised word between two agents (`mesh promise`): who owes, who waits, what ends it, when word is due, the last
-- news and how it ended. Records are protobuf blobs (Promise).

CREATE TABLE promises (
  id              TEXT NOT NULL PRIMARY KEY,
  promiser_id     TEXT NOT NULL,
  waiter_id       TEXT NOT NULL,
  promiser_run_id TEXT NOT NULL,
  waiter_run_id   TEXT NOT NULL,
  outcome         TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  data            BLOB NOT NULL
);

CREATE INDEX promises_parties ON promises (promiser_id, waiter_id);
CREATE INDEX promises_open ON promises (outcome, created_at);

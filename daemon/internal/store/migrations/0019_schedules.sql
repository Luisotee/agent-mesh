-- Schedules (`mesh schedule add`): daemon-level records that start a run or a worker on a cron spec or on an event
-- of this host, with their own run history. Records are protobuf blobs. Times are Unix nanoseconds; a cron's
-- next_fire_at is 0 when it has none (disabled or an event schedule).

CREATE TABLE schedules (
  id           TEXT PRIMARY KEY,
  enabled      INTEGER NOT NULL,
  next_fire_at INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  data         BLOB NOT NULL
);
CREATE INDEX schedules_due ON schedules (enabled, next_fire_at);

-- One firing. (schedule_id, fire_key) is unique: the key is the cron slot or the event's sequence, so a retried
-- claim cannot start the same fire twice.
CREATE TABLE schedule_runs (
  id          TEXT PRIMARY KEY,
  schedule_id TEXT NOT NULL,
  fire_key    TEXT NOT NULL,
  at          INTEGER NOT NULL,
  status      INTEGER NOT NULL,
  run_id      TEXT NOT NULL DEFAULT '',
  agent_id    TEXT NOT NULL DEFAULT '',
  detail      TEXT NOT NULL DEFAULT '',
  data        BLOB NOT NULL,
  UNIQUE (schedule_id, fire_key)
);
CREATE INDEX schedule_runs_schedule ON schedule_runs (schedule_id, at DESC);
CREATE INDEX schedule_runs_started ON schedule_runs (schedule_id, status, at);

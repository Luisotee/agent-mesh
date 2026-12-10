-- Messages to an agent on a paired host that could not be delivered (`remote_outbox`), replayed by a host-level
-- loop: an unreachable host keeps what was sent to it instead of losing it. `id` is the queued message's own id
-- here, so a row and its message are one fact. `kind` says how to reach the agent: `mirror` through the guest run
-- of `run_id` on `host_id`, `host-send` through the host link (a cross-run send, `SendCrossRun`). `target_id` is
-- the agent's id on the host, and the remaining columns are the send's arguments, kept whole for the replay.
-- `re` is the local id of the message answered; the replay translates it to the host's id, which may only exist
-- after the send that was last queued goes through. `mid` is the caller's mutation id when it had one, reused on
-- replay so a send the host already applied is not made again.
CREATE TABLE remote_outbox (
  id         TEXT PRIMARY KEY,
  run_id     TEXT NOT NULL,
  host_id    TEXT NOT NULL,
  kind       TEXT NOT NULL,
  target_id  TEXT NOT NULL,
  type       INTEGER NOT NULL,
  body       TEXT NOT NULL,
  until      TEXT NOT NULL DEFAULT '',
  about      TEXT NOT NULL DEFAULT '',
  plan       INTEGER NOT NULL DEFAULT 0,
  tier       TEXT NOT NULL DEFAULT '',
  effort     TEXT NOT NULL DEFAULT '',
  re         TEXT NOT NULL DEFAULT '',
  mid        TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX remote_outbox_host ON remote_outbox (host_id, created_at);
CREATE INDEX remote_outbox_run ON remote_outbox (run_id);

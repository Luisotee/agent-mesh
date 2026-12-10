-- The pushes meshd has made for a phone and not yet seen the push service take (`push_queue`): a restart replays them
-- instead of losing them. `body` is the RFC 8291 ciphertext for the device's keys (`keys` is their fingerprint), so a row
-- says nothing in the clear. A row goes when its push is taken or refused for good, when its device's endpoint or keys
-- change or go, and after a day (the push TTL). `dedupe` is the notice's event number: one push per notice and endpoint.
CREATE TABLE push_queue (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  device_id TEXT NOT NULL,
  endpoint  TEXT NOT NULL,
  keys      BLOB NOT NULL,
  body      BLOB NOT NULL,
  topic     TEXT NOT NULL DEFAULT '',
  urgent    INTEGER NOT NULL DEFAULT 0,
  agent_id  TEXT NOT NULL DEFAULT '',
  waiting   INTEGER NOT NULL DEFAULT 0,
  dedupe    TEXT NOT NULL DEFAULT '',
  queued_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX push_queue_dedupe ON push_queue (device_id, endpoint, dedupe) WHERE dedupe != '';
CREATE INDEX push_queue_device ON push_queue (device_id, endpoint);

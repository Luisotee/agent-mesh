-- The collector's D1 tables (worker.js). Safe to apply again: every statement is IF NOT EXISTS.
-- evidence: one row per accepted share, with the UTC day it came and nothing about its sender.
CREATE TABLE IF NOT EXISTS evidence (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  day           TEXT    NOT NULL,
  schema        INTEGER NOT NULL,
  version       TEXT    NOT NULL,
  chains_serial INTEGER NOT NULL,
  window_days   INTEGER NOT NULL,
  cells         TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS evidence_day ON evidence (day);
-- reports: replies a user reported as offensive from the Android app, the text and the UTC day only; 30 days.
CREATE TABLE IF NOT EXISTS reports (
  id   INTEGER PRIMARY KEY AUTOINCREMENT,
  day  TEXT    NOT NULL,
  text TEXT    NOT NULL
);
-- limits: today's posts per sender key (a salted hash of the address and the day); older days are deleted.
CREATE TABLE IF NOT EXISTS limits (
  key TEXT    PRIMARY KEY,
  day TEXT    NOT NULL,
  n   INTEGER NOT NULL
);

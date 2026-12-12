-- Accounts added to a CLI (one login each) beside the user's own: metadata only, the key or login lives in the
-- account's directory. The CLI's own login (the implicit `default` account) is not a row: its id is "".
CREATE TABLE accounts (
  cli        TEXT NOT NULL,
  id         TEXT NOT NULL,
  name       TEXT NOT NULL,
  position   INTEGER NOT NULL,
  -- How the account signs in: "token" (a key this daemon holds), "login" (a terminal login this daemon starts),
  -- "env" (a variable the CLI reads, Cursor's CURSOR_API_KEY).
  method     TEXT NOT NULL,
  provider   TEXT NOT NULL DEFAULT '',
  -- 1 when the account is a paid plan, 0 when free: only a hint for the pick order, never a gate.
  paid       INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (cli, id)
);

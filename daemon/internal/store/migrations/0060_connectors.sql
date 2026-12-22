-- The user's connected accounts (connectors.go), on the knowledge home: `value` is the sign-in, encrypted as a secret's
-- is (`key_id` says under which key), `account` and `scopes` are what may be shown of it, `broken` why it stopped working.
CREATE TABLE connectors (
  provider TEXT PRIMARY KEY,
  key_id TEXT NOT NULL,
  value BLOB NOT NULL,
  account TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL DEFAULT '',
  broken TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);
-- The calls that wait for the user, on the host of the agent that made them. A row is deleted, with the text it holds,
-- once it is decided or expires; `running` is set just before an approved call is sent, so a daemon that died
-- meanwhile never sends it twice. `data` is a ConnectorRequest, `args` the frozen arguments.
CREATE TABLE connector_requests (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  running INTEGER NOT NULL DEFAULT 0,
  args TEXT NOT NULL,
  fingerprint TEXT NOT NULL DEFAULT '',
  resource TEXT NOT NULL DEFAULT '',
  data BLOB NOT NULL
);
-- One line per call on the home: who called what and how it ended, never its content. Pruned after 90 days.
CREATE TABLE connector_calls (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at INTEGER NOT NULL,
  who TEXT NOT NULL,
  service TEXT NOT NULL,
  tool TEXT NOT NULL,
  outcome TEXT NOT NULL,
  approved_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX connector_calls_at ON connector_calls (at);

-- Several accounts of one service (connectors.go). `id` never changes and is what the sign-in is sealed with, so the
-- accounts signed in to before keep their provider's name as theirs. `name` is the user's short name. An account the
-- user signed out keeps its row with an empty `value`, so its projects get an error and not another account.
CREATE TABLE connector_accounts (
  id TEXT PRIMARY KEY,
  provider TEXT NOT NULL,
  name TEXT NOT NULL UNIQUE,
  key_id TEXT NOT NULL,
  value BLOB NOT NULL,
  account TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL DEFAULT '',
  broken TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);
INSERT INTO connector_accounts (id, provider, name, key_id, value, account, scopes, broken, updated_at)
  SELECT provider, provider, provider, key_id, value, account, scopes, broken, updated_at FROM connectors;
-- Which project's agents may use which account. `project` is `*` (every project with no rule of its own) or
-- `<daemon id>:<folder>`; `services` is empty for all of them, else names with a space between.
CREATE TABLE connector_access (
  project TEXT NOT NULL,
  account_id TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  services TEXT NOT NULL DEFAULT '',
  read_only INTEGER NOT NULL DEFAULT 0,
  send_mail INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (project, account_id)
);
INSERT INTO connector_access (project, account_id) SELECT '*', provider FROM connectors;
DROP TABLE connectors;
ALTER TABLE connector_calls ADD COLUMN account TEXT NOT NULL DEFAULT '';

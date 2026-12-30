-- What the user lets agents do in a connected service without asking. One agent's rows are on its host, a project's and
-- every project's on the knowledge home. `data` is a ConnectorPermission; empty for a row moved from the old meta keys.
CREATE TABLE connector_allowed (
  id         TEXT    NOT NULL PRIMARY KEY,
  account_id TEXT    NOT NULL,
  key        TEXT    NOT NULL,
  project    TEXT    NOT NULL,
  agent_id   TEXT    NOT NULL,
  created_at INTEGER NOT NULL,
  data       BLOB    NOT NULL
);

-- `connector_allow:<agent>` held a JSON list of `drive:<id>` or `<account>|drive:<id>`; a bare one is Google's first account.
INSERT INTO connector_allowed (id, account_id, key, project, agent_id, created_at, data)
SELECT 'cp-' || lower(hex(randomblob(8))),
  CASE WHEN instr(j.value, '|') > 0 THEN substr(j.value, 1, instr(j.value, '|') - 1) ELSE 'google' END,
  substr(j.value, instr(j.value, '|') + 1),
  '', substr(m.key, 17), 0, x''
FROM meta m, json_each(m.value) j
WHERE m.key LIKE 'connector_allow:%' AND json_valid(m.value);

DELETE FROM meta WHERE key LIKE 'connector_allow:%';

-- A model's limit is held per account: the same model on two accounts has two independent resets. The implicit
-- `default` account keeps the empty id, so every held row from before this migration carries "" and reads the same.
CREATE TABLE model_limits_new (
  kind       TEXT NOT NULL,
  account    TEXT NOT NULL DEFAULT '',
  model      TEXT NOT NULL,
  until      INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (kind, account, model)
);
INSERT INTO model_limits_new (kind, account, model, until, updated_at)
  SELECT kind, '', model, until, updated_at FROM model_limits;
DROP TABLE model_limits;
ALTER TABLE model_limits_new RENAME TO model_limits;

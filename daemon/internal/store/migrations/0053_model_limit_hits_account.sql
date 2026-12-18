-- An OpenCode free-model limit hit belongs to one account's pool: the same event keyed by account keeps two added
-- accounts' pools independent. Old per-model rows carry the empty id, the implicit `default` account.
ALTER TABLE model_limit_hits ADD COLUMN account TEXT NOT NULL DEFAULT '';

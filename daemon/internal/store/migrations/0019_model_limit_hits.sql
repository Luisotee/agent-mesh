-- Each time an OpenCode free model is hit at a limit (a daily cap), so `mesh usage` can show how often and when it
-- resets, and an estimate of the tokens a day it allows. tokens_since_reset is 0 when the daemon could not count
-- them (it never counts them on the write path).
CREATE TABLE model_limit_hits (
  kind TEXT NOT NULL,
  model TEXT NOT NULL,
  hit_at INTEGER NOT NULL,
  resets_at INTEGER NOT NULL,
  tokens_since_reset INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX model_limit_hits_kind_model_hit ON model_limit_hits (kind, model, hit_at);

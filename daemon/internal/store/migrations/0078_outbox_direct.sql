-- A queued remote task sent with `--direct` replays direct on the far host: without the column its replay
-- would arrive with neither flag and be refused there (the far host's lead actor owes one).
ALTER TABLE remote_outbox ADD COLUMN direct INTEGER NOT NULL DEFAULT 0;

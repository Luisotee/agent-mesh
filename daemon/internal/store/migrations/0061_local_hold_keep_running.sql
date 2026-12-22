-- A reservation: a hold that keeps the engine running for its owner instead of stopping it (mesh local-hold --keep-running).
ALTER TABLE local_holds ADD COLUMN keep_running INTEGER NOT NULL DEFAULT 0;

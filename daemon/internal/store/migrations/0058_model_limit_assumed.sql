-- A hold's assumed length in nanoseconds: the hold a limit that named no reset got (noteLimit), 0 for a named hold. A
-- repeat of an assumed hold right after it ends lengthens it (backoffHoldUntil); a named hold never does.
ALTER TABLE model_limits ADD COLUMN assumed_ns INTEGER NOT NULL DEFAULT 0;

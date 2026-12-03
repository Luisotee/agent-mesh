-- A redeem that survives a lost reply: the SHA-256 of the redeem id the first redeem sent (empty when it sent none),
-- and how many times a retry with that id was given a fresh device token.
ALTER TABLE pairings ADD COLUMN redeem_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE pairings ADD COLUMN redeems INTEGER NOT NULL DEFAULT 0;

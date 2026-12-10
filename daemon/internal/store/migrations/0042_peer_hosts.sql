-- Who the other end of a host link is, bound to the pairing rather than trusted from a later request: a HOST
-- redeem sends its own daemon id and name (`RedeemPairingRequest.daemon_id`/`host_name`), and the minter keeps
-- them with the pairing and with the HOST token it mints (`SendCrossRun` checks the vouch against them).
-- Empty for a device pairing and for a host link made before this change (that one is asked to re-pair).
ALTER TABLE tokens ADD COLUMN peer_daemon_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tokens ADD COLUMN peer_name TEXT NOT NULL DEFAULT '';
ALTER TABLE pairings ADD COLUMN peer_daemon_id TEXT NOT NULL DEFAULT '';
ALTER TABLE pairings ADD COLUMN peer_name TEXT NOT NULL DEFAULT '';

-- The security review is on by default in every repo (2026-12-13): `review.security.repos` (the opt-in list) is
-- retired for `review.security.skip` (the opt-out list), so a stored override of the old key would stay in the
-- table unread and goes. A host that had opted repos in keeps them in: every repo is in now.
DELETE FROM settings WHERE key = 'review.security.repos';

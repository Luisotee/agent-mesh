-- `models.strengths` (per-model prose notes) was removed on the user's call (2026-12-11): the lead follows
-- the configured chains, not per-model prose. A stored override would stay in the table unread, so it goes;
-- chains, tiers and their notes, `models.facts` and `models.efforts` are untouched.
DELETE FROM settings WHERE key = 'models.strengths';

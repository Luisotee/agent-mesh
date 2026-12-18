-- The free-pool share cap is gone (2026-12-18): normal pace passes over free models while a cost-first run is active
-- on the same OpenCode account, so a stored pace.patient.free_share would stay in the table unread and goes.
DELETE FROM settings WHERE key = 'pace.patient.free_share';

-- Notifications follow one setting for every app (docs/apps.md, "Notifications"): `app.notify.events` now names classes
-- (stuck, answered, report, exited, limited, finished, ready, guidance) and the host marks each notice `notify`. A value
-- stored under the old kinds (input, plan, question, failed, error, ...) means something else now, so it is dropped and the
-- default (stuck and answered) applies; a phone's own list is no longer read, so it is cleared too.
DELETE FROM settings WHERE key = 'app.notify.events';
UPDATE push_endpoints SET events = '';

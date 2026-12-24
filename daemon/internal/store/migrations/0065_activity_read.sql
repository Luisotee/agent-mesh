-- What the user has read is the host's now (`MarkRead`). Everything told before is read: an update marks nothing as new.
INSERT INTO meta (key, value) SELECT 'activity_read_seq', CAST(COALESCE(MAX(seq), 0) AS TEXT) FROM events;

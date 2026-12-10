-- 1 for a browser's push subscription (a PushSubscription): its push service wants the sender's VAPID header (RFC 8292),
-- which ntfy and the other UnifiedPush endpoints must not get (ntfy reads Authorization as its own login).
ALTER TABLE push_endpoints ADD COLUMN vapid INTEGER NOT NULL DEFAULT 0;

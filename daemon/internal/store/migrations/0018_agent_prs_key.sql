-- The key `PRsByURL` looks a pull request up by (case, a trailing slash, `?` and `#` don't matter: PRKey), so the
-- lookup reads the index instead of decoding every row of the table. Rows from before this column are filled at
-- open (`backfillPRKeys`), which is the only place that can use PRKey.

ALTER TABLE agent_prs ADD COLUMN key TEXT NOT NULL DEFAULT '';

CREATE INDEX agent_prs_key ON agent_prs (key);

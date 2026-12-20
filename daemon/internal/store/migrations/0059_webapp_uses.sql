-- One row per web app courier (`webapp_uses`): what the site's own quota was spent on, for `mesh webapps`. A chat and
-- a Deep Research report are separate lines (kind), as the app limits them apart. A courier's end and verdicts are read
-- from its agent and asks; a re-route is written when the question is re-run on a CLI. Pruned after 30 days.
CREATE TABLE webapp_uses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at INTEGER NOT NULL,
  site TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'chat',
  run_id TEXT NOT NULL DEFAULT '',
  caller_id TEXT NOT NULL DEFAULT '',
  agent_id TEXT NOT NULL DEFAULT '',
  rerouted TEXT NOT NULL DEFAULT ''
);
CREATE INDEX webapp_uses_site_at ON webapp_uses (site, at);
CREATE UNIQUE INDEX webapp_uses_agent ON webapp_uses (agent_id);

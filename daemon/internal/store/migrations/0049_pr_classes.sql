-- Review-class records of pull requests (`SetPullRequestClass`): a worker's proposal, the lead's or the user's
-- decision, each with its reason, append-only and keyed by the PR's normalized URL (`PRKey`) so the records outlive
-- every `agent_prs` row and show over time how often a class was raised or lowered.

CREATE TABLE pr_classes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  repo TEXT NOT NULL DEFAULT '',
  data BLOB NOT NULL
);
CREATE INDEX pr_classes_key ON pr_classes (key);

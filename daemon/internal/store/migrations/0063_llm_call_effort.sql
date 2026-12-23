-- What effort a one-shot call (`mesh llm`) ran at, and how many of its output tokens were reasoning (0 when the backend
-- doesn't say): a slow call that mostly reasoned shows as one.
ALTER TABLE llm_calls ADD COLUMN effort TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_calls ADD COLUMN reasoning_tokens INTEGER NOT NULL DEFAULT 0;

-- A run's messages (`RunMessages`) and the messages whose doorbell hasn't rung (`AgentsWithUndelivered`) are read by passes
-- that run every few seconds, and each read scanned and sorted the whole table, bodies included.
CREATE INDEX messages_run ON messages (run_id, created_at, id);
CREATE INDEX messages_undelivered ON messages (created_at, id) WHERE delivered_at IS NULL AND read_at IS NULL;
-- The loops that follow terminals ask for the agents that have one, a few of all the agents ever started.
CREATE INDEX agents_terminal ON agents (terminal_id);

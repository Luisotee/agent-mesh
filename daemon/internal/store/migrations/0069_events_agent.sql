-- When an agent was reopened, retired or at work is asked of its own events, not of its whole run's.
CREATE INDEX events_agent ON events (agent_id, seq);

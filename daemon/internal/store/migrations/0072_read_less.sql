-- Indexes for reads that walked a whole table.
-- Pruning the stored answers of applied writes by age: they are most of the database, and all of them were read.
CREATE INDEX mutations_created ON mutations (created_at);
-- The rounds in the queue, asked for several times a minute. asks_open held the open ones alone.
CREATE INDEX asks_status ON asks (status, created_at, id);
DROP INDEX asks_open;
-- An agent named without its run, as most `mesh` commands do.
CREATE INDEX agents_name ON agents (name);

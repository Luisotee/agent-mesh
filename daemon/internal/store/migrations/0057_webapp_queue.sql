-- A routed ask queued for a web app's courier slot (`webappQueue`): kept until its courier starts or a CLI takes it, so a
-- daemon restart gives it to a CLI instead of dropping it. request and actor are the marshalled AskRequest and Actor.
CREATE TABLE webapp_queue (
    id       TEXT PRIMARY KEY,
    site     TEXT NOT NULL,
    label    TEXT NOT NULL,
    body     TEXT NOT NULL,
    cbody    TEXT NOT NULL,
    top      TEXT NOT NULL,
    research INTEGER NOT NULL,
    job      TEXT NOT NULL,
    request  BLOB NOT NULL,
    actor    BLOB NOT NULL,
    deadline INTEGER NOT NULL
);

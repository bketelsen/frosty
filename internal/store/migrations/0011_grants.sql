-- The owner can give a stopped task one more attempt with a passkey
-- (ADR-0020). tasks.budget stays the approved plan's budget; granted counts
-- the extra attempts, and a 'grant' step records the round each one starts.
ALTER TABLE tasks ADD COLUMN granted INTEGER NOT NULL DEFAULT 0 CHECK(granted BETWEEN 0 AND 10);

ALTER TABLE steps RENAME TO old_steps;
DROP INDEX open_steps;
CREATE TABLE steps (
    id INTEGER PRIMARY KEY,
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    name TEXT NOT NULL CHECK(name IN ('implement','acceptance','review','publish','ci','replay','replay_review','grant')),
    round INTEGER NOT NULL,
    try INTEGER NOT NULL CHECK(try >= 1),
    stageflow_task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    checkout TEXT NOT NULL,
    status TEXT NOT NULL,
    attempts INTEGER NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    outcome TEXT NOT NULL,
    UNIQUE(task_id, round, name, try)
);
CREATE INDEX open_steps ON steps(finished_at) WHERE finished_at = '';
INSERT INTO steps SELECT * FROM old_steps;
DROP TABLE old_steps;

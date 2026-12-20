-- Rebuild both sides of the FK to extend the status and step CHECK constraints.
ALTER TABLE tasks RENAME TO old_tasks;
ALTER TABLE steps RENAME TO old_steps;
DROP INDEX tasks_queue;
DROP INDEX tasks_repo;
DROP INDEX open_steps;

CREATE TABLE tasks (
    id INTEGER PRIMARY KEY,
    batch_id INTEGER NOT NULL REFERENCES batches(id),
    position INTEGER NOT NULL,
    name TEXT NOT NULL,
    repo TEXT NOT NULL,
    plan_json TEXT NOT NULL,
    plan_digest TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('awaiting_approval','queued','running','reviewed','needs_scope','budget_exhausted','withdrawn','denied','error',
        'publishing','ci','your_review','ci_failed','publish_refused','stale_base','merged','closed')),
    step TEXT NOT NULL DEFAULT '',
    attempts_used INTEGER NOT NULL DEFAULT 0,
    round INTEGER NOT NULL DEFAULT 0,
    budget INTEGER NOT NULL CHECK(budget BETWEEN 1 AND 10),
    candidate TEXT NOT NULL DEFAULT '',
    verdict TEXT NOT NULL DEFAULT '',
    feedback TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    pr_summary TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    UNIQUE(batch_id, position)
);
CREATE INDEX tasks_queue ON tasks(status, id);
CREATE INDEX tasks_repo ON tasks(status, repo);

CREATE TABLE steps (
    id INTEGER PRIMARY KEY,
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    name TEXT NOT NULL CHECK(name IN ('implement','acceptance','review','publish','ci')),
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

INSERT INTO tasks SELECT * FROM old_tasks;
INSERT INTO steps SELECT * FROM old_steps;
DROP TABLE old_steps;
DROP TABLE old_tasks;

CREATE TABLE pull_requests (
    task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
    repo TEXT NOT NULL,
    number INTEGER NOT NULL,
    url TEXT NOT NULL,
    branch TEXT NOT NULL,
    head_sha TEXT NOT NULL,
    base_branch TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('open','closed','merged')),
    draft INTEGER NOT NULL,
    ci_state TEXT NOT NULL CHECK(ci_state IN ('pending','passed','failed')),
    ci_summary TEXT NOT NULL,
    failures TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(repo, number)
);

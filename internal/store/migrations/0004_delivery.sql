CREATE TABLE targets (
    repo TEXT PRIMARY KEY,
    base_branch TEXT NOT NULL,
    check_command TEXT NOT NULL,
    coder TEXT NOT NULL,
    reviewer TEXT NOT NULL,
    budget INTEGER NOT NULL CHECK(budget BETWEEN 1 AND 10),
    updated_at TEXT NOT NULL
);

CREATE TABLE drafts (
    name TEXT PRIMARY KEY,
    repo TEXT NOT NULL,
    base_branch TEXT NOT NULL,
    spec TEXT NOT NULL,
    check_command TEXT NOT NULL,
    coder TEXT NOT NULL,
    reviewer TEXT NOT NULL,
    budget INTEGER NOT NULL CHECK(budget BETWEEN 1 AND 10),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE batches (
    id INTEGER PRIMARY KEY,
    digest TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('awaiting_approval','approved','denied','withdrawn')),
    created_at TEXT NOT NULL,
    decided_at TEXT NOT NULL DEFAULT '',
    decided_by TEXT NOT NULL DEFAULT ''
);

CREATE TABLE tasks (
    id INTEGER PRIMARY KEY,
    batch_id INTEGER NOT NULL REFERENCES batches(id),
    position INTEGER NOT NULL,
    name TEXT NOT NULL,
    repo TEXT NOT NULL,
    plan_json TEXT NOT NULL,
    plan_digest TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('awaiting_approval','queued','running','reviewed','needs_scope','budget_exhausted','withdrawn','denied','error')),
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
    name TEXT NOT NULL CHECK(name IN ('implement','acceptance','review')),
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

-- Preserve delivery history, open PRs and outstanding authorizations.
ALTER TABLE merge_waits RENAME TO old_merge_waits;
ALTER TABLE pull_requests RENAME TO old_pull_requests;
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
        'publishing','ci','your_review','ci_failed','publish_refused','stale_base','merged','closed','approved','merging','updating','question')),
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
    name TEXT NOT NULL CHECK(name IN ('implement','acceptance','review','publish','ci','replay','replay_review')),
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

INSERT INTO pull_requests SELECT * FROM old_pull_requests;
DROP TABLE old_pull_requests;
ALTER TABLE tasks ADD COLUMN update_base TEXT NOT NULL DEFAULT '';

-- A merge requires a durable authorization for this exact PR revision.
CREATE TABLE merge_waits (
    task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
    approval_id INTEGER NOT NULL REFERENCES approvals(id),
    head TEXT NOT NULL,
    base_sha TEXT NOT NULL,
    method TEXT NOT NULL CHECK(method IN ('squash','merge','rebase')),
    workflow_since TEXT NOT NULL,
    started_at TEXT NOT NULL
);

INSERT INTO merge_waits SELECT * FROM old_merge_waits;
DROP TABLE old_merge_waits;
DROP TABLE old_tasks;

CREATE TABLE reruns (
    id INTEGER PRIMARY KEY,
    repo TEXT NOT NULL,
    run_id INTEGER NOT NULL,
    attempt INTEGER NOT NULL,
    head_sha TEXT NOT NULL,
    requested_by TEXT NOT NULL,
    reason TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('requested','approved','unknown','done','refused')),
    workflow TEXT NOT NULL DEFAULT '',
    event TEXT NOT NULL DEFAULT '',
    -- Dismissing an unknown outcome must not release the unique attempt.
    dismissed INTEGER NOT NULL DEFAULT 0
);
-- A fresh request cannot bypass an uncertain or completed POST.
CREATE UNIQUE INDEX rerun_attempt ON reruns(repo,run_id,attempt) WHERE status <> 'refused';

CREATE TABLE pr_reviews (
    id INTEGER PRIMARY KEY,
    repo TEXT NOT NULL,
    number INTEGER NOT NULL,
    focus TEXT NOT NULL,
    reviewer TEXT NOT NULL,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    branch TEXT NOT NULL,
    head_sha TEXT NOT NULL,
    base_sha TEXT NOT NULL,
    merge_base TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('queued','running','done','error','cancelling','cancelled')),
    verdict TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    findings TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    stop_requested_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX pr_review_queue ON pr_reviews(status,id);
CREATE INDEX pr_review_head ON pr_reviews(repo,number,head_sha,id);

CREATE TABLE questions (
    id INTEGER PRIMARY KEY,
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    run_id TEXT NOT NULL,
    stage_id TEXT NOT NULL,
    prompt_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('free_text','confirm','multi_question','artifact_backed')),
    message TEXT NOT NULL,
    sub_questions TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('open','answered','withdrawn')),
    resume_status TEXT NOT NULL CHECK(resume_status IN ('running','updating')),
    UNIQUE(task_id,run_id,stage_id,prompt_id)
);
CREATE UNIQUE INDEX open_question ON questions(task_id) WHERE status='open';

-- Withdrawal, PR closure and external head changes all invalidate the gate.
CREATE TRIGGER retire_question AFTER UPDATE OF status ON tasks
WHEN OLD.status='question' AND NEW.status<>'question'
BEGIN
    UPDATE questions SET status='withdrawn' WHERE task_id=NEW.id AND status='open';
END;

-- frosty:foreign-keys-off
-- Memory schema phase 1: a repositories table, and a foreign key to it from
-- every table that names a repository (webhook_deliveries excepted: it is a
-- log). Generated from the migrations before this one; see the phase 1 spec.

CREATE TABLE repository_criticalities (value TEXT PRIMARY KEY, position INTEGER NOT NULL UNIQUE);
INSERT INTO repository_criticalities VALUES ('unset',0),('critical',1),('high',2),('medium',3),('low',4);
CREATE TABLE repository_lifecycles (value TEXT PRIMARY KEY, position INTEGER NOT NULL UNIQUE);
INSERT INTO repository_lifecycles VALUES ('unset',0),('new',1),('growing',2),('stable',3),('infra',4),('upstream-fork',5),('retired',6);
CREATE TABLE repository_priorities (value TEXT PRIMARY KEY, position INTEGER NOT NULL UNIQUE);
INSERT INTO repository_priorities VALUES ('unset',0),('invest',1),('sustain',2),('hold',3);

CREATE TABLE repositories (
    full_name   TEXT PRIMARY KEY COLLATE NOCASE CHECK (full_name GLOB '?*/?*' AND full_name NOT GLOB '*/*/*'),
    purpose     TEXT NOT NULL DEFAULT '',
    criticality TEXT NOT NULL DEFAULT 'unset' REFERENCES repository_criticalities(value),
    lifecycle   TEXT NOT NULL DEFAULT 'unset' REFERENCES repository_lifecycles(value),
    priority    TEXT NOT NULL DEFAULT 'unset' REFERENCES repository_priorities(value),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

-- Seed: every repository already named in the nine tables.
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM drafts;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM tasks;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM pull_requests;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM findings;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM snapshots;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM targets;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM watches;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM pr_reviews;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM reruns;

-- drafts
CREATE TABLE drafts_new (
    name TEXT PRIMARY KEY,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
    base_branch TEXT NOT NULL,
    spec TEXT NOT NULL,
    check_command TEXT NOT NULL,
    coder TEXT NOT NULL,
    reviewer TEXT NOT NULL,
    budget INTEGER NOT NULL CHECK(budget BETWEEN 1 AND 10),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
, title TEXT NOT NULL DEFAULT '');
INSERT INTO drafts_new SELECT * FROM drafts;
DROP TABLE drafts;
ALTER TABLE drafts_new RENAME TO drafts;

-- tasks
CREATE TABLE tasks_new (
    id INTEGER PRIMARY KEY,
    batch_id INTEGER NOT NULL REFERENCES batches(id),
    position INTEGER NOT NULL,
    name TEXT NOT NULL,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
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
    finished_at TEXT NOT NULL DEFAULT '', update_base TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '', external INTEGER NOT NULL DEFAULT 0, granted INTEGER NOT NULL DEFAULT 0 CHECK(granted BETWEEN 0 AND 10), priority INTEGER NOT NULL DEFAULT 0 CHECK(priority IN (0,1)), refresh_error TEXT NOT NULL DEFAULT '',
    UNIQUE(batch_id, position)
);
INSERT INTO tasks_new SELECT * FROM tasks;
DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;
CREATE INDEX tasks_queue ON tasks(status, id);
CREATE INDEX tasks_repo ON tasks(status, repo);
CREATE TRIGGER retire_question AFTER UPDATE OF status ON tasks
WHEN OLD.status='question' AND NEW.status<>'question'
BEGIN
    UPDATE questions SET status='withdrawn' WHERE task_id=NEW.id AND status='open';
END;

-- pull_requests
CREATE TABLE pull_requests_new (
    task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
    repo TEXT NOT NULL REFERENCES repositories(full_name),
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
    updated_at TEXT NOT NULL, ready_label INTEGER NOT NULL DEFAULT 0,
    UNIQUE(repo, number)
);
INSERT INTO pull_requests_new SELECT * FROM pull_requests;
DROP TABLE pull_requests;
ALTER TABLE pull_requests_new RENAME TO pull_requests;

-- findings
CREATE TABLE findings_new (
    key TEXT PRIMARY KEY,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
    title TEXT NOT NULL,
    problem TEXT NOT NULL,
    source_url TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('open','in_progress','deferred','resolved','dismissed')),
    defer_reason TEXT NOT NULL DEFAULT '',
    revisit_when TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
INSERT INTO findings_new SELECT * FROM findings;
DROP TABLE findings;
ALTER TABLE findings_new RENAME TO findings;

-- snapshots
CREATE TABLE snapshots_new (
    id TEXT PRIMARY KEY,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
    observed_at TEXT NOT NULL,
    snapshot TEXT NOT NULL,
    items TEXT NOT NULL
);
INSERT INTO snapshots_new SELECT * FROM snapshots;
DROP TABLE snapshots;
ALTER TABLE snapshots_new RENAME TO snapshots;
CREATE INDEX snapshots_latest ON snapshots(repo, observed_at DESC);

-- targets
CREATE TABLE targets_new (
    repo TEXT PRIMARY KEY REFERENCES repositories(full_name),
    base_branch TEXT NOT NULL,
    check_command TEXT NOT NULL,
    coder TEXT NOT NULL,
    reviewer TEXT NOT NULL,
    budget INTEGER NOT NULL CHECK(budget BETWEEN 1 AND 10),
    updated_at TEXT NOT NULL
, merge_method TEXT NOT NULL DEFAULT ''
    CHECK(merge_method IN ('','squash','merge','rebase')));
INSERT INTO targets_new SELECT * FROM targets;
DROP TABLE targets;
ALTER TABLE targets_new RENAME TO targets;

-- watches
CREATE TABLE watches_new (
    repo TEXT PRIMARY KEY REFERENCES repositories(full_name),
    enabled INTEGER NOT NULL DEFAULT 1,
    every_hours INTEGER NOT NULL DEFAULT 1 CHECK(every_hours > 0),
    min_prs INTEGER NOT NULL DEFAULT 1 CHECK(min_prs >= 0),
    min_failures INTEGER NOT NULL DEFAULT 1 CHECK(min_failures >= 0),
    last_success TEXT NOT NULL DEFAULT '',
    next_due TEXT NOT NULL DEFAULT '',
    attention TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);
INSERT INTO watches_new SELECT * FROM watches;
DROP TABLE watches;
ALTER TABLE watches_new RENAME TO watches;

-- pr_reviews
CREATE TABLE pr_reviews_new (
    id INTEGER PRIMARY KEY,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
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
, error TEXT NOT NULL DEFAULT '');
INSERT INTO pr_reviews_new SELECT * FROM pr_reviews;
DROP TABLE pr_reviews;
ALTER TABLE pr_reviews_new RENAME TO pr_reviews;
CREATE INDEX pr_review_head ON pr_reviews(repo,number,head_sha,id);
CREATE INDEX pr_review_queue ON pr_reviews(status,id);

-- reruns
CREATE TABLE reruns_new (
    id INTEGER PRIMARY KEY,
    repo TEXT NOT NULL REFERENCES repositories(full_name),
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
INSERT INTO reruns_new SELECT * FROM reruns;
DROP TABLE reruns;
ALTER TABLE reruns_new RENAME TO reruns;
CREATE UNIQUE INDEX rerun_attempt ON reruns(repo,run_id,attempt) WHERE status <> 'refused';

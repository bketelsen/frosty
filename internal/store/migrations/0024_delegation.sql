-- One owner delegation lets a designated MCP connection send a Frosty PR back
-- (ADR-0032). Only the SHA-256 digest of its credential is kept. At most one
-- delegation is active at a time.
CREATE TABLE delegations (
    id INTEGER PRIMARY KEY,
    node TEXT NOT NULL CHECK(node <> ''),
    secret_digest TEXT NOT NULL UNIQUE CHECK(length(secret_digest) = 64),
    created_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX one_active_delegation ON delegations(revoked_at) WHERE revoked_at = '';

-- Each call by a delegate leaves one row: who, which task and head, a digest
-- of the comments (never the text), a fixed outcome code and when.
CREATE TABLE delegate_audit (
    id INTEGER PRIMARY KEY,
    delegation_id INTEGER NOT NULL REFERENCES delegations(id),
    task_id INTEGER NOT NULL,
    head TEXT NOT NULL,
    comments_digest TEXT NOT NULL,
    outcome TEXT NOT NULL,
    at TEXT NOT NULL
);
-- At most one delegated round is accepted for a task and head.
CREATE UNIQUE INDEX one_delegated_round ON delegate_audit(task_id, head) WHERE outcome IN ('queued', 'waiting_for_owner');

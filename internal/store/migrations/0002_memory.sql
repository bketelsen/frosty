CREATE TABLE watches (
    repo TEXT PRIMARY KEY,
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

-- A snapshot and its ordered evidence are immutable and always read together.
CREATE TABLE snapshots (
    id TEXT PRIMARY KEY,
    repo TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    snapshot TEXT NOT NULL,
    items TEXT NOT NULL
);
CREATE INDEX snapshots_latest ON snapshots(repo, observed_at DESC);

CREATE TABLE findings (
    key TEXT PRIMARY KEY,
    repo TEXT NOT NULL,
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

CREATE TABLE initiatives (
    key TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    summary TEXT NOT NULL CHECK(length(trim(summary)) > 0),
    done_when TEXT NOT NULL CHECK(length(trim(done_when)) > 0),
    status TEXT NOT NULL CHECK(status IN ('proposed','active','done','dropped')),
    position INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE milestones (
    key TEXT PRIMARY KEY,
    initiative TEXT NOT NULL REFERENCES initiatives(key),
    title TEXT NOT NULL,
    acceptance TEXT NOT NULL,
    evidence TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('planned','in_progress','done','dropped')),
    prerequisites TEXT NOT NULL,
    position INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX milestone_order ON milestones(initiative, position, key);

CREATE TABLE links (
    from_ref TEXT NOT NULL,
    to_ref TEXT NOT NULL,
    relation TEXT NOT NULL,
    url TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(from_ref, to_ref, relation)
);
CREATE INDEX links_to ON links(to_ref);

CREATE TABLE notes (
    id INTEGER PRIMARY KEY,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    source TEXT NOT NULL,
    scope TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

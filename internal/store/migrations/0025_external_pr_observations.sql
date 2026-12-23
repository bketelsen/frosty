-- Open pull requests that Frosty did not create, as the watch loop last read
-- them from GitHub (ADR-0033), and the once-only record of automatic
-- Dependabot advisory reviews.
CREATE TABLE external_prs (
    repo TEXT NOT NULL,
    number INTEGER NOT NULL CHECK(number > 0),
    class TEXT NOT NULL CHECK(class IN ('contributor','automation','dependabot')),
    author_login TEXT NOT NULL DEFAULT '',
    author_type TEXT NOT NULL DEFAULT '',
    author_id INTEGER NOT NULL DEFAULT 0,
    draft INTEGER NOT NULL DEFAULT 0,
    head_sha TEXT NOT NULL DEFAULT '',
    head_repo TEXT NOT NULL DEFAULT '',
    base_sha TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    github_created_at TEXT NOT NULL DEFAULT '',
    github_updated_at TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'open' CHECK(state IN ('open','closed')),
    -- stale: the last read did not confirm this row; last_seen says when one did.
    stale INTEGER NOT NULL DEFAULT 0,
    first_seen TEXT NOT NULL,
    last_seen TEXT NOT NULL,
    PRIMARY KEY (repo, number)
);
CREATE INDEX external_prs_open ON external_prs(state, repo);

-- One row per repository: how the latest pull request read ended.
CREATE TABLE external_pr_scans (
    repo TEXT PRIMARY KEY,
    scanned_at TEXT NOT NULL,
    complete INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
);

-- A head that was queued, or already had an advisory review, is never queued
-- automatically again. The primary key is the atomic once-only guard.
CREATE TABLE dependabot_vets (
    repo TEXT NOT NULL,
    number INTEGER NOT NULL,
    head_sha TEXT NOT NULL,
    review_id INTEGER NOT NULL DEFAULT 0,
    queued_at TEXT NOT NULL,
    PRIMARY KEY (repo, number, head_sha)
);

-- Memory schema phase 2, part 1: groups of repositories. A repository can be
-- in several groups. group_members.repo is COLLATE NOCASE, like
-- repositories.full_name, so one repository can't be a member twice under two
-- spellings.
CREATE TABLE groups (
    key        TEXT PRIMARY KEY CHECK (key GLOB '[a-z0-9]*' AND key NOT GLOB '*[^a-z0-9-]*'),
    title      TEXT NOT NULL CHECK (length(trim(title)) > 0),
    purpose    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE group_members (
    group_key TEXT NOT NULL REFERENCES groups(key) ON DELETE CASCADE,
    repo      TEXT NOT NULL COLLATE NOCASE REFERENCES repositories(full_name) ON DELETE CASCADE,
    PRIMARY KEY (group_key, repo)
);
CREATE INDEX group_members_repo ON group_members(repo);

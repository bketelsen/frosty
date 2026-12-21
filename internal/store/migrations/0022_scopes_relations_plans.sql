-- frosty:foreign-keys-off
-- Memory schema phase 3, with the planning design's tables.
-- 1. Findings and initiatives are scoped like memories. Each finding's repo
--    becomes one repository scope and the column goes; initiatives start
--    unscoped.
-- 2. Loose links become typed relations where a typed home exists: milestone
--    prerequisites, the PRs that fixed a finding, and the findings that block
--    an initiative. Milestone prerequisite text that names no other milestone
--    moves into its evidence. links is kept, read-only, as links_legacy.
-- 3. Planning's tables, which nothing writes until the release loop ships.

-- 1. Scopes ------------------------------------------------------------------

CREATE TABLE finding_scopes (
    finding_key TEXT NOT NULL REFERENCES findings(key) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('org','group','repository')),
    group_key   TEXT REFERENCES groups(key),
    repo        TEXT COLLATE NOCASE REFERENCES repositories(full_name),
    CHECK ((kind = 'org'        AND group_key IS NULL     AND repo IS NULL)
        OR (kind = 'group'      AND group_key IS NOT NULL AND repo IS NULL)
        OR (kind = 'repository' AND group_key IS NULL     AND repo IS NOT NULL))
);
CREATE UNIQUE INDEX finding_scope_org   ON finding_scopes(finding_key) WHERE kind = 'org';
CREATE UNIQUE INDEX finding_scope_group ON finding_scopes(finding_key, group_key) WHERE kind = 'group';
CREATE UNIQUE INDEX finding_scope_repo  ON finding_scopes(finding_key, repo) WHERE kind = 'repository';
CREATE INDEX finding_scopes_finding ON finding_scopes(finding_key);
CREATE INDEX finding_scopes_repo    ON finding_scopes(repo)      WHERE kind = 'repository';
CREATE INDEX finding_scopes_group   ON finding_scopes(group_key) WHERE kind = 'group';
CREATE TRIGGER finding_scopes_org_alone BEFORE INSERT ON finding_scopes
WHEN NEW.kind = 'org' AND EXISTS (SELECT 1 FROM finding_scopes WHERE finding_key = NEW.finding_key AND kind <> 'org')
BEGIN
    SELECT RAISE(ABORT, 'an org scope cannot be combined with group or repository scopes');
END;
CREATE TRIGGER finding_scopes_org_exclusive BEFORE INSERT ON finding_scopes
WHEN NEW.kind <> 'org' AND EXISTS (SELECT 1 FROM finding_scopes WHERE finding_key = NEW.finding_key AND kind = 'org')
BEGIN
    SELECT RAISE(ABORT, 'a finding with an org scope cannot also have group or repository scopes');
END;
CREATE TRIGGER finding_scopes_replace_only BEFORE UPDATE ON finding_scopes
BEGIN
    SELECT RAISE(ABORT, 'finding scopes are replaced, not updated');
END;

INSERT INTO finding_scopes(finding_key, kind, repo)
    SELECT key, 'repository', repo FROM findings;

CREATE TABLE findings_new (
    key TEXT PRIMARY KEY,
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
INSERT INTO findings_new(key, title, problem, source_url, status, defer_reason, revisit_when, resolution, created_at, updated_at)
    SELECT key, title, problem, source_url, status, defer_reason, revisit_when, resolution, created_at, updated_at FROM findings;
DROP TABLE findings;
ALTER TABLE findings_new RENAME TO findings;

CREATE TABLE initiative_scopes (
    initiative_key TEXT NOT NULL REFERENCES initiatives(key) ON DELETE CASCADE,
    kind           TEXT NOT NULL CHECK (kind IN ('org','group','repository')),
    group_key      TEXT REFERENCES groups(key),
    repo           TEXT COLLATE NOCASE REFERENCES repositories(full_name),
    CHECK ((kind = 'org'        AND group_key IS NULL     AND repo IS NULL)
        OR (kind = 'group'      AND group_key IS NOT NULL AND repo IS NULL)
        OR (kind = 'repository' AND group_key IS NULL     AND repo IS NOT NULL))
);
CREATE UNIQUE INDEX initiative_scope_org   ON initiative_scopes(initiative_key) WHERE kind = 'org';
CREATE UNIQUE INDEX initiative_scope_group ON initiative_scopes(initiative_key, group_key) WHERE kind = 'group';
CREATE UNIQUE INDEX initiative_scope_repo  ON initiative_scopes(initiative_key, repo) WHERE kind = 'repository';
CREATE INDEX initiative_scopes_initiative ON initiative_scopes(initiative_key);
CREATE INDEX initiative_scopes_repo       ON initiative_scopes(repo)      WHERE kind = 'repository';
CREATE INDEX initiative_scopes_group      ON initiative_scopes(group_key) WHERE kind = 'group';
CREATE TRIGGER initiative_scopes_org_alone BEFORE INSERT ON initiative_scopes
WHEN NEW.kind = 'org' AND EXISTS (SELECT 1 FROM initiative_scopes WHERE initiative_key = NEW.initiative_key AND kind <> 'org')
BEGIN
    SELECT RAISE(ABORT, 'an org scope cannot be combined with group or repository scopes');
END;
CREATE TRIGGER initiative_scopes_org_exclusive BEFORE INSERT ON initiative_scopes
WHEN NEW.kind <> 'org' AND EXISTS (SELECT 1 FROM initiative_scopes WHERE initiative_key = NEW.initiative_key AND kind = 'org')
BEGIN
    SELECT RAISE(ABORT, 'an initiative with an org scope cannot also have group or repository scopes');
END;
CREATE TRIGGER initiative_scopes_replace_only BEFORE UPDATE ON initiative_scopes
BEGIN
    SELECT RAISE(ABORT, 'initiative scopes are replaced, not updated');
END;

-- 2. Typed relations ---------------------------------------------------------

CREATE TABLE milestone_dependencies (
    milestone    TEXT NOT NULL REFERENCES milestones(key) ON DELETE CASCADE,
    prerequisite TEXT NOT NULL REFERENCES milestones(key),
    PRIMARY KEY (milestone, prerequisite),
    CHECK (milestone <> prerequisite)
);
CREATE INDEX milestone_dependencies_prerequisite ON milestone_dependencies(prerequisite);

-- Prerequisite text that names another milestone's key becomes a row: the
-- exact key, or the trimmed text when no key matches exactly. Any other
-- text, a list of keys included, is kept in the milestone's evidence. Keys
-- that look like credentials, which the store refuses as relation keys, and
-- rows that would form a cycle, which the store also refuses, stay text.
INSERT INTO milestone_dependencies(milestone, prerequisite)
    SELECT m.key, p.key FROM milestones m JOIN milestones p
        ON p.key <> m.key AND frosty_scrub(p.key) = p.key
       AND (p.key = m.prerequisites
            OR (p.key = trim(m.prerequisites, ' ' || char(9, 10, 13)) AND NOT EXISTS (SELECT 1 FROM milestones x WHERE x.key = m.prerequisites)));
WITH RECURSIVE reach(start, k) AS (
    SELECT milestone, prerequisite FROM milestone_dependencies
    UNION SELECT r.start, d.prerequisite FROM reach r JOIN milestone_dependencies d ON d.milestone = r.k)
DELETE FROM milestone_dependencies
 WHERE EXISTS (SELECT 1 FROM reach WHERE reach.start = milestone_dependencies.prerequisite AND reach.k = milestone_dependencies.milestone);
UPDATE milestones
   SET evidence = CASE WHEN length(trim(evidence)) = 0 THEN '' ELSE evidence || char(10, 10) END
               || 'Prerequisites (text): ' || frosty_scrub(trim(prerequisites, ' ' || char(9, 10, 13)))
 WHERE length(trim(prerequisites, ' ' || char(9, 10, 13))) > 0
   AND NOT EXISTS (SELECT 1 FROM milestone_dependencies d WHERE d.milestone = milestones.key);

CREATE TABLE milestones_new (
    key TEXT PRIMARY KEY,
    initiative TEXT NOT NULL REFERENCES initiatives(key),
    title TEXT NOT NULL,
    acceptance TEXT NOT NULL,
    evidence TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('planned','in_progress','done','dropped')),
    position INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
INSERT INTO milestones_new(key, initiative, title, acceptance, evidence, status, position, created_at, updated_at)
    SELECT key, initiative, title, acceptance, evidence, status, position, created_at, updated_at FROM milestones;
DROP TABLE milestones;
ALTER TABLE milestones_new RENAME TO milestones;
CREATE INDEX milestone_order ON milestones(initiative, position, key);

-- finding_fixes also covers PRs Frosty didn't open.
CREATE TABLE finding_fixes (
    finding_key TEXT NOT NULL REFERENCES findings(key) ON DELETE CASCADE,
    repo        TEXT NOT NULL COLLATE NOCASE REFERENCES repositories(full_name),
    number      INTEGER NOT NULL CHECK (number > 0),
    PRIMARY KEY (finding_key, repo, number)
);
CREATE INDEX finding_fixes_repo ON finding_fixes(repo, number);

-- "finding:K fixed by pr:owner/repo#N" links, for findings that exist and
-- refs that parse. N may carry a plus sign, which the old link tool accepted,
-- and earlier builds' tests spelled the relation "fixed-by".
CREATE TEMP TABLE fix_refs AS
    SELECT finding_key, repo, CAST(ltrim(num, '+') AS INTEGER) AS number FROM (
        SELECT substr(from_ref, 9) AS finding_key,
               lower(substr(to_ref, 4, instr(to_ref, '#') - 4)) AS repo,
               substr(to_ref, instr(to_ref, '#') + 1) AS num
          FROM links
         WHERE from_ref LIKE 'finding:%' AND to_ref LIKE 'pr:%#%' AND (relation LIKE 'fixed by%' OR relation LIKE 'fixed-by%'))
     WHERE finding_key IN (SELECT key FROM findings)
       AND repo GLOB '?*/?*' AND repo NOT GLOB '*/*/*' AND repo NOT GLOB '*[^a-z0-9._/-]*'
       AND ltrim(num, '+') GLOB '[0-9]*' AND ltrim(num, '+') NOT GLOB '*[^0-9]*' AND length(num) - length(ltrim(num, '+')) <= 1
       AND CAST(ltrim(num, '+') AS INTEGER) > 0;
INSERT OR IGNORE INTO repositories(full_name, created_at, updated_at)
    SELECT DISTINCT repo, strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM fix_refs;
INSERT OR IGNORE INTO finding_fixes(finding_key, repo, number) SELECT finding_key, repo, number FROM fix_refs;
DROP TABLE fix_refs;

CREATE TABLE initiative_blockers (
    initiative  TEXT NOT NULL REFERENCES initiatives(key) ON DELETE CASCADE,
    finding_key TEXT NOT NULL REFERENCES findings(key),
    PRIMARY KEY (initiative, finding_key)
);
CREATE INDEX initiative_blockers_finding ON initiative_blockers(finding_key);

-- "initiative:I blocked by finding:K" links, where both exist and neither
-- key looks like a credential.
INSERT OR IGNORE INTO initiative_blockers(initiative, finding_key)
    SELECT substr(from_ref, 12), substr(to_ref, 9) FROM links
     WHERE from_ref LIKE 'initiative:%' AND to_ref LIKE 'finding:%' AND relation LIKE 'blocked by%'
       AND substr(from_ref, 12) IN (SELECT key FROM initiatives)
       AND substr(to_ref, 9) IN (SELECT key FROM findings)
       AND frosty_scrub(substr(from_ref, 12)) = substr(from_ref, 12)
       AND frosty_scrub(substr(to_ref, 9)) = substr(to_ref, 9);

-- The rest (milestone-to-batch URLs of a dropped initiative) stays as history.
ALTER TABLE links RENAME TO links_legacy;
CREATE TRIGGER links_legacy_no_insert BEFORE INSERT ON links_legacy
BEGIN
    SELECT RAISE(ABORT, 'links_legacy is read-only');
END;
CREATE TRIGGER links_legacy_no_update BEFORE UPDATE ON links_legacy
BEGIN
    SELECT RAISE(ABORT, 'links_legacy is read-only');
END;
CREATE TRIGGER links_legacy_no_delete BEFORE DELETE ON links_legacy
BEGIN
    SELECT RAISE(ABORT, 'links_legacy is read-only');
END;

-- 3. Planning ----------------------------------------------------------------

-- Kinds are rows, so adding one is an INSERT, not a table rebuild.
CREATE TABLE plan_dependency_kinds (value TEXT PRIMARY KEY);
INSERT INTO plan_dependency_kinds(value) VALUES ('merged'), ('released');

CREATE TABLE plan_stages (
    id          INTEGER PRIMARY KEY,
    milestone   TEXT NOT NULL REFERENCES milestones(key),
    position    INTEGER NOT NULL,
    title       TEXT NOT NULL CHECK (length(trim(title)) > 0),
    status      TEXT NOT NULL DEFAULT 'drafting'
                CHECK (status IN ('drafting','planned','held','submitted','done','dropped')),
    hold_reason TEXT NOT NULL DEFAULT '',
    batch_id    INTEGER REFERENCES batches(id),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE (milestone, position),
    CHECK (status <> 'held' OR length(trim(hold_reason)) > 0)
);
CREATE INDEX plan_stages_status ON plan_stages(status);
CREATE INDEX plan_stages_batch ON plan_stages(batch_id) WHERE batch_id IS NOT NULL;

CREATE TABLE plan_steps (
    id              INTEGER PRIMARY KEY,
    stage           INTEGER NOT NULL REFERENCES plan_stages(id),
    position        INTEGER NOT NULL,
    name            TEXT NOT NULL UNIQUE,
    repo            TEXT NOT NULL COLLATE NOCASE REFERENCES repositories(full_name),
    kind            TEXT NOT NULL CHECK (kind IN ('frosty','by_hand')),
    assignee        TEXT CHECK (assignee IN ('brian','claude')),
    title           TEXT NOT NULL CHECK (length(trim(title)) > 0),
    spec            TEXT NOT NULL DEFAULT '',
    check_command   TEXT NOT NULL DEFAULT '',
    coder           TEXT NOT NULL DEFAULT '',
    reviewer        TEXT NOT NULL DEFAULT '',
    budget          INTEGER CHECK (budget BETWEEN 1 AND 10),
    base_branch     TEXT NOT NULL DEFAULT '',
    checked_base    TEXT NOT NULL DEFAULT '',
    checked_at      TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'planned'
                    CHECK (status IN ('planned','submitted','stuck','met','failed','dropped')),
    evidence        TEXT NOT NULL DEFAULT '',
    evidence_commit TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    UNIQUE (stage, position),
    CHECK ((kind = 'by_hand') = (assignee IS NOT NULL)),
    CHECK (kind = 'by_hand' OR (length(trim(spec)) > 0 AND length(trim(check_command)) > 0
        AND budget IS NOT NULL AND length(trim(base_branch)) > 0
        AND length(trim(coder)) > 0 AND length(trim(reviewer)) > 0)),
    CHECK (kind = 'frosty' OR status <> 'met' OR length(trim(evidence)) > 0)
);
CREATE INDEX plan_steps_repo ON plan_steps(repo);

-- Every task that delivered a step; the highest position is current.
CREATE TABLE plan_step_tasks (
    step     INTEGER NOT NULL REFERENCES plan_steps(id),
    task     INTEGER NOT NULL UNIQUE REFERENCES tasks(id),
    position INTEGER NOT NULL,
    PRIMARY KEY (step, position)
);

CREATE TABLE plan_step_dependencies (
    step         INTEGER NOT NULL REFERENCES plan_steps(id) ON DELETE CASCADE,
    prerequisite INTEGER NOT NULL REFERENCES plan_steps(id),
    kind         TEXT NOT NULL REFERENCES plan_dependency_kinds(value),
    PRIMARY KEY (step, prerequisite),
    CHECK (step <> prerequisite)
);
CREATE INDEX plan_step_dependencies_prerequisite ON plan_step_dependencies(prerequisite);

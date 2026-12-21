-- Memory schema phase 2, part 2: typed memories, each scoped to the
-- organization, to groups or to repositories. Notes stay until the next
-- change moves them here. memory_types.position orders "what applies to a
-- repository". memory_scopes.repo is COLLATE NOCASE, like
-- repositories.full_name, so one repository can't be a scope twice under two
-- spellings.
CREATE TABLE memory_types (
    value     TEXT PRIMARY KEY,
    authority TEXT NOT NULL CHECK (authority IN ('brian','anyone')),
    position  INTEGER NOT NULL UNIQUE
);
INSERT INTO memory_types VALUES
  ('decision','brian',1),('principle','brian',2),('goal','brian',3),
  ('question','anyone',4),('aspiration','anyone',5),('fact','anyone',6);

CREATE TABLE memories (
    id            INTEGER PRIMARY KEY,
    type          TEXT NOT NULL REFERENCES memory_types(value),
    title         TEXT NOT NULL CHECK (length(trim(title)) > 0),
    body          TEXT NOT NULL,
    rationale     TEXT NOT NULL DEFAULT '',
    source        TEXT NOT NULL CHECK (length(trim(source)) > 0),
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','retired','superseded','promoted')),
    revisit_when  TEXT NOT NULL DEFAULT '',
    superseded_by INTEGER REFERENCES memories(id),
    promoted_to   TEXT REFERENCES initiatives(key),
    ended_reason  TEXT NOT NULL DEFAULT '',
    ended_at      TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    CHECK ((status = 'superseded') = (superseded_by IS NOT NULL)),
    CHECK ((status = 'promoted')  = (promoted_to IS NOT NULL)),
    CHECK (status <> 'retired' OR length(trim(ended_reason)) > 0),
    CHECK (superseded_by IS NULL OR superseded_by <> id)
);

CREATE TABLE memory_scopes (
    memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    kind      TEXT NOT NULL CHECK (kind IN ('org','group','repository')),
    group_key TEXT REFERENCES groups(key),
    repo      TEXT COLLATE NOCASE REFERENCES repositories(full_name),
    CHECK ((kind = 'org'        AND group_key IS NULL     AND repo IS NULL)
        OR (kind = 'group'      AND group_key IS NOT NULL AND repo IS NULL)
        OR (kind = 'repository' AND group_key IS NULL     AND repo IS NOT NULL))
);
CREATE UNIQUE INDEX memory_scope_org   ON memory_scopes(memory_id) WHERE kind = 'org';
CREATE UNIQUE INDEX memory_scope_group ON memory_scopes(memory_id, group_key) WHERE kind = 'group';
CREATE UNIQUE INDEX memory_scope_repo  ON memory_scopes(memory_id, repo) WHERE kind = 'repository';
-- The partial indexes above can't serve a lookup by memory_id alone: reading
-- a memory's scopes, replacing them, or the cascade from memories.
CREATE INDEX memory_scopes_memory ON memory_scopes(memory_id);
CREATE INDEX memory_scopes_repo  ON memory_scopes(repo)      WHERE kind = 'repository';
CREATE INDEX memory_scopes_group ON memory_scopes(group_key) WHERE kind = 'group';

-- An org scope stands alone. The store also refuses the mix with a clearer
-- message; these keep raw SQL honest.
CREATE TRIGGER memory_scopes_org_alone BEFORE INSERT ON memory_scopes
WHEN NEW.kind = 'org' AND EXISTS (SELECT 1 FROM memory_scopes WHERE memory_id = NEW.memory_id AND kind <> 'org')
BEGIN
    SELECT RAISE(ABORT, 'an org scope cannot be combined with group or repository scopes');
END;
CREATE TRIGGER memory_scopes_org_exclusive BEFORE INSERT ON memory_scopes
WHEN NEW.kind <> 'org' AND EXISTS (SELECT 1 FROM memory_scopes WHERE memory_id = NEW.memory_id AND kind = 'org')
BEGIN
    SELECT RAISE(ABORT, 'a memory with an org scope cannot also have group or repository scopes');
END;
-- Scope rows are replaced, never updated: an update could get round the two
-- triggers above.
CREATE TRIGGER memory_scopes_replace_only BEFORE UPDATE ON memory_scopes
BEGIN
    SELECT RAISE(ABORT, 'memory scopes are replaced, not updated');
END;

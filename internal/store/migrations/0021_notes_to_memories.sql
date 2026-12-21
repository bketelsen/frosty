-- Memory schema phase 2, part 3: every note becomes a memory, and notes go.
-- Type: decision only when the title is marked as one ("Decision: ..." or
-- "...: Brian's decisions ...") and the source attributes it to Brian ("Brian",
-- "Brian, ..." or "Brian's ..."), since decisions come only from his words;
-- anything else, ambiguous notes included, is a fact. Scope: the
-- repository the note names, when it is registered, otherwise the org, with
-- the note's scope text kept in the source so the broadening can be seen and
-- corrected. Text is scrubbed with frosty_scrub (redact.Scrub), as agent
-- writes are.
-- Memory ids are offset past any memory that already exists, and links that
-- name a note are rewritten to name its memory. Scopes are trimmed of
-- spaces, tabs and line breaks, which notes stored as given.
CREATE TEMP TABLE note_memory AS
    SELECT id AS note_id, id + (SELECT coalesce(max(id), 0) FROM memories) AS memory_id FROM notes;

INSERT INTO memories(id, type, title, body, source, created_at, updated_at)
SELECT nm.memory_id,
       CASE WHEN (lower(n.title) LIKE 'decision:%' OR lower(n.title) LIKE '%: brian''s decisions%')
                 AND (lower(n.source) = 'brian' OR lower(n.source) LIKE 'brian,%' OR lower(n.source) LIKE 'brian''s %')
            THEN 'decision' ELSE 'fact' END,
       -- A blank title or source falls back to "note N". length() stops at a
       -- NUL, as the destination CHECKs do.
       CASE WHEN length(trim(n.title, ' ' || char(9, 10, 13))) > 0 THEN frosty_scrub(n.title) ELSE 'note ' || n.id END,
       frosty_scrub(n.body),
       CASE WHEN length(trim(n.source, ' ' || char(9, 10, 13))) > 0 THEN frosty_scrub(n.source) ELSE 'note ' || n.id END
       || CASE WHEN length(trim(n.scope, ' ' || char(9, 10, 13))) > 0
                 AND NOT EXISTS (SELECT 1 FROM repositories r WHERE r.full_name = trim(n.scope, ' ' || char(9, 10, 13)))
               THEN ' (note scope: ' || frosty_scrub(trim(n.scope, ' ' || char(9, 10, 13))) || ')' ELSE '' END,
       n.created_at, n.updated_at
FROM notes n JOIN note_memory nm ON nm.note_id = n.id;

-- repositories.full_name is COLLATE NOCASE, so the match ignores case.
INSERT INTO memory_scopes(memory_id, kind, repo)
SELECT nm.memory_id, 'repository', r.full_name
FROM notes n JOIN note_memory nm ON nm.note_id = n.id JOIN repositories r ON r.full_name = trim(n.scope, ' ' || char(9, 10, 13));

INSERT INTO memory_scopes(memory_id, kind)
SELECT nm.memory_id, 'org'
FROM notes n JOIN note_memory nm ON nm.note_id = n.id
WHERE NOT EXISTS (SELECT 1 FROM repositories r WHERE r.full_name = trim(n.scope, ' ' || char(9, 10, 13)));

-- Early builds stored note refs as given and looked a note up with
-- id = <text after "note:">, so note:01, note: 1 and note:+1 all named note 1.
-- The rewrite resolves refs the same way: note_id has INTEGER affinity, which
-- SQLite applies to the text in the comparison. A rewrite that would
-- duplicate a link is skipped, and any note ref left (such a duplicate, or a
-- note that no longer exists) is dropped, since note refs stop resolving.
UPDATE OR IGNORE links SET from_ref = (SELECT 'memory:' || memory_id FROM note_memory
    WHERE note_id = substr(links.from_ref, 6))
WHERE from_ref LIKE 'note:%' AND EXISTS (SELECT 1 FROM note_memory WHERE note_id = substr(links.from_ref, 6));
UPDATE OR IGNORE links SET to_ref = (SELECT 'memory:' || memory_id FROM note_memory
    WHERE note_id = substr(links.to_ref, 6))
WHERE to_ref LIKE 'note:%' AND EXISTS (SELECT 1 FROM note_memory WHERE note_id = substr(links.to_ref, 6));
DELETE FROM links WHERE from_ref LIKE 'note:%' OR to_ref LIKE 'note:%';

DROP TABLE note_memory;
DROP TABLE notes;

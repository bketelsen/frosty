-- Memory schema phase 2, part 3: every note becomes a memory, and notes go.
-- Type: decision when the title says so, otherwise fact. Scope: the
-- repository the note names, when it is registered, otherwise the org.
-- Memory ids are offset past any memory that already exists, and links that
-- name a note are rewritten to name its memory.
CREATE TEMP TABLE note_memory AS
    SELECT id AS note_id, id + (SELECT coalesce(max(id), 0) FROM memories) AS memory_id FROM notes;

INSERT INTO memories(id, type, title, body, source, created_at, updated_at)
SELECT nm.memory_id,
       CASE WHEN lower(n.title) LIKE '%decision%' THEN 'decision' ELSE 'fact' END,
       CASE WHEN trim(n.title) = '' THEN 'note ' || n.id ELSE n.title END,
       n.body,
       CASE WHEN trim(n.source) = '' THEN 'note ' || n.id ELSE n.source END,
       n.created_at, n.updated_at
FROM notes n JOIN note_memory nm ON nm.note_id = n.id;

-- repositories.full_name is COLLATE NOCASE, so the match ignores case.
INSERT INTO memory_scopes(memory_id, kind, repo)
SELECT nm.memory_id, 'repository', r.full_name
FROM notes n JOIN note_memory nm ON nm.note_id = n.id JOIN repositories r ON r.full_name = trim(n.scope);

INSERT INTO memory_scopes(memory_id, kind)
SELECT nm.memory_id, 'org'
FROM notes n JOIN note_memory nm ON nm.note_id = n.id
WHERE NOT EXISTS (SELECT 1 FROM repositories r WHERE r.full_name = trim(n.scope));

UPDATE links SET from_ref = (SELECT 'memory:' || memory_id FROM note_memory WHERE 'note:' || note_id = links.from_ref)
WHERE from_ref IN (SELECT 'note:' || note_id FROM note_memory);
UPDATE links SET to_ref = (SELECT 'memory:' || memory_id FROM note_memory WHERE 'note:' || note_id = links.to_ref)
WHERE to_ref IN (SELECT 'note:' || note_id FROM note_memory);

DROP TABLE note_memory;
DROP TABLE notes;
